package ui

// Read-only API вкладки «Сети» (GET /ui/networks*): список серверов, детали сервера и
// канала. Харнесс — usage_reset_test.go/newUsageTest: настоящая ui.db и полный a.routes()
// с JWT, поэтому проверяются и данные, и охрана маршрутов. Секретов в ответах быть не должно.

import (
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/maeneko/forgetting/internal/jsjson"
)

// networksCall — GET через настоящий роутер панели; тело отдаётся и разобранным, и сырым
// (для проверки отсутствия секретов и точной формы ответа).
func networksCall(t *testing.T, app *Router, target, token string) (int, jsjson.Object, string) {
	t.Helper()
	r := httptest.NewRequest("GET", target, nil)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	app.ServeHTTP(w, r)
	raw, _ := io.ReadAll(w.Body)
	if w.Code == 401 {
		return w.Code, nil, string(raw)
	}
	v, err := jsjson.Decode(raw)
	if err != nil {
		t.Fatalf("GET %s: ответ не JSON (%d): %s", target, w.Code, raw)
	}
	o, _ := v.(jsjson.Object)
	return w.Code, o, string(raw)
}

// networksSeedServer — профиль сервера с двумя каналами и активным awg1.
func networksSeedServer(t *testing.T, a *App, id int) {
	t.Helper()
	mustExec(t, a.db, `INSERT INTO server_profiles (server_id, profile, updated_at) VALUES (?, ?, 1)`, id,
		`{"name":"VPN","endpoint":"198.51.100.1:51820","server_pub":"S0",`+
			`"slots":[{"name":"awg1","kind":"vpn","listen_port":51820,"subnet":"10.9","up":true,`+
			`"endpoint":"198.51.100.1:51820","server_pub":"S0"},`+
			`{"name":"sen0","kind":"sen","listen_port":51821,"subnet":"10.10","up":false,`+
			`"endpoint":"198.51.100.1:51821","server_pub":"S1"}],`+
			`"active_slot":"awg1"}`)
	mustExec(t, a.db, "INSERT INTO server_state (server_id, active_slot, updated_at) VALUES (?, 'awg1', 1)", id)
}

func TestNetworksList(t *testing.T) {
	a, _, _, _ := newUsageTest(t, 2) // серверы 0 (локальный) и 1 (нода)
	app := a.routes()
	seedDevice(t, a.db)
	networksSeedServer(t, a, 0)

	// Точки входа: опубликованная на awg1, дренаж на sen0. published у sen0 = false.
	mustExec(t, a.db, `INSERT INTO entrypoints (server_id, slot, kind, host, port, state) VALUES
        (0, 'awg1', 'direct', '198.51.100.1', 51820, 'published'),
        (0, 'sen0', 'relay', '203.0.113.9', 443, 'draining')`)
	mustExec(t, a.db, `INSERT INTO device_moves (device_id, server_id, from_slot, to_slot, state, created_at, updated_at) VALUES
        (1, 0, 'awg1', 'sen0', 'pending', 10, 10),
        (1, 0, 'sen0', 'awg1', 'confirmed', 11, 11),
        (1, 1, 'awg1', 'sen0', 'pending', 12, 12)`)

	// Нода 1 не на связи: список должен ответить 200 и online:false, а не 5xx.
	a.nodes.mu.Lock()
	delete(a.nodes.conns, 1)
	a.nodes.mu.Unlock()

	code, out, _ := networksCall(t, app, "/ui/networks", a.sign())
	if code != 200 {
		t.Fatalf("список: %d", code)
	}
	servers := arr(out.Get2("servers"))
	if len(servers) != 2 {
		t.Fatalf("серверов %d, ожидали 2: %v", len(servers), servers)
	}

	// Сервер с профилем.
	s0, _ := servers[0].(jsjson.Object)
	if got := field(s0, "server_id"); got != float64(0) {
		t.Errorf("server_id = %v", got)
	}
	if got := field(s0, "name"); got != "VPN" {
		t.Errorf("name = %v", got)
	}
	if got := field(s0, "online"); got != true {
		t.Errorf("online = %v", got)
	}
	if got := field(s0, "active_slot"); got != "awg1" {
		t.Errorf("active_slot = %v", got)
	}
	if got := field(s0, "entrypoints_count"); got != float64(2) {
		t.Errorf("entrypoints_count = %v", got)
	}
	// pending и running считаются незавершёнными; confirmed — нет.
	if got := field(s0, "pending_moves"); got != float64(1) {
		t.Errorf("pending_moves = %v", got)
	}
	if got := field(s0, "last_seen"); got != nil {
		t.Errorf("last_seen локального сервера = %v, ожидали null", got)
	}
	slots := arr(field(s0, "slots"))
	if len(slots) != 2 {
		t.Fatalf("каналов %d, ожидали 2: %v", len(slots), slots)
	}
	awg1, _ := slots[0].(jsjson.Object)
	if field(awg1, "name") != "awg1" || field(awg1, "kind") != "vpn" || field(awg1, "state") != "up" ||
		field(awg1, "listen_port") != float64(51820) || field(awg1, "subnet") != "10.9" || field(awg1, "published") != true {
		t.Errorf("awg1 в списке: %v", awg1)
	}
	sen0, _ := slots[1].(jsjson.Object)
	if field(sen0, "name") != "sen0" || field(sen0, "state") != "down" || field(sen0, "published") != false {
		t.Errorf("sen0 в списке: %v", sen0)
	}

	// Сервер без профиля: slots [] и active_slot "", но строка есть.
	s1, _ := servers[1].(jsjson.Object)
	if field(s1, "server_id") != float64(1) || field(s1, "online") != false {
		t.Errorf("нода 1: %v", s1)
	}
	if got := field(s1, "active_slot"); got != "" {
		t.Errorf("active_slot без профиля = %v, ожидали пусто", got)
	}
	if got := arr(field(s1, "slots")); len(got) != 0 {
		t.Errorf("slots без профиля: %v, ожидали []", got)
	}
	if field(s1, "entrypoints_count") != float64(0) || field(s1, "pending_moves") != float64(1) {
		t.Errorf("счётчики ноды 1: %v", s1)
	}

	// ?server=0 — только один сервер.
	code, out, _ = networksCall(t, app, "/ui/networks?server=0", a.sign())
	if code != 200 || len(arr(out.Get2("servers"))) != 1 {
		t.Fatalf("?server=0: %d %v", code, out)
	}

	// Кривой и несуществующий id — 400 и 404.
	if code, _, _ := networksCall(t, app, "/ui/networks?server=abc", a.sign()); code != 400 {
		t.Errorf("?server=abc: %d", code)
	}
	if code, _, _ := networksCall(t, app, "/ui/networks?server=999", a.sign()); code != 404 {
		t.Errorf("?server=999: %d", code)
	}
}

func TestNetworksDetail(t *testing.T) {
	a, _, _, _ := newUsageTest(t, 1)
	app := a.routes()
	seedDevice(t, a.db)
	networksSeedServer(t, a, 0)
	mustExec(t, a.db, `INSERT INTO device_peers (device_id, server_id, slot, state, drain_until, peer_pub, ip, psk) VALUES
        (1, 0, 'awg1', 'active', NULL, 'PUB1', '10.9.0.2', 'PSK1'),
        (2, 0, 'awg1', 'draining', 1700000000, 'PUB2', '10.9.0.3', 'PSK2'),
        (1, 0, 'sen0', 'active', NULL, 'PUB1', '10.10.0.2', 'PSK3')`)
	mustExec(t, a.db, `INSERT INTO entrypoints (server_id, slot, kind, host, port, state, label) VALUES
        (0, 'awg1', 'direct', '198.51.100.1', 51820, 'published', 'direct'),
        (0, 'sen0', 'relay', '203.0.113.9', 443, 'draining', 'relay')`)
	mustExec(t, a.db, `INSERT INTO device_moves (device_id, server_id, from_slot, to_slot, state, created_at, updated_at) VALUES
        (1, 0, 'awg1', 'sen0', 'pending', 10, 100),
        (2, 0, NULL, 'awg1', 'failed', 11, 200)`)

	code, out, _ := networksCall(t, app, "/ui/networks/0", a.sign())
	if code != 200 {
		t.Fatalf("детали: %d", code)
	}
	if field(out, "server_id") != float64(0) || field(out, "name") != "VPN" ||
		field(out, "active_slot") != "awg1" || field(out, "online") != true {
		t.Errorf("шапка деталей: %v", out)
	}
	slots := arr(field(out, "slots"))
	if len(slots) != 2 {
		t.Fatalf("каналов %d: %v", len(slots), slots)
	}
	awg1, _ := slots[0].(jsjson.Object)
	if field(awg1, "kind") != "vpn" || field(awg1, "listen_port") != float64(51820) ||
		field(awg1, "server_pub") != "S0" || field(awg1, "endpoint") != "198.51.100.1:51820" {
		t.Errorf("настройки awg1: %v", awg1)
	}
	// active и draining не смешиваются.
	if got := field(awg1, "peers", "active"); got != float64(1) {
		t.Errorf("awg1 active = %v", got)
	}
	if got := field(awg1, "peers", "draining"); got != float64(1) {
		t.Errorf("awg1 draining = %v", got)
	}
	sen0, _ := slots[1].(jsjson.Object)
	if field(sen0, "peers", "active") != float64(1) || field(sen0, "peers", "draining") != float64(0) {
		t.Errorf("sen0 peer counts: %v", sen0)
	}

	eps := arr(field(out, "entrypoints"))
	if len(eps) != 2 {
		t.Fatalf("точек входа %d: %v", len(eps), eps)
	}
	ep, _ := eps[0].(jsjson.Object)
	if field(ep, "slot") != "awg1" || field(ep, "host") != "198.51.100.1" ||
		field(ep, "port") != float64(51820) || field(ep, "state") != "published" {
		t.Errorf("точка входа: %v", ep)
	}

	moves := arr(field(out, "moves"))
	if len(moves) != 2 {
		t.Fatalf("переносов %d: %v", len(moves), moves)
	}
	// Новые сверху: failed (created_at 11) раньше pending (10).
	m, _ := moves[0].(jsjson.Object)
	if field(m, "device_id") != float64(2) || field(m, "from_slot") != nil ||
		field(m, "to_slot") != "awg1" || field(m, "state") != "failed" || field(m, "updated_at") != float64(200) {
		t.Errorf("перенос: %v", m)
	}
	if field(m, "id") == nil {
		t.Errorf("у переноса нет id: %v", m)
	}

	// capabilities — из MULTI_NETWORK на каждый запрос.
	t.Setenv("MULTI_NETWORK", "")
	if got := field(out, "capabilities", "multi_network"); got != false {
		t.Errorf("multi_network по умолчанию = %v", got)
	}
	t.Setenv("MULTI_NETWORK", "1")
	_, out, _ = networksCall(t, app, "/ui/networks/0", a.sign())
	if got := field(out, "capabilities", "multi_network"); got != true {
		t.Errorf("multi_network=1: %v", got)
	}
}

// Пиры канала несут список всех сетей устройства на этом сервере: при переносе или
// ротации один device_id может стоять в нескольких каналах. Чужие сети и другие
// серверы в подсказку не попадают.
func TestNetworksSlotPeerNetworks(t *testing.T) {
	a, _, _, _ := newUsageTest(t, 2)
	app := a.routes()
	seedDevice(t, a.db)
	networksSeedServer(t, a, 0)
	networksSeedServer(t, a, 1)
	mustExec(t, a.db, `INSERT INTO device_peers (device_id, server_id, slot, state, drain_until, peer_pub, ip, psk) VALUES
        (1, 0, 'awg1', 'active', NULL, 'PUB1', '10.9.0.2', 'PSK1'),
        (1, 0, 'sen0', 'draining', 1700000000, 'PUB1', '10.10.0.2', 'PSK2'),
        (2, 0, 'awg1', 'active', NULL, 'PUB2', '10.9.0.3', 'PSK3'),
        (1, 1, 'sen0', 'active', NULL, 'PUB1', '10.10.0.9', 'PSK4')`)

	findPeer := func(slot string, deviceID float64) jsjson.Object {
		t.Helper()
		code, out, _ := networksCall(t, app, "/ui/networks/0/slots/"+slot, a.sign())
		if code != 200 {
			t.Fatalf("%s: %d", slot, code)
		}
		for _, p := range arr(field(out, "peers")) {
			po, _ := p.(jsjson.Object)
			if field(po, "device_id") == deviceID {
				return po
			}
		}
		t.Fatalf("%s: нет пира устройства %.0f: %v", slot, deviceID, out)
		return nil
	}

	// У устройства 1 в awg1 две сети — awg1 и sen0, без пира с другого сервера (server_id=1).
	p1 := findPeer("awg1", 1)
	nets := arr(field(p1, "networks"))
	if len(nets) != 2 {
		t.Fatalf("сетей устройства 1: %d, ожидали 2: %v", len(nets), nets)
	}
	n0, _ := nets[0].(jsjson.Object)
	n1, _ := nets[1].(jsjson.Object)
	if field(n0, "slot") != "awg1" || field(n0, "ip") != "10.9.0.2" || field(n0, "state") != "active" || field(n0, "drain_until") != nil {
		t.Errorf("сеть awg1: %v", n0)
	}
	if field(n1, "slot") != "sen0" || field(n1, "ip") != "10.10.0.2" || field(n1, "state") != "draining" || field(n1, "drain_until") != float64(1700000000) {
		t.Errorf("сеть sen0: %v", n1)
	}

	// У устройства 2 пир только в awg1.
	p2 := findPeer("awg1", 2)
	nets2 := arr(field(p2, "networks"))
	if len(nets2) != 1 {
		t.Fatalf("сетей устройства 2: %d, ожидали 1: %v", len(nets2), nets2)
	}
	if one, _ := nets2[0].(jsjson.Object); field(one, "slot") != "awg1" {
		t.Errorf("сеть устройства 2: %v", one)
	}

	// В sen0 тот же список сетей устройства 1.
	ps := findPeer("sen0", 1)
	if got := arr(field(ps, "networks")); len(got) != 2 {
		t.Errorf("сетей устройства 1 в sen0: %d, ожидали 2: %v", len(got), got)
	}
}

// Старый профиль 0.5 без slots[]: один awg1, kind=vpn, state=active, без выдуманных
// порта и подсети.
func TestNetworksOldProfileOneSlot(t *testing.T) {
	a, _, _, _ := newUsageTest(t, 1)
	app := a.routes()
	mustExec(t, a.db, `INSERT INTO server_profiles (server_id, profile, updated_at) VALUES
        (0, '{"name":"Old","endpoint":"198.51.100.5:51820","server_pub":"S5"}', 1)`)

	code, out, _ := networksCall(t, app, "/ui/networks/0", a.sign())
	if code != 200 {
		t.Fatalf("детали: %d", code)
	}
	slots := arr(field(out, "slots"))
	if len(slots) != 1 {
		t.Fatalf("каналов %d, ожидали 1: %v", len(slots), slots)
	}
	s, _ := slots[0].(jsjson.Object)
	if field(s, "name") != "awg1" || field(s, "kind") != "vpn" || field(s, "state") != "active" {
		t.Errorf("старый канал: %v", s)
	}
	if field(s, "listen_port") != float64(0) || field(s, "subnet") != "" {
		t.Errorf("выдуманные порт/подсеть: %v", s)
	}
	if field(out, "active_slot") != "awg1" {
		t.Errorf("active_slot = %v", field(out, "active_slot"))
	}

	// Детали канала тоже работают без данных о порте.
	code, slot, _ := networksCall(t, app, "/ui/networks/0/slots/awg1", a.sign())
	if code != 200 || field(slot, "slot", "name") != "awg1" || field(slot, "slot", "kind") != "vpn" {
		t.Fatalf("канал awg1: %d %v", code, slot)
	}
	if got := arr(field(slot, "peers")); len(got) != 0 {
		t.Errorf("пиры без device_peers: %v", got)
	}
}

// Секреты не уходят наружу ни одним маршрутом: приватные ключи, PSK, auth_pub и пути к
// ключевым файлам остаются в ui.db.
func TestNetworksNoSecrets(t *testing.T) {
	a, _, _, _ := newUsageTest(t, 1)
	app := a.routes()
	seedDevice(t, a.db)
	mustExec(t, a.db, `INSERT INTO server_profiles (server_id, profile, updated_at) VALUES
        (0, '{"name":"S","priv_key_file":"/etc/awg/awg1_private.key","private_key":"PRIVVALUE","psk":"PSKVALUE","secret":"SECRETVALUE","auth_pub":"AUTHPUB",`+
		`"slots":[{"name":"awg1","kind":"vpn","priv_key_file":"/etc/awg/awg1_private.key","psk":"PSKVALUE"}]}', 1)`)
	mustExec(t, a.db, `INSERT INTO device_peers (device_id, server_id, slot, state, peer_pub, ip, psk) VALUES
        (1, 0, 'awg1', 'active', 'PUB1', '10.9.0.2', 'PSKVALUE')`)

	forbidden := []string{"priv_key_file", "private_key", "psk", "secret", "auth_pub", "PRIVVALUE", "PSKVALUE", "SECRETVALUE", "AUTHPUB"}
	for _, target := range []string{"/ui/networks", "/ui/networks/0", "/ui/networks/0/slots/awg1"} {
		code, _, raw := networksCall(t, app, target, a.sign())
		if code != 200 {
			t.Fatalf("GET %s: %d", target, code)
		}
		low := strings.ToLower(raw)
		for _, f := range forbidden {
			if strings.Contains(raw, f) || strings.Contains(low, strings.ToLower(f)) {
				t.Errorf("GET %s: в ответе есть секрет %q: %s", target, f, raw)
			}
		}
	}
}

func TestNetworksAuthAndErrors(t *testing.T) {
	a, _, _, _ := newUsageTest(t, 1)
	app := a.routes()
	networksSeedServer(t, a, 0)

	// 401 без JWT — на всех трёх маршрутах, как на остальных /ui/*.
	for _, target := range []string{"/ui/networks", "/ui/networks/0", "/ui/networks/0/slots/awg1"} {
		if code, _, _ := networksCall(t, app, target, ""); code != 401 {
			t.Errorf("GET %s без токена: %d", target, code)
		}
	}

	tok := a.sign()
	cases := []struct {
		target string
		want   int
	}{
		{"/ui/networks/abc", 400},
		{"/ui/networks/-1", 400},
		{"/ui/networks/999", 404},
		{"/ui/networks/0/slots/BAD", 400},
		{"/ui/networks/0/slots/nope", 404},
	}
	for _, c := range cases {
		if code, _, _ := networksCall(t, app, c.target, tok); code != c.want {
			t.Errorf("GET %s: %d, ожидали %d", c.target, code, c.want)
		}
	}
}
