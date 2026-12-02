package ui

// P3c: HTTP-слой переноса SEN — preflight, чтение и управление заданием. Коды 400/401/404/409
// проверяются через настоящий роутер панели (JWT), как у networks/rotation.

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/maeneko/forgetting/internal/jsjson"
)

// migrationOfflinePanel — панель с сервером 0 (в сети) и 1 (нода без соединения).
func migrationOfflinePanel(t *testing.T) (*App, *Sub, *fakeMigrationCtrl) {
	t.Helper()
	a, s, _, _ := newUsageTest(t, 2)
	fake := newFakeMigrationCtrl()
	s.ctrlFor = fake.ctrlFor
	// Нода 1 есть в реестре, но без соединения — preflight должен отказать 409.
	a.nodes.mu.Lock()
	delete(a.nodes.conns, 1)
	a.nodes.mu.Unlock()
	mustExec(t, a.db, `INSERT INTO server_profiles (server_id, profile, updated_at) VALUES (0, ?, 1)`,
		`{"name":"VPN","endpoint":"198.51.100.1:51820","server_pub":"S0",`+
			`"slots":[{"name":"awg1","kind":"vpn"},{"name":"sen0","kind":"sen"}],"active_slot":"awg1"}`)
	mustExec(t, a.db, "INSERT INTO server_state (server_id, active_slot, updated_at) VALUES (0, 'awg1', 1)")
	seedDevice(t, a.db)
	mustExec(t, a.db, `INSERT INTO device_peers (device_id, server_id, slot, state, peer_pub, ip, psk)
        VALUES (1, 0, 'awg1', 'active', 'PUB1', '10.9.0.2', 'PSK1')`)
	fake.put("awg1", "PUB1", "10.9.0.2", "PSK1", 0, 0, 0)
	return a, s, fake
}

func TestMigrationLegacyPreflight(t *testing.T) {
	a, _, fake := migrationOfflinePanel(t)
	app := a.routes()
	tok := a.sign()

	if code, _, _ := migrationHTTP(t, app, "POST", "/ui/migrations/legacy-sen", "", `{"server_id":0,"to_slot":"sen0"}`); code != 401 {
		t.Fatalf("без токена: %d", code)
	}
	if code, _, _ := migrationHTTP(t, app, "GET", "/ui/migrations", "", ""); code != 401 {
		t.Fatalf("GET без токена: %d", code)
	}

	cases := []struct {
		name, body string
		code       int
	}{
		{"нет server_id", `{"to_slot":"sen0"}`, 400},
		{"server_id не число", `{"server_id":"x","to_slot":"sen0"}`, 400},
		{"нет to_slot", `{"server_id":0}`, 400},
		{"кривой to_slot", `{"server_id":0,"to_slot":"SEN!"}`, 400},
		{"hard не bool", `{"server_id":0,"to_slot":"sen0","hard":"yes"}`, 400},
		{"неизвестный сервер", `{"server_id":9,"to_slot":"sen0"}`, 404},
		{"сервер офлайн", `{"server_id":1,"to_slot":"sen0"}`, 409},
		{"to == активный", `{"server_id":0,"to_slot":"awg1"}`, 409},
		{"канала нет в ctrl", `{"server_id":0,"to_slot":"sen9"}`, 404},
	}
	for _, tc := range cases {
		if code, out, _ := migrationHTTP(t, app, "POST", "/ui/migrations/legacy-sen", tok, tc.body); code != tc.code {
			t.Errorf("%s: %d %v, ожидали %d", tc.name, code, out, tc.code)
		}
	}

	fake.addSlot("vpn2", "vpn")
	if code, out, _ := migrationHTTP(t, app, "POST", "/ui/migrations/legacy-sen", tok,
		`{"server_id":0,"to_slot":"vpn2"}`); code != 400 {
		t.Fatalf("не-SEN канал: %d %v", code, out)
	}

	// Успех: 202 и одно задание на одно устройство.
	code, out, raw := migrationHTTP(t, app, "POST", "/ui/migrations/legacy-sen", tok,
		`{"server_id":0,"to_slot":"sen0"}`)
	if code != 202 || field(out, "job_id") == nil || field(out, "total") != float64(1) {
		t.Fatalf("preflight: %d %v", code, out)
	}
	jobID := int64(field(out, "job_id").(float64))
	if strings.Contains(raw, "PUB1") || strings.Contains(raw, "PSK") {
		t.Fatalf("в ответе preflight секреты: %s", raw)
	}
	// Повтор с той же целью — то же задание.
	if code, again, _ := migrationHTTP(t, app, "POST", "/ui/migrations/legacy-sen", tok,
		`{"server_id":0,"to_slot":"sen0"}`); code != 202 || field(again, "job_id") != float64(jobID) {
		t.Fatalf("повтор: %d %v", code, again)
	}
	// Другой активный перенос — 409.
	fake.addSlot("sen1", "sen")
	if code, out, _ := migrationHTTP(t, app, "POST", "/ui/migrations/legacy-sen", tok,
		`{"server_id":0,"to_slot":"sen1"}`); code != 409 {
		t.Fatalf("второй перенос: %d %v", code, out)
	}
}

func TestMigrationLegacyPreflightRotationAndCycle(t *testing.T) {
	a, _, _ := migrationOfflinePanel(t)
	app := a.routes()
	tok := a.sign()
	mustExec(t, a.db, "UPDATE server_state SET cycle_id = 'rotation-run:7' WHERE server_id = 0")
	if code, out, _ := migrationHTTP(t, app, "POST", "/ui/migrations/legacy-sen", tok,
		`{"server_id":0,"to_slot":"sen0"}`); code != 409 {
		t.Fatalf("активная ротация: %d %v", code, out)
	}
}

func TestMigrationsReadAndGuard(t *testing.T) {
	a, s, _ := migrationOfflinePanel(t)
	app := a.routes()
	tok := a.sign()

	if code, out, _ := migrationHTTP(t, app, "POST", "/ui/migrations/legacy-sen", tok,
		`{"server_id":0,"to_slot":"sen0"}`); code != 202 {
		t.Fatalf("задание: %d %v", code, out)
	}
	jobID := s.maintenanceJob(1).ID

	code, out, raw := migrationHTTP(t, app, "GET", "/ui/migrations?server=0", tok, "")
	if code != 200 {
		t.Fatalf("список: %d %v", code, out)
	}
	jobs := arr(field(out, "jobs"))
	if len(jobs) != 1 {
		t.Fatalf("заданий %d, ожидали 1: %v", len(jobs), jobs)
	}
	job, _ := jobs[0].(jsjson.Object)
	if field(job, "id") != float64(jobID) || field(job, "from") != "awg1" || field(job, "to") != "sen0" {
		t.Fatalf("задание в списке: %v", job)
	}
	moves := arr(field(job, "moves"))
	if len(moves) != 1 {
		t.Fatalf("переносов %d: %v", len(moves), moves)
	}
	if strings.Contains(raw, "PUB1") || strings.Contains(raw, "PSK1") {
		t.Fatalf("в списке секреты: %s", raw)
	}

	if code, out, _ := migrationHTTP(t, app, "GET", "/ui/migrations/999", tok, ""); code != 404 {
		t.Fatalf("чужое задание: %d %v", code, out)
	}
	if code, _, _ := migrationHTTP(t, app, "GET", "/ui/migrations/abc", tok, ""); code != 400 {
		t.Fatalf("кривой id: %d", code)
	}
	if code, out, _ := migrationHTTP(t, app, "GET", "/ui/migrations/1", tok, ""); code != 200 || field(out, "id") != float64(jobID) {
		t.Fatalf("детали: %d %v", code, out)
	}

	// start выполняющегося задания и retry не-failed — 409.
	if code, _, _ := migrationHTTP(t, app, "POST", "/ui/migrations/1/retry", tok, ""); code != 409 {
		t.Fatalf("retry pending: %d", code)
	}
	mustExec(t, a.db, "UPDATE maintenance_jobs SET state = 'done' WHERE id = ?", jobID)
	if code, _, _ := migrationHTTP(t, app, "POST", "/ui/migrations/1/start", tok, ""); code != 409 {
		t.Fatalf("start done: %d", code)
	}
	if code, _, _ := migrationHTTP(t, app, "POST", "/ui/migrations/1/abort", tok, ""); code != 409 {
		t.Fatalf("abort done: %d", code)
	}
}

func TestMigrationsListUnknownServer(t *testing.T) {
	a, _, _ := migrationOfflinePanel(t)
	app := a.routes()
	if code, _, _ := migrationHTTP(t, app, "GET", "/ui/migrations?server=9", a.sign(), ""); code != 404 {
		t.Fatalf("неизвестный сервер: %d", code)
	}
	if code, _, _ := migrationHTTP(t, app, "GET", "/ui/migrations?server=x", a.sign(), ""); code != 400 {
		t.Fatalf("кривой server: %d", code)
	}
}

// migrationNotAuth — страховка: action-роуты тоже за auth.
func TestMigrationActionsRequireAuth(t *testing.T) {
	a, _, _ := migrationOfflinePanel(t)
	app := a.routes()
	for _, target := range []string{
		"/ui/migrations/1/start", "/ui/migrations/1/retry", "/ui/migrations/1/abort",
	} {
		r := httptest.NewRequest("POST", target, nil)
		w := httptest.NewRecorder()
		app.ServeHTTP(w, r)
		if w.Code != 401 {
			t.Errorf("%s без токена: %d", target, w.Code)
		}
	}
}
