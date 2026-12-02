package ui

// P3c: reconcile/sync по каналам. Раньше все peer-вызовы ctrl шли без slot и после switch
// на sen0 обновляли awg1. Здесь проверяется, что канал берётся из строки device_peers, а
// sync каждого канала получает только свой keep.

import (
	"testing"
)

func newSlotsReconcileTest(t *testing.T) (*App, *Sub, *fakeMigrationCtrl) {
	t.Helper()
	a, s, _, _ := newUsageTest(t, 1)
	fake := newFakeMigrationCtrl()
	s.ctrlFor = fake.ctrlFor
	mustExec(t, a.db, `INSERT INTO server_profiles (server_id, profile, updated_at) VALUES (0, ?, 1)`,
		`{"name":"VPN","endpoint":"198.51.100.1:51820","server_pub":"S0",`+
			`"slots":[{"name":"awg1","kind":"vpn"},{"name":"sen0","kind":"sen"}],"active_slot":"awg1"}`)
	mustExec(t, a.db, "INSERT INTO server_state (server_id, active_slot, updated_at) VALUES (0, 'awg1', 1)")
	seedDevice(t, a.db) // устройства 1 (PUB1) и 2 (PUB2), мастер-ключ 1
	return a, s, fake
}

func peerRow(t *testing.T, s *Sub, deviceID int64, slot string) *devicePeerRow {
	t.Helper()
	return s.devicePeer(deviceID, 0, slot)
}

func containsAny(list []any, v string) bool {
	for _, x := range list {
		if s, _ := x.(string); s == v {
			return true
		}
	}
	return false
}

// После switch активный канал — sen0: rekey-обновление идёт в sen0, awg1 не меняется.
func TestReconcileUsesPeerSlot(t *testing.T) {
	a, s, ctrl := newSlotsReconcileTest(t)
	mustExec(t, a.db, "UPDATE server_state SET active_slot = 'sen0' WHERE server_id = 0")
	mustExec(t, a.db, "UPDATE devices SET pub_key = 'PUB1B' WHERE id = 1")

	// На awg1 — старый ключ, уже дренирует; на sen0 — тот же старый ключ, который после
	// rekey надо заменить на новый.
	if _, err := a.db.Exec(`INSERT INTO device_peers (device_id, server_id, slot, state, peer_pub, ip, psk) VALUES
        (1, 0, 'awg1', 'draining', 'PUB1', '10.9.0.2', 'PSK-A'),
        (1, 0, 'sen0', 'active', 'PUB1', '10.10.0.2', 'PSK-S')`); err != nil {
		t.Fatal(err)
	}
	ctrl.put("awg1", "PUB1", "10.9.0.2", "PSK-A", 100, 11, 12)
	ctrl.put("sen0", "PUB1", "10.10.0.2", "PSK-S", 0, 0, 0)

	if err := s.reconcileNow(0); err != nil {
		t.Fatalf("reconcileNow: %v", err)
	}

	// sen0: ключ заменён на текущий.
	if p := peerRow(t, s, 1, "sen0"); p == nil || p.PeerPub.String != "PUB1B" {
		t.Fatalf("sen0 после reconcile: %+v", p)
	}
	if !ctrl.has("sen0", "PUB1B") || ctrl.has("sen0", "PUB1") {
		t.Fatalf("ctrl sen0: %+v", ctrl.peers["sen0"])
	}
	// awg1: и строка, и пир ctrl остались старыми и дренирующими.
	if p := peerRow(t, s, 1, "awg1"); p == nil || p.PeerPub.String != "PUB1" || p.State != peerDraining {
		t.Fatalf("awg1 после reconcile: %+v", p)
	}
	if !ctrl.has("awg1", "PUB1") {
		t.Fatal("старый awg1-пир изменён reconcile")
	}
	if !ctrl.called("?slot=sen0") {
		t.Fatalf("в ctrl не было вызова со slot=sen0: %v", ctrl.calls)
	}
}

// sync — отдельный вызов на каждый канал; keep не смешивает устройства разных каналов.
func TestSyncPeersPerSlot(t *testing.T) {
	a, s, ctrl := newSlotsReconcileTest(t)
	mustExec(t, a.db, "UPDATE server_state SET active_slot = 'sen0' WHERE server_id = 0")
	mustExec(t, a.db, "INSERT INTO devices (id, master_id, device_id, pub_key, auth_pub, created_at) VALUES (3, 1, 'tablet', 'PUB3', 'AUTH3', 1)")

	if _, err := a.db.Exec(`INSERT INTO device_peers (device_id, server_id, slot, state, peer_pub, ip, psk) VALUES
        (1, 0, 'awg1', 'draining', 'PUB1-OLD', '10.9.0.2', 'PSK1A'),
        (1, 0, 'sen0', 'active', 'PUB1', '10.10.0.2', 'PSK1S'),
        (2, 0, 'awg1', 'active', 'PUB2', '10.9.0.3', 'PSK2A'),
        (3, 0, 'sen0', 'active', 'PUB3', '10.10.0.3', 'PSK3S')`); err != nil {
		t.Fatal(err)
	}

	if err := s.syncPeers(0, ctrl.ctrlFor(0)); err != nil {
		t.Fatalf("syncPeers: %v", err)
	}

	keptAwg1, keptSen0 := ctrl.keepFor("awg1"), ctrl.keepFor("sen0")
	if keptAwg1 == nil || keptSen0 == nil {
		t.Fatalf("sync не по каждому каналу: awg1=%v sen0=%v", keptAwg1, keptSen0)
	}
	// awg1: его устройства и старый ключ дренирующего пира.
	for _, want := range []string{"PUB1", "PUB1-OLD", "PUB2"} {
		if !containsAny(keptAwg1, want) {
			t.Errorf("keep awg1 = %v, нет %s", keptAwg1, want)
		}
	}
	// sen0-ключи в awg1 не уходят.
	if containsAny(keptAwg1, "PUB3") {
		t.Errorf("keep awg1 = %v, попал ключ sen0-устройства", keptAwg1)
	}
	// sen0: свои устройства; awg1-ключи (и старый pub дренажа) не уходят.
	for _, want := range []string{"PUB1", "PUB3"} {
		if !containsAny(keptSen0, want) {
			t.Errorf("keep sen0 = %v, нет %s", keptSen0, want)
		}
	}
	for _, bad := range []string{"PUB2", "PUB1-OLD"} {
		if containsAny(keptSen0, bad) {
			t.Errorf("keep sen0 = %v, попал awg1-ключ %s", keptSen0, bad)
		}
	}
	// Строка awg1 остаётся draining: sync не меняет состояние и не снимает её.
	if p := peerRow(t, s, 1, "awg1"); p == nil || p.State != peerDraining || p.PeerPub.String != "PUB1-OLD" {
		t.Fatalf("awg1 после sync: %+v", p)
	}
}

// Синхронизация не должна трогать ключ, стоящий на другом канале: present sen0 не влияет
// на самолечение awg1 и наоборот.
func TestSyncDoesNotCrossSlots(t *testing.T) {
	a, s, ctrl := newSlotsReconcileTest(t)
	mustExec(t, a.db, "UPDATE server_state SET active_slot = 'sen0' WHERE server_id = 0")
	// device 1 стоит только на awg1; на sen0 у него строки нет.
	if _, err := a.db.Exec(`INSERT INTO device_peers (device_id, server_id, slot, state, peer_pub, ip, psk)
        VALUES (1, 0, 'awg1', 'active', 'PUB1', '10.9.0.2', 'PSK1')`); err != nil {
		t.Fatal(err)
	}
	if err := s.syncPeers(0, ctrl.ctrlFor(0)); err != nil {
		t.Fatal(err)
	}
	// На sen0 keep пуст (устройства этого канала нет) — ключ awg1 туда не попал.
	if kept := ctrl.keepFor("sen0"); len(kept) != 0 {
		t.Fatalf("keep sen0 = %v, ожидали пусто", kept)
	}
	if kept := ctrl.keepFor("awg1"); !containsAny(kept, "PUB1") {
		t.Fatalf("keep awg1 = %v, ключ устройства потерян", kept)
	}
	// Самолечение не сбросило ip/psk из-за чужого канала.
	if p := peerRow(t, s, 1, "awg1"); p == nil || !p.IP.Valid || p.IP.String != "10.9.0.2" {
		t.Fatalf("awg1 после sync: %+v", p)
	}
}
