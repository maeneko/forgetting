package rotation

import (
	"fmt"
	"time"
)

// RunState — состояние запуска ротации.
//
//	queued  — поставлен в очередь, ещё не начат;
//	running — выполняется;
//	paused  — приостановлен, можно продолжить;
//	skipped — пропущен (не выполнялся);
//	aborted — прерван (в том числе вручную) и не будет продолжен;
//	done    — завершён.
type RunState string

const (
	RunQueued  RunState = "queued"
	RunRunning RunState = "running"
	RunPaused  RunState = "paused"
	RunSkipped RunState = "skipped"
	RunAborted RunState = "aborted"
	RunDone    RunState = "done"
)

// Run — запуск ротации. Times заполняет вызывающий слой: пакет не берёт
// текущее время сам, чтобы решения оставались воспроизводимыми.
type Run struct {
	Scope       ScopeKind
	Preset      Preset
	Components  []Component
	Cohort      Cohort
	State       RunState
	ScheduledAt time.Time
	StartedAt   time.Time
	FinishedAt  time.Time
	CatchUp     bool
}

// Valid — известное ли состояние.
func (s RunState) Valid() bool {
	switch s {
	case RunQueued, RunRunning, RunPaused, RunSkipped, RunAborted, RunDone:
		return true
	}
	return false
}

// Terminal — закончено ли состояние: из skipped, aborted и done переходов нет.
func (s RunState) Terminal() bool {
	switch s {
	case RunSkipped, RunAborted, RunDone:
		return true
	}
	return false
}

var runTransitions = map[RunState]map[RunState]bool{
	RunQueued: {
		RunRunning: true,
		RunSkipped: true,
		RunAborted: true,
	},
	RunRunning: {
		RunPaused:  true,
		RunAborted: true,
		RunDone:    true,
	},
	RunPaused: {
		RunRunning: true,
		RunSkipped: true,
		RunAborted: true,
	},
}

// CanTransition — допустим ли переход from → to.
func CanTransition(from, to RunState) bool {
	return runTransitions[from][to]
}

// Transition проверяет переход и возвращает новое состояние. Неизвестное
// состояние или недопустимый переход — ErrInvalidTransition.
func Transition(from, to RunState) (RunState, error) {
	if !CanTransition(from, to) {
		return from, fmt.Errorf("%w: %s → %s", ErrInvalidTransition, from, to)
	}
	return to, nil
}

// Transition переводит запуск в to. При ошибке состояние не меняется.
func (r *Run) Transition(to RunState) error {
	if r == nil {
		return fmt.Errorf("%w: nil run", ErrInvalidTransition)
	}
	next, err := Transition(r.State, to)
	if err != nil {
		return err
	}
	r.State = next
	return nil
}
