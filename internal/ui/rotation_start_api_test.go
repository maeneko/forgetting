package ui

// P4d: POST /ui/rotation/start и GET /ui/rotation/runs/:id. Проверяются коды, dry-run
// без побочных эффектов и идемпотентность на уникальном индексе.

import (
	"errors"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/maeneko/forgetting/internal/jsjson"
	"github.com/maeneko/forgetting/internal/rotation"
)

func rotationSetOnline(a *App, id int, online bool) {
	a.nodes.mu.Lock()
	defer a.nodes.mu.Unlock()
	if online {
		a.nodes.conns[int64(id)] = &nodeConn{}
		return
	}
	delete(a.nodes.conns, int64(id))
}

func TestRotationStartValidation(t *testing.T) {
	a, _, _ := newRotationApplyFixture(t)
	app := a.routes()
	tok := a.sign()

	for _, body := range []string{`{}`, `{"server_id":"x"}`, `{"server_id":-1}`, `{"server_id":1,"dry_run":"yes"}`} {
		if code, out := rotationCall(t, app, "POST", "/ui/rotation/start", tok, body); code != 400 {
			t.Errorf("%s: %d %v", body, code, out)
		}
	}
	if code, _ := rotationCall(t, app, "POST", "/ui/rotation/start", tok, `{"server_id":99}`); code != 404 {
		t.Errorf("неизвестный сервер: %d", code)
	}
	if code, _ := rotationCall(t, app, "POST", "/ui/rotation/start", "", `{"server_id":1}`); code != 401 {
		t.Errorf("без токена: %d", code)
	}
}

func TestRotationStartDryRunNoSideEffects(t *testing.T) {
	rotationStructuralOn(t)
	a, s, _ := newRotationApplyFixture(t)
	app := a.routes()
	tok := a.sign()

	policy := s.rotationPolicy("server", rotationApplyServer)
	if policy == nil {
		t.Fatal("нет политики")
	}
	before := *policy
	runsBefore, err := s.listServerRuns(rotationApplyServer, 0)
	if err != nil {
		t.Fatal(err)
	}

	code, out := rotationCall(t, app, "POST", "/ui/rotation/start", tok, `{"server_id":1,"dry_run":true}`)
	if code != 200 {
		t.Fatalf("dry_run: %d %v", code, out)
	}
	if field(out, "would_start") != true {
		t.Errorf("would_start = %v (%v)", field(out, "would_start"), field(out, "blocked"))
	}
	plan, _ := field(out, "plan").(jsjson.Object)
	if field(plan, "preset") != "custom" {
		t.Errorf("plan.preset = %v", field(plan, "preset"))
	}
	cohort := arr(field(plan, "cohort", "devices"))
	if len(cohort) == 0 {
		t.Errorf("plan.cohort.devices пуст: %v", plan)
	}
	if got := arr(field(plan, "supported")); len(got) == 0 {
		t.Errorf("plan.supported = %v", got)
	}
	if got := arr(field(plan, "unsupported")); len(got) != 0 {
		t.Errorf("plan.unsupported на sen1 = %v", got)
	}
	if field(plan, "target_slot") != "sen0" {
		t.Errorf("plan.target_slot = %v, ожидали sen0", field(plan, "target_slot"))
	}

	after := s.rotationPolicy("server", rotationApplyServer)
	if after.CohortIndex != before.CohortIndex || after.NextAt != before.NextAt {
		t.Fatalf("dry_run сдвинул политику: было %+v, стало %+v", before, after)
	}
	runsAfter, err := s.listServerRuns(rotationApplyServer, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(runsAfter) != len(runsBefore) {
		t.Fatalf("dry_run создал запуск: %d → %d", len(runsBefore), len(runsAfter))
	}

	// Офлайн — не 409 у dry-run, а would_start:false с причиной.
	rotationSetOnline(a, 1, false)
	code, out = rotationCall(t, app, "POST", "/ui/rotation/start", tok, `{"server_id":1,"dry_run":true}`)
	if code != 200 || field(out, "would_start") != false || len(arr(field(out, "blocked"))) == 0 {
		t.Fatalf("dry_run офлайн: %d %v", code, out)
	}
}

func TestRotationStartConflicts(t *testing.T) {
	t.Run("нет политики", func(t *testing.T) {
		a, s, _ := newRotationApplyFixture(t)
		mustExec(t, a.db, "DELETE FROM rotation_policy")
		code, out := rotationCall(t, a.routes(), "POST", "/ui/rotation/start", a.sign(), `{"server_id":1}`)
		if code != 409 {
			t.Fatalf("нет политики: %d %v", code, out)
		}
		if runs, _ := s.listServerRuns(rotationApplyServer, 0); len(runs) != 0 {
			t.Fatalf("запуск создан без политики: %+v", runs)
		}
	})

	t.Run("только глобальная", func(t *testing.T) {
		a, s, _ := newRotationApplyFixture(t)
		mustExec(t, a.db, "DELETE FROM rotation_policy")
		if err := s.savePolicy(&RotationPolicy{Policy: rotation.Policy{
			Scope: rotation.ScopeGlobal, Enabled: true, Preset: rotation.PresetCustom,
			Components: []rotation.Component{rotation.CompPSK}, CohortTotal: 1,
		}}); err != nil {
			t.Fatal(err)
		}
		code, out := rotationCall(t, a.routes(), "POST", "/ui/rotation/start", a.sign(), `{"server_id":1}`)
		if code != 409 || !strings.Contains(msgOf(out), "политики") {
			t.Fatalf("глобальная: %d %v", code, out)
		}
		if runs, _ := s.listServerRuns(rotationApplyServer, 0); len(runs) != 0 {
			t.Fatalf("запуск создан без серверной политики: %+v", runs)
		}
	})

	t.Run("только канальная", func(t *testing.T) {
		a, s, _ := newRotationApplyFixture(t)
		mustExec(t, a.db, "DELETE FROM rotation_policy")
		if err := s.savePolicy(&RotationPolicy{ScopeID: rotationApplyServer, Channel: "sen1", Policy: rotation.Policy{
			Scope: rotation.ScopeChannel, Enabled: true, Preset: rotation.PresetCustom,
			Components: []rotation.Component{rotation.CompPSK}, CohortTotal: 1,
		}}); err != nil {
			t.Fatal(err)
		}
		code, out := rotationCall(t, a.routes(), "POST", "/ui/rotation/start", a.sign(), `{"server_id":1}`)
		if code != 409 || !strings.Contains(msgOf(out), "политики") {
			t.Fatalf("канальная без серверной: %d %v", code, out)
		}
		if runs, _ := s.listServerRuns(rotationApplyServer, 0); len(runs) != 0 {
			t.Fatalf("запуск создан без серверной политики: %+v", runs)
		}
	})

	t.Run("структурная на awg1", func(t *testing.T) {
		a, s, _ := newRotationApplyFixture(t)
		mustExec(t, a.db, "UPDATE server_state SET active_slot = 'awg1' WHERE server_id = ?", rotationApplyServer)
		rotationSetComponents(t, s, []rotation.Component{rotation.CompPSK, rotation.CompServerKey})
		code, out := rotationCall(t, a.routes(), "POST", "/ui/rotation/start", a.sign(), `{"server_id":1}`)
		if code != 409 {
			t.Fatalf("структурная на awg1: %d %v", code, out)
		}
		bad := arr(field(out, "unsupported_components"))
		if !rotationListHas(bad, "server_key") {
			t.Fatalf("unsupported_components = %v", bad)
		}
	})

	t.Run("сервер офлайн", func(t *testing.T) {
		a, _, _ := newRotationApplyFixture(t)
		rotationSetOnline(a, 1, false)
		code, out := rotationCall(t, a.routes(), "POST", "/ui/rotation/start", a.sign(), `{"server_id":1}`)
		if code != 409 {
			t.Fatalf("офлайн: %d %v", code, out)
		}
	})

	t.Run("идёт перенос SEN", func(t *testing.T) {
		a, _, _ := newRotationApplyFixture(t)
		mustExec(t, a.db, `INSERT INTO device_moves (device_id, server_id, from_slot, to_slot, reason, state, attempts, created_at, updated_at)
            VALUES (1, 1, 'awg1', 'sen0', 'legacy-sen', 'pending', 0, 1, 1)`)
		code, out := rotationCall(t, a.routes(), "POST", "/ui/rotation/start", a.sign(), `{"server_id":1}`)
		if code != 409 || !strings.Contains(msgOf(out), "перенос") {
			t.Fatalf("перенос SEN: %d %v", code, out)
		}
	})

	t.Run("уже идёт запуск", func(t *testing.T) {
		a, s, _ := newRotationApplyFixture(t)
		app := a.routes()
		tok := a.sign()
		code, out := rotationCall(t, app, "POST", "/ui/rotation/start", tok, `{"server_id":1}`)
		if code != 202 {
			t.Fatalf("первый старт: %d %v", code, out)
		}
		runID := field(out, "run", "id")
		code, out = rotationCall(t, app, "POST", "/ui/rotation/start", tok, `{"server_id":1}`)
		if code != 409 || field(out, "run_id") != runID {
			t.Fatalf("второй старт: %d %v (run_id первого %v)", code, out, runID)
		}
		if runs, _ := s.listServerRuns(rotationApplyServer, 0); len(runs) != 1 {
			t.Fatalf("создано запусков: %d", len(runs))
		}
	})
}

// Два параллельных POST: один 202, второй 409 — держит уникальный частичный индекс.
func TestRotationStartParallelOneWins(t *testing.T) {
	a, _, _ := newRotationApplyFixture(t)
	app := a.routes()
	tok := a.sign()

	call := func() int {
		r := httptest.NewRequest("POST", "/ui/rotation/start", strings.NewReader(`{"server_id":1}`))
		r.Header.Set("Authorization", "Bearer "+tok)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		app.ServeHTTP(w, r)
		return w.Code
	}
	var wg sync.WaitGroup
	codes := make(chan int, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); codes <- call() }()
	}
	wg.Wait()
	close(codes)
	got := map[int]int{}
	for code := range codes {
		got[code]++
	}
	if got[202] != 1 || got[409] != 1 {
		t.Fatalf("коды параллельных POST: %v", got)
	}
}

func TestRotationStartAndRunDetail(t *testing.T) {
	rotationStructuralOn(t)
	a, s, _ := newRotationApplyFixture(t)
	app := a.routes()
	tok := a.sign()

	code, out := rotationCall(t, app, "POST", "/ui/rotation/start", tok, `{"server_id":1}`)
	if code != 202 {
		t.Fatalf("старт: %d %v", code, out)
	}
	if field(out, "ok") != true || field(out, "run", "state") != "running" ||
		field(out, "run", "server_id") != float64(1) || field(out, "run", "slot") != "sen1" {
		t.Fatalf("202: %v", out)
	}
	runID := int64(field(out, "run", "id").(float64))
	devices := arr(field(out, "plan", "cohort", "devices"))
	if len(devices) == 0 {
		t.Fatalf("план без устройств: %v", out)
	}

	// Обзор показывает активный запуск и матрицу канала.
	code, out = rotationCall(t, app, "GET", "/ui/rotation?server=1", tok, "")
	if code != 200 {
		t.Fatalf("обзор: %d %v", code, out)
	}
	if field(out, "active_run", "id") != float64(runID) {
		t.Errorf("active_run = %v", field(out, "active_run"))
	}
	supported := arr(field(out, "supported_components"))
	if !rotationListHas(supported, "i1") || !rotationListHas(supported, "endpoint") ||
		!rotationListHas(supported, "server_key") {
		t.Errorf("supported_components на sen1 = %v", supported)
	}
	if got := arr(field(out, "unsupported_components")); len(got) != 0 {
		t.Errorf("unsupported_components на sen1 = %v", got)
	}

	code, out = rotationCall(t, app, "GET", "/ui/rotation/runs/"+itoa(runID), tok, "")
	if code != 200 {
		t.Fatalf("детали: %d %v", code, out)
	}
	if field(out, "run", "id") != float64(runID) || field(out, "progress", "total") != float64(len(devices)) {
		t.Fatalf("детали запуска: %v", out)
	}
	if devs := arr(field(out, "devices")); len(devs) != len(devices) {
		t.Fatalf("устройств в деталях %d, в плане %d", len(devs), len(devices))
	}
	if runs, _ := s.listServerRuns(rotationApplyServer, 0); len(runs) != 1 {
		t.Fatalf("запусков: %d", len(runs))
	}

	if code, _ := rotationCall(t, app, "GET", "/ui/rotation/runs/99999", tok, ""); code != 404 {
		t.Errorf("неизвестный запуск: %d", code)
	}
	if code, _ := rotationCall(t, app, "GET", "/ui/rotation/runs/abc", tok, ""); code != 400 {
		t.Errorf("кривой id: %d", code)
	}
}

// msgOf — текст ошибки из ответа.
func msgOf(o jsjson.Object) string {
	msg, _ := field(o, "error").(string)
	return msg
}

func rotationListHas(list []any, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

// Активный запуск блокирует сервер целиком, а не только свою политику: при смене
// политики у старого и нового запуска разные policy_id, и уникальный индекс пары
// (policy_id, server_id) второй бы пропустил. Другие серверы не затронуты.
func TestRotationStartBlocksAnyActiveRunOnServer(t *testing.T) {
	t.Run("другой сервер", func(t *testing.T) {
		a, s, _ := newRotationApplyFixture(t)
		const other = int64(2)
		mustExec(t, a.db, "INSERT INTO nodes (id, name, pub, created_at) VALUES (2, 'нода 2', 'pub', 1)")
		rotationSetOnline(a, int(other), true)
		if err := s.savePolicy(&RotationPolicy{ScopeID: other, Policy: rotation.Policy{
			Scope: rotation.ScopeServer, Enabled: true, Preset: rotation.PresetCustom,
			Components: []rotation.Component{rotation.CompPSK, rotation.CompDeviceKey}, CohortTotal: 1,
		}}); err != nil {
			t.Fatal(err)
		}
		app := a.routes()
		tok := a.sign()
		if code, out := rotationCall(t, app, "POST", "/ui/rotation/start", tok, `{"server_id":1}`); code != 202 {
			t.Fatalf("старт A: %d %v", code, out)
		}
		code, out := rotationCall(t, app, "POST", "/ui/rotation/start", tok, `{"server_id":2}`)
		if code != 202 {
			t.Fatalf("старт B при активном запуске A: %d %v", code, out)
		}
		if field(out, "run", "server_id") != float64(other) {
			t.Fatalf("запуск не на сервере B: %v", out)
		}
	})

	t.Run("смена политики", func(t *testing.T) {
		a, s, _ := newRotationApplyFixture(t)
		app := a.routes()
		tok := a.sign()

		code, out := rotationCall(t, app, "POST", "/ui/rotation/start", tok, `{"server_id":1}`)
		if code != 202 {
			t.Fatalf("старт по серверной политике: %d %v", code, out)
		}
		runID := field(out, "run", "id")

		// Канальная политика сохраняется, но в выборе не участвует. Повторный старт
		// всё равно упирается в активный запуск сервера — индекс пары
		// (policy_id, server_id) его одного бы не остановил.
		if err := s.savePolicy(&RotationPolicy{ScopeID: rotationApplyServer, Channel: "sen1", Policy: rotation.Policy{
			Scope: rotation.ScopeChannel, Enabled: true, Preset: rotation.PresetCustom,
			Components: []rotation.Component{rotation.CompPSK}, CohortTotal: 1,
		}}); err != nil {
			t.Fatal(err)
		}

		code, out = rotationCall(t, app, "POST", "/ui/rotation/start", tok, `{"server_id":1}`)
		if code != 409 {
			t.Fatalf("старт по второй политике при активном запуске: %d %v", code, out)
		}
		if field(out, "run_id") != runID {
			t.Fatalf("409 без run_id первого запуска (%v): %v", runID, out)
		}
		if runs, err := s.listServerRuns(rotationApplyServer, 0); err != nil || len(runs) != 1 {
			t.Fatalf("создано запусков: %+v (%v)", runs, err)
		}
	})
}

// Один активный запуск на сервер — гарантия БД, а не только Preview: вставка запуска по
// другой политике того же сервера отклоняется и превращается в ErrRotationRunActive
// (HTTP 409), а соседний сервер не занят чужим запуском.
func TestRotationActiveRunUniquePerServer(t *testing.T) {
	_, s, _ := newRotationApplyFixture(t)
	channel := &RotationPolicy{ScopeID: rotationApplyServer, Channel: "sen1", Policy: rotation.Policy{
		Scope: rotation.ScopeChannel, Enabled: true, Preset: rotation.PresetCustom,
		Components: []rotation.Component{rotation.CompPSK}, CohortTotal: 1,
	}}
	if err := s.savePolicy(channel); err != nil {
		t.Fatal(err)
	}
	server := int64(rotationApplyServer)
	cohort := rotation.Cohort{Index: 0, Total: 1}
	if _, err := s.createRunAt(&server, "sen1", "", channel.ID, []rotation.Component{rotation.CompPSK}, cohort, time.Unix(1_000, 0)); err != nil {
		t.Fatalf("первый запуск: %v", err)
	}
	serverPolicy := s.rotationPolicy("server", rotationApplyServer)
	if serverPolicy == nil {
		t.Fatal("нет серверной политики")
	}
	if _, err := s.createRunAt(&server, "sen1", "", serverPolicy.ID, []rotation.Component{rotation.CompPSK}, cohort, time.Unix(1_100, 0)); !errors.Is(err, ErrRotationRunActive) {
		t.Fatalf("второй запуск по другой политике того же сервера: %v", err)
	}
	if n := activeRunsOn(t, s, server); n != 1 {
		t.Fatalf("активных запусков сервера A: %d, ожидали 1", n)
	}

	neighbour := int64(rotationApplyServer + 1)
	if _, err := s.createRunAt(&neighbour, "sen1", "", serverPolicy.ID, []rotation.Component{rotation.CompPSK}, cohort, time.Unix(1_200, 0)); err != nil {
		t.Fatalf("запуск соседнего сервера заблокирован чужим: %v", err)
	}
	if n := activeRunsOn(t, s, neighbour); n != 1 {
		t.Fatalf("активных запусков сервера B: %d, ожидали 1", n)
	}
}

// activeRunsOn — число незавершённых запусков сервера по любой политике.
func activeRunsOn(t *testing.T, s *Sub, serverID int64) int {
	t.Helper()
	var n int
	if err := s.a.db.QueryRow(`SELECT COUNT(*) FROM rotation_runs
        WHERE server_id = ? AND result IN (?, ?, ?)`,
		serverID, rotationRunQueued, rotationRunRunning, rotationRunPaused).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
