package ui

// Конфиг подписки по каналу (P2): buildConfig берёт настройки канала из slots[], точку
// входа — из entrypoints, а для awg1 остаётся байт-в-байт прежним. Здесь же добавление
// канала в профиль (addProfileSlot) и цель привязки релея по каналу.

import (
	"database/sql"
	"strings"
	"testing"

	"github.com/maeneko/forgetting/internal/jsjson"
)

// configServerJSON — единственный сервер конфига; тесты строят его для одного пира.
func configServerJSON(t *testing.T, s *Sub, dev *deviceRow) jsjson.Object {
	t.Helper()
	cfg := s.buildConfig(dev, nil)
	servers := arr(cfg.Get2("servers"))
	if len(servers) != 1 {
		t.Fatalf("серверов в конфиге %d, ожидали 1: %v", len(servers), cfg)
	}
	o, ok := servers[0].(jsjson.Object)
	if !ok {
		t.Fatalf("сервер не объект: %#v", servers[0])
	}
	return o
}

func configKeys(o jsjson.Object) []string {
	keys := make([]string, len(o))
	for i, kv := range o {
		keys[i] = kv.Key
	}
	return keys
}

// Профиль без slots[] и профиль с slots[awg1] дают одинаковый конфиг и rev для пира awg1:
// верхний endpoint важнее endpoint канала, остальные поля слота не подменяют профиль.
func TestBuildConfigAWG1ByteIdentical(t *testing.T) {
	s, db := newNetworksSub(t)
	seedDevice(t, db)
	s.host, s.port = "203.0.113.7", 40123

	mustExec(t, db, `INSERT INTO server_profiles (server_id, profile, updated_at) VALUES (0, ?, 1)`,
		`{"name":"VPN","endpoint":"198.51.100.1:47619","server_pub":"S0","dns":["1.1.1.1"],`+
			`"keepalive":25,"mtu":1376,"gen":"3.1","awg":{"Jc":"4"}}`)
	mustExec(t, db, `INSERT INTO device_peers (device_id, server_id, slot, state, peer_pub, ip, psk)
        VALUES (1, 0, 'awg1', 'active', 'PUB1', '10.9.0.2', 'PSK1')`)

	dev := s.deviceByID(db, 1)
	if dev == nil {
		t.Fatal("устройство не найдено")
	}
	before := jsjson.MustMarshal(s.buildConfig(dev, nil))

	// Тот же профиль, но с объектом канала: его endpoint/server_pub/mtu не должны победить
	// верхние поля — иначе у уже выданных клиентов сменился бы rev.
	mustExec(t, db, `UPDATE server_profiles SET profile = ? WHERE server_id = 0`,
		`{"name":"VPN","endpoint":"198.51.100.1:47619","server_pub":"S0","dns":["1.1.1.1"],`+
			`"keepalive":25,"mtu":1376,"gen":"3.1","awg":{"Jc":"4"},`+
			`"slots":[{"name":"awg1","kind":"vpn","endpoint":"192.0.2.99:1","server_pub":"OTHER","mtu":1280}]}`)
	after := jsjson.MustMarshal(s.buildConfig(dev, nil))

	if string(before) != string(after) {
		t.Fatalf("конфиг awg1 изменился от slots[]:\n было %s\nстало %s", before, after)
	}
	e := configServerJSON(t, s, dev)
	if e.Get2("endpoint") != "198.51.100.1:47619" {
		t.Errorf("endpoint = %v, ожидали верхний", e.Get2("endpoint"))
	}
	if e.Get2("server_pub") != "S0" || e.Get2("mtu") != float64(1376) {
		t.Errorf("поля профиля подменены слотом: %v", e)
	}
}

// Не-awg1 берёт endpoint и настройки из slots[slot] поверх верхних полей профиля.
func TestBuildConfigNonAWG1Slot(t *testing.T) {
	s, db := newNetworksSub(t)
	seedDevice(t, db)
	s.host, s.port = "203.0.113.7", 40123

	mustExec(t, db, `INSERT INTO server_profiles (server_id, profile, updated_at) VALUES (0, ?, 1)`,
		`{"name":"VPN","endpoint":"198.51.100.1:51820","server_pub":"S0","dns":["1.1.1.1"],"mtu":1376,"gen":"3.1",`+
			`"slots":[{"name":"awg1","kind":"vpn","endpoint":"198.51.100.1:51820","server_pub":"S0"},`+
			`{"name":"sen0","kind":"sen","endpoint":"203.0.113.9:443","server_pub":"S1","dns":["9.9.9.9"],`+
			`"keepalive":15,"mtu":1280,"gen":"sen","awg":{"Jc":"3"}}]}`)
	mustExec(t, db, "INSERT INTO server_state (server_id, active_slot, updated_at) VALUES (0, 'sen0', 1)")
	mustExec(t, db, `INSERT INTO device_peers (device_id, server_id, slot, state, peer_pub, ip, psk)
        VALUES (1, 0, 'sen0', 'active', 'PUB1', '10.10.0.2', 'PSK3')`)

	dev := s.deviceByID(db, 1)
	e := configServerJSON(t, s, dev)
	if e.Get2("endpoint") != "203.0.113.9:443" {
		t.Errorf("endpoint sen0 = %v", e.Get2("endpoint"))
	}
	if e.Get2("server_pub") != "S1" || e.Get2("dns") == nil || e.Get2("keepalive") != float64(15) ||
		e.Get2("mtu") != float64(1280) || e.Get2("gen") != "sen" || field(e.Get2("awg"), "Jc") != "3" {
		t.Errorf("настройки sen0 не взяты из слота: %v", e)
	}
	if e.Get2("name") != "VPN" || e.Get2("address") != "10.10.0.2/32" || e.Get2("psk") != "PSK3" {
		t.Errorf("общие поля сервера: %v", e)
	}
	// Порядок полей прежний: от него зависит rev.
	want := []string{"id", "name", "endpoint", "server_pub", "psk", "address", "dns", "keepalive", "mtu", "gen", "awg"}
	if got := configKeys(e); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("порядок полей: %v, ожидали %v", got, want)
	}

	// Канал без объекта в slots[] (старая запись строкой) откатывается на верхний профиль.
	mustExec(t, db, `UPDATE server_profiles SET profile = ? WHERE server_id = 0`,
		`{"name":"VPN","endpoint":"198.51.100.1:51820","server_pub":"S0",`+
			`"slots":[{"name":"awg1","kind":"vpn"},{"name":"sen1"}]}`)
	mustExec(t, db, `INSERT INTO device_peers (device_id, server_id, slot, state, peer_pub, ip, psk)
        VALUES (1, 0, 'sen1', 'active', 'PUB1', '10.11.0.2', 'PSK4')`)
	mustExec(t, db, "UPDATE server_state SET active_slot = 'sen1' WHERE server_id = 0")

	e = configServerJSON(t, s, dev)
	if e.Get2("endpoint") != "198.51.100.1:51820" || e.Get2("server_pub") != "S0" {
		t.Errorf("откат на верхний профиль: %v", e)
	}
}

// Привязанная точка входа важнее slots[].endpoint; retired-точка откатывается на профиль.
func TestBuildConfigEntrypoint(t *testing.T) {
	s, db := newNetworksSub(t)
	seedDevice(t, db)
	s.host, s.port = "203.0.113.7", 40123

	mustExec(t, db, `INSERT INTO server_profiles (server_id, profile, updated_at) VALUES (0, ?, 1)`,
		`{"name":"VPN","endpoint":"198.51.100.1:51820","server_pub":"S0",`+
			`"slots":[{"name":"awg1","kind":"vpn"},{"name":"sen0","kind":"sen","endpoint":"203.0.113.9:443","server_pub":"S1"}]}`)
	mustExec(t, db, "INSERT INTO server_state (server_id, active_slot, updated_at) VALUES (0, 'sen0', 1)")
	mustExec(t, db, `INSERT INTO device_peers (device_id, server_id, slot, state, peer_pub, ip, psk)
        VALUES (1, 0, 'sen0', 'active', 'PUB1', '10.10.0.2', 'PSK3')`)
	mustExec(t, db, `INSERT INTO entrypoints (id, server_id, slot, kind, host, port, state)
        VALUES (7, 0, 'sen0', 'direct', '198.51.100.7', 51821, 'published')`)

	dev := s.deviceByID(db, 1)
	if err := s.setPeerEntrypoint(1, 0, "sen0", sql.NullInt64{Int64: 7, Valid: true}); err != nil {
		t.Fatal(err)
	}
	if e := configServerJSON(t, s, dev); e.Get2("endpoint") != "198.51.100.7:51821" {
		t.Errorf("endpoint точки входа = %v", e.Get2("endpoint"))
	}

	// draining ещё принимает: адрес тот же.
	if err := s.setEntrypointState(7, entrypointDraining); err != nil {
		t.Fatal(err)
	}
	if e := configServerJSON(t, s, dev); e.Get2("endpoint") != "198.51.100.7:51821" {
		t.Errorf("endpoint draining = %v", e.Get2("endpoint"))
	}

	// retired — не пустой endpoint, а откат на профиль канала.
	if err := s.setEntrypointState(7, entrypointRetired); err != nil {
		t.Fatal(err)
	}
	if e := configServerJSON(t, s, dev); e.Get2("endpoint") != "203.0.113.9:443" {
		t.Errorf("endpoint retired = %v, ожидали профиль канала", e.Get2("endpoint"))
	}

	// Чужой канал: точка входа awg1 не привязывается к sen0.
	if err := s.setPeerEntrypoint(1, 0, "sen0", sql.NullInt64{Int64: 7, Valid: true}); err != nil {
		t.Fatalf("повторная привязка: %v", err)
	}
	mustExec(t, db, "UPDATE entrypoints SET slot = 'awg1' WHERE id = 7")
	if err := s.setPeerEntrypoint(1, 0, "sen0", sql.NullInt64{Int64: 7, Valid: true}); err == nil {
		t.Error("точка входа чужого канала принята")
	}
}

// endpoint-ротация на awg1: привязанная точка входа важнее верхнего endpoint профиля, rev
// меняется, а сброс привязки возвращает прежний конфиг байт в байт. retired-точка не
// используется — остаётся верхний endpoint, как без привязки.
func TestBuildConfigAWG1Entrypoint(t *testing.T) {
	s, db := newNetworksSub(t)
	seedDevice(t, db)
	s.host, s.port = "203.0.113.7", 40123

	mustExec(t, db, `INSERT INTO server_profiles (server_id, profile, updated_at) VALUES (0, ?, 1)`,
		`{"name":"VPN","endpoint":"198.51.100.1:47619","server_pub":"S0","dns":["1.1.1.1"],`+
			`"keepalive":25,"mtu":1376,"gen":"3.1","awg":{"Jc":"4"},`+
			`"slots":[{"name":"awg1","kind":"vpn","endpoint":"192.0.2.99:1"}]}`)
	mustExec(t, db, `INSERT INTO device_peers (device_id, server_id, slot, state, peer_pub, ip, psk)
        VALUES (1, 0, 'awg1', 'active', 'PUB1', '10.9.0.2', 'PSK1')`)
	mustExec(t, db, `INSERT INTO entrypoints (id, server_id, slot, kind, host, port, state)
        VALUES (7, 0, 'awg1', 'direct', '198.51.100.7', 51821, 'published')`)

	dev := s.deviceByID(db, 1)
	before := s.buildConfig(dev, nil)
	beforeJSON := jsjson.MustMarshal(before)
	if e := configServerJSON(t, s, dev); e.Get2("endpoint") != "198.51.100.1:47619" {
		t.Fatalf("без привязки endpoint = %v", e.Get2("endpoint"))
	}

	// published-точка: клиент идёт на её host:port, rev меняется.
	if err := s.setPeerEntrypoint(1, 0, "awg1", sql.NullInt64{Int64: 7, Valid: true}); err != nil {
		t.Fatal(err)
	}
	bound := s.buildConfig(dev, nil)
	if e := configServerJSON(t, s, dev); e.Get2("endpoint") != "198.51.100.7:51821" {
		t.Errorf("endpoint привязанной точки = %v", e.Get2("endpoint"))
	}
	if field(bound, "rev") == field(before, "rev") {
		t.Errorf("rev не изменился после привязки точки входа: %v", field(bound, "rev"))
	}

	// draining ещё принимает: адрес тот же.
	if err := s.setEntrypointState(7, entrypointDraining); err != nil {
		t.Fatal(err)
	}
	if e := configServerJSON(t, s, dev); e.Get2("endpoint") != "198.51.100.7:51821" {
		t.Errorf("endpoint draining = %v", e.Get2("endpoint"))
	}

	// retired — откат на верхний endpoint awg1, как без привязки.
	if err := s.setEntrypointState(7, entrypointRetired); err != nil {
		t.Fatal(err)
	}
	if e := configServerJSON(t, s, dev); e.Get2("endpoint") != "198.51.100.1:47619" {
		t.Errorf("endpoint retired = %v", e.Get2("endpoint"))
	}

	// Сброс привязки — конфиг снова байт в байт прежний.
	if err := s.setPeerEntrypoint(1, 0, "awg1", sql.NullInt64{}); err != nil {
		t.Fatal(err)
	}
	if after := jsjson.MustMarshal(s.buildConfig(dev, nil)); string(after) != string(beforeJSON) {
		t.Errorf("конфиг после сброса привязки изменился:\n было %s\nстало %s", beforeJSON, after)
	}
}

// Релей форвардит не-awg1 на endpoint канала, а не на верхний endpoint профиля; старые
// привязки без slot остаются на awg1.
func TestRelayTargetUsesSlot(t *testing.T) {
	s, db := newNetworksSub(t)
	s.a.sub = s
	n := &Nodes{a: s.a, local: true}

	mustExec(t, db, `INSERT INTO server_profiles (server_id, profile, updated_at) VALUES (0, ?, 1)`,
		`{"name":"VPN","endpoint":"198.51.100.1:51820","server_pub":"S0",`+
			`"slots":[{"name":"awg1","kind":"vpn"},`+
			`{"name":"sen0","kind":"sen","endpoint":"203.0.113.9:5000"},`+
			`{"name":"sen1","kind":"sen","host":"198.51.100.50","listen_port":6000}]}`)

	cases := []struct {
		slot string
		host string
		port int
	}{
		{"sen0", "203.0.113.9", 5000},
		{"sen1", "198.51.100.50", 6000},
		{"awg1", "198.51.100.1", 51820},
		{"", "198.51.100.1", 51820}, // старый bind без slot
	}
	for _, c := range cases {
		host, port, err := n.targetOf(relayBind{Kind: "vpn",
			ServerID: sql.NullInt64{Int64: 0, Valid: true}, Slot: c.slot})
		if err != nil {
			t.Fatalf("%q: %v", c.slot, err)
		}
		if host != c.host || port != c.port {
			t.Errorf("%q: %s:%d, ожидали %s:%d", c.slot, host, port, c.host, c.port)
		}
	}

	// parseBinds читает slot и берёт порт слушателя по умолчанию из цели канала.
	binds, err := n.parseBinds([]any{jsjson.Object{
		{Key: "kind", Val: "vpn"}, {Key: "server_id", Val: float64(0)}, {Key: "slot", Val: "sen0"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(binds) != 1 || binds[0].Slot != "sen0" || binds[0].Listen != 5000 {
		t.Fatalf("привязка sen0: %+v", binds)
	}
	if err := n.setBinds(9, binds); err != nil {
		t.Fatal(err)
	}
	view := n.bindsView(9)
	if len(view) != 1 || field(view[0], "slot") != "sen0" || field(view[0], "listen") != 5000 {
		t.Errorf("bindsView: %v", view)
	}
}

// addProfileSlot дополняет slots[] и не теряет объекты, порядок и active_slot.
func TestAddProfileSlot(t *testing.T) {
	s, db := newNetworksSub(t)
	mustExec(t, db, `INSERT INTO server_profiles (server_id, profile, updated_at) VALUES (0, ?, 1)`,
		`{"name":"srv","endpoint":"198.51.100.1:51820","active_slot":"sen0","slots":[`+
			`{"name":"awg1","kind":"vpn","listen_port":51820},`+
			`{"name":"sen0","kind":"sen","listen_port":51821}]}`)

	if err := s.addProfileSlot(0, "sen1"); err != nil {
		t.Fatal(err)
	}
	raw, _, _ := s.storedProfileRaw(db, 0)
	v, err := jsjson.Decode([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	o, _ := v.(jsjson.Object)
	if o.Get2("active_slot") != "sen0" {
		t.Errorf("active_slot = %v", o.Get2("active_slot"))
	}
	list := arr(o.Get2("slots"))
	if len(list) != 3 {
		t.Fatalf("slots[]: %v", list)
	}
	want := []string{"awg1", "sen0", "sen1"}
	for i, x := range list {
		if name := slotNameOf(x); name != want[i] {
			t.Errorf("слот %d = %q, ожидали %q (порядок)", i, name, want[i])
		}
	}
	first, _ := list[0].(jsjson.Object)
	if first.Get2("kind") != "vpn" || first.Get2("listen_port") != float64(51820) {
		t.Errorf("настройки awg1 потеряны: %v", first)
	}

	// Повтор идемпотентен.
	if err := s.addProfileSlot(0, "sen1"); err != nil {
		t.Fatal(err)
	}
	if _, slots := s.profileSlots(0); len(slots) != 3 {
		t.Errorf("повтор добавил канал: %v", slots)
	}

	// Профиль без slots[] получает active_slot awg1 и один канал.
	mustExec(t, db, `UPDATE server_profiles SET profile = '{"name":"x","endpoint":"e:1"}' WHERE server_id = 0`)
	if err := s.addProfileSlot(0, "awg2"); err != nil {
		t.Fatal(err)
	}
	active, slots := s.profileSlots(0)
	if active != "awg1" || len(slots) != 1 || slots[0] != "awg2" {
		t.Errorf("профиль без slots: active=%q slots=%v", active, slots)
	}

	// Профиля нет — не ошибка; кривое имя канала — ошибка.
	if err := s.addProfileSlot(5, "awg1"); err != nil {
		t.Errorf("сервер без профиля: %v", err)
	}
	if err := s.addProfileSlot(0, "AWG!"); err == nil {
		t.Error("неверное имя канала принято")
	}
}
