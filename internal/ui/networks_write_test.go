package ui

// Write API точек входа (POST/PUT/DELETE /ui/networks/:server/entrypoints*): запись в ui.db
// через настоящий роутер панели. Проверяются коды, состояние и белый список полей ответа —
// секретов в entrypoints нет, но ответ не должен копировать строку таблицы целиком.

import (
	"io"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/maeneko/forgetting/internal/jsjson"
)

// networksWriteCall — запрос с телом через настоящий роутер; raw нужен для проверки формы
// ответа. 401 отдаётся без разбора JSON.
func networksWriteCall(t *testing.T, app *Router, method, target, token, body string) (int, jsjson.Object, string) {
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
	if w.Code == 401 {
		return w.Code, nil, string(raw)
	}
	v, err := jsjson.Decode(raw)
	if err != nil {
		t.Fatalf("%s %s: ответ не JSON (%d): %s", method, target, w.Code, raw)
	}
	o, _ := v.(jsjson.Object)
	return w.Code, o, string(raw)
}

func TestEntrypointsWriteCRUD(t *testing.T) {
	a, _, _, _ := newUsageTest(t, 1)
	app := a.routes()
	networksSeedServer(t, a, 0)
	tok := a.sign()

	body := `{"slot":"awg1","kind":"direct","host":" 198.51.100.7 ","port":51820,"label":"Германия","provider":"hetzner"}`
	code, ep, raw := networksWriteCall(t, app, "POST", "/ui/networks/0/entrypoints", tok, body)
	if code != 201 {
		t.Fatalf("создание: %d %s", code, raw)
	}
	id := field(ep, "id")
	if id == nil || field(ep, "slot") != "awg1" || field(ep, "kind") != "direct" ||
		field(ep, "host") != "198.51.100.7" || field(ep, "port") != float64(51820) ||
		field(ep, "state") != entrypointPublished || field(ep, "published_at") == nil ||
		field(ep, "label") != "Германия" || field(ep, "provider") != "hetzner" {
		t.Fatalf("созданная точка входа: %v", ep)
	}
	// Секретов в ответе нет: только белый список.
	for _, secret := range []string{"psk", "priv_key", "private_key", "auth_pub", "secret"} {
		if strings.Contains(strings.ToLower(raw), secret) {
			t.Errorf("в ответе поле %q: %s", secret, raw)
		}
	}

	// PUT правит адрес и подпись, состояние и время публикации не сбрасывает.
	publishedAt := field(ep, "published_at")
	code, ep, raw = networksWriteCall(t, app, "PUT", "/ui/networks/0/entrypoints/"+jsonNum(id), tok,
		`{"host":"198.51.100.8","port":51821,"label":"Германия-2"}`)
	if code != 200 {
		t.Fatalf("обновление: %d %s", code, raw)
	}
	if field(ep, "id") != id || field(ep, "host") != "198.51.100.8" ||
		field(ep, "port") != float64(51821) || field(ep, "label") != "Германия-2" ||
		field(ep, "state") != entrypointPublished || field(ep, "published_at") != publishedAt {
		t.Errorf("после обновления: %v", ep)
	}

	base := "/ui/networks/0/entrypoints/" + jsonNum(id)
	for _, tc := range []struct{ action, state string }{
		{"drain", entrypointDraining},
		{"publish", entrypointPublished},
		{"retire", entrypointRetired},
	} {
		code, ep, raw = networksWriteCall(t, app, "POST", base+"/"+tc.action, tok, "")
		if code != 200 || field(ep, "state") != tc.state {
			t.Fatalf("%s: %d %v %s", tc.action, code, ep, raw)
		}
	}

	// Список сервера видит точку входа и её состояние.
	code, out, _ := networksCall(t, app, "/ui/networks/0", tok)
	if code != 200 {
		t.Fatalf("детали сервера: %d", code)
	}
	eps := arr(field(out, "entrypoints"))
	if len(eps) != 1 || field(eps[0], "state") != entrypointRetired {
		t.Errorf("список точек входа: %v", eps)
	}

	// DELETE идемпотентен.
	for i := 0; i < 2; i++ {
		code, out, raw = networksWriteCall(t, app, "DELETE", base, tok, "")
		if code != 200 || field(out, "success") != true {
			t.Fatalf("удаление #%d: %d %v %s", i, code, out, raw)
		}
	}
	if n := countRows(t, a.db, "entrypoints"); n != 0 {
		t.Errorf("осталось %d точек входа", n)
	}
}

// jsonNum — id из распарсенного JSON (float64) в строку пути.
func jsonNum(v any) string {
	f, _ := v.(float64)
	return strconv.FormatInt(int64(f), 10)
}

func TestEntrypointsValidation(t *testing.T) {
	a, _, _, _ := newUsageTest(t, 2)
	app := a.routes()
	networksSeedServer(t, a, 0)
	tok := a.sign()

	cases := []struct {
		name, target, body string
		want               int
	}{
		{"неизвестный вид", "/ui/networks/0/entrypoints", `{"kind":"bogus","host":"h","port":1}`, 400},
		{"пустой адрес", "/ui/networks/0/entrypoints", `{"kind":"direct","host":"  ","port":1}`, 400},
		{"порт 0", "/ui/networks/0/entrypoints", `{"kind":"direct","host":"h","port":0}`, 400},
		{"порт 70000", "/ui/networks/0/entrypoints", `{"kind":"direct","host":"h","port":70000}`, 400},
		{"порт дробный", "/ui/networks/0/entrypoints", `{"kind":"direct","host":"h","port":1.5}`, 400},
		{"кривой канал", "/ui/networks/0/entrypoints", `{"slot":"BAD","kind":"direct","host":"h","port":1}`, 400},
		{"кривой id сервера", "/ui/networks/abc/entrypoints", `{"kind":"direct","host":"h","port":1}`, 400},
		{"нет сервера", "/ui/networks/999/entrypoints", `{"kind":"direct","host":"h","port":1}`, 404},
	}
	for _, c := range cases {
		if code, _, _ := networksWriteCall(t, app, "POST", c.target, tok, c.body); code != c.want {
			t.Errorf("%s: %d, ожидали %d", c.name, code, c.want)
		}
	}

	// Без JWT — 401 на всех маршрутах записи.
	for _, c := range []struct{ method, target string }{
		{"POST", "/ui/networks/0/entrypoints"},
		{"PUT", "/ui/networks/0/entrypoints/1"},
		{"POST", "/ui/networks/0/entrypoints/1/publish"},
		{"POST", "/ui/networks/0/entrypoints/1/drain"},
		{"POST", "/ui/networks/0/entrypoints/1/retire"},
		{"DELETE", "/ui/networks/0/entrypoints/1"},
	} {
		if code, _, _ := networksWriteCall(t, app, c.method, c.target, "", `{}`); code != 401 {
			t.Errorf("%s %s без токена: %d", c.method, c.target, code)
		}
	}

	// Чужая точка входа не видна через id другого сервера.
	code, ep, _ := networksWriteCall(t, app, "POST", "/ui/networks/0/entrypoints", tok,
		`{"kind":"direct","host":"198.51.100.7","port":51820}`)
	if code != 201 {
		t.Fatalf("создание: %d", code)
	}
	id := jsonNum(field(ep, "id"))
	for _, c := range []struct{ method, target string }{
		{"PUT", "/ui/networks/1/entrypoints/" + id},
		{"POST", "/ui/networks/1/entrypoints/" + id + "/publish"},
		{"DELETE", "/ui/networks/1/entrypoints/" + id},
	} {
		if code, _, _ := networksWriteCall(t, app, c.method, c.target, tok, `{}`); code != 404 {
			t.Errorf("%s %s: %d, ожидали 404", c.method, c.target, code)
		}
	}
	// Идемпотентный DELETE по чужому серверу не удаляет строку.
	if n := countRows(t, a.db, "entrypoints"); n != 1 {
		t.Errorf("чужая точка входа удалена: осталось %d", n)
	}
	if code, _, _ := networksWriteCall(t, app, "PUT", "/ui/networks/0/entrypoints/999", tok, `{}`); code != 404 {
		t.Errorf("PUT несуществующей: %d", code)
	}
}

func TestEntrypointsRelay(t *testing.T) {
	a, _, _, _ := newUsageTest(t, 1)
	app := a.routes()
	networksSeedServer(t, a, 0)
	tok := a.sign()
	mustExec(t, a.db, "INSERT INTO nodes (id, name, role, created_at, public_host) VALUES (9, 'Relay', 'relay', 1, '203.0.113.9')")
	mustExec(t, a.db, "INSERT INTO nodes (id, name, role, created_at) VALUES (10, 'NoHostRelay', 'relay', 1)")
	mustExec(t, a.db, `INSERT INTO relay_binds (relay_id, idx, kind, server_id, listen, slot)
        VALUES (9, 0, 'vpn', 0, 51821, 'awg1')`)

	// Релей — не сервер: точки входа ему не пишутся.
	if code, _, _ := networksWriteCall(t, app, "POST", "/ui/networks/9/entrypoints", tok,
		`{"kind":"direct","host":"h","port":1}`); code != 404 {
		t.Errorf("релей как сервер: %d, ожидали 404", code)
	}

	// direct не носит relay_id: ответ null. Канал sen0, чтобы не конфликтовать с relay awg1.
	code, ep, _ := networksWriteCall(t, app, "POST", "/ui/networks/0/entrypoints", tok,
		`{"kind":"direct","relay_id":9,"host":"198.51.100.7","port":51820,"slot":"sen0"}`)
	if code != 201 || field(ep, "relay_id") != nil {
		t.Fatalf("relay_id у direct: %d %v", code, ep)
	}

	// Валидация relay по привязке: host = public_host, port = listen, есть vpn-привязка.
	for _, tc := range []struct {
		name string
		body string
		want int
	}{
		{"чужой host", `{"kind":"relay","relay_id":9,"host":"203.0.113.10","port":51821,"slot":"awg1"}`, 400},
		{"чужой port", `{"kind":"relay","relay_id":9,"host":"203.0.113.9","port":443,"slot":"awg1"}`, 400},
		{"чужой канал", `{"kind":"relay","relay_id":9,"host":"203.0.113.9","port":51821,"slot":"sen0"}`, 409},
		{"без public_host", `{"kind":"relay","relay_id":10,"host":"203.0.113.9","port":51821,"slot":"awg1"}`, 400},
		{"нет привязки к серверу", `{"kind":"relay","relay_id":9,"host":"203.0.113.9","port":51821,"slot":"awg2"}`, 409},
	} {
		if code, _, raw := networksWriteCall(t, app, "POST", "/ui/networks/0/entrypoints", tok, tc.body); code != tc.want {
			t.Errorf("%s: %d, ожидали %d (%s)", tc.name, code, tc.want, raw)
		}
	}

	code, ep, raw := networksWriteCall(t, app, "POST", "/ui/networks/0/entrypoints", tok,
		`{"kind":"relay","relay_id":9,"host":"203.0.113.9","port":51821,"slot":"awg1"}`)
	if code != 201 || field(ep, "relay_id") != float64(9) || field(ep, "kind") != "relay" {
		t.Fatalf("relay: %d %v %s", code, ep, raw)
	}
	// Несуществующий релей.
	if code, _, _ := networksWriteCall(t, app, "POST", "/ui/networks/0/entrypoints", tok,
		`{"kind":"relay","relay_id":77,"host":"h","port":1}`); code != 400 {
		t.Errorf("несуществующий релей: %d", code)
	}

	// PUT с kind relay проверяет привязку так же, как создание.
	id := jsonNum(field(ep, "id"))
	if code, _, _ := networksWriteCall(t, app, "PUT", "/ui/networks/0/entrypoints/"+id, tok,
		`{"kind":"relay","relay_id":9,"slot":"sen0"}`); code != 409 {
		t.Errorf("PUT relay на чужой канал: %d, ожидали 409", code)
	}
	if code, _, _ := networksWriteCall(t, app, "PUT", "/ui/networks/0/entrypoints/"+id, tok,
		`{"kind":"relay","relay_id":9,"host":"203.0.113.10"}`); code != 400 {
		t.Errorf("PUT relay чужой host: %d, ожидали 400", code)
	}
	if code, _, _ := networksWriteCall(t, app, "PUT", "/ui/networks/0/entrypoints/"+id, tok,
		`{"kind":"dnat"}`); code != 200 {
		t.Errorf("PUT kind dnat: %d", code)
	}
}
