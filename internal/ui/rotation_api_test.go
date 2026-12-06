package ui

// P4c-backend: HTTP-слой политик и истории ротации. Харнесс — newUsageTest:
// настоящая ui.db и полный a.routes() с JWT, поэтому проверяются и данные, и
// охрана маршрутов. Применения компонентов здесь нет: только состояние.

import (
	"io"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/maeneko/forgetting/internal/jsjson"
	"github.com/maeneko/forgetting/internal/rotation"
)

// rotationCall — запрос через настоящий роутер панели. body — JSON-строка;
// пустая означает запрос без тела.
func rotationCall(t *testing.T, app *Router, method, target, token, body string) (int, jsjson.Object) {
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
	raw := w.Body.Bytes()
	v, err := jsjson.Decode(raw)
	if err != nil {
		t.Fatalf("%s %s: ответ не JSON (%d): %s", method, target, w.Code, raw)
	}
	o, _ := v.(jsjson.Object)
	return w.Code, o
}

// seedRotationPolicy — политика области через слой хранения P4b.
func seedRotationPolicy(t *testing.T, s *Sub, scope rotation.ScopeKind, serverID int64, channel string,
	preset rotation.Preset, components []rotation.Component) *RotationPolicy {
	t.Helper()
	p := &RotationPolicy{ScopeID: serverID, Channel: channel, Policy: rotation.Policy{
		Scope: scope, Enabled: true, Preset: preset, Components: components, CohortTotal: 3,
	}}
	if err := s.savePolicy(p); err != nil {
		t.Fatalf("savePolicy %s: %v", scope, err)
	}
	return p
}

func TestRotationOverview(t *testing.T) {
	a, s, _, _ := newUsageTest(t, 2) // сервер 0 (локальный) и 1 (нода)
	app := a.routes()
	tok := a.sign()
	mustExec(t, a.db, "INSERT INTO server_state (server_id, active_slot, updated_at) VALUES (1, 'sen0', 1)")
	mustExec(t, a.db, "INSERT INTO server_state (server_id, active_slot, updated_at) VALUES (0, 'sen0', 1)")

	global := seedRotationPolicy(t, s, rotation.ScopeGlobal, 0, "", rotation.PresetSafe, nil)
	server := seedRotationPolicy(t, s, rotation.ScopeServer, 1, "", rotation.PresetCustom,
		[]rotation.Component{rotation.CompPSK, rotation.CompDeviceKey})
	channel := seedRotationPolicy(t, s, rotation.ScopeChannel, 1, "sen0", rotation.PresetCustom,
		[]rotation.Component{rotation.CompPSK, rotation.CompDeviceKey})
	// Локальный сервер панели (id 0) — такой же сервер со своей канальной политикой.
	local := seedRotationPolicy(t, s, rotation.ScopeChannel, 0, "sen0", rotation.PresetCustom,
		[]rotation.Component{rotation.CompPSK})
	zero, one := int64(0), int64(1)
	cohort := rotation.Cohort{Index: 0, Total: 1}
	if _, err := s.createRunAt(&zero, "sen0", "", local.ID, []rotation.Component{rotation.CompPSK}, cohort, time.Unix(900, 0)); err != nil {
		t.Fatal(err)
	}

	older, err := s.createRunAt(&one, "sen0", "", channel.ID, []rotation.Component{rotation.CompPSK}, cohort, time.Unix(1_000, 0))
	if err != nil {
		t.Fatal(err)
	}
	// Завершённый запуск не занимает уникальный активный слот.
	if _, err := s.a.db.Exec("UPDATE rotation_runs SET result = 'ok', finished_at = ? WHERE id = ?", 1_020, older.ID); err != nil {
		t.Fatal(err)
	}
	newer, err := s.createRunAt(&one, "sen0", "", channel.ID, []rotation.Component{rotation.CompPSK}, rotation.Cohort{Index: 1, Total: 2}, time.Unix(1_060, 0))
	if err != nil {
		t.Fatal(err)
	}

	code, out := rotationCall(t, app, "GET", "/ui/rotation?server=1", tok, "")
	if code != 200 {
		t.Fatalf("обзор: %d %v", code, out)
	}
	if got := field(out, "server_id"); got != float64(1) {
		t.Errorf("server_id = %v", got)
	}
	// Канал не указан — активный канал сервера. Действует только серверная
	// политика; политика канала sen0 сохранена, но не побеждает.
	if got := field(out, "channel"); got != "sen0" {
		t.Errorf("channel = %v, ожидали активный sen0", got)
	}
	if got := field(out, "resolved", "id"); got != float64(server.ID) {
		t.Errorf("resolved.id = %v, ожидали серверную %d", got, server.ID)
	}
	if got := field(out, "resolved", "scope"); got != "server" {
		t.Errorf("resolved.scope = %v", got)
	}
	if got := field(out, "resolved", "preset"); got != "custom" {
		t.Errorf("resolved.preset = %v", got)
	}
	comps := arr(field(out, "resolved", "components"))
	if len(comps) != 2 || comps[0] != "psk" || comps[1] != "device_key" {
		t.Errorf("resolved.components = %v", comps)
	}

	if got := field(out, "policies", "global", "id"); got != float64(global.ID) {
		t.Errorf("policies.global.id = %v", got)
	}
	if got := field(out, "policies", "server", "id"); got != float64(server.ID) {
		t.Errorf("policies.server.id = %v", got)
	}
	if got := field(out, "policies", "channel", "id"); got != float64(channel.ID) {
		t.Errorf("policies.channel.id = %v", got)
	}
	// next_at ещё не назначен — считается, но в ответе число, а не null.
	if got := field(out, "next_at"); got == nil {
		t.Error("next_at = null, ожидали рассчитанное время")
	}

	runs := arr(field(out, "runs"))
	if len(runs) != 2 {
		t.Fatalf("запусков %d, ожидали 2: %v", len(runs), runs)
	}
	first, _ := runs[0].(jsjson.Object)
	if field(first, "id") != float64(newer.ID) {
		t.Errorf("новый запуск сверху: %v", first)
	}
	if field(first, "policy_id") != float64(channel.ID) || field(first, "state") != "running" ||
		field(first, "result") != "" || field(first, "cohort_index") != float64(1) {
		t.Errorf("поля запуска: %v", first)
	}
	if field(first, "started_at") != float64(1_060) || field(first, "finished_at") != nil || field(first, "error") != "" {
		t.Errorf("время и ошибка запуска: %v", first)
	}
	second, _ := runs[1].(jsjson.Object)
	if field(second, "id") != float64(older.ID) {
		t.Errorf("второй запуск: %v", second)
	}

	// Явный канал без своей политики — действует серверная.
	code, out = rotationCall(t, app, "GET", "/ui/rotation?server=1&channel=sen9", tok, "")
	if code != 200 || field(out, "resolved", "id") != float64(server.ID) || field(out, "resolved", "scope") != "server" {
		t.Fatalf("sen9: %d %v", code, out)
	}

	// server=0 — локальный сервер панели, а не «сервера нет»: полный серверный контекст.
	code, out = rotationCall(t, app, "GET", "/ui/rotation?server=0", tok, "")
	if code != 200 {
		t.Fatalf("server=0: %d %v", code, out)
	}
	if got := field(out, "server_id"); got != float64(0) {
		t.Errorf("server=0: server_id = %v", got)
	}
	if got := field(out, "channel"); got != "sen0" {
		t.Errorf("server=0: channel = %v, ожидали активный sen0", got)
	}
	if got := field(out, "resolved"); got != nil {
		t.Errorf("server=0: resolved = %v, ожидали null без серверной политики", got)
	}
	if got := field(out, "policies", "channel", "id"); got != float64(local.ID) {
		t.Errorf("server=0: policies.channel.id = %v, ожидали %d", got, local.ID)
	}
	if got := field(out, "next_at"); got != nil {
		t.Error("server=0: next_at = null, ожидали отсутствие расписания без серверной политики")
	}
	if got := arr(field(out, "runs")); len(got) != 1 {
		t.Errorf("server=0: runs = %v, ожидали один запуск", got)
	}

	// Без server — только глобальная политика: resolved и запусков нет.
	code, out = rotationCall(t, app, "GET", "/ui/rotation", tok, "")
	if code != 200 {
		t.Fatalf("без сервера: %d %v", code, out)
	}
	if got := field(out, "resolved"); got != nil {
		t.Errorf("resolved без сервера = %v, ожидали null", got)
	}
	if got := field(out, "policies", "global", "id"); got != float64(global.ID) {
		t.Errorf("policies.global без сервера = %v", got)
	}
	if field(out, "policies", "server") != nil || field(out, "policies", "channel") != nil {
		t.Errorf("серверные уровни без server: %v", out)
	}
	if got := field(out, "next_at"); got != nil {
		t.Errorf("next_at без сервера = %v, ожидали null", got)
	}
	if got := arr(field(out, "runs")); len(got) != 0 {
		t.Errorf("runs без сервера: %v", got)
	}

	// Кривой параметр — 400; без JWT — 401.
	if code, _ := rotationCall(t, app, "GET", "/ui/rotation?server=abc", tok, ""); code != 400 {
		t.Errorf("server=abc: %d", code)
	}
	if code, _ := rotationCall(t, app, "GET", "/ui/rotation?server=1&channel=BAD", tok, ""); code != 400 {
		t.Errorf("канал BAD: %d", code)
	}
	if code, _ := rotationCall(t, app, "GET", "/ui/rotation", "", ""); code != 401 {
		t.Errorf("без токена: %d", code)
	}
}

func TestRotationPolicyPut(t *testing.T) {
	a, s, _, _ := newUsageTest(t, 2)
	app := a.routes()
	tok := a.sign()

	body := `{"scope":"channel","server_id":1,"channel":"sen2","enabled":true,"preset":"custom",` +
		`"components":["psk","device_key"],"interval_min_hours":60,"interval_max_hours":90,` +
		`"days":["mon","wed"],"hours":[3,4],"cohort_total":3}`
	code, out := rotationCall(t, app, "PUT", "/ui/rotation/policy", tok, body)
	if code != 200 {
		t.Fatalf("PUT канала: %d %v", code, out)
	}
	if field(out, "id") == nil || field(out, "scope") != "channel" || field(out, "server_id") != float64(1) ||
		field(out, "channel") != "sen2" || field(out, "enabled") != true ||
		field(out, "preset") != "custom" || field(out, "interval_min_hours") != float64(60) ||
		field(out, "interval_max_hours") != float64(90) || field(out, "cohort_total") != float64(3) ||
		field(out, "cohort_index") != float64(0) || field(out, "next_at") != nil {
		t.Fatalf("ответ PUT: %v", out)
	}
	comps := arr(field(out, "components"))
	if len(comps) != 2 || comps[0] != "psk" || comps[1] != "device_key" {
		t.Errorf("components = %v", comps)
	}
	days := arr(field(out, "days"))
	if len(days) != 2 || days[0] != "mon" || days[1] != "wed" {
		t.Errorf("days = %v", days)
	}
	hours := arr(field(out, "hours"))
	if len(hours) != 2 || hours[0] != float64(3) || hours[1] != float64(4) {
		t.Errorf("hours = %v", hours)
	}

	stored, err := s.loadPolicy("channel:sen2", 1)
	if err != nil || stored == nil {
		t.Fatalf("политика не сохранена: %v", err)
	}
	if stored.Policy.Preset != rotation.PresetCustom || stored.Policy.IntervalMax != 90*time.Hour {
		t.Errorf("сохранённая политика: %+v", stored.Policy)
	}

	// Накопленное состояние не сбрасывается правкой политики.
	at := time.Unix(1_800_000_000, 0)
	stored.Policy.CohortIndex = 2
	stored.Policy.NextAt = at
	if err := s.savePolicy(stored); err != nil {
		t.Fatal(err)
	}
	body3 := `{"scope":"channel","server_id":1,"channel":"sen2","enabled":true,"preset":"custom",` +
		`"components":["psk"],"interval_min_hours":60,"interval_max_hours":120,"days":[],"hours":[],"cohort_total":3}`
	code, out = rotationCall(t, app, "PUT", "/ui/rotation/policy", tok, body3)
	if code != 200 {
		t.Fatalf("повторный PUT: %d %v", code, out)
	}
	if got := field(out, "cohort_index"); got != float64(2) {
		t.Errorf("cohort_index = %v, ожидали сохранённый 2", got)
	}
	if got := field(out, "next_at"); got != float64(at.Unix()) {
		t.Errorf("next_at = %v, ожидали %d", got, at.Unix())
	}
	// Когорта не влезает в новый размер — цикл начинается с нуля.
	body2 := `{"scope":"channel","server_id":1,"channel":"sen2","enabled":true,"preset":"custom",` +
		`"components":["psk"],"cohort_total":2}`
	code, out = rotationCall(t, app, "PUT", "/ui/rotation/policy", tok, body2)
	if code != 200 {
		t.Fatalf("PUT с когортой 2: %d %v", code, out)
	}
	if got := field(out, "cohort_index"); got != float64(0) {
		t.Errorf("cohort_index при total 2 = %v, ожидали 0", got)
	}

	// Глобальная политика: server_id игнорируется, интервалы и когорта — по умолчанию,
	// safe разворачивается в компоненты пресета.
	code, out = rotationCall(t, app, "PUT", "/ui/rotation/policy", tok,
		`{"scope":"global","server_id":999,"preset":"safe","enabled":true,"interval_min_hours":0,"interval_max_hours":0}`)
	if code != 200 {
		t.Fatalf("PUT global: %d %v", code, out)
	}
	if field(out, "scope") != "global" || field(out, "server_id") != float64(0) || field(out, "channel") != "" {
		t.Errorf("область global: %v", out)
	}
	if field(out, "interval_min_hours") != float64(60) || field(out, "interval_max_hours") != float64(120) ||
		field(out, "cohort_total") != float64(1) {
		t.Errorf("значения по умолчанию: %v", out)
	}
	comps = arr(field(out, "components"))
	if len(comps) != 1 || comps[0] != "i1" {
		t.Errorf("components safe = %v", comps)
	}

	// Локальный сервер панели — id 0: server_id разрешён, но поле должно быть передано.
	code, out = rotationCall(t, app, "PUT", "/ui/rotation/policy", tok,
		`{"scope":"server","server_id":0,"preset":"safe","enabled":true}`)
	if code != 200 {
		t.Fatalf("PUT server_id=0: %d %v", code, out)
	}
	if field(out, "scope") != "server" || field(out, "server_id") != float64(0) || field(out, "channel") != "" {
		t.Errorf("server_id=0: %v", out)
	}
	code, out = rotationCall(t, app, "PUT", "/ui/rotation/policy", tok,
		`{"scope":"channel","server_id":0,"channel":"sen0","preset":"safe","enabled":true}`)
	if code != 200 {
		t.Fatalf("PUT channel server_id=0: %d %v", code, out)
	}
	if field(out, "server_id") != float64(0) || field(out, "channel") != "sen0" {
		t.Errorf("channel server_id=0: %v", out)
	}
	if p, _ := s.loadPolicy("channel:sen0", 0); p == nil {
		t.Error("канальная политика локального сервера не сохранилась")
	}

	// Ошибки валидации и формы — 400 с текстом, политика не сохраняется.
	cases := []struct {
		name string
		body string
	}{
		{"нет scope", `{"preset":"safe"}`},
		{"неизвестный scope", `{"scope":"world","preset":"safe"}`},
		{"server без server_id", `{"scope":"server","preset":"safe"}`},
		{"server с отрицательным id", `{"scope":"server","server_id":-1,"preset":"safe"}`},
		{"channel без канала", `{"scope":"channel","server_id":1,"preset":"safe"}`},
		{"channel с кривым каналом", `{"scope":"channel","server_id":1,"channel":"BAD","preset":"safe"}`},
		{"нет preset", `{"scope":"global"}`},
		{"неизвестный preset", `{"scope":"global","preset":"bogus"}`},
		{"custom без компонентов", `{"scope":"global","preset":"custom"}`},
		{"components не массив", `{"scope":"global","preset":"custom","components":"psk"}`},
		{"identity без структурных", `{"scope":"global","preset":"custom","components":["identity"]}`},
		{"интервал вне окна", `{"scope":"global","preset":"safe","interval_min_hours":10}`},
		{"минимум больше максимума", `{"scope":"global","preset":"safe","interval_min_hours":100,"interval_max_hours":80}`},
		{"неизвестный день", `{"scope":"global","preset":"safe","days":["funday"]}`},
		{"час вне диапазона", `{"scope":"global","preset":"safe","hours":[25]}`},
		{"отрицательная когорта", `{"scope":"global","preset":"safe","cohort_total":-1}`},
		{"enabled не bool", `{"scope":"global","preset":"safe","enabled":"yes"}`},
	}
	for _, c := range cases {
		code, out := rotationCall(t, app, "PUT", "/ui/rotation/policy", tok, c.body)
		if code != 400 {
			t.Errorf("%s: %d %v", c.name, code, out)
			continue
		}
		if msg, _ := field(out, "error").(string); msg == "" {
			t.Errorf("%s: пустой текст ошибки", c.name)
		}
	}

	if code, _ := rotationCall(t, app, "PUT", "/ui/rotation/policy", "", `{"scope":"global","preset":"safe"}`); code != 401 {
		t.Errorf("без токена: %d", code)
	}
}

func TestRotationRunsList(t *testing.T) {
	a, s, _, _ := newUsageTest(t, 1)
	app := a.routes()
	tok := a.sign()

	policy := seedRotationPolicy(t, s, rotation.ScopeGlobal, 0, "", rotation.PresetSafe, nil)
	for i := 0; i < 3; i++ {
		if _, err := s.createRunAt(nil, "awg1", "", policy.ID, []rotation.Component{rotation.CompI1},
			rotation.Cohort{Index: 0, Total: 1}, time.Unix(1_000+int64(i)*60, 0)); err != nil {
			t.Fatal(err)
		}
	}

	code, out := rotationCall(t, app, "GET", "/ui/rotation/runs?policy_id="+itoa(policy.ID), tok, "")
	if code != 200 {
		t.Fatalf("история: %d %v", code, out)
	}
	runs := arr(field(out, "runs"))
	if len(runs) != 3 {
		t.Fatalf("запусков %d, ожидали 3: %v", len(runs), runs)
	}
	first, _ := runs[0].(jsjson.Object)
	if field(first, "started_at") != float64(1_120) {
		t.Errorf("новые сверху: %v", first)
	}

	// limit 1…100, по умолчанию 20.
	code, out = rotationCall(t, app, "GET", "/ui/rotation/runs?policy_id="+itoa(policy.ID)+"&limit=1", tok, "")
	if code != 200 || len(arr(field(out, "runs"))) != 1 {
		t.Fatalf("limit=1: %d %v", code, out)
	}
	for _, target := range []string{
		"/ui/rotation/runs",
		"/ui/rotation/runs?policy_id=abc",
		"/ui/rotation/runs?policy_id=0",
		"/ui/rotation/runs?policy_id=" + itoa(policy.ID) + "&limit=0",
		"/ui/rotation/runs?policy_id=" + itoa(policy.ID) + "&limit=101",
		"/ui/rotation/runs?policy_id=" + itoa(policy.ID) + "&limit=abc",
	} {
		if code, _ := rotationCall(t, app, "GET", target, tok, ""); code != 400 {
			t.Errorf("GET %s: %d, ожидали 400", target, code)
		}
	}
	// Неизвестная политика — пустая история, а не 404.
	code, out = rotationCall(t, app, "GET", "/ui/rotation/runs?policy_id=9999", tok, "")
	if code != 200 || len(arr(field(out, "runs"))) != 0 {
		t.Fatalf("неизвестная политика: %d %v", code, out)
	}
	if code, _ := rotationCall(t, app, "GET", "/ui/rotation/runs?policy_id="+itoa(policy.ID), "", ""); code != 401 {
		t.Errorf("без токена: %d", code)
	}
}

func TestRotationRunActions(t *testing.T) {
	a, s, _, _ := newUsageTest(t, 1)
	app := a.routes()
	tok := a.sign()
	policy := seedRotationPolicy(t, s, rotation.ScopeGlobal, 0, "", rotation.PresetSafe, nil)

	newRun := func(state string) *RotationRun {
		t.Helper()
		run, err := s.createRunAt(nil, "awg1", "", policy.ID, []rotation.Component{rotation.CompI1},
			rotation.Cohort{Index: 0, Total: 1}, time.Unix(1_000, 0))
		if err != nil {
			t.Fatal(err)
		}
		if state != run.State {
			if _, err := s.a.db.Exec("UPDATE rotation_runs SET result = ? WHERE id = ?", state, run.ID); err != nil {
				t.Fatal(err)
			}
			run, err = s.runByID(run.ID)
			if err != nil {
				t.Fatal(err)
			}
		}
		return run
	}
	action := func(id int64, verb string, token string) (int, jsjson.Object) {
		t.Helper()
		return rotationCall(t, app, "POST", "/ui/rotation/runs/"+itoa(id)+"/"+verb, token, "")
	}

	// queued → paused нельзя, а queued → running (resume) — можно.
	queued := newRun(rotationRunQueued)
	if code, out := action(queued.ID, "pause", tok); code != 409 {
		t.Errorf("pause queued: %d %v", code, out)
	}
	running := newRun(rotationRunQueued)
	code, out := action(running.ID, "resume", tok)
	if code != 200 || field(out, "ok") != true || field(out, "run", "state") != "running" {
		t.Fatalf("resume queued: %d %v", code, out)
	}
	if code, _ := action(running.ID, "resume", tok); code != 409 {
		t.Errorf("resume running: %d, ожидали 409", code)
	}

	// abort из queued завершает запуск.
	aborted := newRun(rotationRunQueued)
	code, out = action(aborted.ID, "abort", tok)
	if code != 200 || field(out, "run", "state") != "aborted" || field(out, "run", "finished_at") == nil {
		t.Fatalf("abort queued: %d %v", code, out)
	}
	if code, _ := action(aborted.ID, "abort", tok); code != 409 {
		t.Errorf("повторный abort: %d, ожидали 409", code)
	}

	// running → paused → running → skipped: skip у running идёт через paused внутри.
	cycled := newRun(rotationRunRunning)
	if code, out := action(cycled.ID, "pause", tok); code != 200 || field(out, "run", "state") != "paused" {
		t.Fatalf("pause running: %d %v", code, out)
	}
	if code, out := action(cycled.ID, "resume", tok); code != 200 || field(out, "run", "state") != "running" {
		t.Fatalf("resume paused: %d %v", code, out)
	}
	code, out = action(cycled.ID, "skip", tok)
	if code != 200 || field(out, "run", "state") != "skipped" || field(out, "run", "finished_at") == nil {
		t.Fatalf("skip running: %d %v", code, out)
	}
	if code, _ := action(cycled.ID, "abort", tok); code != 409 {
		t.Errorf("abort skipped: %d, ожидали 409", code)
	}

	// Нет запуска — 404; кривой id — 400; без JWT — 401.
	if code, _ := action(9999, "pause", tok); code != 404 {
		t.Errorf("неизвестный запуск: %d", code)
	}
	if code, _ := rotationCall(t, app, "POST", "/ui/rotation/runs/abc/pause", tok, ""); code != 400 {
		t.Errorf("id abc: %d", code)
	}
	if code, _ := action(queued.ID, "pause", ""); code != 401 {
		t.Errorf("без токена: %d", code)
	}
}

// itoa — id в пути; без лишних зависимостей в тесте.
func itoa(id int64) string { return strconv.FormatInt(id, 10) }
