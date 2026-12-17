package ui

// PR1+PR2: внешняя цель релея, публичный/наблюдаемый адрес, проверки петель, клиентский
// адрес (published entrypoint) и подтверждения вывода точек входа.

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/maeneko/forgetting/internal/jsjson"
)

func enableRelayHub(a *App) {
	a.nodes.port = 40500
	a.nodes.tls = &tls.Config{}
	a.nodes.pin = []byte{1}
}

func createRelay(t *testing.T, app *Router, tok, body string) int64 {
	t.Helper()
	code, out, raw := networksWriteCall(t, app, "POST", "/ui/relays", tok, body)
	if code != 201 {
		t.Fatalf("создание релея: %d %s", code, raw)
	}
	id, _ := out.Get2("id").(float64)
	return int64(id)
}

func relayGET(t *testing.T, app *Router, tok string) []jsjson.Object {
	t.Helper()
	code, out, raw := networksWriteCall(t, app, "GET", "/ui/relays", tok, "")
	if code != 200 {
		t.Fatalf("GET /ui/relays: %d %s", code, raw)
	}
	var res []jsjson.Object
	for _, x := range arr(out.Get2("relays")) {
		if o, ok := x.(jsjson.Object); ok {
			res = append(res, o)
		}
	}
	return res
}

func findRelay(t *testing.T, app *Router, tok string, id int64) jsjson.Object {
	t.Helper()
	for _, r := range relayGET(t, app, tok) {
		if field(r, "id") == float64(id) {
			return r
		}
	}
	t.Fatalf("релея #%d нет в списке", id)
	return nil
}

func TestRelayExternalTargetAndValidation(t *testing.T) {
	a, _, _, _ := newUsageTest(t, 1)
	app := a.routes()
	networksSeedServer(t, a, 0)
	enableRelayHub(a)
	tok := a.sign()

	// Чистый форвард без server_id с внешней целью (IPv6 в скобках нормализуется).
	id := createRelay(t, app, tok, `{"name":"Ext","public_host":"198.51.100.50",
        "binds":[{"kind":"vpn","target_host":"[2001:db8::1]","target_port":4432}]}`)
	r := findRelay(t, app, tok, id)
	if r.Get2("public_host") != "198.51.100.50" || r.Get2("observed_host") != nil || r.Get2("route_error") != nil {
		t.Fatalf("поля релея: %v", r)
	}
	binds := arr(r.Get2("binds"))
	if len(binds) != 1 {
		t.Fatalf("привязки: %v", binds)
	}
	b := binds[0].(jsjson.Object)
	if field(b, "listen") != float64(4432) || field(b, "target_host") != "2001:db8::1" ||
		field(b, "target_port") != float64(4432) || field(b, "server_id") != nil {
		t.Fatalf("внешняя привязка: %v", b)
	}
	udp, _, list, err := a.nodes.relayRoutes(id)
	if err != nil {
		t.Fatal(err)
	}
	if udp != "4432=[2001:db8::1]:4432" || len(list) != 1 {
		t.Fatalf("маршруты: %q %v", udp, list)
	}

	// Ошибки валидации: не-vpn цель, не пара, порт, пустой/кривой хост, нет ни сервера, ни цели.
	cases := []struct{ name, body string }{
		{"цель у sub", `{"name":"R1","binds":[{"kind":"sub","target_host":"1.2.3.4","target_port":1000}]}`},
		{"цель у hub", `{"name":"R2","binds":[{"kind":"hub","target_host":"1.2.3.4","target_port":1000}]}`},
		{"цель у ui", `{"name":"R3","binds":[{"kind":"ui","target_host":"1.2.3.4","target_port":1000}]}`},
		{"только host", `{"name":"R4","binds":[{"kind":"vpn","target_host":"1.2.3.4"}]}`},
		{"только port", `{"name":"R5","binds":[{"kind":"vpn","target_port":1000}]}`},
		{"порт 0", `{"name":"R6","binds":[{"kind":"vpn","target_host":"1.2.3.4","target_port":0}]}`},
		{"порт 70000", `{"name":"R7","binds":[{"kind":"vpn","target_host":"1.2.3.4","target_port":70000}]}`},
		{"дробный порт", `{"name":"R8","binds":[{"kind":"vpn","target_host":"1.2.3.4","target_port":1.5}]}`},
		{"пустой хост", `{"name":"R9","binds":[{"kind":"vpn","target_host":" ","target_port":1000}]}`},
		{"кривой хост", `{"name":"R10","binds":[{"kind":"vpn","target_host":"bad host","target_port":1000}]}`},
		{"нет сервера и цели", `{"name":"R11","binds":[{"kind":"vpn"}]}`},
		{"slot без server_id", `{"name":"R12","binds":[{"kind":"vpn","target_host":"1.2.3.4","target_port":1000,"slot":"awg2"}]}`},
		{"server_id у sub", `{"name":"R13","binds":[{"kind":"sub","server_id":0}]}`},
	}
	for _, c := range cases {
		if code, _, raw := networksWriteCall(t, app, "POST", "/ui/relays", tok, c.body); code != 400 {
			t.Errorf("%s: %d, ожидали 400 (%s)", c.name, code, raw)
		}
	}

	// vpn с server_id и внешней целью: цель важнее профиля сервера.
	id2 := createRelay(t, app, tok, `{"name":"Ext2","binds":[{"kind":"vpn","server_id":0,"slot":"awg1",
        "target_host":"198.51.100.77","target_port":6000}]}`)
	bs := a.nodes.bindsOf(id2)
	if len(bs) != 1 {
		t.Fatal("привязка не сохранена")
	}
	host, port, err := a.nodes.targetOf(bs[0])
	if err != nil || host != "198.51.100.77" || port != 6000 {
		t.Fatalf("targetOf внешней цели: %s:%d %v", host, port, err)
	}
}

func TestRelayLoopsSelfAndCycle(t *testing.T) {
	a, _, _, _ := newUsageTest(t, 1)
	app := a.routes()
	networksSeedServer(t, a, 0)
	enableRelayHub(a)
	tok := a.sign()

	// Петля на себя: цель совпадает с public_host и портом прослушивания.
	code, _, raw := networksWriteCall(t, app, "POST", "/ui/relays", tok,
		`{"name":"Self","public_host":"203.0.113.50","binds":[{"kind":"vpn","target_host":"203.0.113.50","target_port":4444}]}`)
	if code != 400 || !strings.Contains(raw, "петля") {
		t.Fatalf("self-loop: %d %s", code, raw)
	}

	// Цикл A → B → A.
	aID := createRelay(t, app, tok, `{"name":"A","public_host":"203.0.113.10","binds":[{"kind":"vpn","target_host":"203.0.113.20","target_port":4444}]}`)
	code, _, raw = networksWriteCall(t, app, "POST", "/ui/relays", tok,
		`{"name":"B","public_host":"203.0.113.20","binds":[{"kind":"vpn","target_host":"203.0.113.10","target_port":4444}]}`)
	if code != 400 || !strings.Contains(raw, "петля релеев") {
		t.Fatalf("цикл A↔B: %d %s", code, raw)
	}
	if n := countRows(t, a.db, "nodes"); n != 1 { // только релей A; неудачный B откатан
		t.Errorf("после отказа осталось %d строк nodes", n)
	}

	// B без цикла, затем смена привязки B на A даёт цикл при сохранении.
	bID := createRelay(t, app, tok, `{"name":"B","public_host":"203.0.113.20","binds":[{"kind":"vpn","target_host":"198.51.100.1","target_port":51820}]}`)
	code, _, raw = networksWriteCall(t, app, "POST", fmt.Sprintf("/ui/relays/%d/bind", bID), tok,
		`{"binds":[{"kind":"vpn","target_host":"203.0.113.10","target_port":4444}]}`)
	if code != 400 || !strings.Contains(raw, "петля релеев") {
		t.Fatalf("цикл через bind: %d %s", code, raw)
	}
	// Старая привязка B не изменилась.
	if bs := a.nodes.bindsOf(bID); len(bs) != 1 || bs[0].TargetHost.String != "198.51.100.1" {
		t.Errorf("привязка B изменилась после отказа: %+v", bs)
	}
	_ = aID

	// Петля через observed_host: цель равна наблюдаемому IP агента и своему listen-порту.
	mustExec(t, a.db, "UPDATE nodes SET observed_host = '203.0.113.60' WHERE id = ?", aID)
	// A сейчас смотрит на 203.0.113.20:4444; направим A на свой observed_host:4444.
	code, _, raw = networksWriteCall(t, app, "POST", fmt.Sprintf("/ui/relays/%d/bind", aID), tok,
		`{"binds":[{"kind":"vpn","target_host":"203.0.113.60","target_port":4444}]}`)
	if code != 400 || !strings.Contains(raw, "петля") {
		t.Fatalf("self-loop по observed_host: %d %s", code, raw)
	}
}

func TestRelayLegacyProfileLoopOnPush(t *testing.T) {
	a, _, _, _ := newUsageTest(t, 1)
	app := a.routes()
	networksSeedServer(t, a, 0)
	enableRelayHub(a)
	tok := a.sign()

	id := createRelay(t, app, tok, `{"name":"Legacy","public_host":"203.0.113.77",
        "binds":[{"kind":"vpn","server_id":0,"slot":"awg1"}]}`)
	// Профиль сервера теперь указывает на сам релей (CLIENT_ENDPOINT-петля).
	mustExec(t, a.db, `UPDATE server_profiles SET profile = ? WHERE server_id = 0`,
		`{"name":"VPN","endpoint":"203.0.113.77:51820","server_pub":"S0","slots":[{"name":"awg1","endpoint":"203.0.113.77:51820"}]}`)
	if a.nodes.pushRelay(id) {
		t.Fatal("пуш с петлёй не должен проходить")
	}
	r := findRelay(t, app, tok, id)
	re, _ := r.Get2("route_error").(string)
	if !strings.Contains(re, "петля") {
		t.Fatalf("route_error = %v, ожидали текст про петлю", r.Get2("route_error"))
	}
	// Убираем петлю — успешная проверка очищает route_error.
	mustExec(t, a.db, `UPDATE server_profiles SET profile = ? WHERE server_id = 0`,
		`{"name":"VPN","endpoint":"198.51.100.1:51820","server_pub":"S0","slots":[{"name":"awg1","endpoint":"198.51.100.1:51820"}]}`)
	a.nodes.pushRelay(id) // офлайн -> false, но проверка прошла и ошибка очищена
	r = findRelay(t, app, tok, id)
	if r.Get2("route_error") != nil {
		t.Fatalf("route_error не очищен: %v", r.Get2("route_error"))
	}
}

func TestRelayBindActualListenAndRetire(t *testing.T) {
	a, _, _, _ := newUsageTest(t, 1)
	app := a.routes()
	networksSeedServer(t, a, 0)
	enableRelayHub(a)
	tok := a.sign()

	id := createRelay(t, app, tok, `{"name":"Bind","public_host":"203.0.113.9","binds":[]}`)
	// Вторая привязка просит занятый listen 6000 — получает фактический 51820 (порт цели).
	body := `{"binds":[
        {"kind":"vpn","server_id":0,"slot":"awg1","target_host":"198.51.100.9","target_port":6000,"listen":6000},
        {"kind":"vpn","server_id":0,"slot":"awg1","listen":6000}]}`
	code, out, raw := networksWriteCall(t, app, "POST", fmt.Sprintf("/ui/relays/%d/bind", id), tok, body)
	if code != 200 {
		t.Fatalf("bind: %d %s", code, raw)
	}
	bs := arr(out.Get2("binds"))
	if len(bs) != 2 {
		t.Fatalf("binds в ответе: %v", bs)
	}
	b0 := bs[0].(jsjson.Object)
	b1 := bs[1].(jsjson.Object)
	if field(b0, "listen") != float64(6000) || field(b0, "target_host") != "198.51.100.9" ||
		field(b0, "target_port") != float64(6000) {
		t.Errorf("bind0: %v", b0)
	}
	if field(b1, "listen") != float64(51820) {
		t.Errorf("bind1 фактический listen: %v", b1)
	}

	// Публикуем точку входа через client-address на привязке #0.
	code, out, raw = networksWriteCall(t, app, "POST", fmt.Sprintf("/ui/relays/%d/client-address", id), tok,
		`{"server_id":0,"slot":"awg1","bind_index":0}`)
	if code != 200 {
		t.Fatalf("client-address: %d %s", code, raw)
	}
	epID := field(out, "entrypoint", "id")

	// Меняем привязку #0 (listen 6000 -> 7000): активный entrypoint требует подтверждения.
	code, out, raw = networksWriteCall(t, app, "POST", fmt.Sprintf("/ui/relays/%d/bind", id), tok,
		`{"binds":[{"kind":"vpn","server_id":0,"slot":"awg1","target_host":"198.51.100.9","target_port":6000,"listen":7000}]}`)
	if code != 409 || field(out, "confirm_required") != true || len(arr(field(out, "entrypoints"))) != 1 {
		t.Fatalf("смена привязки без подтверждения: %d %s", code, raw)
	}
	if e := a.sub.entrypoint(int64(epID.(float64))); e == nil || e.State != entrypointPublished {
		t.Fatalf("entrypoint изменён без подтверждения: %+v", e)
	}
	code, _, raw = networksWriteCall(t, app, "POST", fmt.Sprintf("/ui/relays/%d/bind", id), tok,
		`{"confirm_retire":true,"binds":[{"kind":"vpn","server_id":0,"slot":"awg1","target_host":"198.51.100.9","target_port":6000,"listen":7000}]}`)
	if code != 200 {
		t.Fatalf("смена привязки с подтверждением: %d %s", code, raw)
	}
	if e := a.sub.entrypoint(int64(epID.(float64))); e == nil || e.State != entrypointRetired {
		t.Fatalf("старый entrypoint не выведен: %+v", e)
	}
}

func TestRelayPublicHostAndDeleteRetire(t *testing.T) {
	a, _, _, _ := newUsageTest(t, 1)
	app := a.routes()
	networksSeedServer(t, a, 0)
	enableRelayHub(a)
	tok := a.sign()

	id := createRelay(t, app, tok, `{"name":"R","public_host":"203.0.113.9","binds":[{"kind":"vpn","server_id":0,"slot":"awg1"}]}`)
	code, out, raw := networksWriteCall(t, app, "POST", fmt.Sprintf("/ui/relays/%d/client-address", id), tok,
		`{"server_id":0,"slot":"awg1","label":"Cascade"}`)
	if code != 200 {
		t.Fatalf("client-address: %d %s", code, raw)
	}
	epID := int64(field(out, "entrypoint", "id").(float64))

	// Смена public_host при активной точке входа — 409, потом с confirm_retire — 200 и retired.
	code, out, raw = networksWriteCall(t, app, "PUT", fmt.Sprintf("/ui/relays/%d", id), tok,
		`{"public_host":"203.0.113.10"}`)
	if code != 409 || field(out, "confirm_required") != true {
		t.Fatalf("смена public_host без подтверждения: %d %s", code, raw)
	}
	if r := a.nodes.row(id); r.PublicHost.String != "203.0.113.9" {
		t.Fatalf("public_host изменился без подтверждения: %q", r.PublicHost.String)
	}
	// Имя меняется без подтверждения.
	code, _, raw = networksWriteCall(t, app, "PUT", fmt.Sprintf("/ui/relays/%d", id), tok, `{"name":"R2"}`)
	if code != 200 {
		t.Fatalf("смена имени: %d %s", code, raw)
	}
	code, _, raw = networksWriteCall(t, app, "PUT", fmt.Sprintf("/ui/relays/%d", id), tok,
		`{"public_host":"203.0.113.10","confirm_retire":true}`)
	if code != 200 {
		t.Fatalf("смена public_host с подтверждением: %d %s", code, raw)
	}
	if e := a.sub.entrypoint(epID); e == nil || e.State != entrypointRetired {
		t.Fatalf("entrypoint после смены public_host: %+v", e)
	}

	// Новая активная точка входа: удаление релея без confirm — 409, с confirm=1 — retired и удаление.
	code, out, raw = networksWriteCall(t, app, "POST", fmt.Sprintf("/ui/relays/%d/client-address", id), tok,
		`{"server_id":0,"slot":"awg1"}`)
	if code != 200 {
		t.Fatalf("client-address #2: %d %s", code, raw)
	}
	epID = int64(field(out, "entrypoint", "id").(float64))
	code, out, raw = networksWriteCall(t, app, "DELETE", fmt.Sprintf("/ui/relays/%d", id), tok, "")
	if code != 409 || field(out, "confirm_required") != true {
		t.Fatalf("удаление без подтверждения: %d %s", code, raw)
	}
	if a.nodes.row(id) == nil {
		t.Fatal("релей удалён без подтверждения")
	}
	code, _, raw = networksWriteCall(t, app, "DELETE", fmt.Sprintf("/ui/relays/%d?confirm=1", id), tok, "")
	if code != 200 {
		t.Fatalf("удаление с подтверждением: %d %s", code, raw)
	}
	if a.nodes.row(id) != nil || len(a.nodes.bindsOf(id)) != 0 {
		t.Error("релей/привязки не удалены")
	}
	if e := a.sub.entrypoint(epID); e == nil || e.State != entrypointRetired {
		t.Fatalf("entrypoint после удаления релея: %+v", e)
	}
}

func TestClientAddressCreateUpdateAssign(t *testing.T) {
	a, _, _, _ := newUsageTest(t, 2)
	app := a.routes()
	networksSeedServer(t, a, 0)
	networksSeedServer(t, a, 1)
	seedDevice(t, a.db)
	enableRelayHub(a)
	tok := a.sign()

	// Опубликованный direct на awg1 сервера 0.
	code, oldEP, raw := networksWriteCall(t, app, "POST", "/ui/networks/0/entrypoints", tok,
		`{"kind":"direct","host":"198.51.100.1","port":51820,"slot":"awg1"}`)
	if code != 201 {
		t.Fatalf("старый entrypoint: %d %s", code, raw)
	}
	oldID := int64(field(oldEP, "id").(float64))
	mustExec(t, a.db, `INSERT INTO device_peers (device_id, server_id, slot, state, peer_pub, ip, psk, entrypoint_id) VALUES
        (1, 0, 'awg1', 'active', 'PUB1', '10.9.0.2', 'PSK1', ?),
        (2, 0, 'awg1', 'draining', 'PUB2', '10.9.0.3', 'PSK2', ?)`, oldID, oldID)

	id := createRelay(t, app, tok, `{"name":"Cascade","public_host":"203.0.113.9","binds":[{"kind":"vpn","server_id":0,"slot":"awg1"}]}`)

	// Без confirm_replace — 409 со старым entrypoint, ничего не меняется.
	code, out, raw := networksWriteCall(t, app, "POST", fmt.Sprintf("/ui/relays/%d/client-address", id), tok,
		`{"server_id":0,"slot":"awg1","assign_devices":true,"label":"Amnezia Cascade","provider":"Amnezia Cascade"}`)
	if code != 409 || field(out, "confirm_required") != true || field(out, "old_entrypoint", "id") != float64(oldID) {
		t.Fatalf("конфликт замены: %d %s", code, raw)
	}
	if e := a.sub.entrypoint(oldID); e.State != entrypointPublished {
		t.Fatalf("старый entrypoint изменён до подтверждения: %+v", e)
	}
	if n := countRows(t, a.db, "entrypoints"); n != 1 {
		t.Fatalf("после 409 создано entrypoints: %d", n)
	}

	// С confirm_replace и assign_devices: старый draining, новый published, активные пиры перепривязаны.
	code, out, raw = networksWriteCall(t, app, "POST", fmt.Sprintf("/ui/relays/%d/client-address", id), tok,
		`{"server_id":0,"slot":"awg1","confirm_replace":true,"assign_devices":true,
          "label":"Amnezia Cascade","provider":"Amnezia Cascade"}`)
	if code != 200 {
		t.Fatalf("client-address: %d %s", code, raw)
	}
	ep := out.Get2("entrypoint")
	if field(ep, "kind") != "relay" || field(ep, "relay_id") != float64(id) || field(ep, "server_id") != float64(0) ||
		field(ep, "slot") != "awg1" || field(ep, "host") != "203.0.113.9" || field(ep, "port") != float64(51820) ||
		field(ep, "state") != entrypointPublished || field(ep, "label") != "Amnezia Cascade" ||
		field(ep, "provider") != "Amnezia Cascade" {
		t.Fatalf("entrypoint: %v", ep)
	}
	newID := int64(field(ep, "id").(float64))
	if field(out, "assigned") != float64(1) || field(out, "old_entrypoint_id") != float64(oldID) ||
		field(out, "old_state") != entrypointPublished || field(out, "bind_listen") != float64(51820) ||
		field(out, "relay_public_host") != "203.0.113.9" {
		t.Fatalf("ответ client-address: %v", out)
	}
	if e := a.sub.entrypoint(oldID); e.State != entrypointDraining {
		t.Fatalf("старый entrypoint не переведён в draining: %+v", e)
	}
	var ep1, ep2 sql.NullInt64
	a.db.QueryRow("SELECT entrypoint_id FROM device_peers WHERE device_id=1 AND server_id=0 AND slot='awg1'").Scan(&ep1)
	a.db.QueryRow("SELECT entrypoint_id FROM device_peers WHERE device_id=2 AND server_id=0 AND slot='awg1'").Scan(&ep2)
	if !ep1.Valid || ep1.Int64 != newID {
		t.Errorf("активный пир не перепривязан: %+v", ep1)
	}
	if !ep2.Valid || ep2.Int64 != oldID {
		t.Errorf("draining-пир не должен меняться: %+v", ep2)
	}

	// Повторный вызов без confirm_replace обновляет тот же entrypoint (id сохраняется).
	code, out, raw = networksWriteCall(t, app, "POST", fmt.Sprintf("/ui/relays/%d/client-address", id), tok,
		`{"server_id":0,"slot":"awg1","confirm_replace":false}`)
	if code != 200 || field(out, "entrypoint", "id") != float64(newID) || field(out, "old_entrypoint_id") != nil {
		t.Fatalf("повторный client-address: %d %s", code, raw)
	}

	// assign_devices=false не трогает существующие привязки пиров.
	mustExec(t, a.db, "UPDATE device_peers SET entrypoint_id = ? WHERE device_id = 1 AND server_id = 0 AND slot = 'awg1'", oldID)
	code, out, raw = networksWriteCall(t, app, "POST", fmt.Sprintf("/ui/relays/%d/client-address", id), tok,
		`{"server_id":0,"slot":"awg1","assign_devices":false}`)
	if code != 200 || field(out, "assigned") != float64(0) {
		t.Fatalf("assign_devices=false: %d %s", code, raw)
	}
	a.db.QueryRow("SELECT entrypoint_id FROM device_peers WHERE device_id=1 AND server_id=0 AND slot='awg1'").Scan(&ep1)
	if !ep1.Valid || ep1.Int64 != oldID {
		t.Errorf("пир изменён при assign_devices=false: %+v", ep1)
	}
}

func TestClientAddressValidation(t *testing.T) {
	a, _, _, _ := newUsageTest(t, 2)
	app := a.routes()
	networksSeedServer(t, a, 0)
	networksSeedServer(t, a, 1)
	enableRelayHub(a)
	tok := a.sign()

	// Релей без public_host.
	noHost := createRelay(t, app, tok, `{"name":"NoHost","binds":[{"kind":"vpn","server_id":0,"slot":"awg1"}]}`)
	code, out, raw := networksWriteCall(t, app, "POST", fmt.Sprintf("/ui/relays/%d/client-address", noHost), tok,
		`{"server_id":0,"slot":"awg1"}`)
	if code != 400 || !strings.Contains(fmt.Sprint(field(out, "error")), "public_host") {
		t.Fatalf("без public_host: %d %s", code, raw)
	}

	// Два vpn-bind на один server+slot: без bind_index — 400, с bind_index — ок.
	multi := createRelay(t, app, tok, `{"name":"Multi","public_host":"203.0.113.11","binds":[
        {"kind":"vpn","server_id":0,"slot":"awg1","listen":6001},
        {"kind":"vpn","server_id":0,"slot":"awg1","listen":6002}]}`)
	code, _, raw = networksWriteCall(t, app, "POST", fmt.Sprintf("/ui/relays/%d/client-address", multi), tok,
		`{"server_id":0,"slot":"awg1"}`)
	if code != 400 {
		t.Fatalf("неоднозначная привязка: %d %s", code, raw)
	}
	code, out, raw = networksWriteCall(t, app, "POST", fmt.Sprintf("/ui/relays/%d/client-address", multi), tok,
		`{"server_id":0,"slot":"awg1","bind_index":1}`)
	if code != 200 || field(out, "bind_listen") != float64(6002) || field(out, "entrypoint", "port") != float64(6002) {
		t.Fatalf("bind_index=1: %d %s", code, raw)
	}

	// Неверный server_id / slot / bind_index / тип привязки.
	one := createRelay(t, app, tok, `{"name":"One","public_host":"203.0.113.12","binds":[
        {"kind":"vpn","server_id":1,"slot":"awg1","listen":6003}]}`)
	for _, tc := range []struct{ name, body string }{
		{"нет такого сервера", `{"server_id":99,"slot":"awg1"}`},
		{"чужой сервер", `{"server_id":0,"slot":"awg1"}`},
		{"чужой слот", `{"server_id":1,"slot":"sen0"}`},
		{"bind_index вне диапазона", `{"server_id":1,"slot":"awg1","bind_index":5}`},
		{"bind_index не число", `{"server_id":1,"slot":"awg1","bind_index":"x"}`},
		{"server_id не задан", `{"slot":"awg1"}`},
	} {
		if code, _, raw := networksWriteCall(t, app, "POST", fmt.Sprintf("/ui/relays/%d/client-address", one), tok, tc.body); code != 400 {
			t.Errorf("%s: %d, ожидали 400 (%s)", tc.name, code, raw)
		}
	}
	// bind_index указывает на hub — 400.
	mustExec(t, a.db, `INSERT INTO relay_binds (relay_id, idx, kind, server_id, listen, slot, target_host, target_port)
        VALUES (?, 1, 'hub', NULL, 6010, 'awg1', '198.51.100.9', 8080)`, one)
	code, _, raw = networksWriteCall(t, app, "POST", fmt.Sprintf("/ui/relays/%d/client-address", one), tok,
		`{"server_id":1,"slot":"awg1","bind_index":1}`)
	if code != 400 {
		t.Fatalf("bind_index не vpn: %d %s", code, raw)
	}
	_ = out
}

func TestEntrypointSinglePublishedConfirmReplace(t *testing.T) {
	a, _, _, _ := newUsageTest(t, 1)
	app := a.routes()
	networksSeedServer(t, a, 0)
	tok := a.sign()

	code, e1, raw := networksWriteCall(t, app, "POST", "/ui/networks/0/entrypoints", tok,
		`{"kind":"direct","host":"198.51.100.1","port":51820,"slot":"awg1"}`)
	if code != 201 {
		t.Fatalf("первый direct: %d %s", code, raw)
	}
	id1 := int64(field(e1, "id").(float64))

	// Второй published без подтверждения — 409 с old_entrypoint.
	code, out, raw := networksWriteCall(t, app, "POST", "/ui/networks/0/entrypoints", tok,
		`{"kind":"direct","host":"198.51.100.2","port":51820,"slot":"awg1"}`)
	if code != 409 || field(out, "confirm_required") != true || field(out, "old_entrypoint", "id") != float64(id1) {
		t.Fatalf("конфликт published: %d %s", code, raw)
	}
	if n := countRows(t, a.db, "entrypoints"); n != 1 {
		t.Fatalf("entrypoints после 409: %d", n)
	}
	// С confirm_replace старый draining, новый published.
	code, e2, raw := networksWriteCall(t, app, "POST", "/ui/networks/0/entrypoints", tok,
		`{"kind":"direct","host":"198.51.100.2","port":51820,"slot":"awg1","confirm_replace":true}`)
	if code != 201 {
		t.Fatalf("второй direct с подтверждением: %d %s", code, raw)
	}
	id2 := int64(field(e2, "id").(float64))
	if s := a.sub.entrypoint(id1); s.State != entrypointDraining {
		t.Fatalf("старый entrypoint: %+v", s)
	}
	if s := a.sub.entrypoint(id2); s.State != entrypointPublished {
		t.Fatalf("новый entrypoint: %+v", s)
	}
	// Обновление того же entrypoint не конфликтует само с собой.
	if code, _, raw := networksWriteCall(t, app, "PUT", fmt.Sprintf("/ui/networks/0/entrypoints/%d", id2), tok,
		`{"host":"198.51.100.3"}`); code != 200 {
		t.Fatalf("PUT self: %d %s", code, raw)
	}
	// publish старого через действие тоже требует подтверждения и переводит id2 в draining.
	code, out, raw = networksWriteCall(t, app, "POST", fmt.Sprintf("/ui/networks/0/entrypoints/%d/publish", id1), tok, `{}`)
	if code != 409 || field(out, "old_entrypoint", "id") != float64(id2) {
		t.Fatalf("publish без подтверждения: %d %s", code, raw)
	}
	if code, _, raw := networksWriteCall(t, app, "POST", fmt.Sprintf("/ui/networks/0/entrypoints/%d/publish", id1), tok,
		`{"confirm_replace":true}`); code != 200 {
		t.Fatalf("publish с подтверждением: %d %s", code, raw)
	}
	if e := a.sub.entrypoint(id1); e.State != entrypointPublished {
		t.Errorf("id1 не опубликован: %+v", e)
	}
	if e := a.sub.entrypoint(id2); e.State != entrypointDraining {
		t.Errorf("id2 не переведён в draining: %+v", e)
	}
}

func TestDevicePeerInheritsPublishedEntrypoint(t *testing.T) {
	s, db := newNetworksSub(t)
	seedDevice(t, db)
	mustExec(t, db, `INSERT INTO entrypoints (id, server_id, slot, kind, host, port, state)
        VALUES (5, 0, 'awg1', 'direct', '198.51.100.5', 51820, 'published')`)
	// Новая строка наследует единственную published-точку входа.
	if err := s.upsertDevicePeer(&devicePeerRow{DeviceID: 1, ServerID: 0, Slot: "awg1",
		PeerPub: sql.NullString{String: "PUB1", Valid: true}}); err != nil {
		t.Fatal(err)
	}
	if p := s.devicePeer(1, 0, "awg1"); p == nil {
		t.Fatal("пир не создан")
	}
	var ep sql.NullInt64
	db.QueryRow("SELECT entrypoint_id FROM device_peers WHERE device_id=1 AND server_id=0 AND slot='awg1'").Scan(&ep)
	if !ep.Valid || ep.Int64 != 5 {
		t.Fatalf("новый пир наследовал entrypoint_id = %+v, ожидали 5", ep)
	}
	// Существующая строка (NULL) при upsert не меняется.
	mustExec(t, db, `INSERT INTO device_peers (device_id, server_id, slot, state, entrypoint_id)
        VALUES (2, 0, 'awg1', 'active', NULL)`)
	if err := s.upsertDevicePeer(&devicePeerRow{DeviceID: 2, ServerID: 0, Slot: "awg1",
		PeerPub: sql.NullString{String: "PUB2", Valid: true}}); err != nil {
		t.Fatal(err)
	}
	db.QueryRow("SELECT entrypoint_id FROM device_peers WHERE device_id=2 AND server_id=0 AND slot='awg1'").Scan(&ep)
	if ep.Valid {
		t.Fatalf("существующий пир получил entrypoint_id = %+v", ep)
	}
	// Несколько published (legacy) — новый пир остаётся NULL.
	mustExec(t, db, `INSERT INTO entrypoints (id, server_id, slot, kind, host, port, state) VALUES
        (7, 0, 'awg2', 'direct', '198.51.100.7', 51822, 'published'),
        (8, 0, 'awg2', 'direct', '198.51.100.8', 51823, 'published')`)
	if err := s.upsertDevicePeer(&devicePeerRow{DeviceID: 1, ServerID: 0, Slot: "awg2",
		PeerPub: sql.NullString{String: "PUB1B", Valid: true}}); err != nil {
		t.Fatal(err)
	}
	db.QueryRow("SELECT entrypoint_id FROM device_peers WHERE device_id=1 AND server_id=0 AND slot='awg2'").Scan(&ep)
	if ep.Valid {
		t.Fatalf("при нескольких published пир получил entrypoint_id = %+v", ep)
	}
}

func TestRelayObservedHostOnConnect(t *testing.T) {
	p := newMovePanel(t, "off", "")
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	pub := priv.Public().(ed25519.PublicKey)
	if _, err := p.a.db.Exec("INSERT INTO nodes (id, name, pub, role, created_at) VALUES (7, 'Relay', ?, 'relay', 1)",
		b64url.EncodeToString(pub)); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(p.a.nodes.serveWS))
	defer srv.Close()
	dialNode(t, srv.URL, 7, priv)
	if !waitNodeOnline(p.a.nodes, 7, true) {
		t.Fatal("релей не подключился")
	}
	row := p.a.nodes.row(7)
	if row == nil || !row.ObservedHost.Valid || row.ObservedHost.String == "" {
		t.Fatalf("observed_host не записан: %+v", row)
	}
}

func TestClientAddressConfigEndpointFallback(t *testing.T) {
	a, _, _, _ := newUsageTest(t, 1)
	app := a.routes()
	networksSeedServer(t, a, 0)
	seedDevice(t, a.db)
	enableRelayHub(a)
	tok := a.sign()
	mustExec(t, a.db, `INSERT INTO server_state (server_id, active_slot, updated_at) VALUES (0, 'awg1', 1) ON CONFLICT(server_id) DO NOTHING`)
	mustExec(t, a.db, `INSERT INTO device_peers (device_id, server_id, slot, state, peer_pub, ip, psk)
        VALUES (1, 0, 'awg1', 'active', 'PUB1', '10.9.0.2', 'PSK1')`)

	id := createRelay(t, app, tok, `{"name":"Cascade","public_host":"203.0.113.9","binds":[{"kind":"vpn","server_id":0,"slot":"awg1"}]}`)
	code, out, raw := networksWriteCall(t, app, "POST", fmt.Sprintf("/ui/relays/%d/client-address", id), tok,
		`{"server_id":0,"slot":"awg1","assign_devices":true}`)
	if code != 200 || field(out, "assigned") != float64(1) {
		t.Fatalf("client-address: %d %s", code, raw)
	}
	dev := a.sub.deviceByID(a.db, 1)
	servers := arr(field(a.sub.buildConfig(dev, nil), "servers"))
	if len(servers) != 1 || field(servers[0], "endpoint") != "203.0.113.9:51820" {
		t.Fatalf("sen config endpoint: %v", servers)
	}
	// После удаления релея (entrypoint retired) sen:// откатывается на профиль сервера.
	code, _, raw = networksWriteCall(t, app, "DELETE", fmt.Sprintf("/ui/relays/%d?confirm=1", id), tok, "")
	if code != 200 {
		t.Fatalf("DELETE relay: %d %s", code, raw)
	}
	servers = arr(field(a.sub.buildConfig(dev, nil), "servers"))
	if len(servers) != 1 || field(servers[0], "endpoint") != "198.51.100.1:51820" {
		t.Fatalf("sen config после retired: %v", servers)
	}
}

// ── client-address + update_vpn: перевод ключей vpn:// на адрес релея ─────────

type clientEndpointCall struct{ method, path, body string }

// fakeClientEndpointCtrl — awg-ctrl локального сервера под httptest: запоминает вызовы
// PUT /api/client-endpoint и отдаёт заданный ответ (успех или ошибку).
type fakeClientEndpointCtrl struct {
	srv    *httptest.Server
	mu     sync.Mutex
	calls  []clientEndpointCall
	status int
	resp   string
}

func newFakeClientEndpointCtrl(t *testing.T) *fakeClientEndpointCtrl {
	t.Helper()
	f := &fakeClientEndpointCtrl{
		status: 200,
		resp: `{"endpoint":"203.0.113.9:51820","own_endpoint":"198.51.100.1:51820","active":true,` +
			`"reissue":{"total":1,"reissued":1,"regenerated":[],"backup":"/tmp/users.db.bak"}}`,
	}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.calls = append(f.calls, clientEndpointCall{r.Method, r.URL.Path, string(raw)})
		status, body := f.status, f.resp
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		io.WriteString(w, body)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeClientEndpointCtrl) setResponse(status int, body string) {
	f.mu.Lock()
	f.status, f.resp = status, body
	f.mu.Unlock()
}

func (f *fakeClientEndpointCtrl) recorded() []clientEndpointCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]clientEndpointCall{}, f.calls...)
}

func TestClientAddressUpdateVpnAwg1(t *testing.T) {
	a, _, _, _ := newUsageTest(t, 1)
	app := a.routes()
	networksSeedServer(t, a, 0)
	enableRelayHub(a)
	tok := a.sign()
	fake := newFakeClientEndpointCtrl(t)
	a.ctrlURL = fake.srv.URL

	id := createRelay(t, app, tok, `{"name":"Cascade","public_host":"203.0.113.9","binds":[{"kind":"vpn","server_id":0,"slot":"awg1"}]}`)
	code, out, raw := networksWriteCall(t, app, "POST", fmt.Sprintf("/ui/relays/%d/client-address", id), tok,
		`{"server_id":0,"slot":"awg1","update_vpn":true}`)
	if code != 200 {
		t.Fatalf("client-address update_vpn: %d %s", code, raw)
	}
	if out.Get2("vpn_endpoint_error") != nil {
		t.Fatalf("неожиданная ошибка vpn: %v", out.Get2("vpn_endpoint_error"))
	}
	vp, _ := out.Get2("vpn_endpoint").(jsjson.Object)
	if vp == nil || vp.Get2("endpoint") != "203.0.113.9:51820" || vp.Get2("own_endpoint") != "198.51.100.1:51820" ||
		vp.Get2("active") != true {
		t.Fatalf("vpn_endpoint: %v", out.Get2("vpn_endpoint"))
	}
	calls := fake.recorded()
	if len(calls) != 1 || calls[0].method != "PUT" || calls[0].path != "/api/client-endpoint" {
		t.Fatalf("вызовы awg-ctrl: %+v", calls)
	}
	v, err := jsjson.Decode([]byte(calls[0].body))
	if err != nil {
		t.Fatalf("тело PUT не JSON: %v (%s)", err, calls[0].body)
	}
	body, _ := v.(jsjson.Object)
	if body.Get2("endpoint") != "203.0.113.9:51820" || body.Get2("reissue") != true {
		t.Fatalf("тело PUT /api/client-endpoint: %s", calls[0].body)
	}
}

func TestClientAddressUpdateVpnErrorKeepsPublish(t *testing.T) {
	a, _, _, _ := newUsageTest(t, 1)
	app := a.routes()
	networksSeedServer(t, a, 0)
	enableRelayHub(a)
	tok := a.sign()
	fake := newFakeClientEndpointCtrl(t)
	fake.setResponse(409, `{"error":"нужен AmneziaWG 3.1"}`)
	a.ctrlURL = fake.srv.URL

	id := createRelay(t, app, tok, `{"name":"Cascade","public_host":"203.0.113.9","binds":[{"kind":"vpn","server_id":0,"slot":"awg1"}]}`)
	code, out, raw := networksWriteCall(t, app, "POST", fmt.Sprintf("/ui/relays/%d/client-address", id), tok,
		`{"server_id":0,"slot":"awg1","update_vpn":true}`)
	if code != 200 {
		t.Fatalf("client-address при ошибке ctrl: %d %s", code, raw)
	}
	if out.Get2("vpn_endpoint") != nil {
		t.Fatalf("vpn_endpoint при ошибке: %v", out.Get2("vpn_endpoint"))
	}
	if msg, _ := out.Get2("vpn_endpoint_error").(string); !strings.Contains(msg, "нужен AmneziaWG 3.1") {
		t.Fatalf("vpn_endpoint_error = %v", out.Get2("vpn_endpoint_error"))
	}
	if ep, _ := out.Get2("entrypoint").(jsjson.Object); ep == nil || ep.Get2("state") != entrypointPublished {
		t.Fatalf("entrypoint не опубликован при ошибке vpn: %v", out.Get2("entrypoint"))
	}
}

func TestClientAddressUpdateVpnNonAwg1(t *testing.T) {
	a, _, _, _ := newUsageTest(t, 1)
	app := a.routes()
	networksSeedServer(t, a, 0)
	enableRelayHub(a)
	tok := a.sign()
	fake := newFakeClientEndpointCtrl(t)
	a.ctrlURL = fake.srv.URL

	id := createRelay(t, app, tok, `{"name":"Sen","public_host":"203.0.113.12","binds":[{"kind":"vpn","server_id":0,"slot":"sen0","listen":6001}]}`)
	code, out, raw := networksWriteCall(t, app, "POST", fmt.Sprintf("/ui/relays/%d/client-address", id), tok,
		`{"server_id":0,"slot":"sen0","bind_index":0,"update_vpn":true}`)
	if code != 400 || !strings.Contains(fmt.Sprint(out.Get2("error")), "awg1") {
		t.Fatalf("update_vpn на sen0: %d %s", code, raw)
	}
	if n := countRows(t, a.db, "entrypoints"); n != 0 {
		t.Fatalf("при отказе создано entrypoints: %d", n)
	}
	if calls := fake.recorded(); len(calls) != 0 {
		t.Fatalf("ctrl вызван при отказе: %+v", calls)
	}
}

func TestClientAddressUpdateVpnOffline(t *testing.T) {
	a, _, _, _ := newUsageTest(t, 2)
	app := a.routes()
	networksSeedServer(t, a, 0)
	networksSeedServer(t, a, 1)
	enableRelayHub(a)
	tok := a.sign()
	a.nodes.mu.Lock()
	delete(a.nodes.conns, 1)
	a.nodes.mu.Unlock()

	id := createRelay(t, app, tok, `{"name":"Cascade","public_host":"203.0.113.13","binds":[{"kind":"vpn","server_id":1,"slot":"awg1"}]}`)
	code, out, raw := networksWriteCall(t, app, "POST", fmt.Sprintf("/ui/relays/%d/client-address", id), tok,
		`{"server_id":1,"slot":"awg1","update_vpn":true}`)
	if code != 200 {
		t.Fatalf("client-address offline: %d %s", code, raw)
	}
	if out.Get2("vpn_endpoint") != nil {
		t.Fatalf("vpn_endpoint у офлайн-сервера: %v", out.Get2("vpn_endpoint"))
	}
	if msg, _ := out.Get2("vpn_endpoint_error").(string); !strings.Contains(msg, "не на связи") {
		t.Fatalf("vpn_endpoint_error = %v", out.Get2("vpn_endpoint_error"))
	}
	if ep, _ := out.Get2("entrypoint").(jsjson.Object); ep == nil || ep.Get2("state") != entrypointPublished {
		t.Fatalf("entrypoint не опубликован: %v", out.Get2("entrypoint"))
	}
}

func TestClientAddressWithoutUpdateVpnNoCtrl(t *testing.T) {
	a, _, _, _ := newUsageTest(t, 1)
	app := a.routes()
	networksSeedServer(t, a, 0)
	enableRelayHub(a)
	tok := a.sign()
	fake := newFakeClientEndpointCtrl(t)
	a.ctrlURL = fake.srv.URL

	id := createRelay(t, app, tok, `{"name":"Cascade","public_host":"203.0.113.9","binds":[{"kind":"vpn","server_id":0,"slot":"awg1"}]}`)
	code, out, raw := networksWriteCall(t, app, "POST", fmt.Sprintf("/ui/relays/%d/client-address", id), tok,
		`{"server_id":0,"slot":"awg1"}`)
	if code != 200 {
		t.Fatalf("client-address без update_vpn: %d %s", code, raw)
	}
	if out.Get2("vpn_endpoint") != nil || out.Get2("vpn_endpoint_error") != nil {
		t.Fatalf("поля vpn при update_vpn=false: %s", raw)
	}
	if calls := fake.recorded(); len(calls) != 0 {
		t.Fatalf("ctrl вызван без update_vpn: %+v", calls)
	}
}
