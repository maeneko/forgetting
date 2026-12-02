package migration

import (
	"errors"
	"math"
	"testing"
)

func newTestJob(t *testing.T) *Job {
	t.Helper()
	plan, err := PlanMoves([]Device{
		{ID: "d1", SupportsRekey: true},
		{ID: "d2", SupportsRekey: false},
		{ID: "d3", SupportsRekey: true},
	}, testTarget())
	if err != nil {
		t.Fatal(err)
	}
	job, err := NewJob(plan)
	if err != nil {
		t.Fatal(err)
	}
	return job
}

func almostEqual(a, b float64) bool {
	return math.Abs(a-b) < 1e-9
}

func TestJobLifecycleAndProgress(t *testing.T) {
	job := newTestJob(t)

	s := job.State()
	if s.Total != 3 || s.Queued != 2 || s.Skipped != 1 || s.Done != 0 || s.Failed != 0 || s.Rekeyed != 0 || s.Confirmed != 0 {
		t.Fatalf("начальный агрегат: %+v", s)
	}
	if !almostEqual(s.Progress(), 1.0/3) {
		t.Fatalf("начальный прогресс: %v", s.Progress())
	}

	m, ok := job.Lookup("d1")
	if !ok || m.State != StateQueued {
		t.Fatalf("Lookup d1: %+v, %v", m, ok)
	}
	if byKey, ok := job.LookupKey(m.Key()); !ok || byKey != m {
		t.Fatal("LookupKey не нашёл перенос")
	}

	if err := job.MarkRekeyed("d1"); err != nil {
		t.Fatal(err)
	}
	if s := job.State(); s.Rekeyed != 1 || s.Queued != 1 {
		t.Fatalf("после rekey: %+v", s)
	}
	if err := job.MarkConfirmed("d1"); err != nil {
		t.Fatal(err)
	}
	if s := job.State(); s.Confirmed != 1 {
		t.Fatalf("после confirmed: %+v", s)
	}
	if err := job.MarkDone("d1"); err != nil {
		t.Fatal(err)
	}
	if s := job.State(); s.Done != 1 || !almostEqual(s.Progress(), 2.0/3) {
		t.Fatalf("после done: %+v, прогресс %v", s, s.Progress())
	}

	// Повторный start и MarkDone для завершённого — no-op.
	if err := job.Start("d1"); err != nil {
		t.Fatalf("повторный start done: %v", err)
	}
	if err := job.MarkDone("d1"); err != nil {
		t.Fatalf("повторный MarkDone: %v", err)
	}
	if s := job.State(); s.Done != 1 || s.Total != 3 {
		t.Fatalf("повторный start/MarkDone изменил агрегат: %+v", s)
	}

	if err := job.MarkFailed("d3", "таймаут"); err != nil {
		t.Fatal(err)
	}
	if s := job.State(); s.Failed != 1 || !almostEqual(s.Progress(), 1) {
		t.Fatalf("после failed: %+v, прогресс %v", s, s.Progress())
	}
	if err := job.Retry("d3"); err != nil {
		t.Fatal(err)
	}
	if s := job.State(); s.Queued != 1 || s.Failed != 0 || !almostEqual(s.Progress(), 2.0/3) {
		t.Fatalf("после retry: %+v, прогресс %v", s, s.Progress())
	}

	if err := job.MarkRekeyed("d3"); err != nil {
		t.Fatal(err)
	}
	if err := job.MarkConfirmed("d3"); err != nil {
		t.Fatal(err)
	}
	if err := job.MarkDone("d3"); err != nil {
		t.Fatal(err)
	}
	if s := job.State(); s.Done != 2 || s.Skipped != 1 || !almostEqual(s.Progress(), 1) {
		t.Fatalf("финальный агрегат: %+v, прогресс %v", s, s.Progress())
	}
}

func TestJobSkipWithoutRekey(t *testing.T) {
	job := newTestJob(t)
	m, _ := job.Lookup("d2")
	if m.State != StateSkipped || m.SupportsRekey {
		t.Fatalf("d2 должен быть skipped: %+v", m)
	}
	if err := job.Start("d2"); err != nil {
		t.Fatalf("start skipped: %v", err)
	}
	if err := job.MarkRekeyed("d2"); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("rekey skipped: %v", err)
	}
	if err := job.MarkDone("d2"); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("done skipped: %v", err)
	}
	if s := job.State(); s.Skipped != 1 {
		t.Fatalf("skipped потерян: %+v", s)
	}
}

func TestJobAbortFromRekeyedAndConfirmed(t *testing.T) {
	job := newTestJob(t)
	if err := job.MarkRekeyed("d1"); err != nil {
		t.Fatal(err)
	}
	if err := job.Abort("d1", "ручной abort"); err != nil {
		t.Fatal(err)
	}
	m, _ := job.Lookup("d1")
	if m.State != StateFailed || m.Error != "ручной abort" {
		t.Fatalf("abort из rekeyed: %+v", m)
	}
	// Сделанный rekey не откатывается: вариант hard/rekeyed остаётся в полях.
	if !m.SupportsRekey {
		t.Fatal("abort изменил поддержку rekey")
	}
	if err := job.Abort("d1", "ещё раз"); err != nil || m.Error != "ручной abort" {
		t.Fatalf("повторный abort: %q, %v", m.Error, err)
	}

	if err := job.MarkRekeyed("d3"); err != nil {
		t.Fatal(err)
	}
	if err := job.MarkConfirmed("d3"); err != nil {
		t.Fatal(err)
	}
	if err := job.Abort("d3", "abort после handshake"); err != nil {
		t.Fatal(err)
	}
	if m, _ := job.Lookup("d3"); m.State != StateFailed || m.Error != "abort после handshake" {
		t.Fatalf("abort из confirmed: %+v", m)
	}
	if s := job.State(); s.Failed != 2 || s.Rekeyed != 0 || s.Confirmed != 0 {
		t.Fatalf("агрегат после abort: %+v", s)
	}
}

func TestJobUnknownDevice(t *testing.T) {
	job := newTestJob(t)
	tests := []struct {
		name string
		call func() error
	}{
		{"start", func() error { return job.Start("nope") }},
		{"rekeyed", func() error { return job.MarkRekeyed("nope") }},
		{"confirmed", func() error { return job.MarkConfirmed("nope") }},
		{"done", func() error { return job.MarkDone("nope") }},
		{"failed", func() error { return job.MarkFailed("nope", "x") }},
		{"retry", func() error { return job.Retry("nope") }},
		{"abort", func() error { return job.Abort("nope", "x") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.call(); !errors.Is(err, ErrMoveNotFound) {
				t.Fatalf("%v, want ErrMoveNotFound", err)
			}
		})
	}
	if _, ok := job.Lookup("nope"); ok {
		t.Fatal("Lookup нашёл несуществующее устройство")
	}
	if _, ok := job.LookupKey("move:1:nope"); ok {
		t.Fatal("LookupKey нашёл несуществующий ключ")
	}
}

func TestNewJobRejects(t *testing.T) {
	target := testTarget()
	move := Move{DeviceID: "d1", State: StateQueued, SupportsRekey: true}
	tests := []struct {
		name string
		plan Plan
		want error
	}{
		{"цель", Plan{Target: Target{}, Moves: []Move{move}}, ErrInvalidTarget},
		{"устройство", Plan{Target: target, Moves: []Move{{State: StateQueued}}}, ErrInvalidDevice},
		{"состояние", Plan{Target: target, Moves: []Move{{DeviceID: "d1", State: "bogus"}}}, ErrInvalidState},
		{"дубль", Plan{Target: target, Moves: []Move{move, move}}, ErrDuplicateMove},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := NewJob(tt.plan); !errors.Is(err, tt.want) {
				t.Fatalf("%v, want %v", err, tt.want)
			}
		})
	}
}

func TestNewJobFillsTargetFields(t *testing.T) {
	target := testTarget()
	job, err := NewJob(Plan{Target: target, Moves: []Move{{
		DeviceID: "d1", State: StateQueued, SupportsRekey: true,
	}}})
	if err != nil {
		t.Fatal(err)
	}
	m, _ := job.Lookup("d1")
	if m.ServerID != target.ServerID || m.From != target.From || m.To != target.To || m.Reason != target.Reason {
		t.Fatalf("поля цели не заполнены: %+v", m)
	}
}

func TestJobStateProgress(t *testing.T) {
	tests := []struct {
		state JobState
		want  float64
	}{
		{JobState{}, 1},
		{JobState{Total: 4, Queued: 4}, 0},
		{JobState{Total: 4, Rekeyed: 1, Confirmed: 1, Done: 1, Queued: 1}, 0.25},
		{JobState{Total: 4, Done: 1, Failed: 1, Skipped: 1, Queued: 1}, 0.75},
		{JobState{Total: 2, Done: 1, Skipped: 1}, 1},
		{JobState{Total: 1, Failed: 1}, 1},
	}
	for _, tt := range tests {
		if got := tt.state.Progress(); !almostEqual(got, tt.want) {
			t.Errorf("%+v: Progress() = %v, want %v", tt.state, got, tt.want)
		}
	}
}

func TestJobEmpty(t *testing.T) {
	job, err := NewJob(Plan{Target: testTarget()})
	if err != nil {
		t.Fatal(err)
	}
	if job.Len() != 0 {
		t.Fatalf("пустой job: %d", job.Len())
	}
	if got := job.Progress(); !almostEqual(got, 1) {
		t.Fatalf("пустой прогресс: %v", got)
	}
	if s := job.State(); s.Total != 0 {
		t.Fatalf("пустой агрегат: %+v", s)
	}
	if len(job.Moves()) != 0 {
		t.Fatal("Moves не пуст")
	}

	var nilJob *Job
	if nilJob.Len() != 0 || nilJob.Progress() != 1 || len(nilJob.Moves()) != 0 {
		t.Fatal("nil job")
	}
	if _, ok := nilJob.Lookup("d1"); ok {
		t.Fatal("nil Lookup")
	}
	if err := nilJob.Start("d1"); !errors.Is(err, ErrMoveNotFound) {
		t.Fatalf("nil Start: %v", err)
	}
}
