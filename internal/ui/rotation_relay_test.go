package ui

// Ротация релея: переключение опубликованной точки входа SEN-канала на другой
// online-релей (своя привязка или наследование одной привязки старого релея).
// Старый релей остаётся draining 24 часа, активные пиры канала переводятся на новую
// точку, vpn:// / awg1 не трогаются.

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/maeneko/forgetting/internal/rotation"
)

// rotationTestRelayBinds заводит релей с заданными привязками и считает его online.
func rotationTestRelayBinds(t *testing.T, a *App, id int64, name, host string, binds []relayBind) {
	t.Helper()
	mustExec(t, a.db, `INSERT INTO nodes (id, name, pub, created_at, version, role, public_host)
        VALUES (?, ?, ?, 1, '0.6.3', 'relay', ?)`, id, name, "RELAYPUB"+itoa(id), host)
	for i, b := range binds {
		slot := b.Slot
		if slot == "" {
			slot = slotDefault
		}
		mustExec(t, a.db, `INSERT INTO relay_binds (relay_id, idx, kind, server_id, listen, slot, target_host, target_port)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, id, i, b.Kind, b.ServerID, b.Listen, slot, b.TargetHost, b.TargetPort)
	}
	a.nodes.mu.Lock()
	a.nodes.conns[id] = &nodeConn{}
	if a.nodes.relaySend == nil {
		a.nodes.relaySend = func(int64, string, string) error { return nil }
	}
	a.nodes.mu.Unlock()
}

// rotationTestRelay заводит релей с одной vpn-привязкой и считает его online.
func rotationTestRelay(t *testing.T, a *App, id int64, name, host string, bindServer int64, bindSlot string, listen int) {
	t.Helper()
	rotationTestRelayBinds(t, a, id, name, host, []relayBind{{
		Kind: "vpn", ServerID: sql.NullInt64{Int64: bindServer, Valid: true}, Listen: listen, Slot: bindSlot,
	}})
}

func rotationTPBind(listen int) relayBind {
	return relayBind{
		Kind: "vpn", ServerID: sql.NullInt64{Int64: rotationApplyServer, Valid: true},
		Listen: listen, Slot: "sen1",
	}
}

func rotationExternalBind(listen int, host string, port int) relayBind {
	return relayBind{
		Kind: "vpn", Listen: listen, Slot: slotDefault,
		TargetHost: sql.NullString{String: host, Valid: true},
		TargetPort: sql.NullInt64{Int64: int64(port), Valid: true},
	}
}

func rotationTestEntrypointAdd(t *testing.T, s *Sub, e *entrypointRow) int64 {
	t.Helper()
	if e.ServerID == 0 {
		e.ServerID = rotationApplyServer
	}
	if e.Slot == "" {
		e.Slot = "sen1"
	}
	if e.State == "" {
		e.State = entrypointPublished
	}
	if err := s.saveEntrypoint(e); err != nil {
		t.Fatal(err)
	}
	return e.ID
}

func rotationTestRelayEntrypoint(t *testing.T, s *Sub, relayID int64, label, host string, port int64) int64 {
	t.Helper()
	return rotationTestEntrypointAdd(t, s, &entrypointRow{
		Slot: "sen1", Kind: "relay",
		RelayID: sql.NullInt64{Int64: relayID, Valid: true}, Label: label,
		Host: host, Port: port, State: entrypointPublished,
	})
}

func rotationPeerEntrypoint(t *testing.T, s *Sub, deviceID int64) sql.NullInt64 {
	t.Helper()
	var ep sql.NullInt64
	if err := s.a.db.QueryRow(`SELECT entrypoint_id FROM device_peers
        WHERE device_id = ? AND server_id = ? AND slot = 'sen1'`, deviceID, rotationApplyServer).Scan(&ep); err != nil {
		t.Fatal(err)
	}
	return ep
}

// rotationPublishedEntrypoint — опубликованная точка входа канала (первая по id).
func rotationTestPublishedEp(t *testing.T, s *Sub, slot string) *entrypointRow {
	t.Helper()
	for _, e := range s.entrypoints(rotationApplyServer) {
		if e.Slot == slot && e.State == entrypointPublished {
			return e
		}
	}
	return nil
}

func rotationEntrypointsForRelay(t *testing.T, s *Sub, relayID int64, slot string) []*entrypointRow {
	t.Helper()
	var out []*entrypointRow
	for _, e := range s.entrypoints(rotationApplyServer) {
		if e.Slot == slot && e.Kind == "relay" && e.RelayID.Valid && e.RelayID.Int64 == relayID {
			out = append(out, e)
		}
	}
	return out
}

type relaySendCall struct {
	ID       int64
	UDP, TCP string
}

type relaySendCapture struct {
	mu    sync.Mutex
	calls []relaySendCall
}

func rotationCaptureRelaySends(a *App) *relaySendCapture {
	c := &relaySendCapture{}
	a.nodes.mu.Lock()
	a.nodes.relaySend = func(id int64, udp, tcp string) error {
		c.mu.Lock()
		c.calls = append(c.calls, relaySendCall{ID: id, UDP: udp, TCP: tcp})
		c.mu.Unlock()
		return nil
	}
	a.nodes.mu.Unlock()
	return c
}

func (c *relaySendCapture) reset() {
	c.mu.Lock()
	c.calls = nil
	c.mu.Unlock()
}

func (c *relaySendCapture) forID(id int64) []relaySendCall {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []relaySendCall
	for _, call := range c.calls {
		if call.ID == id {
			out = append(out, call)
		}
	}
	return out
}

func TestRotationRelayApplySwitchesAndCycles(t *testing.T) {
	a, s, _ := newRotationApplyFixture(t)
	applier := NewRotationApplier(s)
	t0 := time.Unix(2_000_000_000, 0)
	applier.clock = func() time.Time { return t0 }
	ctx := context.Background()

	oldID := rotationTestRelayEntrypoint(t, s, 101, "Релей A", "198.51.100.20", 51821)
	rotationTestRelay(t, a, 101, "Релей A", "198.51.100.20", rotationApplyServer, "sen1", 51821)
	rotationTestRelay(t, a, 102, "Релей B", "198.51.100.21", rotationApplyServer, "sen1", 51822)

	// Неподходящие: выключен, ошибка маршрута, без public_host.
	rotationTestRelay(t, a, 103, "Выкл", "198.51.100.22", rotationApplyServer, "sen1", 51823)
	a.nodes.mu.Lock()
	delete(a.nodes.conns, 103)
	a.nodes.mu.Unlock()
	rotationTestRelay(t, a, 106, "Петля", "198.51.100.26", rotationApplyServer, "sen1", 51826)
	a.nodes.mu.Lock()
	a.nodes.state[106] = &nodeState{routeError: "петля"}
	a.nodes.mu.Unlock()
	rotationTestRelay(t, a, 107, "Без адреса", "", rotationApplyServer, "sen1", 51827)

	if err := applier.ApplyRelay(ctx, rotationApplyServer, "sen1", []int64{1}, nil); err != nil {
		t.Fatalf("ApplyRelay: %v", err)
	}
	eps := s.entrypoints(rotationApplyServer)
	var published *entrypointRow
	var old *entrypointRow
	for _, e := range eps {
		if e.State == entrypointPublished {
			published = e
		}
		if e.ID == oldID {
			old = e
		}
	}
	if published == nil || published.RelayID.Int64 != 102 || published.Host != "198.51.100.21" || published.Port != 51822 {
		t.Fatalf("опубликованная точка после ротации: %+v", published)
	}
	if old == nil || old.State != entrypointDraining || !old.DrainUntil.Valid || old.DrainUntil.Int64 != t0.Unix()+relayDrainSeconds {
		t.Fatalf("старая точка не draining 24ч: %+v", old)
	}
	// Свои привязки не дублируются и не наследуются.
	if binds := a.nodes.bindsOf(102); len(binds) != 1 || binds[0].Listen != 51822 {
		t.Fatalf("binds B изменились: %+v", binds)
	}
	if binds := a.nodes.bindsOf(101); len(binds) != 1 || binds[0].Listen != 51821 {
		t.Fatalf("binds A во время draining: %+v", binds)
	}
	// Все активные пиры канала, включая вне когорты (devices=[1]), переведены на новый релей.
	for id := int64(1); id <= 5; id++ {
		if ep := rotationPeerEntrypoint(t, s, id); !ep.Valid || ep.Int64 != published.ID {
			t.Fatalf("устройство %d: entrypoint_id=%+v, ожидали #%d", id, ep, published.ID)
		}
	}
	if got := rotationConfigEndpoint(t, s, 1); got != "198.51.100.21:51822" {
		t.Fatalf("endpoint в конфиге = %q", got)
	}

	// Следующая ротация возвращается на A: старый published уходит в draining.
	t1 := t0.Add(time.Hour)
	applier.clock = func() time.Time { return t1 }
	if err := applier.ApplyRelay(ctx, rotationApplyServer, "sen1", []int64{1}, nil); err != nil {
		t.Fatalf("ApplyRelay обратно: %v", err)
	}
	if got := rotationEntrypointsForRelay(t, s, 101, "sen1"); len(got) != 1 || got[0].ID != oldID ||
		got[0].State != entrypointPublished || got[0].DrainUntil.Valid {
		t.Fatalf("точка A не опубликована снова: %+v", got)
	}
	if got := rotationEntrypointsForRelay(t, s, 102, "sen1"); len(got) != 1 ||
		got[0].State != entrypointDraining || !got[0].DrainUntil.Valid ||
		got[0].DrainUntil.Int64 != t1.Unix()+relayDrainSeconds {
		t.Fatalf("точка B не выведена в draining 24ч: %+v", got)
	}
	if got := rotationConfigEndpoint(t, s, 1); got != "198.51.100.20:51821" {
		t.Fatalf("endpoint после возврата = %q", got)
	}
}

func TestRotationRelayInheritsSingleBindFromSource(t *testing.T) {
	a, s, fake := newRotationApplyFixture(t)
	applier := NewRotationApplier(s)
	t0 := time.Unix(2_000_000_100, 0)
	applier.clock = func() time.Time { return t0 }
	ctx := context.Background()

	oldID := rotationTestEntrypointAdd(t, s, &entrypointRow{
		Slot: "sen1", Kind: "relay",
		RelayID: sql.NullInt64{Int64: 101, Valid: true}, Label: "Старая точка", Provider: "Мой провайдер",
		Host: "198.51.100.20", Port: 51821, State: entrypointPublished,
	})
	// У A три привязки: канал sen1, другой канал awg1 и внешняя цель.
	rotationTestRelayBinds(t, a, 101, "Релей A", "198.51.100.20", []relayBind{
		rotationTPBind(51821),
		{Kind: "vpn", ServerID: sql.NullInt64{Int64: rotationApplyServer, Valid: true}, Listen: 51830, Slot: "awg1"},
		rotationExternalBind(51840, "203.0.113.5", 53),
	})
	// B без своих привязок — наследует только одну привязку канала у A.
	rotationTestRelayBinds(t, a, 102, "Релей B", "198.51.100.21", nil)

	if err := applier.ApplyRelay(ctx, rotationApplyServer, "sen1", []int64{1}, nil); err != nil {
		t.Fatalf("ApplyRelay: %v", err)
	}
	ep := rotationTestPublishedEp(t, s, "sen1")
	if ep == nil || ep.RelayID.Int64 != 102 || ep.Host != "198.51.100.21" || ep.Port != 51821 {
		t.Fatalf("новая опубликованная точка: %+v", ep)
	}
	if ep.Label != "Старая точка" || ep.Provider != "Мой провайдер" {
		t.Fatalf("label/provider не унаследованы от источника: %+v", ep)
	}
	gotB := a.nodes.bindsOf(102)
	if len(gotB) != 1 {
		t.Fatalf("B должен получить ровно одну привязку: %+v", gotB)
	}
	b := gotB[0]
	if b.Kind != "vpn" || !b.ServerID.Valid || b.ServerID.Int64 != rotationApplyServer ||
		b.Slot != "sen1" || b.Listen != 51821 || b.TargetHost.Valid || b.TargetPort.Valid {
		t.Fatalf("унаследованная привязка B: %+v", b)
	}
	// Старый релей сохраняет все три привязки, пока draining.
	gotA := a.nodes.bindsOf(101)
	if len(gotA) != 3 {
		t.Fatalf("A потерял свои привязки: %+v", gotA)
	}
	for _, want := range []int{51821, 51830, 51840} {
		if !slices.ContainsFunc(gotA, func(x relayBind) bool { return x.Listen == want }) {
			t.Errorf("у A пропала привязка listen=%d: %+v", want, gotA)
		}
	}
	var old *entrypointRow
	for _, e := range s.entrypoints(rotationApplyServer) {
		if e.ID == oldID {
			old = e
		}
	}
	if old == nil || old.State != entrypointDraining || !old.DrainUntil.Valid ||
		old.DrainUntil.Int64 != t0.Unix()+relayDrainSeconds {
		t.Fatalf("точка A не draining 24ч: %+v", old)
	}
	if len(fake.clientEP) != 0 {
		t.Fatalf("relay не должен трогать vpn:// endpoint: %v", fake.clientEP)
	}
}

func TestRotationRelayInheritNextFreePort(t *testing.T) {
	a, s, _ := newRotationApplyFixture(t)
	rotationTestRelayEntrypoint(t, s, 101, "A", "198.51.100.20", 51821)
	rotationTestRelayBinds(t, a, 101, "Релей A", "198.51.100.20", []relayBind{rotationTPBind(51821)})
	// У B порт 51821 уже занят собственной привязкой другого канала — берётся 51822.
	rotationTestRelayBinds(t, a, 102, "Релей B", "198.51.100.21", []relayBind{
		{Kind: "vpn", ServerID: sql.NullInt64{Int64: rotationApplyServer, Valid: true}, Listen: 51821, Slot: "awg1"},
	})
	if err := NewRotationApplier(s).ApplyRelay(context.Background(), rotationApplyServer, "sen1", []int64{1}, nil); err != nil {
		t.Fatalf("ApplyRelay: %v", err)
	}
	binds := a.nodes.bindsOf(102)
	if len(binds) != 2 {
		t.Fatalf("binds B: %+v", binds)
	}
	if binds[0].Slot != "awg1" || binds[0].Listen != 51821 {
		t.Fatalf("собственная привязка B должна остаться первой: %+v", binds[0])
	}
	last := binds[1]
	if last.Slot != "sen1" || last.Listen != 51822 || !last.ServerID.Valid || last.ServerID.Int64 != rotationApplyServer {
		t.Fatalf("унаследованная привязка с занятым портом: %+v", last)
	}
	ep := rotationTestPublishedEp(t, s, "sen1")
	if ep == nil || ep.Port != 51822 {
		t.Fatalf("entrypoint должен получить фактический порт 51822: %+v", ep)
	}
}

func TestRotationRelayInheritExternalTargetCopied(t *testing.T) {
	a, s, _ := newRotationApplyFixture(t)
	rotationTestRelayEntrypoint(t, s, 101, "A", "198.51.100.20", 51821)
	rotationTestRelayBinds(t, a, 101, "Релей A", "198.51.100.20", []relayBind{{
		Kind: "vpn", ServerID: sql.NullInt64{Int64: rotationApplyServer, Valid: true},
		Slot: "sen1", Listen: 51821,
		TargetHost: sql.NullString{String: "203.0.113.5", Valid: true},
		TargetPort: sql.NullInt64{Int64: 53, Valid: true},
	}})
	rotationTestRelayBinds(t, a, 102, "Релей B", "198.51.100.21", nil)
	if err := NewRotationApplier(s).ApplyRelay(context.Background(), rotationApplyServer, "sen1", []int64{1}, nil); err != nil {
		t.Fatalf("ApplyRelay: %v", err)
	}
	binds := a.nodes.bindsOf(102)
	if len(binds) != 1 {
		t.Fatalf("binds B: %+v", binds)
	}
	b := binds[0]
	if !b.TargetHost.Valid || b.TargetHost.String != "203.0.113.5" ||
		!b.TargetPort.Valid || b.TargetPort.Int64 != 53 {
		t.Fatalf("внешняя цель не скопирована как есть: %+v", b)
	}
	if b.Listen != 51821 || b.Slot != "sen1" {
		t.Fatalf("listen/slot унаследованной привязки: %+v", b)
	}
	ep := rotationTestPublishedEp(t, s, "sen1")
	if ep == nil || ep.Host != "198.51.100.21" || ep.Port != 51821 {
		t.Fatalf("entrypoint: %+v", ep)
	}
}

func TestRotationRelayInheritRejectsLoopAndLimit(t *testing.T) {
	t.Run("self-loop", func(t *testing.T) {
		a, s, _ := newRotationApplyFixture(t)
		rotationTestRelayEntrypoint(t, s, 101, "A", "198.51.100.20", 51822)
		rotationTestRelayBinds(t, a, 101, "Релей A", "198.51.100.20", []relayBind{
			rotationExternalBind(51822, "198.51.100.21", 51822),
		})
		rotationTestRelayBinds(t, a, 102, "Релей B", "198.51.100.21", nil)
		if cands := rotationRelayCandidates(s, rotationApplyServer, "sen1", nil); len(cands) != 0 {
			t.Fatalf("self-loop кандидат не отсеян: %+v", cands)
		}
		err := NewRotationApplier(s).ApplyRelay(context.Background(), rotationApplyServer, "sen1", []int64{1}, nil)
		if !errors.Is(err, errRotationPermanent) ||
			!strings.Contains(err.Error(), "нет другого доступного релея для сервера #1") {
			t.Fatalf("ожидали permanent без кандидата, получили %v", err)
		}
	})

	t.Run("лимит 8 привязок", func(t *testing.T) {
		a, s, _ := newRotationApplyFixture(t)
		rotationTestRelayEntrypoint(t, s, 101, "A", "198.51.100.20", 51821)
		rotationTestRelayBinds(t, a, 101, "Релей A", "198.51.100.20", []relayBind{rotationTPBind(51821)})

		var binds7, binds8 []relayBind
		for i := 0; i < 7; i++ {
			binds7 = append(binds7, rotationExternalBind(52000+i, "203.0.113.10", 1000+i))
		}
		for i := 0; i < 8; i++ {
			binds8 = append(binds8, rotationExternalBind(52100+i, "203.0.113.11", 2000+i))
		}
		rotationTestRelayBinds(t, a, 102, "Релей B", "198.51.100.21", binds7)
		rotationTestRelayBinds(t, a, 103, "Релей C", "198.51.100.22", binds8)

		cands := rotationRelayCandidates(s, rotationApplyServer, "sen1", nil)
		if len(cands) != 1 || cands[0].RelayID != 102 || !cands[0].Inherited {
			t.Fatalf("ожидали только B (7+1=8): %+v", cands)
		}
		if err := NewRotationApplier(s).ApplyRelay(context.Background(), rotationApplyServer, "sen1", []int64{1}, nil); err != nil {
			t.Fatalf("ApplyRelay: %v", err)
		}
		got := a.nodes.bindsOf(102)
		if len(got) != 8 || got[7].Slot != "sen1" || got[7].Listen != 51821 {
			t.Fatalf("binds B после наследования: %+v", got)
		}
		if len(a.nodes.bindsOf(103)) != 8 {
			t.Fatalf("C не должен был измениться: %+v", a.nodes.bindsOf(103))
		}
	})
}

func TestRotationRelayFiltersCandidates(t *testing.T) {
	a, s, _ := newRotationApplyFixture(t)
	applier := NewRotationApplier(s)
	t0 := time.Unix(2_000_000_200, 0)
	applier.clock = func() time.Time { return t0 }

	// Прямая published-точка — наследовать нечего, подходят только релеи со своей привязкой.
	directID := rotationTestEntrypointAdd(t, s, &entrypointRow{
		Slot: "sen1", Kind: "udp", Host: "198.51.100.20", Port: 51821, State: entrypointPublished,
	})
	rotationTestRelay(t, a, 110, "Подходит", "198.51.100.30", rotationApplyServer, "sen1", 51830)
	rotationTestRelay(t, a, 111, "Чужой канал", "198.51.100.31", rotationApplyServer, "awg1", 51831)
	rotationTestRelay(t, a, 112, "Чужой сервер", "198.51.100.32", 2, "sen1", 51832)
	rotationTestRelay(t, a, 113, "Выкл", "198.51.100.33", rotationApplyServer, "sen1", 51833)
	a.nodes.mu.Lock()
	delete(a.nodes.conns, 113)
	a.nodes.mu.Unlock()
	rotationTestRelay(t, a, 114, "Ошибка", "198.51.100.34", rotationApplyServer, "sen1", 51834)
	a.nodes.mu.Lock()
	a.nodes.state[114] = &nodeState{routeError: "петля"}
	a.nodes.mu.Unlock()
	rotationTestRelay(t, a, 115, "Без адреса", "", rotationApplyServer, "sen1", 51835)

	cands := rotationRelayCandidates(s, rotationApplyServer, "sen1", nil)
	if len(cands) != 1 || cands[0].RelayID != 110 {
		t.Fatalf("кандидаты: %+v", cands)
	}
	if got := rotationRelayCandidates(s, rotationApplyServer, "sen1", []int64{111}); len(got) != 0 {
		t.Fatalf("цель 111 не должна подходить: %+v", got)
	}
	if err := applier.ApplyRelay(context.Background(), rotationApplyServer, "sen1", []int64{1}, []int64{110}); err != nil {
		t.Fatalf("ApplyRelay: %v", err)
	}
	ep := rotationTestPublishedEp(t, s, "sen1")
	if ep == nil || ep.RelayID.Int64 != 110 || ep.Host != "198.51.100.30" || ep.Port != 51830 {
		t.Fatalf("опубликованная точка: %+v", ep)
	}
	for _, e := range s.entrypoints(rotationApplyServer) {
		if e.ID == directID && (e.State != entrypointDraining || !e.DrainUntil.Valid ||
			e.DrainUntil.Int64 != t0.Unix()+relayDrainSeconds) {
			t.Fatalf("прямая точка-источник не draining 24ч: %+v", e)
		}
	}
}

func TestRotationRelayPreviewBlocksWithoutCandidate(t *testing.T) {
	a, s, _ := newRotationApplyFixture(t)
	rotationTestRelayEntrypoint(t, s, 101, "Релей A", "198.51.100.20", 51821)
	rotationTestRelay(t, a, 101, "Релей A", "198.51.100.20", rotationApplyServer, "sen1", 51821)
	rotationSetComponents(t, s, []rotation.Component{rotation.CompRelay})

	sc := rotationTestScheduler(s)
	prev, err := sc.Preview(nowFn(), rotationApplyServer)
	if err != nil {
		t.Fatal(err)
	}
	if len(prev.Blocked) == 0 || prev.Blocked[0].Component != rotation.CompRelay {
		t.Fatalf("ожидали блокировку relay: %+v", prev.Blocked)
	}
	reason := prev.Blocked[0].Reason
	if !strings.Contains(reason, "relay: нет другого доступного релея для сервера #1 (канал sen1)") ||
		strings.Contains(reason, "vpn-привязкой") {
		t.Fatalf("новый текст блокировки relay: %q", reason)
	}
	if _, _, err := sc.Start(nowFn(), rotationApplyServer); err == nil {
		t.Fatal("запуск без второго релея должен быть отклонён")
	}
}

func TestRotationRelayAwg1UnsupportedAndNoCtrl(t *testing.T) {
	a, s, fake := newRotationApplyFixture(t)
	mustExec(t, a.db, "UPDATE server_state SET active_slot = 'awg1' WHERE server_id = ?", rotationApplyServer)
	curID := rotationTestRelayEntrypoint(t, s, 101, "Релей A", "198.51.100.20", 51821)
	mustExec(t, a.db, "UPDATE entrypoints SET slot = 'awg1' WHERE id = ?", curID)
	rotationTestRelay(t, a, 101, "Релей A", "198.51.100.20", rotationApplyServer, "awg1", 51821)
	rotationTestRelay(t, a, 102, "Релей B", "198.51.100.21", rotationApplyServer, "awg1", 51822)
	rotationSetComponents(t, s, []rotation.Component{rotation.CompRelay})

	sc := rotationTestScheduler(s)
	prev, err := sc.Preview(nowFn(), rotationApplyServer)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(prev.Supported, rotation.CompRelay) {
		t.Fatalf("relay указан поддерживаемым на awg1: %v", prev.Supported)
	}
	if !slices.Contains(prev.Unsupported, rotation.CompRelay) {
		t.Fatalf("relay не указан неподдерживаемым на awg1: %v", prev.Unsupported)
	}
	if len(prev.Blocked) == 0 || prev.Blocked[0].Component != rotation.CompRelay {
		t.Fatalf("ожидали блокировку relay на awg1: %+v", prev.Blocked)
	}
	var unsup *UnsupportedComponentsError
	if !errors.As(prev.Blocked[0].Cause, &unsup) {
		t.Fatalf("причина не UnsupportedComponentsError: %+v", prev.Blocked[0].Cause)
	}
	if !strings.Contains(prev.Blocked[0].Reason, "awg1") || !strings.Contains(prev.Blocked[0].Reason, "SEN") {
		t.Fatalf("причина блокировки relay на awg1: %q", prev.Blocked[0].Reason)
	}
	if _, _, err := sc.Start(nowFn(), rotationApplyServer); !errors.As(err, &unsup) {
		t.Fatalf("Start на awg1 с relay: %v", err)
	}

	// Ручной HTTP Start на awg1 с relay — 409 с понятным текстом, запуск не создан.
	code, out := rotationCall(t, a.routes(), "POST", "/ui/rotation/start", a.sign(), `{"server_id":1}`)
	if code != 409 {
		t.Fatalf("POST /ui/rotation/start на awg1: %d %v", code, out)
	}
	if msg := msgOf(out); !strings.Contains(msg, "awg1") || !strings.Contains(msg, "relay") {
		t.Fatalf("сообщение блокировки: %q", msg)
	}
	if runs, _ := s.listServerRuns(rotationApplyServer, 0); len(runs) != 0 {
		t.Fatalf("запуск создан несмотря на блокировку: %+v", runs)
	}

	// Прямой вызов бэкенда на awg1 тоже отказ, ctrl/vpn:// не вызывается.
	err = NewRotationApplier(s).ApplyRelay(context.Background(), rotationApplyServer, "awg1", []int64{1}, nil)
	if !errors.Is(err, errRotationPermanent) {
		t.Fatalf("ApplyRelay awg1: %v, ожидали permanent", err)
	}
	if !strings.Contains(err.Error(), "awg1") || !strings.Contains(err.Error(), "SEN") {
		t.Fatalf("текст ошибки ApplyRelay awg1: %v", err)
	}
	if len(fake.clientEP) != 0 {
		t.Fatalf("CLIENT_ENDPOINT не должен вызываться: %v", fake.clientEP)
	}
	if got := rotationTestPublishedEp(t, s, "awg1"); got == nil || got.ID != curID {
		t.Fatalf("опубликованная точка awg1 изменилась: %+v", got)
	}
	if got := rotationEntrypointsForRelay(t, s, 102, "awg1"); len(got) != 0 {
		t.Fatalf("для B создана точка на awg1: %+v", got)
	}
}

func TestRotationWorkerRelaySwitchesAndConfirms(t *testing.T) {
	a, s, fake := newRotationApplyFixture(t)
	rotationTestRelayEntrypoint(t, s, 101, "Релей A", "198.51.100.20", 51821)
	rotationTestRelay(t, a, 101, "Релей A", "198.51.100.20", rotationApplyServer, "sen1", 51821)
	rotationTestRelay(t, a, 102, "Релей B", "198.51.100.21", rotationApplyServer, "sen1", 51822)
	rotationSetComponents(t, s, []rotation.Component{rotation.CompRelay})
	handshake := nowFn().Unix() + 300
	for id := int64(1); id <= 5; id++ {
		fake.setPeer("sen1", "PUB"+string(rune('0'+id)), handshake)
	}

	sc := rotationTestScheduler(s)
	start := nowFn()
	if _, run, err := sc.Start(start, rotationApplyServer); err != nil {
		t.Fatalf("Start: %v", err)
	} else {
		if err := rotationPass(s, run.ID, start); err != nil {
			t.Fatalf("rotationPass: %v", err)
		}
		got := rotationRunState(t, s, run.ID)
		if got.State != rotationRunDone || got.Result != runOK {
			t.Fatalf("запуск relay: %+v", got)
		}
		notes := rotationNotes(got)
		if !slices.ContainsFunc(notes, func(n string) bool { return len(n) >= 5 && n[:5] == "relay" }) {
			t.Fatalf("в notes нет relay: %v", notes)
		}
		for _, d := range rotationDevicesOf(t, s, run.ID) {
			if d.State != runDeviceConfirmed {
				t.Errorf("устройство %d: %s, ожидали confirmed", d.DeviceID, d.State)
			}
		}
	}
	if got := rotationConfigEndpoint(t, s, 1); got != "198.51.100.21:51822" {
		t.Fatalf("endpoint после рабочего прохода = %q", got)
	}
}

// Релей требует подтверждения рукопожатием устройств когорты, как endpoint:
// без handshake запуск остаётся running с applied-устройствами, а после handshake
// (в том числе вместе с i1) завершается ok.
func TestRotationWorkerRelayRequiresHandshake(t *testing.T) {
	a, s, fake := newRotationApplyFixture(t)
	rotationTestRelayEntrypoint(t, s, 101, "Релей A", "198.51.100.20", 51821)
	rotationTestRelay(t, a, 101, "Релей A", "198.51.100.20", rotationApplyServer, "sen1", 51821)
	rotationTestRelay(t, a, 102, "Релей B", "198.51.100.21", rotationApplyServer, "sen1", 51822)
	rotationSetComponents(t, s, []rotation.Component{rotation.CompI1, rotation.CompRelay})

	sc := rotationTestScheduler(s)
	start := nowFn()
	_, run, err := sc.Start(start, rotationApplyServer)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := rotationPass(s, run.ID, start); err != nil {
		t.Fatalf("rotationPass: %v", err)
	}
	got := rotationRunState(t, s, run.ID)
	if got.State != rotationRunRunning || got.Result != "" {
		t.Fatalf("i1+relay без handshake завершился: %+v", got)
	}
	for _, d := range rotationDevicesOf(t, s, run.ID) {
		if d.State != runDeviceApplied {
			t.Errorf("устройство %d: %s, ожидали applied", d.DeviceID, d.State)
		}
	}
	if ep := rotationTestPublishedEp(t, s, "sen1"); ep == nil || ep.RelayID.Int64 != 102 {
		t.Fatalf("опубликован не релей B: %+v", ep)
	}

	handshake := start.Unix() + 300
	for id := int64(1); id <= 5; id++ {
		fake.setPeer("sen1", "PUB"+string(rune('0'+id)), handshake)
	}
	if err := rotationPass(s, run.ID, start.Add(time.Minute)); err != nil {
		t.Fatalf("rotationPass после handshake: %v", err)
	}
	got = rotationRunState(t, s, run.ID)
	if got.State != rotationRunDone || got.Result != runOK {
		t.Fatalf("i1+relay после handshake: %+v", got)
	}
	for _, d := range rotationDevicesOf(t, s, run.ID) {
		if d.State != runDeviceConfirmed {
			t.Errorf("устройство %d: %s, ожидали confirmed", d.DeviceID, d.State)
		}
	}
}

// Пауза до прохода: запуск не применяет ни i1, ни релей и остаётся paused.
func TestRotationWorkerPausedDoesNotApply(t *testing.T) {
	a, s, _ := newRotationApplyFixture(t)
	oldID := rotationTestRelayEntrypoint(t, s, 101, "Релей A", "198.51.100.20", 51821)
	rotationTestRelay(t, a, 101, "Релей A", "198.51.100.20", rotationApplyServer, "sen1", 51821)
	rotationTestRelay(t, a, 102, "Релей B", "198.51.100.21", rotationApplyServer, "sen1", 51822)
	rotationSetComponents(t, s, []rotation.Component{rotation.CompI1, rotation.CompRelay})

	sc := rotationTestScheduler(s)
	start := nowFn()
	_, run, err := sc.Start(start, rotationApplyServer)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := sc.Pause(run.ID); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	if err := rotationPass(s, run.ID, start); err != nil {
		t.Fatalf("rotationPass: %v", err)
	}
	if got := rotationRunState(t, s, run.ID); got.State != rotationRunPaused || got.Result != "" {
		t.Fatalf("paused-запуск изменился: %+v", got)
	}
	if ep := rotationTestPublishedEp(t, s, "sen1"); ep == nil || ep.ID != oldID || ep.RelayID.Int64 != 101 {
		t.Fatalf("опубликованная точка входа изменилась на паузе: %+v", ep)
	}
	for _, d := range rotationDevicesOf(t, s, run.ID) {
		if d.State != runDevicePending {
			t.Errorf("устройство %d применено на паузе: %s", d.DeviceID, d.State)
		}
	}
}

func TestRotationRelayTargetsFilter(t *testing.T) {
	a, s, _ := newRotationApplyFixture(t)
	applier := NewRotationApplier(s)
	ctx := context.Background()

	rotationTestRelayEntrypoint(t, s, 101, "Релей A", "198.51.100.20", 51821)
	rotationTestRelay(t, a, 101, "Релей A", "198.51.100.20", rotationApplyServer, "sen1", 51821)
	rotationTestRelay(t, a, 102, "Релей B", "198.51.100.21", rotationApplyServer, "sen1", 51822)
	rotationTestRelay(t, a, 103, "Релей C", "198.51.100.22", rotationApplyServer, "sen1", 51823)

	published := func() int64 {
		for _, e := range s.entrypoints(rotationApplyServer) {
			if e.State == entrypointPublished && e.RelayID.Valid {
				return e.RelayID.Int64
			}
		}
		return 0
	}

	// Выбран только C — переключаемся сразу на него, минуя B.
	if err := applier.ApplyRelay(ctx, rotationApplyServer, "sen1", []int64{1}, []int64{103}); err != nil {
		t.Fatalf("ApplyRelay targets [103]: %v", err)
	}
	if got := published(); got != 103 {
		t.Fatalf("published relay = %d, ожидали 103", got)
	}
	// C теперь текущий, других выбранных целей нет — следующий запуск блокируется.
	if err := applier.ApplyRelay(ctx, rotationApplyServer, "sen1", []int64{1}, []int64{103}); err == nil {
		t.Fatal("ожидали ошибку: выбранный релей уже опубликован")
	}
	// С целями [101, 102] от C идём по кругу на A (меньший id).
	if err := applier.ApplyRelay(ctx, rotationApplyServer, "sen1", []int64{1}, []int64{101, 102}); err != nil {
		t.Fatalf("ApplyRelay targets [101,102]: %v", err)
	}
	if got := published(); got != 101 {
		t.Fatalf("published relay = %d, ожидали 101", got)
	}
}

func TestRotationRelayInheritCycleRevivesBeforeTTL(t *testing.T) {
	a, s, _ := newRotationApplyFixture(t)
	applier := NewRotationApplier(s)
	t0 := time.Unix(2_000_000_300, 0)
	applier.clock = func() time.Time { return t0 }
	ctx := context.Background()

	oldID := rotationTestRelayEntrypoint(t, s, 101, "A", "198.51.100.20", 51821)
	rotationTestRelayBinds(t, a, 101, "Релей A", "198.51.100.20", []relayBind{rotationTPBind(51821)})
	rotationTestRelayBinds(t, a, 102, "Релей B", "198.51.100.21", nil)

	if err := applier.ApplyRelay(ctx, rotationApplyServer, "sen1", []int64{1}, nil); err != nil {
		t.Fatalf("A→B: %v", err)
	}
	if got := rotationTestPublishedEp(t, s, "sen1"); got == nil || got.RelayID.Int64 != 102 || got.Port != 51821 {
		t.Fatalf("после A→B опубликован не B: %+v", got)
	}
	if binds := a.nodes.bindsOf(102); len(binds) != 1 || binds[0].Listen != 51821 {
		t.Fatalf("B не унаследовал привязку A: %+v", binds)
	}
	if binds := a.nodes.bindsOf(101); len(binds) != 1 || binds[0].Listen != 51821 {
		t.Fatalf("A должен сохранить свою привязку до TTL: %+v", binds)
	}

	t1 := t0.Add(time.Hour)
	applier.clock = func() time.Time { return t1 }
	if err := applier.ApplyRelay(ctx, rotationApplyServer, "sen1", []int64{1}, nil); err != nil {
		t.Fatalf("B→A: %v", err)
	}
	epsA := rotationEntrypointsForRelay(t, s, 101, "sen1")
	if len(epsA) != 1 || epsA[0].ID != oldID || epsA[0].State != entrypointPublished || epsA[0].DrainUntil.Valid {
		t.Fatalf("точка A должна ожить без дублей: %+v", epsA)
	}
	if binds := a.nodes.bindsOf(101); len(binds) != 1 {
		t.Fatalf("у A должна остаться одна привязка: %+v", binds)
	}
	epsB := rotationEntrypointsForRelay(t, s, 102, "sen1")
	if len(epsB) != 1 || epsB[0].State != entrypointDraining || !epsB[0].DrainUntil.Valid ||
		epsB[0].DrainUntil.Int64 != t1.Unix()+relayDrainSeconds {
		t.Fatalf("точка B должна уйти в draining на 24ч: %+v", epsB)
	}

	// После старого дедлайна A (но до дедлайна B) sweep не трогает ожившую A.
	s.sweepRelayDrains(t0.Add(24 * time.Hour))
	if got := rotationEntrypointsForRelay(t, s, 101, "sen1"); len(got) != 1 || got[0].State != entrypointPublished {
		t.Fatalf("sweep тронул ожившую точку A: %+v", got)
	}
	if binds := a.nodes.bindsOf(101); len(binds) != 1 {
		t.Fatalf("sweep удалил привязку живой A: %+v", binds)
	}
	if got := rotationEntrypointsForRelay(t, s, 102, "sen1"); len(got) != 1 || got[0].State != entrypointDraining {
		t.Fatalf("B ещё рано ретирить: %+v", got)
	}

	// После дедлайна B — B retired, его привязка удалена, A не затронута.
	s.sweepRelayDrains(t1.Add(24*time.Hour + time.Second))
	if got := rotationEntrypointsForRelay(t, s, 102, "sen1"); len(got) != 1 || got[0].State != entrypointRetired {
		t.Fatalf("B не retired после TTL: %+v", got)
	}
	if binds := a.nodes.bindsOf(102); len(binds) != 0 {
		t.Fatalf("привязка B не удалена после TTL: %+v", binds)
	}
	if got := rotationEntrypointsForRelay(t, s, 101, "sen1"); len(got) != 1 || got[0].State != entrypointPublished {
		t.Fatalf("A изменилась после sweep B: %+v", got)
	}
	if binds := a.nodes.bindsOf(101); len(binds) != 1 {
		t.Fatalf("привязка A изменилась после sweep B: %+v", binds)
	}
}

func TestRotationRelaySweepAfterDrainTTL(t *testing.T) {
	a, s, _ := newRotationApplyFixture(t)
	applier := NewRotationApplier(s)
	t0 := time.Unix(2_000_000_400, 0)
	applier.clock = func() time.Time { return t0 }

	oldID := rotationTestRelayEntrypoint(t, s, 101, "A", "198.51.100.20", 51821)
	rotationTestRelayBinds(t, a, 101, "Релей A", "198.51.100.20", []relayBind{
		rotationTPBind(51821),
		rotationExternalBind(51840, "203.0.113.5", 53),
	})
	rotationTestRelay(t, a, 102, "Релей B", "198.51.100.21", rotationApplyServer, "sen1", 51822)
	capture := rotationCaptureRelaySends(a)

	if err := applier.ApplyRelay(context.Background(), rotationApplyServer, "sen1", []int64{1}, nil); err != nil {
		t.Fatalf("ApplyRelay: %v", err)
	}
	capture.reset()
	s.sweepRelayDrains(t0.Add(24 * time.Hour))

	var old *entrypointRow
	for _, e := range s.entrypoints(rotationApplyServer) {
		if e.ID == oldID {
			old = e
		}
	}
	if old == nil || old.State != entrypointRetired {
		t.Fatalf("точка A не retired после TTL: %+v", old)
	}
	if binds := a.nodes.bindsOf(101); len(binds) != 1 || binds[0].Listen != 51840 {
		t.Fatalf("должна остаться только другая привязка A: %+v", binds)
	}
	calls := capture.forID(101)
	if len(calls) == 0 {
		t.Fatal("старому релею не отправлены новые маршруты после удаления привязки")
	}
	last := calls[len(calls)-1]
	if !strings.Contains(last.UDP, "51840=203.0.113.5:53") || strings.Contains(last.UDP, "51821=") {
		t.Fatalf("маршруты старого релея: udp=%q tcp=%q", last.UDP, last.TCP)
	}
	if ep := rotationTestPublishedEp(t, s, "sen1"); ep == nil || ep.RelayID.Int64 != 102 {
		t.Fatalf("новая точка B не должна пострадать: %+v", ep)
	}
}

func TestRotationRelaySweepKeepsBindReferencedAndManualDrain(t *testing.T) {
	a, s, _ := newRotationApplyFixture(t)
	rotationTestRelayBinds(t, a, 101, "Релей A", "198.51.100.20", []relayBind{rotationTPBind(51821)})
	capture := rotationCaptureRelaySends(a)

	expired := time.Unix(2_000_000_500, 0)
	ep1 := rotationTestEntrypointAdd(t, s, &entrypointRow{
		Slot: "sen1", Kind: "relay", RelayID: sql.NullInt64{Int64: 101, Valid: true},
		Host: "198.51.100.20", Port: 51821, State: entrypointDraining,
		DrainUntil: sql.NullInt64{Int64: expired.Unix(), Valid: true},
	})
	ep2 := rotationTestEntrypointAdd(t, s, &entrypointRow{
		Slot: "sen1", Kind: "relay", RelayID: sql.NullInt64{Int64: 101, Valid: true},
		Host: "198.51.100.20", Port: 51821, State: entrypointDraining,
		DrainUntil: sql.NullInt64{Int64: expired.Unix() + 3600, Valid: true},
	})
	manual := rotationTestEntrypointAdd(t, s, &entrypointRow{
		Slot: "sen1", Kind: "relay", RelayID: sql.NullInt64{Int64: 101, Valid: true},
		Host: "198.51.100.20", Port: 51821, State: entrypointDraining,
	})

	s.sweepRelayDrains(expired.Add(time.Second))
	stateOf := func(id int64) string {
		for _, e := range s.entrypoints(rotationApplyServer) {
			if e.ID == id {
				return e.State
			}
		}
		return ""
	}
	if stateOf(ep1) != entrypointRetired {
		t.Fatalf("ep1 не retired: %s", stateOf(ep1))
	}
	if stateOf(ep2) != entrypointDraining || stateOf(manual) != entrypointDraining {
		t.Fatalf("ep2/manual не должны быть retired: %s/%s", stateOf(ep2), stateOf(manual))
	}
	if binds := a.nodes.bindsOf(101); len(binds) != 1 {
		t.Fatalf("привязка удалена, хотя на неё ссылается активная точка: %+v", binds)
	}
	if calls := capture.forID(101); len(calls) != 0 {
		t.Fatalf("привязка не удалялась — пуша быть не должно: %+v", calls)
	}

	// ep2 истекла, но manual с drain_until IS NULL всё ещё активна и держит привязку.
	s.sweepRelayDrains(expired.Add(3600 * time.Second))
	if stateOf(ep2) != entrypointRetired || stateOf(manual) != entrypointDraining {
		t.Fatalf("после TTL ep2: ep2=%s manual=%s", stateOf(ep2), stateOf(manual))
	}
	if binds := a.nodes.bindsOf(101); len(binds) != 1 {
		t.Fatalf("ручная draining-точка должна держать привязку: %+v", binds)
	}

	// Ручную точку можно вывести только вручную — sweep с далёким временем её не трогает.
	s.sweepRelayDrains(expired.Add(100 * 365 * 24 * time.Hour))
	if stateOf(manual) != entrypointDraining {
		t.Fatalf("ручная draining-точка тронута sweep: %s", stateOf(manual))
	}
}

func TestRotationRelayPrePushFailureLeavesDB(t *testing.T) {
	a, s, _ := newRotationApplyFixture(t)
	oldID := rotationTestRelayEntrypoint(t, s, 101, "A", "198.51.100.20", 51821)
	rotationTestRelay(t, a, 101, "Релей A", "198.51.100.20", rotationApplyServer, "sen1", 51821)
	rotationTestRelay(t, a, 102, "Релей B", "198.51.100.21", rotationApplyServer, "sen1", 51822)
	beforeEP := rotationPeerEntrypoint(t, s, 1)

	a.nodes.mu.Lock()
	a.nodes.relaySend = func(id int64, udp, tcp string) error {
		if id == 102 {
			return errors.New("нет связи")
		}
		return nil
	}
	a.nodes.mu.Unlock()

	err := NewRotationApplier(s).ApplyRelay(context.Background(), rotationApplyServer, "sen1", []int64{1}, nil)
	if !errors.Is(err, errRotationTransient) {
		t.Fatalf("ошибка pre-push должна быть transient: %v", err)
	}
	got := rotationTestPublishedEp(t, s, "sen1")
	if got == nil || got.ID != oldID || got.DrainUntil.Valid {
		t.Fatalf("опубликованная точка изменена: %+v", got)
	}
	if eps := rotationEntrypointsForRelay(t, s, 102, "sen1"); len(eps) != 0 {
		t.Fatalf("создана точка B: %+v", eps)
	}
	if binds := a.nodes.bindsOf(102); len(binds) != 1 || binds[0].Listen != 51822 {
		t.Fatalf("binds B изменены: %+v", binds)
	}
	if ep := rotationPeerEntrypoint(t, s, 1); ep != beforeEP {
		t.Fatalf("entrypoint_id пира изменён: %+v (было %+v)", ep, beforeEP)
	}
}

func TestRotationRelayTxRaceIsTransientAndReverts(t *testing.T) {
	a, s, _ := newRotationApplyFixture(t)
	oldID := rotationTestRelayEntrypoint(t, s, 101, "A", "198.51.100.20", 51821)
	rotationTestRelayBinds(t, a, 101, "Релей A", "198.51.100.20", []relayBind{rotationTPBind(51821)})
	rotationTestRelayBinds(t, a, 102, "Релей B", "198.51.100.21", nil)
	beforeEP := rotationPeerEntrypoint(t, s, 1)

	var calls []string
	mutated := false
	a.nodes.mu.Lock()
	a.nodes.relaySend = func(id int64, udp, tcp string) error {
		calls = append(calls, udp+"|"+tcp)
		if id == 102 && !mutated {
			mutated = true
			// Гонка: привязки источника изменились между планом и транзакцией.
			mustExec(t, a.db, `INSERT INTO relay_binds (relay_id, idx, kind, server_id, listen, slot)
                VALUES (101, 9, 'vpn', 1, 51899, 'sen1')`)
		}
		return nil
	}
	a.nodes.mu.Unlock()

	err := NewRotationApplier(s).ApplyRelay(context.Background(), rotationApplyServer, "sen1", []int64{1}, nil)
	if !errors.Is(err, errRotationTransient) {
		t.Fatalf("гонка привязок должна быть transient: %v", err)
	}
	if len(calls) != 2 || calls[0] == "|" {
		// Первый — пробный пуш B, второй — best-effort возврат прежних (пустых) маршрутов B.
		t.Fatalf("ожидали pre-push и откат маршрутов: %v", calls)
	}
	if calls[1] != "|" {
		t.Fatalf("откат должен вернуть B прежние пустые маршруты: %q", calls[1])
	}
	if binds := a.nodes.bindsOf(102); len(binds) != 0 {
		t.Fatalf("B не должен получить унаследованную привязку при откате: %+v", binds)
	}
	if eps := rotationEntrypointsForRelay(t, s, 102, "sen1"); len(eps) != 0 {
		t.Fatalf("точка B создана при откате: %+v", eps)
	}
	got := rotationTestPublishedEp(t, s, "sen1")
	if got == nil || got.ID != oldID || got.DrainUntil.Valid {
		t.Fatalf("точка A изменена при откате: %+v", got)
	}
	if ep := rotationPeerEntrypoint(t, s, 1); ep != beforeEP {
		t.Fatalf("entrypoint_id пира изменён при откате: %+v (было %+v)", ep, beforeEP)
	}
}

func TestRotationPolicyRelayIDsRoundTrip(t *testing.T) {
	a, s, _ := newRotationApplyFixture(t)
	app := a.routes()
	tok := a.sign()
	code, out := rotationCall(t, app, "PUT", "/ui/rotation/policy", tok,
		`{"scope":"server","server_id":1,"preset":"custom","components":["relay"],"relay_ids":[102,103]}`)
	if code != 200 {
		t.Fatalf("PUT policy: %d %v", code, out)
	}
	if got := arr(field(out, "relay_ids")); len(got) != 2 || got[0] != float64(102) || got[1] != float64(103) {
		t.Fatalf("relay_ids в ответе = %v", got)
	}
	loaded, err := s.loadPolicy("server", 1)
	if err != nil || loaded == nil {
		t.Fatalf("loadPolicy: %v %v", loaded, err)
	}
	if !slices.Equal(loaded.Policy.RelayIDs, []int64{102, 103}) {
		t.Fatalf("RelayIDs из БД = %v", loaded.Policy.RelayIDs)
	}
	// Дубликат цели — 400 от ValidatePolicy.
	code, out = rotationCall(t, app, "PUT", "/ui/rotation/policy", tok,
		`{"scope":"server","server_id":1,"preset":"custom","components":["relay"],"relay_ids":[102,102]}`)
	if code != 400 {
		t.Fatalf("дубль relay_ids: %d %v, ожидали 400", code, out)
	}
}
