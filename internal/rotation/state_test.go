package rotation

import (
	"errors"
	"testing"
)

func TestRunStateValid(t *testing.T) {
	for _, s := range []RunState{RunQueued, RunRunning, RunPaused, RunSkipped, RunAborted, RunDone} {
		if !s.Valid() {
			t.Errorf("%q должен быть валидным", s)
		}
	}
	for _, s := range []RunState{"", "bogus"} {
		if s.Valid() {
			t.Errorf("%q не должен быть валидным", s)
		}
	}

	for _, s := range []RunState{RunSkipped, RunAborted, RunDone} {
		if !s.Terminal() {
			t.Errorf("%q должен быть терминальным", s)
		}
	}
	for _, s := range []RunState{RunQueued, RunRunning, RunPaused} {
		if s.Terminal() {
			t.Errorf("%q не должен быть терминальным", s)
		}
	}
}

func TestRunTransitions(t *testing.T) {
	states := []RunState{RunQueued, RunRunning, RunPaused, RunSkipped, RunAborted, RunDone}
	allowed := map[[2]RunState]bool{
		{RunQueued, RunRunning}:  true,
		{RunQueued, RunSkipped}:  true,
		{RunQueued, RunAborted}:  true,
		{RunRunning, RunPaused}:  true,
		{RunRunning, RunAborted}: true,
		{RunRunning, RunDone}:    true,
		{RunPaused, RunRunning}:  true,
		{RunPaused, RunSkipped}:  true,
		{RunPaused, RunAborted}:  true,
	}

	for _, from := range states {
		for _, to := range states {
			if got, want := CanTransition(from, to), allowed[[2]RunState{from, to}]; got != want {
				t.Errorf("CanTransition(%s, %s) = %v, want %v", from, to, got, want)
			}
		}
	}

	if CanTransition("bogus", RunRunning) || CanTransition(RunQueued, "bogus") {
		t.Error("неизвестное состояние не должно переходить")
	}
	if CanTransition(RunDone, RunRunning) {
		t.Error("из done не должно быть переходов")
	}
}

func TestTransition(t *testing.T) {
	if got, err := Transition(RunQueued, RunRunning); err != nil || got != RunRunning {
		t.Fatalf("queued → running: %s, %v", got, err)
	}
	if got, err := Transition(RunDone, RunRunning); !errors.Is(err, ErrInvalidTransition) || got != RunDone {
		t.Fatalf("done → running: %s, %v; want done, ErrInvalidTransition", got, err)
	}

	r := Run{State: RunQueued}
	if err := r.Transition(RunRunning); err != nil || r.State != RunRunning {
		t.Fatalf("Run.Transition: %s, %v", r.State, err)
	}
	if err := r.Transition(RunQueued); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("Run.Transition назад: %v", err)
	}
	if r.State != RunRunning {
		t.Fatalf("ошибка перехода изменила состояние: %s", r.State)
	}

	var nilRun *Run
	if err := nilRun.Transition(RunRunning); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("nil Run: %v", err)
	}
}
