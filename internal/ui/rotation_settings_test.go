package ui

// Глобальный выключатель ротации (P4-настройка): значение живёт в sub_meta под
// ключом rotation_enabled, PUT /ui/rotation/enabled его пишет, GET /ui/rotation
// отдаёт полем enabled, а при false ручной запуск отвечает 409 и фон не продолжает
// и не начинает проходы. Харнесс — newUsageTest/newRotationApplyFixture: настоящая
// ui.db и полный a.routes() с JWT, поэтому проверяются и хранение, и маршруты.

import (
	"database/sql"
	"errors"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/maeneko/forgetting/internal/rotation"
)

// rotationRawCall — запрос через роутер с телом строкой и ответом строкой: нужен,
// когда важна точная форма JSON, а не только разобранные поля.
func rotationRawCall(t *testing.T, app *Router, method, target, token, body string) (int, string) {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	r := httptest.NewRequest(method, target, rd)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	app.ServeHTTP(w, r)
	return w.Code, w.Body.String()
}

// storedRotationEnabled — то, что лежит в sub_meta под ключом выключателя
// (nil/ok=false — ключа нет).
func storedRotationEnabled(t *testing.T, a *App) (string, bool) {
	t.Helper()
	var raw string
	err := a.db.QueryRow("SELECT value FROM sub_meta WHERE key = ?", rotationEnabledMetaKey).Scan(&raw)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", false
		}
		t.Fatalf("sub_meta %s: %v", rotationEnabledMetaKey, err)
	}
	return raw, true
}

// overviewEnabled — поле enabled из GET /ui/rotation.
func overviewEnabled(t *testing.T, app *Router, token string) any {
	t.Helper()
	code, out := rotationCall(t, app, "GET", "/ui/rotation", token, "")
	if code != 200 {
		t.Fatalf("GET /ui/rotation: %d %v", code, out)
	}
	return field(out, "enabled")
}

// 1. Ключа нет — ротация включена, как до появления выключателя, и GET его не создаёт.
func TestRotationEnabledDefaultTrue(t *testing.T) {
	a, _, _, _ := newUsageTest(t, 1)
	app := a.routes()

	if got := overviewEnabled(t, app, a.sign()); got != true {
		t.Fatalf("enabled по умолчанию = %v, ожидали true", got)
	}
	if _, ok := storedRotationEnabled(t, a); ok {
		t.Fatal("GET не должен создавать ключ rotation_enabled")
	}
	if a.rotationEnabled() != true {
		t.Fatal("rotationEnabled() по умолчанию не true")
	}
}

// 2. PUT false сохраняет "0", GET отдаёт false; новый роутер видит сохранённое.
func TestRotationEnabledPutPersists(t *testing.T) {
	a, _, _, _ := newUsageTest(t, 1)
	app := a.routes()
	token := a.sign()

	code, raw := rotationRawCall(t, app, "PUT", "/ui/rotation/enabled", token, `{"enabled":false}`)
	if code != 200 || raw != `{"enabled":false}` {
		t.Fatalf("PUT false: %d %s", code, raw)
	}
	if got, ok := storedRotationEnabled(t, a); !ok || got != "0" {
		t.Fatalf("в sub_meta не \"0\": %q (есть: %v)", got, ok)
	}
	if got := overviewEnabled(t, app, token); got != false {
		t.Fatalf("GET после PUT false: enabled = %v", got)
	}

	// Новый роутер — новый разбор sub_meta, значение то же.
	app2 := a.routes()
	if got := overviewEnabled(t, app2, token); got != false {
		t.Fatalf("новый роутер не видит сохранённое: enabled = %v", got)
	}

	code, raw = rotationRawCall(t, app2, "PUT", "/ui/rotation/enabled", token, `{"enabled":true}`)
	if code != 200 || raw != `{"enabled":true}` {
		t.Fatalf("PUT true: %d %s", code, raw)
	}
	if got, ok := storedRotationEnabled(t, a); !ok || got != "1" {
		t.Fatalf("в sub_meta не \"1\": %q (есть: %v)", got, ok)
	}
	if got := overviewEnabled(t, app2, token); got != true {
		t.Fatalf("GET после PUT true: enabled = %v", got)
	}

	// Без JWT — 401 и значение не меняется.
	if code, _ := rotationRawCall(t, app2, "PUT", "/ui/rotation/enabled", "", `{"enabled":false}`); code != 401 {
		t.Fatalf("PUT без токена: %d", code)
	}
	if got, _ := storedRotationEnabled(t, a); got != "1" {
		t.Fatalf("PUT без токена изменил значение: %q", got)
	}
}

// 3. При выключенной ротации и dry-run, и реальный запуск — 409, запуск не создан.
func TestRotationStartDisabledConflict(t *testing.T) {
	a, s, _ := newRotationApplyFixture(t)
	app := a.routes()
	token := a.sign()
	if err := a.setRotationEnabled(false); err != nil {
		t.Fatal(err)
	}

	for _, body := range []string{`{"server_id":1}`, `{"server_id":1,"dry_run":true}`} {
		code, out := rotationCall(t, app, "POST", "/ui/rotation/start", token, body)
		if code != 409 {
			t.Fatalf("%s: %d %v", body, code, out)
		}
		if msg := msgOf(out); msg != rotationDisabledMessage {
			t.Fatalf("%s: текст %q, ожидали %q", body, msg, rotationDisabledMessage)
		}
	}
	runs, err := s.listServerRuns(rotationApplyServer, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 0 {
		t.Fatalf("при выключенной ротации создан запуск: %+v", runs)
	}
}

// sweepRotation при выключенной ротации не продолжает незавершённый запуск:
// worker не поднимается (уже запущенные проходы не отменяются — их просто не трогают).
func TestRotationSweepDisabledSkipsUnfinished(t *testing.T) {
	a, s, _ := newRotationApplyFixture(t)
	if err := a.setRotationEnabled(false); err != nil {
		t.Fatal(err)
	}
	policy := s.rotationPolicy("server", rotationApplyServer)
	if policy == nil {
		t.Fatal("нет серверной политики")
	}
	server := int64(rotationApplyServer)
	run, err := s.createRunAt(&server, "sen1", "", policy.ID,
		[]rotation.Component{rotation.CompPSK}, rotation.Cohort{Index: 0, Total: 1}, time.Unix(1_000, 0))
	if err != nil {
		t.Fatal(err)
	}

	a.sweepRotation()

	if rotationWorkers.running(a, run.ID) {
		t.Fatalf("sweep поднял worker для запуска #%d при выключенной ротации", run.ID)
	}
}

// 4. Невалидное тело PUT — 400, сохранённое значение не меняется.
func TestRotationEnabledPutBadBody(t *testing.T) {
	a, _, _, _ := newUsageTest(t, 1)
	app := a.routes()
	token := a.sign()
	if err := a.setRotationEnabled(false); err != nil {
		t.Fatal(err)
	}

	cases := []string{
		`{}`,
		`{"enabled":"false"}`,
		`{"enabled":1}`,
		`{"enabled":null}`,
		`[]`,
		`null`,
	}
	for _, body := range cases {
		code, raw := rotationRawCall(t, app, "PUT", "/ui/rotation/enabled", token, body)
		if code != 400 {
			t.Fatalf("%s: %d %s", body, code, raw)
		}
	}
	if got, ok := storedRotationEnabled(t, a); !ok || got != "0" {
		t.Fatalf("400 изменил значение: %q (есть: %v)", got, ok)
	}
}

// 5. "1"/"0" читаются, мусор в sub_meta не ломает панель и трактуется как true.
func TestRotationEnabledReadsSubMeta(t *testing.T) {
	a, _, _, _ := newUsageTest(t, 1)
	app := a.routes()
	token := a.sign()

	execLimits(t, a, `INSERT INTO sub_meta (key, value) VALUES ('rotation_enabled', '1')`)
	if got := overviewEnabled(t, app, token); got != true {
		t.Fatalf("\"1\": enabled = %v", got)
	}

	execLimits(t, a, `UPDATE sub_meta SET value = '0' WHERE key = 'rotation_enabled'`)
	if got := overviewEnabled(t, app, token); got != false {
		t.Fatalf("\"0\": enabled = %v", got)
	}

	for _, junk := range []string{"не 1", "", "true", "2"} {
		if _, err := a.db.Exec(`UPDATE sub_meta SET value = ? WHERE key = 'rotation_enabled'`, junk); err != nil {
			t.Fatalf("sub_meta %q: %v", junk, err)
		}
		code, out := rotationCall(t, app, "GET", "/ui/rotation", token, "")
		if code != 200 {
			t.Fatalf("мусор %q: %d %v", junk, code, out)
		}
		if got := field(out, "enabled"); got != true {
			t.Fatalf("мусор %q: enabled = %v, ожидали true", junk, got)
		}
	}
}
