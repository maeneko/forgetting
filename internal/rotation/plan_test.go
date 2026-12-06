package rotation

import (
	"errors"
	"slices"
	"testing"
)

func TestCyclePlanCohorts(t *testing.T) {
	// Механика волн не зависит от пресета: safe теперь меняет только I1 и
	// принудительно идёт одной волной, поэтому берём custom с PSK.
	p := validPolicy()
	p.Preset = PresetCustom
	p.Components = []Component{CompPSK}
	p.CohortTotal = 3
	devices := []string{"d0", "d1", "d2", "d3", "d4", "d5", "d6", "d7", "d8", "d9"}
	want := [][]string{
		{"d0", "d3", "d6", "d9"},
		{"d1", "d4", "d7"},
		{"d2", "d5", "d8"},
	}

	for idx := range want {
		plan, err := CyclePlan(p, devices, idx)
		if err != nil {
			t.Fatalf("когорта %d: %v", idx, err)
		}
		if plan.Cohort.Index != idx || plan.Cohort.Total != 3 {
			t.Fatalf("когорта %d: %+v", idx, plan.Cohort)
		}
		if !slices.Equal(plan.Cohort.Devices, want[idx]) {
			t.Fatalf("когорта %d: %v, want %v", idx, plan.Cohort.Devices, want[idx])
		}
		if !slices.Equal(plan.Components, []Component{CompPSK}) {
			t.Fatalf("компоненты: %v", plan.Components)
		}
		if plan.HasStructural() || len(plan.Structural) != 0 {
			t.Fatalf("план не должен быть структурным: %v", plan.Structural)
		}
	}
}

// Политика без CohortTotal получает три когорты: полный цикл — три запуска,
// а не один на всех клиентов.
func TestDefaultCohortCycle(t *testing.T) {
	p := validPolicy()
	p.Preset = PresetCustom
	p.Components = []Component{CompPSK}
	devices := []string{"d0", "d1", "d2", "d3", "d4", "d5"}

	idx := p.CohortIndex
	var got []int
	for range DefaultCohortTotal {
		plan, err := CyclePlan(p, devices, idx)
		if err != nil {
			t.Fatalf("когорта %d: %v", idx, err)
		}
		if plan.Cohort.Total != 3 {
			t.Fatalf("когорта %d: total %d, want 3", idx, plan.Cohort.Total)
		}
		if len(plan.Cohort.Devices) != 2 {
			t.Fatalf("когорта %d: %v, want 2 устройства", idx, plan.Cohort.Devices)
		}
		got = append(got, plan.Cohort.Index)
		idx = NextCohort(idx, plan.Cohort.Total)
	}

	if !slices.Equal(got, []int{0, 1, 2}) {
		t.Fatalf("цикл когорт: %v, want [0 1 2]", got)
	}
	if idx != 0 {
		t.Fatalf("после полного цикла индекс %d, want 0", idx)
	}
}

func TestCyclePlanStructural(t *testing.T) {
	p := validPolicy()
	p.Preset = PresetFull
	plan, err := CyclePlan(p, []string{"a", "b"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.HasStructural() || len(plan.Structural) != 4 {
		t.Fatalf("full structural = %v", plan.Structural)
	}
	for _, c := range plan.Structural {
		if !IsStructural(c) {
			t.Fatalf("%s в structural, но не структурный", c)
		}
	}
	if !slices.Equal(plan.Components, allComponents) {
		t.Fatalf("full components = %v", plan.Components)
	}

	p = validPolicy()
	p.Preset = PresetCustom
	p.Components = []Component{CompPSK, CompDeviceKey}
	plan, err = CyclePlan(p, []string{"a"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if plan.HasStructural() {
		t.Fatalf("psk/device_key структурные: %v", plan.Structural)
	}
}

func TestCyclePlanErrors(t *testing.T) {
	p := validPolicy()
	if _, err := CyclePlan(Policy{}, []string{"a"}, 0); !errors.Is(err, ErrInvalidPreset) {
		t.Fatalf("пустая политика: %v", err)
	}

	p.CohortTotal = 3
	if _, err := CyclePlan(p, []string{"a"}, 3); !errors.Is(err, ErrInvalidCohort) {
		t.Fatalf("индекс 3 при total 3: %v", err)
	}
	if _, err := CyclePlan(p, []string{"a"}, -1); !errors.Is(err, ErrInvalidCohort) {
		t.Fatalf("индекс -1: %v", err)
	}

	plan, err := CyclePlan(p, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Cohort.Devices) != 0 {
		t.Fatalf("пустой список устройств: %v", plan.Cohort.Devices)
	}
}

func TestNextCohort(t *testing.T) {
	tests := []struct {
		index, total, want int
	}{
		{0, 3, 1},
		{1, 3, 2},
		{2, 3, 0},
		{0, 1, 0},
		{5, 3, 0},
		{-1, 3, 0},
		{0, 0, 0},
		{-2, 0, 0},
	}
	for _, tt := range tests {
		if got := NextCohort(tt.index, tt.total); got != tt.want {
			t.Errorf("NextCohort(%d, %d) = %d, want %d", tt.index, tt.total, got, tt.want)
		}
	}
}

func TestCanStartStructural(t *testing.T) {
	if err := CanStartStructural(true, false, false); err != nil {
		t.Fatalf("всё готово: %v", err)
	}
	tests := []struct {
		name                            string
		reserve, activeCycle, migration bool
		want                            error
	}{
		{"нет резерва", false, false, false, ErrReserveNotReady},
		{"идёт цикл", true, true, false, ErrStructuralCycleActive},
		{"идёт перенос", true, false, true, ErrMigrationActive},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := CanStartStructural(tt.reserve, tt.activeCycle, tt.migration); !errors.Is(err, tt.want) {
				t.Fatalf("%v, want %v", err, tt.want)
			}
		})
	}
}
