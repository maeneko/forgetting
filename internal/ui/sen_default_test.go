package ui

// sen0 по умолчанию: существующие мастер-ключи переезжают с awg1 на sen0,
// старые пиры остаются в draining, повторный проход ничего не дублирует.

import "testing"

func TestEnsureSEN0DefaultCreatesChannelAndMigrates(t *testing.T) {
	_, s, _, _ := newUsageTest(t, 3)
	fake := newFakeRotationCtrl()
	s.ctrlFor = fake.ctrlFor
	s.host = "203.0.113.7"
	seedDevice(t, s.a.db)

	const serverID = int64(1)
	mustExec(t, s.a.db, "INSERT INTO master_servers (master_id, server_id) VALUES (1, ?)", serverID)
	mustExec(t, s.a.db, `INSERT INTO server_profiles (server_id, profile, updated_at) VALUES (?, ?, 1)`,
		serverID, `{"name":"srv","endpoint":"198.51.100.1:47619","server_pub":"SRV","gen":"3.1",`+
			`"active_slot":"awg1","slots":["awg1"]}`)
	mustExec(t, s.a.db, "INSERT INTO server_state (server_id, active_slot, updated_at) VALUES (?, 'awg1', 1)", serverID)
	for _, d := range []struct {
		id  int64
		pub string
	}{{1, "PUB1"}, {2, "PUB2"}} {
		mustExec(t, s.a.db, `INSERT INTO device_peers (device_id, server_id, slot, peer_pub, ip, psk)
            VALUES (?, ?, 'awg1', ?, ?, 'PSK')`, d.id, serverID, d.pub, "10.9.0."+itoa(d.id))
		fake.setPeer("awg1", d.pub, 0)
	}

	if err := s.ensureSEN0Default(serverID); err != nil {
		t.Fatal(err)
	}

	slot := fake.slot(senDefaultSlot)
	if slot == nil || !slot.up {
		t.Fatalf("sen0 не создан/не поднят: %+v", slot)
	}
	if got := s.activeSlot(serverID); got != senDefaultSlot {
		t.Fatalf("активный канал: %s, ожидали sen0", got)
	}
	if active, slots, found := s.profileSlotsQ(s.a.db, serverID); !found || active != senDefaultSlot ||
		!containsString(slots, senDefaultSlot) {
		t.Fatalf("профиль: active=%q slots=%v found=%v", active, slots, found)
	}

	for _, id := range []int64{1, 2} {
		newPeer := s.devicePeer(id, serverID, senDefaultSlot)
		if newPeer == nil || newPeer.State != peerActive {
			t.Fatalf("sen0-пир устройства %d: %+v", id, newPeer)
		}
		oldPeer := s.devicePeer(id, serverID, "awg1")
		if oldPeer == nil || oldPeer.State != peerDraining {
			t.Fatalf("awg1-пир устройства %d не в draining: %+v", id, oldPeer)
		}
	}
	if n := fake.peerCount(senDefaultSlot); n != 2 {
		t.Fatalf("пиров на sen0: %d, ожидали 2", n)
	}

	// Повторный вызов идемпотентен: второй канал/пиры не появляются.
	if err := s.ensureSEN0Default(serverID); err != nil {
		t.Fatal(err)
	}
	if n := fake.peerCount(senDefaultSlot); n != 2 {
		t.Fatalf("после повтора пиров на sen0: %d", n)
	}
	if got := len(fake.slots); got != 2 { // awg1 + sen0
		t.Fatalf("каналов в ctrl: %d (%v)", got, fake.slots)
	}
}
