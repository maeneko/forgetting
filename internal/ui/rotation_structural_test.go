package ui

// Структурная ротация SEN: PrepareReserve + SwitchActive, конфиг всех устройств (не
// только когорты), abort после switch и явный Rollback.

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/maeneko/forgetting/internal/jsjson"
	"github.com/maeneko/forgetting/internal/rotation"
)

const rotationStructuralServer int64 = 1

// newRotationStructuralFixture — сервер 1, активный sen0, 5 устройств с пирами на нём.
// withReserve=false — sen1 ещё нет ни в профиле, ни в ctrl: PrepareReserve создаст.
func newRotationStructuralFixture(t *testing.T, withReserve bool) (*App, *Sub, *fakeRotationCtrl) {
	t.Helper()
	rotationStructuralOn(t)
	t.Setenv("ROTATION_LEGACY_COMPONENTS", "on")
	a, s, _, _ := newUsageTest(t, 2)
	fake := newFakeRotationCtrl()
	s.ctrlFor = fake.ctrlFor
	fake.addSlot("sen0", "SRV0", "10.10")
	if withReserve {
		fake.addSlot("sen1", "SRV1", "10.11")
	}

	seedDevice(t, a.db) // устройства 1 и 2
	for id := int64(3); id <= 5; id++ {
		mustExec(t, a.db, `INSERT INTO devices (id, master_id, device_id, pub_key, auth_pub, created_at)
            VALUES (?, 1, ?, ?, ?, 1)`, id, "dev-"+string(rune('0'+id)), "PUB"+string(rune('0'+id)), "AUTH"+string(rune('0'+id)))
	}
	for id := int64(1); id <= 5; id++ {
		pub := rotationPub(id)
		mustExec(t, a.db, `INSERT INTO device_peers (device_id, server_id, slot, state, peer_pub, ip, psk)
            VALUES (?, ?, 'sen0', 'active', ?, ?, 'PSK')`, id, rotationStructuralServer, pub,
			"10.10.0."+string(rune('0'+id)))
		fake.setPeer("sen0", pub, 0)
	}
	mustExec(t, a.db, "INSERT INTO master_servers (master_id, server_id) VALUES (1, ?)", rotationStructuralServer)
	mustExec(t, a.db, "INSERT INTO server_state (server_id, active_slot, updated_at) VALUES (?, 'sen0', 1)", rotationStructuralServer)
	slots := `["awg1","sen0"]`
	if withReserve {
		slots = `["awg1","sen0","sen1"]`
	}
	mustExec(t, a.db, `INSERT INTO server_profiles (server_id, profile, updated_at) VALUES (?, ?, 1)`,
		rotationStructuralServer, `{"name":"srv","endpoint":"198.51.100.1:47619","server_pub":"SRV","gen":"3.1",`+
			`"active_slot":"sen0","slots":`+slots+`}`)
	if ok, err := s.refreshProfile(int(rotationStructuralServer), fake.ctrlFor(int(rotationStructuralServer))); err != nil || !ok {
		t.Fatalf("профиль: ok=%v err=%v", ok, err)
	}

	// По опубликованной точке на каждый канал: структурный запуск включает endpoint.
	for slot, host := range map[string]string{"sen0": "203.0.113.8", "sen1": "203.0.113.9"} {
		e := &entrypointRow{ServerID: rotationStructuralServer, Slot: slot, Kind: "udp",
			Host: host, Port: 8443, State: entrypointPublished}
		if err := s.saveEntrypoint(e); err != nil {
			t.Fatalf("точка входа %s: %v", slot, err)
		}
	}

	if err := s.savePolicy(&RotationPolicy{ScopeID: rotationStructuralServer, Policy: rotation.Policy{
		Scope: rotation.ScopeServer, Enabled: true, Preset: rotation.PresetCustom,
		Components:  []rotation.Component{rotation.CompPSK, rotation.CompEndpoint, rotation.CompServerKey},
		CohortTotal: 2,
	}}); err != nil {
		t.Fatal(err)
	}
	return a, s, fake
}

func rotationPub(id int64) string { return "PUB" + itoa(id) }

// rotationStructuralServers — серверы в конфиге устройства и их endpoint.
func rotationStructuralServers(t *testing.T, s *Sub, deviceID int64) map[int64]string {
	t.Helper()
	dev := s.deviceByID(s.a.db, deviceID)
	if dev == nil {
		t.Fatalf("устройство %d не найдено", deviceID)
	}
	out := map[int64]string{}
	for _, v := range arr(s.buildConfig(dev, nil).Get2("servers")) {
		o, _ := v.(jsjson.Object)
		var id int64
		switch v := field(o, "id").(type) {
		case int:
			id = int64(v)
		case int64:
			id = v
		case float64:
			id = int64(v)
		}
		ep, _ := o.Get2("endpoint").(string)
		out[id] = ep
	}
	return out
}

// PrepareReserve заводит пиры всем устройствам активного канала, SwitchActive
// переключает конфиг всех пяти (когорта — только применение), rev меняется у всех.
func TestRotationStructuralPrepareSwitchAndConfig(t *testing.T) {
	_, s, fake := newRotationStructuralFixture(t, true)
	sc := rotationTestScheduler(s)
	start := nowFn()

	revBefore := map[int64]string{}
	for id := int64(1); id <= 5; id++ {
		revBefore[id] = rotationRev(t, s, id)
	}

	preview, run, err := sc.Start(start, rotationStructuralServer)
	if err != nil {
		t.Fatal(err)
	}
	if preview.TargetSlot != "sen1" || run.TargetSlot != "sen1" {
		t.Fatalf("target: preview=%q run=%q", preview.TargetSlot, run.TargetSlot)
	}
	if got := s.activeSlot(rotationStructuralServer); got != "sen0" {
		t.Fatalf("Start уже переключил канал: %s", got)
	}
	if got := fake.peerCount("sen1"); got != 5 {
		t.Fatalf("на sen1 пиров %d, ожидали 5 (все устройства, не только когорта)", got)
	}

	hs := start.Unix() + 300
	for id := int64(1); id <= 5; id++ {
		fake.setPeer("sen1", rotationPub(id), hs)
	}
	if err := rotationPass(s, run.ID, start); err != nil {
		t.Fatal(err)
	}

	if got := rotationRunState(t, s, run.ID); got.State != rotationRunDone || got.Result != runOK {
		t.Fatalf("структурный запуск: %+v", got)
	}
	if got := s.activeSlot(rotationStructuralServer); got != "sen1" {
		t.Fatalf("активный канал = %s, ожидали sen1", got)
	}
	for id := int64(1); id <= 5; id++ {
		servers := rotationStructuralServers(t, s, id)
		if len(servers) != 1 {
			t.Fatalf("устройство %d: сервера в конфиге %v", id, servers)
		}
		if ep := servers[rotationStructuralServer]; ep != "203.0.113.9:8443" {
			t.Fatalf("устройство %d: endpoint %q, ожидали точку входа sen1", id, ep)
		}
		if got := rotationRev(t, s, id); got == revBefore[id] {
			t.Fatalf("устройство %d: rev не изменился после переключения", id)
		}
	}
	// Когорта — только устройства 1, 3, 5.
	for _, d := range rotationDevicesOf(t, s, run.ID) {
		if d.State != runDeviceConfirmed {
			t.Errorf("устройство %d: %s", d.DeviceID, d.State)
		}
	}
}

// Без handshake на новом канале запуск остаётся applied, а к дедлайну — partial.
func TestRotationStructuralWithoutHandshakePartial(t *testing.T) {
	_, s, _ := newRotationStructuralFixture(t, true)
	sc := rotationTestScheduler(s)
	start := nowFn()

	_, run, err := sc.Start(start, rotationStructuralServer)
	if err != nil {
		t.Fatal(err)
	}
	if err := rotationPass(s, run.ID, start); err != nil {
		t.Fatal(err)
	}
	if got := rotationRunState(t, s, run.ID); got.State != rotationRunRunning || got.Result != "" {
		t.Fatalf("после применения: %+v", got)
	}
	if got := s.activeSlot(rotationStructuralServer); got != "sen1" {
		t.Fatalf("switch не произошёл: %s", got)
	}
	for _, d := range rotationDevicesOf(t, s, run.ID) {
		if d.State != runDeviceApplied {
			t.Errorf("устройство %d: %s, ожидали applied", d.DeviceID, d.State)
		}
	}

	late := start.Add(25 * time.Hour)
	if err := rotationPass(s, run.ID, late); err != nil {
		t.Fatal(err)
	}
	if got := rotationRunState(t, s, run.ID); got.State != rotationRunDone || got.Result != runPartial {
		t.Fatalf("дедлайн: %+v", got)
	}
	for _, d := range rotationDevicesOf(t, s, run.ID) {
		if d.State != runDeviceTimeout {
			t.Errorf("устройство %d: %s, ожидали timeout", d.DeviceID, d.State)
		}
	}
}

// Abort после switch не откатывает: target активен, target-пиры active, source
// draining. Только явный Rollback возвращает sen0.
func TestRotationStructuralAbortKeepsTargetAndRollback(t *testing.T) {
	_, s, _ := newRotationStructuralFixture(t, true)
	sc := rotationTestScheduler(s)
	start := nowFn()

	_, run, err := sc.Start(start, rotationStructuralServer)
	if err != nil {
		t.Fatal(err)
	}
	if err := rotationPass(s, run.ID, start); err != nil {
		t.Fatal(err)
	}
	if err := sc.Abort(run.ID); err != nil {
		t.Fatal(err)
	}
	if got := rotationRunState(t, s, run.ID); got.State != rotationRunAborted {
		t.Fatalf("abort: %+v", got)
	}
	if got := s.activeSlot(rotationStructuralServer); got != "sen1" {
		t.Fatalf("abort откатил канал: %s", got)
	}
	for id := int64(1); id <= 5; id++ {
		if p := s.devicePeer(id, rotationStructuralServer, "sen1"); p == nil || p.State != peerActive {
			t.Errorf("target-пир %d: %+v", id, p)
		}
		if p := s.devicePeer(id, rotationStructuralServer, "sen0"); p == nil || p.State != peerDraining {
			t.Errorf("source-пир %d: %+v", id, p)
		}
	}
}

func TestRotationStructuralRollbackReturnsSource(t *testing.T) {
	_, s, _ := newRotationStructuralFixture(t, true)
	sc := rotationTestScheduler(s)
	start := nowFn()

	_, run, err := sc.Start(start, rotationStructuralServer)
	if err != nil {
		t.Fatal(err)
	}
	// Откат до переключения — 409-семантика.
	if _, err := sc.Rollback(run.ID); !errors.Is(err, ErrRotationNoSwitch) {
		t.Fatalf("Rollback до switch: %v", err)
	}
	if err := rotationPass(s, run.ID, start); err != nil {
		t.Fatal(err)
	}
	if got := s.activeSlot(rotationStructuralServer); got != "sen1" {
		t.Fatalf("switch: %s", got)
	}

	back, err := sc.Rollback(run.ID)
	if err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	if back == nil || back.ID != run.ID {
		t.Fatalf("Rollback вернул %+v", back)
	}
	if got := s.activeSlot(rotationStructuralServer); got != "sen0" {
		t.Fatalf("Rollback не вернул sen0: %s", got)
	}
	for id := int64(1); id <= 5; id++ {
		if p := s.devicePeer(id, rotationStructuralServer, "sen1"); p == nil || p.State != peerDraining {
			t.Errorf("target-пир %d после отката: %+v", id, p)
		}
		if p := s.devicePeer(id, rotationStructuralServer, "sen0"); p == nil || p.State != peerActive {
			t.Errorf("source-пир %d после отката: %+v", id, p)
		}
	}
}

// Канал уже есть в ctrl, но не в профиле панели: PrepareReserve добавляет имя в
// slots[] (иначе refreshProfile выбросил бы настройки) и заводит пиры.
func TestRotationPrepareAddsCtrlSlotToProfile(t *testing.T) {
	_, s, fake := newRotationStructuralFixture(t, false)
	fake.addSlot("sen1", "SRV-CTRL", "10.42")
	applier := NewRotationApplier(s)
	comps := []rotation.Component{rotation.CompPSK, rotation.CompServerKey}
	if err := applier.PrepareReserve(context.Background(), rotationStructuralServer, "sen1", comps); err != nil {
		t.Fatalf("PrepareReserve: %v", err)
	}
	if slotProfile(s.storedProfile(int(rotationStructuralServer)), "sen1") == nil {
		t.Fatal("канал ctrl не попал в профиль панели")
	}
	if got := fake.peerCount("sen1"); got != 5 {
		t.Fatalf("пиров на sen1: %d", got)
	}
}

// Повторный PrepareReserve/Start ничего не ломает: канал/ключ не пересоздаются, пиры
// те же, уникальный индекс активного запуска сервера продолжает работать.
func TestRotationStructuralPrepareIdempotent(t *testing.T) {
	_, s, fake := newRotationStructuralFixture(t, false)
	applier := NewRotationApplier(s)
	ctx := context.Background()
	comps := []rotation.Component{rotation.CompPSK, rotation.CompEndpoint, rotation.CompServerKey}

	if err := applier.PrepareReserve(ctx, rotationStructuralServer, "sen1", comps); err != nil {
		t.Fatalf("PrepareReserve #1: %v", err)
	}
	if fake.slot("sen1") == nil {
		t.Fatal("канал sen1 не создан")
	}
	if got := fake.peerCount("sen1"); got != 5 {
		t.Fatalf("пиров на sen1: %d", got)
	}
	pub := fake.slot("sen1").pub
	if err := applier.PrepareReserve(ctx, rotationStructuralServer, "sen1", comps); err != nil {
		t.Fatalf("PrepareReserve #2: %v", err)
	}
	if got := fake.slot("sen1").pub; got != pub {
		t.Fatalf("ключ канала сменился повторно: %q → %q", pub, got)
	}
	if got := fake.peerCount("sen1"); got != 5 {
		t.Fatalf("повторный prepare создал пиры: %d", got)
	}
	if got := s.activeSlot(rotationStructuralServer); got != "sen0" {
		t.Fatalf("prepare переключил канал: %s", got)
	}

	sc := rotationTestScheduler(s)
	_, run, err := sc.Start(nowFn(), rotationStructuralServer)
	if err != nil {
		t.Fatal(err)
	}
	if run.TargetSlot != "sen1" {
		t.Fatalf("target в БД: %q", run.TargetSlot)
	}
	if got := activeRunsOn(t, s, rotationStructuralServer); got != 1 {
		t.Fatalf("активных запусков сервера: %d", got)
	}
	if _, _, err := sc.Start(nowFn().Add(time.Minute), rotationStructuralServer); !errors.Is(err, ErrRotationRunActive) {
		t.Fatalf("второй Start: %v", err)
	}
	if got := activeRunsOn(t, s, rotationStructuralServer); got != 1 {
		t.Fatalf("индекс активного запуска сломан: %d", got)
	}
}

// Второй запуск после успешного возвращается на sen0 (пара каналов), и снова
// подтверждается handshake'ом.
func TestRotationStructuralSecondRunBackToSource(t *testing.T) {
	_, s, fake := newRotationStructuralFixture(t, true)
	sc := rotationTestScheduler(s)
	start := nowFn()

	_, run, err := sc.Start(start, rotationStructuralServer)
	if err != nil {
		t.Fatal(err)
	}
	hs := start.Unix() + 300
	for id := int64(1); id <= 5; id++ {
		fake.setPeer("sen1", rotationPub(id), hs)
	}
	if err := rotationPass(s, run.ID, start); err != nil {
		t.Fatal(err)
	}
	if got := rotationRunState(t, s, run.ID); got.Result != runOK {
		t.Fatalf("первый запуск: %+v", got)
	}

	// Старый канал уже отслужил: его draining-пиры можно снять перед новым циклом.
	mustExec(t, s.a.db, "UPDATE device_peers SET drain_until = ? WHERE server_id = ? AND slot = 'sen0'",
		start.Unix()-3600, rotationStructuralServer)
	second := start.Add(time.Minute)
	preview, run2, err := sc.Start(second, rotationStructuralServer)
	if err != nil {
		t.Fatal(err)
	}
	if preview.TargetSlot != "sen0" || run2.TargetSlot != "sen0" {
		t.Fatalf("второй target: preview=%q run=%q", preview.TargetSlot, run2.TargetSlot)
	}
	hs2 := second.Unix() + 300
	for id := int64(1); id <= 5; id++ {
		fake.setPeer("sen0", rotationPub(id), hs2)
	}
	if err := rotationPass(s, run2.ID, second); err != nil {
		t.Fatal(err)
	}
	if got := rotationRunState(t, s, run2.ID); got.State != rotationRunDone || got.Result != runOK {
		t.Fatalf("второй запуск: %+v", got)
	}
	if got := s.activeSlot(rotationStructuralServer); got != "sen0" {
		t.Fatalf("после второго запуска активен %s", got)
	}
}

// rotationPeerRows — сколько строк device_peers у канала сервера.
func rotationPeerRows(t *testing.T, s *Sub, slot string) int {
	t.Helper()
	var n int
	if err := s.a.db.QueryRow("SELECT COUNT(*) FROM device_peers WHERE server_id = ? AND slot = ?",
		rotationStructuralServer, slot).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// rotationFirstStructuralCycle — sen0 → sen1 с handshake: возвращает run и время.
func rotationFirstStructuralCycle(t *testing.T, s *Sub, fake *fakeRotationCtrl, sc *RotationScheduler, start time.Time) *RotationRun {
	t.Helper()
	_, run, err := sc.Start(start, rotationStructuralServer)
	if err != nil {
		t.Fatal(err)
	}
	for id := int64(1); id <= 5; id++ {
		fake.setPeer("sen1", rotationPub(id), start.Unix()+300)
	}
	if err := rotationPass(s, run.ID, start); err != nil {
		t.Fatal(err)
	}
	if got := rotationRunState(t, s, run.ID); got.State != rotationRunDone || got.Result != runOK {
		t.Fatalf("первый цикл: %+v", got)
	}
	return run
}

// Второй цикл sen1 → sen0: draining-пиры sen0 с истёкшим сроком снимаются, канал
// получает новый ключ, пиры создаются заново всем устройствам, конфиг снова на sen0.
func TestRotationStructuralRecycleRotatesKey(t *testing.T) {
	_, s, fake := newRotationStructuralFixture(t, true)
	sc := rotationTestScheduler(s)
	start := nowFn()
	rotationFirstStructuralCycle(t, s, fake, sc, start)

	oldKey := fake.slot("sen0").pub
	// Срок дренажа sen0 истёк: старый канал можно убирать.
	mustExec(t, s.a.db, "UPDATE device_peers SET drain_until = ? WHERE server_id = ? AND slot = 'sen0'",
		start.Unix()-3600, rotationStructuralServer)

	second := start.Add(time.Minute)
	preview, run2, err := sc.Start(second, rotationStructuralServer)
	if err != nil {
		t.Fatalf("второй цикл: %v", err)
	}
	if preview.TargetSlot != "sen0" || run2.TargetSlot != "sen0" {
		t.Fatalf("target второго цикла: preview=%q run=%q", preview.TargetSlot, run2.TargetSlot)
	}
	if got := fake.slot("sen0").pub; got == oldKey {
		t.Fatalf("ключ sen0 не сменился: %q", got)
	}
	if got := fake.peerCount("sen0"); got != 5 {
		t.Fatalf("пиров на sen0 после уборки: %d, ожидали 5", got)
	}
	if got := rotationPeerRows(t, s, "sen0"); got != 5 {
		t.Fatalf("строк device_peers sen0: %d, ожидали 5 (старые удалены)", got)
	}
	for id := int64(1); id <= 5; id++ {
		p := s.devicePeer(id, rotationStructuralServer, "sen0")
		if p == nil || p.State != peerActive || p.PeerPub.String != rotationPub(id) {
			t.Fatalf("пир %d на sen0: %+v", id, p)
		}
	}

	for id := int64(1); id <= 5; id++ {
		fake.setPeer("sen0", rotationPub(id), second.Unix()+300)
	}
	if err := rotationPass(s, run2.ID, second); err != nil {
		t.Fatal(err)
	}
	if got := rotationRunState(t, s, run2.ID); got.State != rotationRunDone || got.Result != runOK {
		t.Fatalf("второй цикл: %+v", got)
	}
	if got := s.activeSlot(rotationStructuralServer); got != "sen0" {
		t.Fatalf("после второго цикла активен %s", got)
	}
	for id := int64(1); id <= 5; id++ {
		if ep := rotationStructuralServers(t, s, id)[rotationStructuralServer]; ep != "203.0.113.8:8443" {
			t.Fatalf("устройство %d: endpoint %q, ожидали точку входа sen0", id, ep)
		}
	}
}

// Пока draining-пиры sen0 ещё нужны офлайн-устройствам, уборка запрещена: запуск
// отклоняется (окончательная ошибка), старые пиры и ключ не меняются.
func TestRotationStructuralRecycleBlockedWhileDraining(t *testing.T) {
	_, s, fake := newRotationStructuralFixture(t, true)
	sc := rotationTestScheduler(s)
	start := nowFn()
	rotationFirstStructuralCycle(t, s, fake, sc, start)

	oldKey := fake.slot("sen0").pub
	oldRows := rotationPeerRows(t, s, "sen0")
	if oldRows != 5 {
		t.Fatalf("draining-строк sen0: %d", oldRows)
	}

	_, _, err := sc.Start(start.Add(time.Minute), rotationStructuralServer)
	if err == nil {
		t.Fatal("второй цикл начался при незавершённом дренаже sen0")
	}
	if !errors.Is(err, errRotationPermanent) {
		t.Fatalf("ошибка уборки не окончательная: %v", err)
	}
	if got := fake.slot("sen0").pub; got != oldKey {
		t.Fatalf("ключ sen0 сменился до истечения дренажа: %q → %q", oldKey, got)
	}
	if got := fake.peerCount("sen0"); got != 5 {
		t.Fatalf("пиры sen0 удалены до истечения дренажа: %d", got)
	}
	if got := rotationPeerRows(t, s, "sen0"); got != oldRows {
		t.Fatalf("строки sen0 удалены до истечения дренажа: %d → %d", oldRows, got)
	}
	if runs, err := s.listServerRuns(rotationStructuralServer, 0); err != nil || len(runs) != 1 {
		t.Fatalf("запуск создан при отказе: %+v (%v)", runs, err)
	}
}

// HTTP: rollback до switch — 409, после switch — 202 и возврат на sen0.
func TestRotationRollbackAPI(t *testing.T) {
	a, s, _ := newRotationStructuralFixture(t, true)
	app := a.routes()
	tok := a.sign()
	sc := rotationTestScheduler(s)
	start := nowFn()

	if _, run, err := sc.Start(start, rotationStructuralServer); err != nil || run == nil {
		t.Fatalf("старт: %v", err)
	} else if code, out, _ := migrationHTTP(t, app, "POST", fmt.Sprintf("/ui/rotation/runs/%d/rollback", run.ID), tok, ""); code != 409 {
		t.Fatalf("rollback до switch: %d %v", code, out)
	}
	run, err := s.activeRunForServer(rotationStructuralServer)
	if err != nil || run == nil {
		t.Fatalf("активный запуск: %+v (%v)", run, err)
	}
	if err := rotationPass(s, run.ID, start); err != nil {
		t.Fatal(err)
	}
	code, out, _ := migrationHTTP(t, app, "POST", fmt.Sprintf("/ui/rotation/runs/%d/rollback", run.ID), tok, "")
	if code != 202 {
		t.Fatalf("rollback: %d %v", code, out)
	}
	if field(out, "run", "target_slot") != "sen1" {
		t.Fatalf("run.target_slot в ответе: %v", field(out, "run", "target_slot"))
	}
	if got := s.activeSlot(rotationStructuralServer); got != "sen0" {
		t.Fatalf("после rollback активен %s", got)
	}
}
