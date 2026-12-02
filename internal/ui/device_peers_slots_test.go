package ui

// Многоканальные пиры: операции, которые не называют канал, идут только по active_slot;
// draining-пиры остаются до своего срока. Перенос создаёт пира явно в to_slot и не переписывает
// старый канал.

import (
	"crypto/ed25519"
	"database/sql"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/maeneko/forgetting/internal/jsjson"
)

const (
	testDrainUntil = int64(4102444800)
	testDeviceID   = int64(5)
	testServerID   = 0
)

func ns(s string) sql.NullString { return sql.NullString{String: s, Valid: true} }

// twoChannelPeer — устройство 5 на сервере 0: sen1 активен, awg1 ещё дренирует. awg-ctrl
// выключен, чтобы проверять только изменения БД, а не последующее сведение.
func twoChannelPeer(t *testing.T) (*Sub, *sql.DB, *devicePeerRow, *devicePeerRow) {
	t.Helper()
	a, s, fake := newLimitsTest(t, 1)
	fixClock(t, 1700000000)
	chain(t, a, 1, "ACTIVE-PUB")
	fake.setDown(testServerID)
	if err := s.setActiveSlot(testServerID, "sen1"); err != nil {
		t.Fatal(err)
	}
	if err := s.setDevicePeerState(testDeviceID, testServerID, "awg1", peerDraining, ptrInt64(testDrainUntil)); err != nil {
		t.Fatal(err)
	}

	active := &devicePeerRow{DeviceID: testDeviceID, ServerID: testServerID, Slot: "sen1", State: peerActive,
		PeerPub: ns("ACTIVE-PUB"), IP: ns("10.10.0.2"), PSK: ns("ACTIVE-PSK")}
	draining := &devicePeerRow{DeviceID: testDeviceID, ServerID: testServerID, Slot: "awg1", State: peerDraining,
		DrainUntil: sql.NullInt64{Int64: testDrainUntil, Valid: true},
		PeerPub:    ns("DRAIN-PUB"), IP: ns("10.9.0.2"), PSK: ns("DRAIN-PSK"), PSKPending: 1}
	for _, p := range []*devicePeerRow{active, draining} {
		if err := s.upsertDevicePeer(p); err != nil {
			t.Fatal(err)
		}
	}
	return s, a.db, active, draining
}

func assertDrainingIntact(t *testing.T, s *Sub, want *devicePeerRow) {
	t.Helper()
	got := s.devicePeer(want.DeviceID, want.ServerID, want.Slot)
	if got == nil {
		t.Fatal("draining-пир исчез")
	}
	if got.State != peerDraining || !got.DrainUntil.Valid || got.DrainUntil.Int64 != testDrainUntil {
		t.Fatalf("состояние draining изменилось: %+v", got)
	}
	if got.PeerPub != want.PeerPub || got.IP != want.IP || got.PSK != want.PSK || got.PSKPending != want.PSKPending {
		t.Fatalf("draining-пир изменился: got %+v, want %+v", got, want)
	}
}

// clearBlock возвращает только активный канал; draining остаётся со старым ключом и PSK.
func TestClearBlockKeepsDrainingPeer(t *testing.T) {
	s, db, active, draining := twoChannelPeer(t)
	mustExec(t, db, "UPDATE master_keys SET blocked_at = 1, blocked_reason = 'manual' WHERE id = 1")

	s.clearBlock(1)

	got := s.devicePeer(active.DeviceID, active.ServerID, active.Slot)
	if got == nil || got.PeerPub.Valid || got.IP.Valid || got.PSK.Valid || got.PSKPending != 0 {
		t.Fatalf("активный канал не очищен: %+v", got)
	}
	assertDrainingIntact(t, s, draining)
}

// rotatePsk ставит psk_pending только активному каналу; draining не трогает и не считает.
func TestRotatePskActiveOnly(t *testing.T) {
	s, _, active, draining := twoChannelPeer(t)

	out := s.rotatePsk(s.deviceByID(s.a.db, active.DeviceID))

	if got := s.devicePeer(active.DeviceID, active.ServerID, active.Slot); got == nil || got.PSKPending != 1 {
		t.Fatalf("активный канал без psk_pending: %+v", got)
	}
	assertDrainingIntact(t, s, draining)
	if pending := out.Get2("pending"); pending != 1 {
		t.Fatalf("pending = %v, ожидали только активный канал", pending)
	}
}

// Удаление сервера из ключа снимает активный пир и его tombstone, draining переживает.
func TestRemoveServerKeepsDrainingPeer(t *testing.T) {
	s, db, active, draining := twoChannelPeer(t)

	if err := s.a.tx(func(tx *sql.Tx) error {
		return s.moveServersTx(tx, 1, nil, []int{0})
	}); err != nil {
		t.Fatal(err)
	}

	if got := s.devicePeer(active.DeviceID, active.ServerID, active.Slot); got != nil {
		t.Fatalf("активный пир не удалён: %+v", got)
	}
	assertDrainingIntact(t, s, draining)

	var n int
	db.QueryRow("SELECT COUNT(*) FROM peer_tombstones WHERE server_id = 0 AND pub_key = 'ACTIVE-PUB'").Scan(&n)
	if n != 1 {
		t.Fatalf("tombstone активного ключа: %d", n)
	}
	db.QueryRow("SELECT COUNT(*) FROM peer_tombstones WHERE server_id = 0 AND pub_key = 'DRAIN-PUB'").Scan(&n)
	if n != 0 {
		t.Fatalf("draining-ключ попал в tombstone: %d", n)
	}
}

// Добавление сервера создаёт заявку на его активном канале, а не на awg1.
func TestAddServerUsesActiveSlot(t *testing.T) {
	s, _, _, _ := twoChannelPeer(t)
	if err := s.setActiveSlot(1, "awg2"); err != nil {
		t.Fatal(err)
	}

	if err := s.a.tx(func(tx *sql.Tx) error {
		return s.moveServersTx(tx, 1, []int{1}, nil)
	}); err != nil {
		t.Fatal(err)
	}

	if p := s.devicePeer(testDeviceID, 1, "awg2"); p == nil || p.State != peerActive {
		t.Fatalf("нет пира на активном канале awg2: %+v", p)
	}
	if p := s.devicePeer(testDeviceID, 1, "awg1"); p != nil {
		t.Fatalf("создан лишний пир на awg1: %+v", p)
	}
}

// Перенос создаёт нового пира явно в to_slot: старый канал остаётся нетронутым.
func TestMovePeerTargetSlotKeepsOld(t *testing.T) {
	s, db, _, _ := twoChannelPeer(t)
	dev := s.deviceByID(db, testDeviceID)
	if err := s.createDeviceMove(&deviceMoveRow{
		DeviceID: dev.ID, ServerID: testServerID, FromSlot: sql.NullString{String: "awg1", Valid: true},
		ToSlot: "sen1", Reason: "SEN-переезд",
	}); err != nil {
		t.Fatal(err)
	}
	before := s.devicePeer(testDeviceID, testServerID, "awg1")

	if err := s.upsertDevicePeer(&devicePeerRow{DeviceID: testDeviceID, ServerID: testServerID, Slot: "sen1", State: peerActive,
		PeerPub: ns("NEW-PUB"), IP: ns("10.10.0.2"), PSK: ns("NEW-PSK")}); err != nil {
		t.Fatal(err)
	}

	after := s.devicePeer(testDeviceID, testServerID, "awg1")
	if after == nil || after.PeerPub != before.PeerPub || after.State != before.State {
		t.Fatalf("целевой канал перезаписал awg1: before %+v, after %+v", before, after)
	}
	if p := s.devicePeer(testDeviceID, testServerID, "sen1"); p == nil || p.PeerPub.String != "NEW-PUB" {
		t.Fatalf("пир не создан в to_slot: %+v", p)
	}
}

// rekey меняет ключ только на активном канале; draining хранит старый ключ до конца дренажа.
func TestRekeyKeepsDrainingPeer(t *testing.T) {
	a, s, fake := newLimitsTest(t, 1)
	fixClock(t, 1700000000)
	chain(t, a, 1, "OLD-PUB")
	if err := s.setActiveSlot(0, "sen1"); err != nil {
		t.Fatal(err)
	}
	if err := s.setDevicePeerState(testDeviceID, testServerID, "awg1", peerDraining, ptrInt64(testDrainUntil)); err != nil {
		t.Fatal(err)
	}
	if err := s.upsertDevicePeer(&devicePeerRow{DeviceID: testDeviceID, ServerID: testServerID, Slot: "sen1", State: peerActive,
		PeerPub: ns("OLD-PUB"), IP: ns("10.10.0.5"), PSK: ns("PSK")}); err != nil {
		t.Fatal(err)
	}
	s.signKey = ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	dev := s.deviceByID(a.db, testDeviceID)
	newPub := strings.Repeat("A", 43) + "="
	c := &Ctx{device: dev, Body: jsjson.Object{{Key: "pub_key", Val: newPub}},
		W: httptest.NewRecorder(), R: httptest.NewRequest("POST", "/sub/v1/rekey", nil)}

	if err := s.rekey(c); err != nil {
		t.Fatal(err)
	}

	if got := s.devicePeer(testDeviceID, testServerID, "sen1"); got == nil || got.PeerPub.String != newPub {
		t.Fatalf("активный канал не получил новый ключ: %+v", got)
	}
	draining := s.devicePeer(testDeviceID, testServerID, "awg1")
	if draining == nil || draining.State != peerDraining || draining.PeerPub.String != "OLD-PUB" || draining.DrainUntil.Int64 != testDrainUntil {
		t.Fatalf("rekey тронул draining-пир: %+v", draining)
	}
	if added := fake.addedKeys(0); !containsStr(added, newPub) {
		t.Fatalf("новый ключ не отправлен на сервер: %v", added)
	}
}
