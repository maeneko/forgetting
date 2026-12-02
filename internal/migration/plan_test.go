package migration

import (
	"errors"
	"strings"
	"testing"
)

func testTarget() Target {
	return Target{
		ServerID: "srv-1",
		From:     "awg1",
		To:       "sen0",
		Reason:   "sen-переезд",
	}
}

func TestIdempotencyKey(t *testing.T) {
	base := IdempotencyKey("dev-1", "srv-1", "awg1", "sen0", "перенос")
	if again := IdempotencyKey("dev-1", "srv-1", "awg1", "sen0", "перенос"); again != base {
		t.Fatalf("ключ нестабилен: %q != %q", again, base)
	}
	if !strings.HasPrefix(base, "move:1:") {
		t.Fatalf("ключ без префикса: %q", base)
	}

	others := []string{
		IdempotencyKey("dev-2", "srv-1", "awg1", "sen0", "перенос"),
		IdempotencyKey("dev-1", "srv-2", "awg1", "sen0", "перенос"),
		IdempotencyKey("dev-1", "srv-1", "awg2", "sen0", "перенос"),
		IdempotencyKey("dev-1", "srv-1", "awg1", "sen1", "перенос"),
		IdempotencyKey("dev-1", "srv-1", "awg1", "sen0", "другая причина"),
	}
	seen := map[string]bool{base: true}
	for _, k := range others {
		if seen[k] {
			t.Fatalf("разные аргументы дали одинаковый ключ %q", k)
		}
		seen[k] = true
	}

	// Длина полей входит в хеш: склейка не должна давать коллизию.
	a := IdempotencyKey("a", "bc", "from", "to", "r")
	b := IdempotencyKey("ab", "c", "from", "to", "r")
	if a == b {
		t.Fatal("конкатенация полей дала коллизию")
	}
}

func TestCanStart(t *testing.T) {
	if err := CanStart(true, false, false); err != nil {
		t.Fatalf("всё готово: %v", err)
	}
	tests := []struct {
		name                      string
		preflight, migration, rot bool
		want                      error
	}{
		{"preflight", false, false, false, ErrPreflight},
		{"перенос идёт", true, true, false, ErrMigrationActive},
		{"ротация идёт", true, false, true, ErrRotationActive},
		{"оба идут", true, true, true, ErrMigrationActive},
		{"preflight важнее", false, true, true, ErrPreflight},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := CanStart(tt.preflight, tt.migration, tt.rot)
			if !errors.Is(err, tt.want) {
				t.Fatalf("%v, want %v", err, tt.want)
			}
		})
	}
}

func TestPlanMoves(t *testing.T) {
	target := testTarget()
	devices := []Device{
		{ID: "d1", SupportsRekey: true},
		{ID: "d2", SupportsRekey: false},
		{ID: "d1", SupportsRekey: false}, // дубль, первое вхождение важнее
		{ID: "d3", SupportsRekey: true},
	}

	plan, err := PlanMoves(devices, target)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Moves) != 3 {
		t.Fatalf("дубли не убраны: %d переносов", len(plan.Moves))
	}
	want := []struct {
		id    string
		state State
		hard  bool
	}{
		{"d1", StateQueued, false},
		{"d2", StateSkipped, false},
		{"d3", StateQueued, false},
	}
	for i, w := range want {
		m := plan.Moves[i]
		if m.DeviceID != w.id || m.State != w.state || m.Hard != w.hard {
			t.Fatalf("move %d = %+v, want %s/%s/hard=%v", i, m, w.id, w.state, w.hard)
		}
		if m.ServerID != target.ServerID || m.From != target.From || m.To != target.To || m.Reason != target.Reason {
			t.Fatalf("move %d не унаследовал цель: %+v", i, m)
		}
		if m.Key() != IdempotencyKey(w.id, target.ServerID, target.From, target.To, target.Reason) {
			t.Fatalf("move %d: нестабильный ключ", i)
		}
	}
	if plan.Moves[1].SupportsRekey {
		t.Fatal("skipped-перенос не должен поддерживать rekey")
	}
}

func TestPlanMovesHard(t *testing.T) {
	target := testTarget()
	target.Hard = true
	plan, err := PlanMoves([]Device{
		{ID: "no-rekey"},
		{ID: "rekey", SupportsRekey: true},
	}, target)
	if err != nil {
		t.Fatal(err)
	}
	if m := plan.Moves[0]; m.State != StateQueued || !m.Hard {
		t.Fatalf("жёсткий переезд: %+v", m)
	}
	if m := plan.Moves[1]; m.State != StateQueued || m.Hard {
		t.Fatalf("rekey-устройство не должно быть hard: %+v", m)
	}
}

func TestPlanMovesRejects(t *testing.T) {
	tests := []struct {
		name    string
		devices []Device
		target  Target
		want    error
	}{
		{"пустой сервер", nil, Target{From: "awg1", To: "sen0"}, ErrInvalidTarget},
		{"пустой from", nil, Target{ServerID: "s", To: "sen0"}, ErrInvalidTarget},
		{"пустой to", nil, Target{ServerID: "s", From: "awg1"}, ErrInvalidTarget},
		{"совпадают", nil, Target{ServerID: "s", From: "sen0", To: "sen0"}, ErrInvalidTarget},
		{"пустой id", []Device{{ID: ""}}, testTarget(), ErrInvalidDevice},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := PlanMoves(tt.devices, tt.target); !errors.Is(err, tt.want) {
				t.Fatalf("%v, want %v", err, tt.want)
			}
		})
	}
}

func TestPlanMovesEmpty(t *testing.T) {
	plan, err := PlanMoves(nil, testTarget())
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Moves) != 0 {
		t.Fatalf("пустой план: %d", len(plan.Moves))
	}
}
