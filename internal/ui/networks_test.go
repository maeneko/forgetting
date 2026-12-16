package ui

// Схема 0.6 (P2): миграция device_peers/relay_binds и слой хранения networks.go.

import (
	"database/sql"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/maeneko/forgetting/internal/jsjson"
)

func newNetworksSub(t *testing.T) (*Sub, *sql.DB) {
	t.Helper()
	dir := t.TempDir()
	db, err := openUIDB(filepath.Join(dir, "ui.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	s := &Sub{a: &App{db: db, baseDir: dir}}
	if err := s.initSchema(); err != nil {
		t.Fatal(err)
	}
	return s, db
}

func mustExec(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.Exec(q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func tableSQL(t *testing.T, db *sql.DB, table string) string {
	t.Helper()
	var raw string
	if err := db.QueryRow("SELECT sql FROM sqlite_master WHERE type = 'table' AND name = ?", table).Scan(&raw); err != nil {
		t.Fatalf("схема %s: %v", table, err)
	}
	return raw
}

func countRows(t *testing.T, db *sql.DB, table string) int {
	t.Helper()
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

// seedDevice — мастер-ключ и два устройства: на них ссылаются пиры.
func seedDevice(t *testing.T, db *sql.DB) {
	t.Helper()
	mustExec(t, db, "INSERT INTO master_keys (id, uuid, label, secret, created_at) VALUES (1, 'u1', 'Семья', x'01', 1)")
	mustExec(t, db, "INSERT INTO devices (id, master_id, device_id, pub_key, auth_pub, created_at) VALUES (1, 1, 'phone', 'PUB1', 'AUTH1', 1)")
	mustExec(t, db, "INSERT INTO devices (id, master_id, device_id, pub_key, auth_pub, created_at) VALUES (2, 1, 'laptop', 'PUB2', 'AUTH2', 1)")
}

// Старая схема (0.5): ключ (device_id, server_id), без slot/state/drain_until.
const oldDevicePeers = `
CREATE TABLE device_peers (
    device_id   INTEGER NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
    server_id   INTEGER NOT NULL,
    peer_pub    TEXT,
    ip          TEXT,
    psk         TEXT,
    psk_pending INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (device_id, server_id)
)`

func TestDevicePeersMigrationV6(t *testing.T) {
	s, db := newNetworksSub(t)
	seedDevice(t, db)

	// Откатываем device_peers к схеме 0.5 и «забываем» версию — как база, прожившая 0.5.
	mustExec(t, db, "DROP TABLE device_peers")
	mustExec(t, db, oldDevicePeers)
	mustExec(t, db, "DELETE FROM sub_meta WHERE key = 'schema_version'")
	mustExec(t, db, `INSERT INTO device_peers (device_id, server_id, peer_pub, ip, psk, psk_pending) VALUES
        (1, 0, 'PUB1', '10.9.0.2', 'PSK0', 0),
        (2, 1, 'PUB2', '10.9.0.3', 'PSK1', 1)`)

	if err := s.initSchema(); err != nil {
		t.Fatal(err)
	}

	ddl := tableSQL(t, db, "device_peers")
	if !strings.Contains(ddl, "PRIMARY KEY (device_id, server_id, slot)") {
		t.Fatalf("ключ device_peers не перестроен:\n%s", ddl)
	}
	for _, col := range []string{"slot", "state", "drain_until", "entrypoint_id"} {
		if !hasColumn(db, "device_peers", col) {
			t.Errorf("в device_peers нет колонки %s", col)
		}
	}
	got := s.devicePeer(1, 0, "awg1")
	if got == nil {
		t.Fatal("пир (1, 0) не пережил миграцию")
	}
	if got.Slot != "awg1" || got.State != "active" || got.DrainUntil.Valid {
		t.Errorf("старая строка: slot=%q state=%q drain=%v, ожидали awg1/active/NULL", got.Slot, got.State, got.DrainUntil)
	}
	// Привязки к точке входа у старой строки нет: адрес берётся из профиля.
	var ep sql.NullInt64
	if err := db.QueryRow("SELECT entrypoint_id FROM device_peers WHERE device_id = 1 AND server_id = 0 AND slot = 'awg1'").Scan(&ep); err != nil {
		t.Fatal(err)
	}
	if ep.Valid {
		t.Errorf("entrypoint_id старой строки = %v, ожидали NULL", ep)
	}
	if got.PeerPub.String != "PUB1" || got.IP.String != "10.9.0.2" || got.PSK.String != "PSK0" {
		t.Errorf("данные пира изменились: %+v", got)
	}
	if got := s.devicePeer(2, 1, "awg1"); got == nil || got.PSKPending != 1 || got.PSK.String != "PSK1" {
		t.Errorf("второй пир после миграции: %+v", got)
	}
	if v, err := s.schemaVersion(); err != nil || v != schemaCurrent {
		t.Errorf("schema_version = %d (%v), ожидали %d", v, err, schemaCurrent)
	}
	for _, idx := range []string{"device_peers_device_server", "device_peers_server_slot", "device_peers_pub"} {
		var n int
		db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?", idx).Scan(&n)
		if n != 1 {
			t.Errorf("нет индекса %s", idx)
		}
	}
}

// Один device/server в двух каналах: строки сосуществуют, ключ не конфликтует.
func TestDevicePeersTwoSlots(t *testing.T) {
	s, db := newNetworksSub(t)
	seedDevice(t, db)

	for _, p := range []devicePeerRow{
		{DeviceID: 1, ServerID: 0, Slot: "awg1", PeerPub: sql.NullString{String: "PUB1", Valid: true},
			IP: sql.NullString{String: "10.9.0.2", Valid: true}, PSK: sql.NullString{String: "PSK1", Valid: true}},
		{DeviceID: 1, ServerID: 0, Slot: "awg2", PeerPub: sql.NullString{String: "PUB1B", Valid: true},
			IP: sql.NullString{String: "10.10.0.2", Valid: true}, PSK: sql.NullString{String: "PSK2", Valid: true}},
	} {
		if err := s.upsertDevicePeer(&p); err != nil {
			t.Fatal(err)
		}
	}
	// Повторный upsert — та же строка, не дубль.
	p := devicePeerRow{DeviceID: 1, ServerID: 0, Slot: "awg1", PeerPub: sql.NullString{String: "PUB1", Valid: true},
		IP: sql.NullString{String: "10.9.0.2", Valid: true}, PSK: sql.NullString{String: "PSK1", Valid: true}}
	if err := s.upsertDevicePeer(&p); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, db, "device_peers"); n != 2 {
		t.Fatalf("строк %d, ожидали 2", n)
	}
	list := s.devicePeers(1, 0)
	if len(list) != 2 || list[0].Slot != "awg1" || list[1].Slot != "awg2" {
		t.Fatalf("каналы: %+v", list)
	}
	if a1, a2 := s.devicePeer(1, 0, "awg1"), s.devicePeer(1, 0, "awg2"); a1.IP.String != "10.9.0.2" || a2.IP.String != "10.10.0.2" {
		t.Errorf("каналы перепутаны: %q / %q", a1.IP.String, a2.IP.String)
	}
	// Состояния: дренаж снимается при возврате в active.
	if err := s.setDevicePeerState(1, 0, "awg2", peerDraining, ptrInt64(1000)); err != nil {
		t.Fatal(err)
	}
	if p := s.devicePeer(1, 0, "awg2"); p.State != peerDraining || p.DrainUntil.Int64 != 1000 {
		t.Fatalf("дренаж: %+v", p)
	}
	if err := s.setDevicePeerState(1, 0, "awg2", peerActive, nil); err != nil {
		t.Fatal(err)
	}
	if p := s.devicePeer(1, 0, "awg2"); p.State != peerActive || p.DrainUntil.Valid {
		t.Fatalf("возврат в active: %+v", p)
	}
	if err := s.setDevicePeerState(1, 0, "awg3", peerActive, nil); err == nil {
		t.Error("состояние несуществующего пира прошло молча")
	}
	if err := s.deleteDevicePeer(1, 0, "awg2"); err != nil {
		t.Fatal(err)
	}
	if err := s.deleteDevicePeer(1, 0, "awg2"); err != nil {
		t.Errorf("повторное удаление не идемпотентно: %v", err)
	}
	if p := s.devicePeer(1, 0, "awg1"); p == nil {
		t.Error("удалился не тот канал")
	}
}

func ptrInt64(v int64) *int64 { return &v }

// relay_binds: старые строки получают awg1, новые пишутся со своим каналом.
func TestRelayBindsSlotMigration(t *testing.T) {
	s, db := newNetworksSub(t)
	n := &Nodes{a: s.a}

	mustExec(t, db, "DROP TABLE relay_binds")
	mustExec(t, db, `CREATE TABLE relay_binds (
        relay_id INTEGER NOT NULL, idx INTEGER NOT NULL, kind TEXT NOT NULL,
        server_id INTEGER, listen INTEGER NOT NULL, PRIMARY KEY (relay_id, idx))`)
	mustExec(t, db, "INSERT INTO relay_binds (relay_id, idx, kind, server_id, listen) VALUES (7, 0, 'vpn', 0, 51820)")
	mustExec(t, db, "DELETE FROM sub_meta WHERE key = 'schema_version'")

	if err := s.initSchema(); err != nil {
		t.Fatal(err)
	}
	binds := n.bindsOf(7)
	if len(binds) != 1 || binds[0].Slot != "awg1" || binds[0].Listen != 51820 {
		t.Fatalf("старая привязка: %+v", binds)
	}
	if err := n.setBinds(7, []relayBind{
		{Kind: "vpn", ServerID: sql.NullInt64{Int64: 0, Valid: true}, Listen: 51820, Slot: "awg2"},
		{Kind: "hub", Listen: 40500},
	}); err != nil {
		t.Fatal(err)
	}
	binds = n.bindsOf(7)
	if len(binds) != 2 || binds[0].Slot != "awg2" || binds[1].Slot != "awg1" {
		t.Errorf("слоты привязок: %+v", binds)
	}
}

func TestEntrypointsCRUD(t *testing.T) {
	s, db := newNetworksSub(t)

	e := &entrypointRow{ServerID: 0, Slot: "", Kind: "vpn", Host: " 198.51.100.7 ", Port: 51820,
		Label: "Германия", Provider: "hetzner"}
	if err := s.saveEntrypoint(e); err != nil {
		t.Fatal(err)
	}
	if e.ID == 0 || e.Slot != "awg1" || e.State != entrypointPublished || !e.PublishedAt.Valid || e.Host != "198.51.100.7" {
		t.Fatalf("после создания: %+v", e)
	}
	list := s.entrypoints(0)
	if len(list) != 1 || list[0].Label != "Германия" {
		t.Fatalf("список точек входа: %+v", list)
	}
	e.Label = "Германия-2"
	e.State = entrypointDraining
	e.DrainUntil = sql.NullInt64{Int64: 2000, Valid: true}
	if err := s.saveEntrypoint(e); err != nil {
		t.Fatal(err)
	}
	if got := s.entrypoint(e.ID); got == nil || got.Label != "Германия-2" || got.State != entrypointDraining || got.DrainUntil.Int64 != 2000 {
		t.Fatalf("обновление: %+v", got)
	}
	if err := s.setEntrypointState(e.ID, entrypointRetired); err != nil {
		t.Fatal(err)
	}
	if got := s.entrypoint(e.ID); got.State != entrypointRetired {
		t.Errorf("состояние после retired: %q", got.State)
	}
	if err := s.setEntrypointState(e.ID, "bogus"); err == nil {
		t.Error("неизвестное состояние принято")
	}
	if err := s.deleteEntrypoint(e.ID); err != nil {
		t.Fatal(err)
	}
	if s.entrypoint(e.ID) != nil {
		t.Error("точка входа не удалилась")
	}
	if err := s.deleteEntrypoint(e.ID); err != nil {
		t.Errorf("повторное удаление: %v", err)
	}
	if err := s.saveEntrypoint(&entrypointRow{Kind: "vpn", Host: "h", Port: 70000}); err == nil {
		t.Error("порт вне диапазона принят")
	}
	if n := countRows(t, db, "entrypoints"); n != 0 {
		t.Errorf("осталось %d строк", n)
	}
}

func TestServerStateAndProfileSlots(t *testing.T) {
	s, db := newNetworksSub(t)
	mustExec(t, db, `INSERT INTO server_profiles (server_id, profile, updated_at) VALUES (0,
        '{"name":"VPN","endpoint":"198.51.100.1:47619","server_pub":"S0"}', 1)`)

	if st := s.serverState(0); st == nil || st.ActiveSlot != "awg1" {
		t.Fatalf("активный канал без server_state: %+v", st)
	}
	if err := s.setActiveSlot(0, "awg2"); err != nil {
		t.Fatal(err)
	}
	if st := s.serverState(0); st == nil || st.ActiveSlot != "awg2" {
		t.Fatalf("после переключения: %+v", st)
	}
	active, slots := s.profileSlots(0)
	if active != "awg2" || len(slots) != 2 || slots[0] != "awg2" || slots[1] != "awg1" {
		t.Errorf("поля профиля: active=%q slots=%v", active, slots)
	}
	raw, _, ok := s.storedProfileRaw(s.a.db, 0)
	if !ok {
		t.Fatal("профиль пропал")
	}
	v, _ := jsjson.Decode([]byte(raw))
	prof, _ := v.(jsjson.Object)
	if prof.Get2("endpoint") != "198.51.100.1:47619" || prof.Get2("name") != "VPN" {
		t.Errorf("верхние поля профиля испорчены: %s", raw)
	}
	if s.serverState(99) != nil {
		t.Error("состояние неизвестного сервера не nil")
	}
	if err := s.setActiveSlot(0, "AWG!"); err == nil {
		t.Error("неверное имя канала принято")
	}
}

func TestDeviceMoves(t *testing.T) {
	s, db := newNetworksSub(t)
	seedDevice(t, db)

	from := sql.NullString{String: "awg1", Valid: true}
	m := &deviceMoveRow{DeviceID: 1, ServerID: 0, FromSlot: from, ToSlot: "awg2", Reason: "ротация PSK"}
	if err := s.createDeviceMove(m); err != nil {
		t.Fatal(err)
	}
	if m.ID == 0 || m.State != movePending || m.CreatedAt == 0 || m.UpdatedAt != m.CreatedAt {
		t.Fatalf("созданный перенос: %+v", m)
	}
	if got := s.deviceMoves(deviceMoveFilter{DeviceID: 1}); len(got) != 1 || got[0].ToSlot != "awg2" {
		t.Fatalf("список переносов: %+v", got)
	}
	if got := s.deviceMoves(deviceMoveFilter{DeviceID: 1, State: moveConfirmed}); len(got) != 0 {
		t.Errorf("фильтр по состоянию: %+v", got)
	}
	m.State, m.Attempts = moveRunning, 1
	m.StartedAt = sql.NullInt64{Int64: now(), Valid: true}
	if err := s.updateDeviceMove(m); err != nil {
		t.Fatal(err)
	}
	if got := s.deviceMoves(deviceMoveFilter{ServerID: 0, State: moveRunning}); len(got) != 1 || got[0].Attempts != 1 {
		t.Fatalf("running: %+v", got)
	}
	m.State = moveConfirmed
	m.ConfirmedAt = sql.NullInt64{Int64: now(), Valid: true}
	if err := s.updateDeviceMove(m); err != nil {
		t.Fatal(err)
	}
	if got := s.deviceMoves(deviceMoveFilter{DeviceID: 1, State: moveConfirmed}); len(got) != 1 || !got[0].ConfirmedAt.Valid {
		t.Fatalf("confirmed: %+v", got)
	}
	if err := s.createDeviceMove(&deviceMoveRow{DeviceID: 1, ServerID: 0}); err == nil {
		t.Error("перенос без целевого канала принят")
	}
	m.State = "bogus"
	if err := s.updateDeviceMove(m); err == nil {
		t.Error("неизвестное состояние переноса принято")
	}
}

func TestMaintenanceJobs(t *testing.T) {
	s, _ := newNetworksSub(t)

	j := &maintenanceJobRow{Kind: "rotate_psk", Scope: "server:0", Total: 10, Options: `{"deep":true}`}
	if err := s.createMaintenanceJob(j); err != nil {
		t.Fatal(err)
	}
	if j.ID == 0 || j.State != jobPending || j.CreatedAt == 0 || j.Options != `{"deep":true}` {
		t.Fatalf("созданное задание: %+v", j)
	}
	j.Done, j.Failed, j.State = 9, 1, jobDone
	j.FinishedAt = sql.NullInt64{Int64: now(), Valid: true}
	if err := s.updateMaintenanceJob(j); err != nil {
		t.Fatal(err)
	}
	got := s.maintenanceJob(j.ID)
	if got == nil || got.Done != 9 || got.Failed != 1 || got.State != jobDone || !got.FinishedAt.Valid {
		t.Fatalf("обновлённое задание: %+v", got)
	}
	if s.maintenanceJob(999) != nil {
		t.Error("несуществующее задание не nil")
	}
	if err := s.createMaintenanceJob(&maintenanceJobRow{Kind: "x", Options: "не json"}); err == nil {
		t.Error("options не JSON принят")
	}
}

func TestRotationPolicyAndRuns(t *testing.T) {
	s, db := newNetworksSub(t)

	if s.rotationPolicy("server", 0) != nil {
		t.Fatal("политика появилась сама")
	}
	p := &rotationPolicyRow{ScopeKind: "server", ScopeID: 0, Components: `["psk","pub"]`,
		IntervalMin: 1440, IntervalMax: 2880, Window: "03:00-05:00", CohortTotal: 4, CohortIndex: 1, Enabled: true}
	if err := s.saveRotationPolicy(p); err != nil {
		t.Fatal(err)
	}
	if p.ID == 0 {
		t.Fatal("id политики не вернулся")
	}
	got := s.rotationPolicy("server", 0)
	if got == nil || got.Components != `["psk","pub"]` || !got.Enabled || got.CohortIndex != 1 || got.IntervalMax != 2880 {
		t.Fatalf("политика: %+v", got)
	}
	id := got.ID
	got.Enabled, got.NextAt = false, sql.NullInt64{Int64: 5000, Valid: true}
	if err := s.saveRotationPolicy(got); err != nil {
		t.Fatal(err)
	}
	if again := s.rotationPolicy("server", 0); again.ID != id || again.Enabled || !again.NextAt.Valid {
		t.Fatalf("повторное сохранение: %+v", again)
	}
	if err := s.saveRotationPolicy(&rotationPolicyRow{ScopeKind: "server", Components: `["x"]`, CohortTotal: 2, CohortIndex: 2}); err == nil {
		t.Error("когорта вне диапазона принята")
	}

	mustExec(t, db, `INSERT INTO rotation_runs (policy_id, started_at, finished_at, components, cohort_index, result)
        VALUES (?, 100, 200, '["psk"]', 1, 'ok')`, id)
	runs := s.rotationRuns(id, 0)
	if len(runs) != 1 || runs[0].Result != runOK || runs[0].CohortIndex != 1 {
		t.Fatalf("проходы: %+v", runs)
	}
	if runs := s.rotationRuns(9999, 0); len(runs) != 0 {
		t.Errorf("чужие проходы: %+v", runs)
	}
}

// v7→v8: у пира появляется entrypoint_id (NULL), у запуска ротации — target_slot (”).
// Данные старых строк не переписываются; повторный initSchema идемпотентен, копия базы
// перед миграцией лежит рядом.
func TestSchemaV8AddsColumns(t *testing.T) {
	s, db := newNetworksSub(t)
	seedDevice(t, db)
	dir := s.a.baseDir

	// Откатываем базу к схеме v7: колонок v8 ещё нет, версия — 7.
	mustExec(t, db, "ALTER TABLE device_peers DROP COLUMN entrypoint_id")
	mustExec(t, db, "ALTER TABLE rotation_runs DROP COLUMN target_slot")
	mustExec(t, db, "INSERT INTO device_peers (device_id, server_id, slot, peer_pub, ip, psk) VALUES (1, 0, 'awg1', 'PUB1', '10.9.0.2', 'PSK1')")
	mustExec(t, db, `INSERT INTO rotation_policy (id, scope_kind, scope_id, components, cohort_total)
        VALUES (1, 'server', 0, '[]', 1)`)
	mustExec(t, db, `INSERT INTO rotation_runs (id, policy_id, server_id, slot, started_at, result)
        VALUES (1, 1, 0, 'awg1', 100, 'ok')`)
	mustExec(t, db, "DELETE FROM sub_meta WHERE key = 'schema_version'")
	mustExec(t, db, "INSERT INTO sub_meta (key, value) VALUES ('schema_version', '7')")

	for i := 0; i < 2; i++ { // миграция идемпотентна
		if err := s.initSchema(); err != nil {
			t.Fatalf("initSchema #%d: %v", i, err)
		}
	}
	if v, err := s.schemaVersion(); err != nil || v != schemaCurrent {
		t.Fatalf("schema_version = %d (%v), ожидали %d", v, err, schemaCurrent)
	}
	for _, col := range []string{"entrypoint_id"} {
		if !hasColumn(db, "device_peers", col) {
			t.Errorf("в device_peers нет колонки %s", col)
		}
	}
	if !hasColumn(db, "rotation_runs", "target_slot") {
		t.Error("в rotation_runs нет колонки target_slot")
	}
	var ep sql.NullInt64
	if err := db.QueryRow("SELECT entrypoint_id FROM device_peers WHERE device_id = 1 AND server_id = 0 AND slot = 'awg1'").Scan(&ep); err != nil {
		t.Fatal(err)
	}
	if ep.Valid {
		t.Errorf("entrypoint_id = %v, ожидали NULL", ep)
	}
	var target string
	if err := db.QueryRow("SELECT target_slot FROM rotation_runs WHERE id = 1").Scan(&target); err != nil {
		t.Fatal(err)
	}
	if target != "" {
		t.Errorf("target_slot = %q, ожидали пусто", target)
	}

	// Копия до изменения: ui.db.bak-v<current>-<ns> рядом с базой.
	matches, err := filepath.Glob(filepath.Join(dir, "ui.db.bak-v"+strconv.Itoa(schemaCurrent)+"-*"))
	if err != nil || len(matches) == 0 {
		t.Errorf("нет резервной копии ui.db.bak-v%d-*: %v %v", schemaCurrent, matches, err)
	}
}

// v8→v9: внешняя цель привязки релея и публичный/наблюдаемый адрес ноды. Старые строки
// получают NULL, повторный initSchema идемпотентен.
func TestSchemaV9AddsColumns(t *testing.T) {
	s, db := newNetworksSub(t)
	// Имитируем v8: relay_binds без target-колонок, nodes без public_host/observed_host.
	mustExec(t, db, "DROP TABLE relay_binds")
	mustExec(t, db, `CREATE TABLE relay_binds (
        relay_id INTEGER NOT NULL, idx INTEGER NOT NULL, kind TEXT NOT NULL,
        server_id INTEGER, listen INTEGER NOT NULL, slot TEXT NOT NULL DEFAULT 'awg1',
        PRIMARY KEY (relay_id, idx))`)
	mustExec(t, db, "INSERT INTO relay_binds (relay_id, idx, kind, server_id, listen, slot) VALUES (7, 0, 'vpn', 0, 51820, 'awg1')")
	mustExec(t, db, `CREATE TABLE nodes (
        id INTEGER PRIMARY KEY, name TEXT NOT NULL, pub TEXT, join_hash BLOB,
        join_expires INTEGER, created_at INTEGER NOT NULL, last_seen INTEGER,
        version TEXT, role TEXT NOT NULL DEFAULT 'vpn')`)
	mustExec(t, db, "INSERT INTO nodes (id, name, role, created_at) VALUES (9, 'Relay', 'relay', 1)")
	mustExec(t, db, "DELETE FROM sub_meta WHERE key = 'schema_version'")
	mustExec(t, db, "INSERT INTO sub_meta (key, value) VALUES ('schema_version', '8')")

	for i := 0; i < 2; i++ {
		if err := s.initSchema(); err != nil {
			t.Fatalf("initSchema #%d: %v", i, err)
		}
	}
	if v, err := s.schemaVersion(); err != nil || v != schemaCurrent {
		t.Fatalf("schema_version = %d (%v), ожидали %d", v, err, schemaCurrent)
	}
	for _, col := range []string{"target_host", "target_port"} {
		if !hasColumn(db, "relay_binds", col) {
			t.Errorf("в relay_binds нет колонки %s", col)
		}
	}
	for _, col := range []string{"public_host", "observed_host"} {
		if !hasColumn(db, "nodes", col) {
			t.Errorf("в nodes нет колонки %s", col)
		}
	}
	var th, to sql.NullString
	var tp sql.NullInt64
	if err := db.QueryRow("SELECT target_host, target_port FROM relay_binds WHERE relay_id = 7 AND idx = 0").Scan(&th, &tp); err != nil {
		t.Fatal(err)
	}
	if th.Valid || tp.Valid {
		t.Errorf("старая привязка получила цель: %v %v", th, tp)
	}
	if err := db.QueryRow("SELECT public_host, observed_host FROM nodes WHERE id = 9").Scan(&th, &to); err != nil {
		t.Fatal(err)
	}
	if th.Valid || to.Valid {
		t.Errorf("старая нода получила адреса: %v %v", th, to)
	}
}

// Обычное обновление пира (PSK/ключ) не сбрасывает привязанную точку входа: её меняет только
// setPeerEntrypoint.
func TestUpsertPeerKeepsEntrypoint(t *testing.T) {
	s, db := newNetworksSub(t)
	seedDevice(t, db)
	mustExec(t, db, `INSERT INTO entrypoints (id, server_id, slot, kind, host, port, state)
        VALUES (7, 0, 'awg1', 'direct', '198.51.100.7', 51820, 'published')`)

	p := devicePeerRow{DeviceID: 1, ServerID: 0, Slot: "awg1",
		PeerPub: sql.NullString{String: "PUB1", Valid: true},
		IP:      sql.NullString{String: "10.9.0.2", Valid: true},
		PSK:     sql.NullString{String: "PSK1", Valid: true}}
	if err := s.upsertDevicePeer(&p); err != nil {
		t.Fatal(err)
	}
	if err := s.setPeerEntrypoint(1, 0, "awg1", sql.NullInt64{Int64: 7, Valid: true}); err != nil {
		t.Fatal(err)
	}
	// Новая PSK и ключ — привязка должна остаться.
	p.PSK = sql.NullString{String: "PSK2", Valid: true}
	p.PeerPub = sql.NullString{String: "PUB1B", Valid: true}
	if err := s.upsertDevicePeer(&p); err != nil {
		t.Fatal(err)
	}
	links := s.linksOf(db, 1)
	if len(links) != 1 || !links[0].EntrypointID.Valid || links[0].EntrypointID.Int64 != 7 {
		t.Fatalf("привязка точки входа потеряна: %+v", links)
	}
	if links[0].PSK.String != "PSK2" {
		t.Errorf("PSK не обновилась: %q", links[0].PSK.String)
	}
	// Снять привязку — NULL.
	if err := s.setPeerEntrypoint(1, 0, "awg1", sql.NullInt64{}); err != nil {
		t.Fatal(err)
	}
	if links := s.linksOf(db, 1); links[0].EntrypointID.Valid {
		t.Errorf("привязка не снята: %+v", links[0])
	}
	// Чужая точка входа и несуществующий пир — ошибки.
	if err := s.setPeerEntrypoint(1, 0, "awg1", sql.NullInt64{Int64: 999, Valid: true}); err == nil {
		t.Error("несуществующая точка входа принята")
	}
	if err := s.setPeerEntrypoint(2, 0, "awg1", sql.NullInt64{Int64: 7, Valid: true}); err == nil {
		t.Errorf("привязка пиру без строки: ожидали ошибку")
	}
}

// Повторный initSchema ничего не мигрирует и не дублирует.
func TestInitSchemaIdempotent(t *testing.T) {
	s, db := newNetworksSub(t)
	seedDevice(t, db)
	mustExec(t, db, "INSERT INTO device_peers (device_id, server_id, peer_pub) VALUES (1, 0, 'PUB1'), (2, 0, 'PUB2')")

	for i := 0; i < 3; i++ {
		if err := s.initSchema(); err != nil {
			t.Fatalf("повторный initSchema #%d: %v", i, err)
		}
	}
	if n := countRows(t, db, "device_peers"); n != 2 {
		t.Errorf("device_peers: %d строк, ожидали 2", n)
	}
	if n := countRows(t, db, "server_state"); n != 0 {
		t.Errorf("server_state наполнился сам: %d", n)
	}
	if v, err := s.schemaVersion(); err != nil || v != schemaCurrent {
		t.Errorf("версия %d (%v)", v, err)
	}
}

// База новее панели — явная ошибка, а не тихая запись в незнакомую схему.
func TestInitSchemaNewerFails(t *testing.T) {
	s, _ := newNetworksSub(t)
	if err := s.setSchemaVersion(schemaCurrent + 1); err != nil {
		t.Fatal(err)
	}
	err := s.initSchema()
	if err == nil || !strings.Contains(err.Error(), "новее") {
		t.Fatalf("ожидали ошибку про новую схему, получили %v", err)
	}
}

// Смена активного канала не должна терять объектные настройки slots[] от ctrl.
func TestSetActiveSlotKeepsSlotObjects(t *testing.T) {
	s, db := newNetworksSub(t)
	mustExec(t, db, `INSERT INTO server_profiles (server_id, profile, updated_at) VALUES (0, ?, 1)`,
		`{"name":"srv","active_slot":"awg1","slots":[{"name":"awg1","kind":"vpn","listen_port":51820,"subnet":"10.9"},{"name":"sen0","kind":"sen","listen_port":51821,"subnet":"10.10"}]}`)

	if err := s.setActiveSlot(0, "sen0"); err != nil {
		t.Fatal(err)
	}
	active, slots := s.profileSlots(0)
	if active != "sen0" || len(slots) != 2 || slots[0] != "sen0" || slots[1] != "awg1" {
		t.Fatalf("после переключения active=%q slots=%v", active, slots)
	}
	raw, _, ok := s.storedProfileRaw(db, 0)
	if !ok {
		t.Fatal("профиль пропал")
	}
	v, err := jsjson.Decode([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	o, ok := v.(jsjson.Object)
	if !ok {
		t.Fatal("профиль не объект")
	}
	list, ok := o.Get2("slots").([]any)
	if !ok || len(list) != 2 {
		t.Fatalf("slots[]: %#v", o.Get2("slots"))
	}
	for _, x := range list {
		obj, ok := x.(jsjson.Object)
		if !ok {
			t.Fatalf("элемент slots[] потерял объект: %#v", x)
		}
		name, _ := obj.Get2("name").(string)
		if name == "" || obj.Get2("kind") == nil || obj.Get2("listen_port") == nil || obj.Get2("subnet") == nil {
			t.Fatalf("настройки канала %q потеряны: %#v", name, obj)
		}
	}
}

// v6→v7: у запуска появляются server_id/slot, таблица состояний устройств и частичный
// уникальный индекс активного запуска; старые запуски серверных/канальных политик
// получают свой сервер. Повторная миграция ничего не ломает.
func TestRotationSchemaV7Migration(t *testing.T) {
	s, db := newNetworksSub(t)
	seedDevice(t, db)

	// Откатываем запуски к схеме v6.
	mustExec(t, db, "DROP INDEX IF EXISTS rotation_runs_active")
	mustExec(t, db, "DROP TABLE IF EXISTS rotation_run_devices")
	mustExec(t, db, `CREATE TABLE rotation_runs_v6 (
        id           INTEGER PRIMARY KEY AUTOINCREMENT,
        policy_id    INTEGER NOT NULL REFERENCES rotation_policy(id) ON DELETE CASCADE,
        started_at   INTEGER NOT NULL,
        finished_at  INTEGER,
        components   TEXT    NOT NULL DEFAULT '[]',
        cohort_index INTEGER NOT NULL DEFAULT 0,
        result       TEXT    NOT NULL DEFAULT '',
        error        TEXT
    )`)
	mustExec(t, db, "DROP TABLE rotation_runs")
	mustExec(t, db, "ALTER TABLE rotation_runs_v6 RENAME TO rotation_runs")
	mustExec(t, db, `CREATE INDEX IF NOT EXISTS rotation_runs_policy ON rotation_runs (policy_id, started_at)`)

	for _, q := range []string{
		`INSERT INTO rotation_policy (id, scope_kind, scope_id, components, cohort_total)
            VALUES (1, 'global', 0, '["safe"]', 1)`,
		`INSERT INTO rotation_policy (id, scope_kind, scope_id, components, cohort_total)
            VALUES (2, 'server', 7, '["psk"]', 1)`,
		`INSERT INTO rotation_policy (id, scope_kind, scope_id, components, cohort_total)
            VALUES (3, 'channel:sen1', 7, '["psk"]', 1)`,
		`INSERT INTO rotation_runs (id, policy_id, started_at, result) VALUES (1, 1, 100, 'ok')`,
		`INSERT INTO rotation_runs (id, policy_id, started_at, result) VALUES (2, 2, 200, 'ok')`,
		`INSERT INTO rotation_runs (id, policy_id, started_at, result) VALUES (3, 3, 300, 'ok')`,
		`DELETE FROM sub_meta WHERE key = 'schema_version'`,
	} {
		mustExec(t, db, q)
	}

	for i := 0; i < 2; i++ { // миграция идемпотентна
		if err := s.initSchema(); err != nil {
			t.Fatalf("initSchema #%d: %v", i, err)
		}
	}

	if v, err := s.schemaVersion(); err != nil || v != schemaCurrent {
		t.Fatalf("schema_version = %d (%v), ожидали %d", v, err, schemaCurrent)
	}
	for _, col := range []string{"server_id", "slot", "target_slot"} {
		if !hasColumn(db, "rotation_runs", col) {
			t.Errorf("в rotation_runs нет колонки %s", col)
		}
	}
	ddl := tableSQL(t, db, "rotation_run_devices")
	if !strings.Contains(ddl, "PRIMARY KEY (run_id, device_id)") {
		t.Fatalf("ключ rotation_run_devices:\n%s", ddl)
	}
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'rotation_runs_active'").Scan(&n); err != nil || n != 1 {
		t.Fatalf("нет индекса rotation_runs_active: n=%d err=%v", n, err)
	}

	global, err := s.runByID(1)
	if err != nil {
		t.Fatal(err)
	}
	if global.ServerID != nil || global.Slot != "" {
		t.Errorf("глобальный запуск получил сервер: %+v", global)
	}
	server, err := s.runByID(2)
	if err != nil {
		t.Fatal(err)
	}
	if server.ServerID == nil || *server.ServerID != 7 {
		t.Errorf("серверный запуск: %+v", server)
	}
	channel, err := s.runByID(3)
	if err != nil {
		t.Fatal(err)
	}
	if channel.ServerID == nil || *channel.ServerID != 7 || channel.Slot != "sen1" {
		t.Errorf("канальный запуск: %+v", channel)
	}

	// Индекс не даёт двум активным запускам одной политики на одном сервере.
	mustExec(t, db, "UPDATE rotation_runs SET result = 'running' WHERE id = 2")
	if _, err := db.Exec(`INSERT INTO rotation_runs (policy_id, server_id, slot, started_at, result)
        VALUES (2, 7, 'sen1', 400, 'running')`); err == nil {
		t.Fatal("второй активный запуск политики на сервере принят индексом")
	}
	// NULL server_id у глобальной политики не конфликтует: NULL-ы в SQLite различны.
	mustExec(t, db, "UPDATE rotation_runs SET result = 'running' WHERE id = 1")
	mustExec(t, db, `INSERT INTO rotation_runs (policy_id, server_id, started_at, result)
        VALUES (1, NULL, 500, 'running')`)
}

// v6→v7 на базе с дублями активных запусков одного сервера: индекс «один активный
// запуск на сервер» создаётся, самым ранним (started_at, затем id) остаётся один запуск,
// остальные закрываются failed с причиной. Повторная миграция — no-op.
func TestRotationSchemaV7DeduplicatesActiveRuns(t *testing.T) {
	s, db := newNetworksSub(t)
	seedDevice(t, db)

	// Откатываем запуски к схеме v6, как в TestRotationSchemaV7Migration.
	mustExec(t, db, "DROP INDEX IF EXISTS rotation_runs_active")
	mustExec(t, db, "DROP INDEX IF EXISTS rotation_runs_active_server")
	mustExec(t, db, "DROP TABLE IF EXISTS rotation_run_devices")
	mustExec(t, db, `CREATE TABLE rotation_runs_v6 (
        id           INTEGER PRIMARY KEY AUTOINCREMENT,
        policy_id    INTEGER NOT NULL REFERENCES rotation_policy(id) ON DELETE CASCADE,
        started_at   INTEGER NOT NULL,
        finished_at  INTEGER,
        components   TEXT    NOT NULL DEFAULT '[]',
        cohort_index INTEGER NOT NULL DEFAULT 0,
        result       TEXT    NOT NULL DEFAULT '',
        error        TEXT
    )`)
	mustExec(t, db, "DROP TABLE rotation_runs")
	mustExec(t, db, "ALTER TABLE rotation_runs_v6 RENAME TO rotation_runs")
	mustExec(t, db, `CREATE INDEX IF NOT EXISTS rotation_runs_policy ON rotation_runs (policy_id, started_at)`)

	for _, q := range []string{
		`INSERT INTO rotation_policy (id, scope_kind, scope_id, components, cohort_total)
            VALUES (2, 'server', 7, '["psk"]', 1)`,
		`INSERT INTO rotation_policy (id, scope_kind, scope_id, components, cohort_total)
            VALUES (3, 'channel:sen1', 7, '["psk"]', 1)`,
		`INSERT INTO rotation_policy (id, scope_kind, scope_id, components, cohort_total)
            VALUES (4, 'server', 8, '["psk"]', 1)`,
		// Сервер 7: самый ранний — канальный запуск id 2 (started_at 100), остальные позже.
		`INSERT INTO rotation_runs (id, policy_id, started_at, result) VALUES (1, 2, 200, 'running')`,
		`INSERT INTO rotation_runs (id, policy_id, started_at, result) VALUES (2, 3, 100, 'paused')`,
		`INSERT INTO rotation_runs (id, policy_id, started_at, result) VALUES (3, 2, 300, 'queued')`,
		// Сервер 8 — свой единственный запуск, его миграция не трогает.
		`INSERT INTO rotation_runs (id, policy_id, started_at, result) VALUES (4, 4, 50, 'running')`,
		`DELETE FROM sub_meta WHERE key = 'schema_version'`,
	} {
		mustExec(t, db, q)
	}

	for i := 0; i < 2; i++ { // миграция идемпотентна
		if err := s.initSchema(); err != nil {
			t.Fatalf("initSchema #%d: %v", i, err)
		}
	}

	if v, err := s.schemaVersion(); err != nil || v != schemaCurrent {
		t.Fatalf("schema_version = %d (%v), ожидали %d", v, err, schemaCurrent)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master
        WHERE type = 'index' AND name = 'rotation_runs_active_server'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("нет индекса rotation_runs_active_server: n=%d err=%v", n, err)
	}

	want := map[int64]string{1: "failed", 2: "paused", 3: "failed", 4: "running"}
	rows, err := db.Query("SELECT id, result, COALESCE(error, '') FROM rotation_runs ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var result, errText string
		if err := rows.Scan(&id, &result, &errText); err != nil {
			t.Fatal(err)
		}
		if result != want[id] {
			t.Errorf("запуск %d: result=%q, ожидали %q", id, result, want[id])
		}
		if result == runFailed && errText != "duplicate active run" {
			t.Errorf("запуск %d: error=%q, ожидали duplicate active run", id, errText)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	// Дубль на занятом сервере больше не вставляется, свободный сервер — можно.
	if _, err := db.Exec(`INSERT INTO rotation_runs (policy_id, server_id, slot, started_at, result)
        VALUES (2, 7, 'sen1', 400, 'running')`); err == nil {
		t.Fatal("второй активный запуск сервера принят индексом")
	}
	mustExec(t, db, `INSERT INTO rotation_runs (policy_id, server_id, slot, started_at, result)
        VALUES (2, 9, 'sen1', 500, 'running')`)
}
