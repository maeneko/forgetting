package ui

// Статистика мастер-ключей на всех каналах сервера: sen://-пиры живут на sen0/sen1,
// а не только на awg1. Панель обязана видеть их handshake и трафик, включая старый
// draining-канал во время переноса/ротации.

import (
	"testing"

	"github.com/maeneko/forgetting/internal/jsjson"
)

func masterSlotFixture(t *testing.T) (*App, *Sub, *fakeSubCtrl) {
	t.Helper()
	a, s, fake := newLimitsTest(t, 1)
	fixClock(t, 1700000000)
	execLimits(t, a,
		"INSERT INTO master_keys (id, uuid, label, secret, created_at) VALUES (1, 'u1', 'Семья', x'01', 1)",
		"INSERT INTO devices (id, master_id, device_id, pub_key, auth_pub, created_at) VALUES (5, 1, 'd', 'NEW', 'AUTH', 1)",
		"INSERT INTO master_servers (master_id, server_id) VALUES (1, 0)")
	return a, s, fake
}

func peerWith(pub string, online bool, hs, rx, tx float64) jsjson.Object {
	return jsjson.Object{
		{Key: "pub_key", Val: pub}, {Key: "online", Val: online},
		{Key: "lastHandshake", Val: hs}, {Key: "rx", Val: rx}, {Key: "tx", Val: tx},
	}
}

func TestMasterDevicesStatsFromSenSlot(t *testing.T) {
	a, s, fake := masterSlotFixture(t)
	execLimits(t, a,
		"INSERT INTO device_peers (device_id, server_id, slot, peer_pub, ip, psk) VALUES (5, 0, 'sen0', 'NEW', '10.10.0.5', 'PSK')")
	fake.setPeersSlot(0, "sen0", peerWith("NEW", true, 1700000123, 1234, 567))
	// На awg1 у этого же ключа лежит устаревший пир: его учитывать нельзя, канал не тот.
	fake.setPeersSlot(0, "awg1", peerWith("NEW", false, 1600000000, 9999, 9999))

	devs, unreachable := s.masterDevices(s.masterByID(a.db, 1))
	if len(unreachable) != 0 {
		t.Fatalf("unreachable = %v", unreachable)
	}
	if len(devs) != 1 {
		t.Fatalf("устройств %d: %v", len(devs), devs)
	}
	d, _ := devs[0].(jsjson.Object)
	if field(d, "online") != true || numOr(field(d, "lastHandshake"), 0) != 1700000123 {
		t.Fatalf("онлайн/handshake не с sen0: %v", d)
	}
	if numOr(field(d, "rx"), 0) != 1234 || numOr(field(d, "tx"), 0) != 567 {
		t.Fatalf("трафик не с sen0: rx=%v tx=%v", field(d, "rx"), field(d, "tx"))
	}
	if field(d, "servers_total") != 1 || field(d, "servers_ok") != 1 {
		t.Fatalf("серверы устройства: total=%v ok=%v", field(d, "servers_total"), field(d, "servers_ok"))
	}
	ips := arr(field(d, "ips"))
	if len(ips) != 1 {
		t.Fatalf("ips = %v", ips)
	}

	rx, tx, complete := s.masterUsage(s.masterByID(a.db, 1))
	if !complete || rx != 1234 || tx != 567 {
		t.Fatalf("расход sen0: rx=%d tx=%d complete=%v, ждём 1234/567/true", rx, tx, complete)
	}
}

func TestMasterStatsSumRotatedSlots(t *testing.T) {
	a, s, fake := masterSlotFixture(t)
	execLimits(t, a,
		"INSERT INTO server_state (server_id, active_slot, updated_at) VALUES (0, 'sen0', 1)",
		`INSERT INTO device_peers (device_id, server_id, slot, state, peer_pub, ip, psk)
         VALUES (5, 0, 'awg1', 'draining', 'OLD', '10.9.0.5', 'PSK1')`,
		`INSERT INTO device_peers (device_id, server_id, slot, state, peer_pub, ip, psk)
         VALUES (5, 0, 'sen0', 'active', 'NEW', '10.10.0.5', 'PSK2')`)
	fake.setPeersSlot(0, "awg1", peerWith("OLD", false, 1700000010, 100, 50))
	fake.setPeersSlot(0, "sen0", peerWith("NEW", true, 1700000020, 200, 25))

	rx, tx, complete := s.masterUsage(s.masterByID(a.db, 1))
	if !complete || rx != 300 || tx != 75 {
		t.Fatalf("расход по двум каналам: rx=%d tx=%d complete=%v, ждём 300/75/true", rx, tx, complete)
	}

	devs, unreachable := s.masterDevices(s.masterByID(a.db, 1))
	if len(unreachable) != 0 || len(devs) != 1 {
		t.Fatalf("devices=%d unreachable=%v", len(devs), unreachable)
	}
	d, _ := devs[0].(jsjson.Object)
	if numOr(field(d, "rx"), 0) != 300 || numOr(field(d, "tx"), 0) != 75 {
		t.Fatalf("трафик устройства по двум каналам: rx=%v tx=%v", field(d, "rx"), field(d, "tx"))
	}
	if field(d, "online") != true || numOr(field(d, "lastHandshake"), 0) != 1700000020 {
		t.Fatalf("онлайн/handshake: %v", d)
	}
	if field(d, "servers_total") != 1 || field(d, "servers_ok") != 1 {
		t.Fatalf("серверы устройства: total=%v ok=%v", field(d, "servers_total"), field(d, "servers_ok"))
	}
	ips := arr(field(d, "ips"))
	if len(ips) != 1 {
		t.Fatalf("ips должны быть без дублей по серверам: %v", ips)
	}
	if ip, _ := ips[0].(jsjson.Object); field(ip, "ip") != "10.10.0.5" {
		t.Fatalf("IP не с активного канала: %v", ip)
	}
}

func TestPeersOfCacheSeparateSlots(t *testing.T) {
	_, s, fake := newLimitsTest(t, 1)
	fake.setPeersSlot(0, "awg1", peerWith("AWG", false, 1, 10, 20))
	fake.setPeersSlot(0, "sen0", peerWith("SEN", true, 2, 30, 40))

	a, err := s.peersOf(0, "awg1")
	if err != nil || len(a) != 1 || field(a[0], "pub_key") != "AWG" {
		t.Fatalf("awg1: %v %v", a, err)
	}
	b, err := s.peersOf(0, "sen0")
	if err != nil || len(b) != 1 || field(b[0], "pub_key") != "SEN" {
		t.Fatalf("sen0: %v %v", b, err)
	}
}
