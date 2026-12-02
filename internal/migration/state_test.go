package migration

import (
	"errors"
	"testing"
)

func TestStateValidTerminal(t *testing.T) {
	all := []State{StateQueued, StateRekeyed, StateConfirmed, StateDone, StateFailed, StateSkipped}
	for _, s := range all {
		if !s.Valid() {
			t.Errorf("%q должен быть валидным", s)
		}
	}
	for _, s := range []State{"", "bogus"} {
		if s.Valid() {
			t.Errorf("%q не должен быть валидным", s)
		}
	}
	for _, s := range []State{StateDone, StateSkipped} {
		if !s.Terminal() {
			t.Errorf("%q должен быть терминальным", s)
		}
	}
	for _, s := range []State{StateQueued, StateRekeyed, StateConfirmed, StateFailed} {
		if s.Terminal() {
			t.Errorf("%q не должен быть терминальным", s)
		}
	}
}

func TestTransitionsMatrix(t *testing.T) {
	states := []State{StateQueued, StateRekeyed, StateConfirmed, StateDone, StateFailed, StateSkipped}
	allowed := map[[2]State]bool{
		{StateQueued, StateRekeyed}:    true,
		{StateQueued, StateFailed}:     true,
		{StateQueued, StateSkipped}:    true,
		{StateQueued, StateDone}:       true,
		{StateRekeyed, StateConfirmed}: true,
		{StateRekeyed, StateFailed}:    true,
		{StateRekeyed, StateSkipped}:   true,
		{StateConfirmed, StateDone}:    true,
		{StateConfirmed, StateFailed}:  true,
		{StateFailed, StateQueued}:     true,
	}

	for _, from := range states {
		for _, to := range states {
			want := allowed[[2]State{from, to}]
			if got := CanTransition(from, to); got != want {
				t.Errorf("CanTransition(%s, %s) = %v, want %v", from, to, got, want)
			}
			got, err := Transition(from, to)
			if want {
				if err != nil || got != to {
					t.Errorf("Transition(%s, %s) = %s, %v; want %s", from, to, got, err, to)
				}
			} else {
				if !errors.Is(err, ErrInvalidTransition) || got != from {
					t.Errorf("Transition(%s, %s) = %s, %v; want %s, ErrInvalidTransition", from, to, got, err, from)
				}
			}
		}
	}

	if CanTransition("bogus", StateQueued) || CanTransition(StateQueued, "bogus") {
		t.Error("неизвестное состояние не должно переходить")
	}
	for _, pair := range [][2]State{{"bogus", StateQueued}, {StateQueued, "bogus"}} {
		if got, err := Transition(pair[0], pair[1]); !errors.Is(err, ErrInvalidState) || got != pair[0] {
			t.Errorf("Transition(%q, %q) = %s, %v; want ErrInvalidState", pair[0], pair[1], got, err)
		}
	}
}

func moveIn(state State) *Move {
	return &Move{
		DeviceID:      "d1",
		ServerID:      "srv-1",
		From:          "awg1",
		To:            "sen0",
		Reason:        "перенос",
		State:         state,
		SupportsRekey: true,
	}
}

func TestMoveStart(t *testing.T) {
	m := moveIn(StateQueued)
	if err := m.Start(); err != nil || m.State != StateQueued {
		t.Fatalf("start queued: %s, %v", m.State, err)
	}
	for _, s := range []State{StateDone, StateSkipped} {
		m := moveIn(s)
		if err := m.Start(); err != nil || m.State != s {
			t.Fatalf("повторный start для %s: %s, %v", s, m.State, err)
		}
	}
	for _, s := range []State{StateRekeyed, StateConfirmed} {
		m := moveIn(s)
		if err := m.Start(); !errors.Is(err, ErrAlreadyStarted) || m.State != s {
			t.Fatalf("start для %s: %s, %v; want ErrAlreadyStarted", s, m.State, err)
		}
	}
	if m := moveIn(StateFailed); !errors.Is(m.Start(), ErrInvalidTransition) {
		t.Fatalf("start failed должен требовать Retry: %v", m.Start())
	}
	if m := moveIn("bogus"); !errors.Is(m.Start(), ErrInvalidState) {
		t.Fatalf("start bogus: %v", m.Start())
	}
	var nilMove *Move
	if err := nilMove.Start(); !errors.Is(err, ErrNilMove) {
		t.Fatalf("nil move: %v", err)
	}
}

func TestMoveMarkRekeyed(t *testing.T) {
	m := moveIn(StateQueued)
	if err := m.MarkRekeyed(); err != nil || m.State != StateRekeyed {
		t.Fatalf("queued → rekeyed: %s, %v", m.State, err)
	}
	if err := m.MarkRekeyed(); err != nil || m.State != StateRekeyed {
		t.Fatalf("повторный MarkRekeyed: %s, %v", m.State, err)
	}

	unsupported := moveIn(StateQueued)
	unsupported.SupportsRekey = false
	if err := unsupported.MarkRekeyed(); !errors.Is(err, ErrRekeyUnsupported) || unsupported.State != StateQueued {
		t.Fatalf("без rekey: %s, %v; want ErrRekeyUnsupported", unsupported.State, err)
	}

	for _, s := range []State{StateConfirmed, StateDone, StateFailed, StateSkipped} {
		m := moveIn(s)
		if err := m.MarkRekeyed(); !errors.Is(err, ErrInvalidTransition) || m.State != s {
			t.Fatalf("%s → rekeyed: %s, %v", s, m.State, err)
		}
	}
	var nilMove *Move
	if err := nilMove.MarkRekeyed(); !errors.Is(err, ErrNilMove) {
		t.Fatalf("nil move: %v", err)
	}
}

func TestMoveMarkConfirmed(t *testing.T) {
	m := moveIn(StateRekeyed)
	if err := m.MarkConfirmed(); err != nil || m.State != StateConfirmed {
		t.Fatalf("rekeyed → confirmed: %s, %v", m.State, err)
	}
	if err := m.MarkConfirmed(); err != nil || m.State != StateConfirmed {
		t.Fatalf("повторный MarkConfirmed: %s, %v", m.State, err)
	}
	for _, s := range []State{StateQueued, StateDone, StateFailed, StateSkipped} {
		m := moveIn(s)
		if err := m.MarkConfirmed(); !errors.Is(err, ErrInvalidTransition) || m.State != s {
			t.Fatalf("%s → confirmed: %s, %v", s, m.State, err)
		}
	}
}

func TestMoveMarkDone(t *testing.T) {
	m := moveIn(StateConfirmed)
	if err := m.MarkDone(); err != nil || m.State != StateDone {
		t.Fatalf("confirmed → done: %s, %v", m.State, err)
	}
	if err := m.MarkDone(); err != nil || m.State != StateDone {
		t.Fatalf("повторный MarkDone: %s, %v", m.State, err)
	}

	nothing := moveIn(StateQueued)
	nothing.NothingToMove = true
	if err := nothing.MarkDone(); err != nil || nothing.State != StateDone {
		t.Fatalf("queued без работы → done: %s, %v", nothing.State, err)
	}

	pending := moveIn(StateQueued)
	if err := pending.MarkDone(); !errors.Is(err, ErrMoveRequired) || pending.State != StateQueued {
		t.Fatalf("queued с работой → done: %s, %v; want ErrMoveRequired", pending.State, err)
	}
	for _, s := range []State{StateRekeyed, StateFailed, StateSkipped} {
		m := moveIn(s)
		if err := m.MarkDone(); !errors.Is(err, ErrInvalidTransition) || m.State != s {
			t.Fatalf("%s → done: %s, %v", s, m.State, err)
		}
	}
}

func TestMoveMarkFailed(t *testing.T) {
	for _, s := range []State{StateQueued, StateRekeyed, StateConfirmed} {
		m := moveIn(s)
		if err := m.MarkFailed("нет связи"); err != nil || m.State != StateFailed || m.Error != "нет связи" {
			t.Fatalf("%s → failed: %s/%q, %v", s, m.State, m.Error, err)
		}
		if err := m.MarkFailed("другая"); err != nil || m.Error != "нет связи" {
			t.Fatalf("повторный MarkFailed перезаписал причину: %q, %v", m.Error, err)
		}
	}
	if m := moveIn(StateQueued); m.MarkFailed("") != nil || m.Error != "" {
		t.Fatalf("failed без причины: %q", m.Error)
	}
	for _, s := range []State{StateDone, StateSkipped} {
		m := moveIn(s)
		if err := m.MarkFailed("x"); !errors.Is(err, ErrInvalidTransition) || m.State != s {
			t.Fatalf("%s → failed: %s, %v", s, m.State, err)
		}
	}
}

func TestMoveRetry(t *testing.T) {
	m := moveIn(StateFailed)
	m.Error = "таймаут"
	if err := m.Retry(); err != nil || m.State != StateQueued || m.Error != "" {
		t.Fatalf("failed → queued: %s/%q, %v", m.State, m.Error, err)
	}
	if err := m.Retry(); err != nil || m.State != StateQueued {
		t.Fatalf("повторный Retry: %s, %v", m.State, err)
	}
	for _, s := range []State{StateRekeyed, StateConfirmed, StateDone, StateSkipped} {
		m := moveIn(s)
		if err := m.Retry(); !errors.Is(err, ErrInvalidTransition) || m.State != s {
			t.Fatalf("%s → queued: %s, %v", s, m.State, err)
		}
	}
}

func TestMoveAbort(t *testing.T) {
	for _, s := range []State{StateQueued, StateRekeyed, StateConfirmed} {
		m := moveIn(s)
		if err := m.Abort("ручной abort"); err != nil || m.State != StateFailed || m.Error != "ручной abort" {
			t.Fatalf("%s → abort: %s/%q, %v", s, m.State, m.Error, err)
		}
		if err := m.Abort("ещё раз"); err != nil || m.Error != "ручной abort" {
			t.Fatalf("повторный abort: %q, %v", m.Error, err)
		}
	}
	if m := moveIn(StateFailed); m.Abort("") != nil {
		t.Fatal("abort уже failed должен быть no-op")
	}
	if m := moveIn(StateQueued); !errors.Is(m.Abort("   "), ErrReasonRequired) || m.State != StateQueued {
		t.Fatalf("abort без причины: %s, %v", m.State, m.Abort("   "))
	}
	for _, s := range []State{StateDone, StateSkipped} {
		m := moveIn(s)
		if err := m.Abort("x"); !errors.Is(err, ErrInvalidTransition) || m.State != s {
			t.Fatalf("%s → abort: %s, %v", s, m.State, err)
		}
	}
}

func TestAdoption(t *testing.T) {
	var a Adoption
	if a.NeedsCleanup() {
		t.Fatal("без подтверждения чистить нечего")
	}
	if err := a.RemoveOld(); !errors.Is(err, ErrNotConfirmed) {
		t.Fatalf("удаление без подтверждения: %v", err)
	}
	if err := a.ReadCounters(PeerCounters{Rx: 1}); !errors.Is(err, ErrNotConfirmed) {
		t.Fatalf("счётчики без подтверждения: %v", err)
	}

	a = Adoption{OldPeer: "old", NewPeer: "new", Confirmed: true}
	if !a.NeedsCleanup() {
		t.Fatal("после подтверждения старый пир ещё держится")
	}
	if err := a.RemoveOld(); !errors.Is(err, ErrCountersNotRead) {
		t.Fatalf("удаление без счётчиков: %v", err)
	}
	if err := a.ReadCounters(PeerCounters{Rx: 10, Tx: 20}); err != nil || !a.CountersRead || a.Counters.Rx != 10 || a.Counters.Tx != 20 {
		t.Fatalf("чтение счётчиков: %+v, %v", a.Counters, err)
	}
	if err := a.RemoveOld(); err != nil || !a.OldPeerRemoved {
		t.Fatalf("удаление старого пира: %+v, %v", a, err)
	}
	if a.NeedsCleanup() {
		t.Fatal("после удаления чистить нечего")
	}
	if err := a.RemoveOld(); err != nil {
		t.Fatalf("повторное удаление: %v", err)
	}
	if err := a.ReadCounters(PeerCounters{}); !errors.Is(err, ErrAlreadyRemoved) {
		t.Fatalf("счётчики после удаления: %v", err)
	}

	noOld := Adoption{NewPeer: "new", Confirmed: true, CountersRead: true}
	if err := noOld.RemoveOld(); !errors.Is(err, ErrOldPeerMissing) {
		t.Fatalf("без старого пира: %v", err)
	}

	var nilAdoption *Adoption
	if err := nilAdoption.ReadCounters(PeerCounters{}); !errors.Is(err, ErrNilAdoption) {
		t.Fatalf("nil ReadCounters: %v", err)
	}
	if err := nilAdoption.RemoveOld(); !errors.Is(err, ErrNilAdoption) {
		t.Fatalf("nil RemoveOld: %v", err)
	}
}
