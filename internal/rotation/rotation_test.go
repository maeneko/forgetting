package rotation

import (
	"errors"
	"slices"
	"testing"
	"time"
)

func validPolicy() Policy {
	return Policy{Scope: ScopeGlobal, Enabled: true, Preset: PresetSafe}
}

func TestComponentsForPreset(t *testing.T) {
	safe, err := ComponentsForPreset(PresetSafe)
	if err != nil {
		t.Fatalf("safe: %v", err)
	}
	if want := []Component{CompI1, CompEndpoint}; !slices.Equal(safe, want) {
		t.Fatalf("safe = %v, want %v", safe, want)
	}

	full, err := ComponentsForPreset(PresetFull)
	if err != nil {
		t.Fatalf("full: %v", err)
	}
	if len(full) != len(allComponents) || !slices.Equal(full, allComponents) {
		t.Fatalf("full = %v, want %v", full, allComponents)
	}

	custom, err := ComponentsForPreset(PresetCustom)
	if err != nil || len(custom) != 0 {
		t.Fatalf("custom = %v, %v; want пусто без ошибки", custom, err)
	}

	for _, bad := range []Preset{"", "bogus"} {
		if _, err := ComponentsForPreset(bad); !errors.Is(err, ErrInvalidPreset) {
			t.Errorf("ComponentsForPreset(%q): %v, want ErrInvalidPreset", bad, err)
		}
	}

	// Возвращённый список — копия: правка не портит следующий вызов.
	safe[0] = CompPSK
	again, _ := ComponentsForPreset(PresetSafe)
	if again[0] != CompI1 {
		t.Fatalf("ComponentsForPreset вернул общий слайс: %v", again)
	}
}

func TestDefaults(t *testing.T) {
	for _, s := range []ScopeKind{ScopeGlobal, ScopeServer, ScopeChannel} {
		if !s.Valid() {
			t.Errorf("%q должен быть валидным", s)
		}
	}
	for _, s := range []ScopeKind{"", "bogus"} {
		if s.Valid() {
			t.Errorf("%q не должен быть валидным", s)
		}
	}

	p := Policy{Preset: PresetSafe}
	q := p.WithDefaults()
	if q.IntervalMin != MinInterval || q.IntervalMax != MaxInterval || q.CohortTotal != DefaultCohortTotal {
		t.Fatalf("WithDefaults: %+v", q)
	}
	if q.CohortTotal != 3 {
		t.Fatalf("когорт по умолчанию = %d, want 3", q.CohortTotal)
	}
	if p.IntervalMin != 0 || p.CohortTotal != 0 {
		t.Fatalf("WithDefaults изменил исходную политику: %+v", p)
	}

	d := DefaultPolicy()
	if err := ValidatePolicy(d); err != nil {
		t.Fatalf("DefaultPolicy невалидна: %v", err)
	}
	if d.CohortTotal != 3 {
		t.Fatalf("DefaultPolicy: когорт %d, want 3", d.CohortTotal)
	}
	if d.Enabled {
		t.Fatal("DefaultPolicy должна быть выключена по умолчанию")
	}
	if !slices.Equal(d.ResolvedComponents(), []Component{CompI1, CompEndpoint}) {
		t.Fatalf("DefaultPolicy components: %v", d.ResolvedComponents())
	}

	if got := (Policy{Preset: "bogus"}).ResolvedComponents(); len(got) != 0 {
		t.Fatalf("неизвестный пресет: %v, want nil", got)
	}
}

func TestIsStructural(t *testing.T) {
	for _, c := range []Component{CompServerKey, CompListenPort, CompSubnet, CompIdentity} {
		if !IsStructural(c) {
			t.Errorf("%s должен быть структурным", c)
		}
	}
	for _, c := range []Component{CompI1, CompEndpoint, CompPSK, CompDeviceKey} {
		if IsStructural(c) {
			t.Errorf("%s не должен быть структурным", c)
		}
	}
}

func TestValidatePolicy(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*Policy)
		wantErr error
	}{
		{"safe по умолчанию", func(*Policy) {}, nil},
		{"full", func(p *Policy) { p.Preset = PresetFull }, nil},
		{"custom", func(p *Policy) {
			p.Preset = PresetCustom
			p.Components = []Component{CompI1, CompPSK}
		}, nil},
		{"граница 2.5 дня", func(p *Policy) {
			p.IntervalMin, p.IntervalMax = MinInterval, MinInterval
		}, nil},
		{"граница 5 дней", func(p *Policy) {
			p.IntervalMin, p.IntervalMax = MaxInterval, MaxInterval
		}, nil},
		{"только минимум", func(p *Policy) { p.IntervalMin = 72 * time.Hour }, nil},
		{"только максимум", func(p *Policy) { p.IntervalMax = 72 * time.Hour }, nil},
		{"пустой пресет", func(p *Policy) { p.Preset = "" }, ErrInvalidPreset},
		{"неизвестный пресет", func(p *Policy) { p.Preset = "bogus" }, ErrInvalidPreset},
		{"неизвестный уровень", func(p *Policy) { p.Scope = "bogus" }, ErrInvalidScope},
		{"пустой уровень — глобальный", func(p *Policy) { p.Scope = "" }, nil},
		{"интервал меньше 2.5 дня", func(p *Policy) {
			p.IntervalMin = MinInterval - time.Nanosecond
		}, ErrInvalidInterval},
		{"интервал больше 5 дней", func(p *Policy) {
			p.IntervalMax = MaxInterval + time.Nanosecond
		}, ErrInvalidInterval},
		{"минимум больше максимума", func(p *Policy) {
			p.IntervalMin, p.IntervalMax = MaxInterval, MinInterval
		}, ErrInvalidInterval},
		{"максимум меньше 2.5 дня", func(p *Policy) {
			p.IntervalMax = 24 * time.Hour
		}, ErrInvalidInterval},
		{"день вне недели", func(p *Policy) { p.Days = []time.Weekday{7} }, ErrInvalidDays},
		{"день дважды", func(p *Policy) {
			p.Days = []time.Weekday{time.Monday, time.Monday}
		}, ErrInvalidDays},
		{"час вне суток", func(p *Policy) { p.Hours = []int{24} }, ErrInvalidHours},
		{"отрицательный час", func(p *Policy) { p.Hours = []int{-1} }, ErrInvalidHours},
		{"час дважды", func(p *Policy) { p.Hours = []int{3, 3} }, ErrInvalidHours},
		{"когорта по умолчанию", func(p *Policy) {
			p.CohortTotal, p.CohortIndex = 0, 0
		}, nil},
		{"индекс когорты вне диапазона", func(p *Policy) {
			p.CohortTotal, p.CohortIndex = 3, 3
		}, ErrInvalidCohort},
		{"отрицательный индекс когорты", func(p *Policy) {
			p.CohortTotal, p.CohortIndex = 3, -1
		}, ErrInvalidCohort},
		{"отрицательный размер когорты", func(p *Policy) { p.CohortTotal = -1 }, ErrInvalidCohort},
		{"индекс при пустом размере", func(p *Policy) {
			p.CohortTotal, p.CohortIndex = 0, 3
		}, ErrInvalidCohort},
		{"custom без компонентов", func(p *Policy) {
			p.Preset = PresetCustom
			p.Components = nil
		}, ErrEmptyComponents},
		{"custom с неизвестным компонентом", func(p *Policy) {
			p.Preset = PresetCustom
			p.Components = []Component{Component("bogus")}
		}, ErrInvalidComponent},
		{"custom с дублем", func(p *Policy) {
			p.Preset = PresetCustom
			p.Components = []Component{CompI1, CompI1}
		}, ErrDuplicateComponent},
		{"identity без структурных", func(p *Policy) {
			p.Preset = PresetCustom
			p.Components = []Component{CompIdentity}
		}, ErrIdentityRequiresStructural},
		{"identity без subnet", func(p *Policy) {
			p.Preset = PresetCustom
			p.Components = []Component{CompIdentity, CompServerKey, CompListenPort}
		}, ErrIdentityRequiresStructural},
		{"identity со структурными", func(p *Policy) {
			p.Preset = PresetCustom
			p.Components = []Component{CompIdentity, CompServerKey, CompListenPort, CompSubnet}
		}, nil},
		{"psk и device_key не структурные", func(p *Policy) {
			p.Preset = PresetCustom
			p.Components = []Component{CompPSK, CompDeviceKey}
		}, nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := validPolicy()
			tt.mutate(&p)
			err := ValidatePolicy(p)
			if tt.wantErr == nil {
				if err != nil {
					t.Fatalf("ValidatePolicy: %v", err)
				}
				return
			}
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("ValidatePolicy: %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestResolvePolicy(t *testing.T) {
	global := &Policy{Scope: ScopeGlobal, Enabled: true, Preset: PresetSafe}
	server := &Policy{Scope: ScopeServer, Enabled: true, Preset: PresetSafe}
	channel := &Policy{Scope: ScopeChannel, Enabled: true, Preset: PresetSafe}

	if got := ResolvePolicy(global, server, channel); got != channel {
		t.Fatalf("канал должен побеждать: %p != %p", got, channel)
	}
	channel.Enabled = false
	if got := ResolvePolicy(global, server, channel); got != server {
		t.Fatalf("без канала должен побеждать сервер: %p != %p", got, server)
	}
	server.Enabled = false
	if got := ResolvePolicy(global, server, channel); got != global {
		t.Fatalf("без канала и сервера должна побеждать глобальная: %p != %p", got, global)
	}
	global.Enabled = false
	if got := ResolvePolicy(global, server, channel); got != nil {
		t.Fatalf("все выключены: %p, want nil", got)
	}
	if got := ResolvePolicy(nil, nil, nil); got != nil {
		t.Fatalf("nil: %p, want nil", got)
	}
}
