package rotation

import (
	"errors"
	"math/rand/v2"
	"testing"
	"time"
)

var testNow = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC) // четверг

func pcg(seed uint64) *rand.Rand {
	return rand.New(rand.NewPCG(seed, seed))
}

func TestNextRunBounds(t *testing.T) {
	p := validPolicy()
	for seed := uint64(0); seed < 64; seed++ {
		at, catchUp, err := NextRun(testNow, p, pcg(seed))
		if err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		if catchUp {
			t.Fatalf("seed %d: неожиданный догоняющий запуск", seed)
		}
		if at.Before(testNow.Add(MinInterval)) || at.After(testNow.Add(MaxInterval)) {
			t.Fatalf("seed %d: %s вне [%s, %s]", seed, at,
				testNow.Add(MinInterval), testNow.Add(MaxInterval))
		}
	}

	// nil rng — глобальный источник, но границы те же.
	at, catchUp, err := NextRun(testNow, p, nil)
	if err != nil || catchUp || at.Before(testNow.Add(MinInterval)) || at.After(testNow.Add(MaxInterval)) {
		t.Fatalf("nil rng: %s, catchUp=%v, err=%v", at, catchUp, err)
	}
}

func TestNextRunIntervalBoundaries(t *testing.T) {
	for _, d := range []time.Duration{MinInterval, MaxInterval} {
		p := validPolicy()
		p.IntervalMin, p.IntervalMax = d, d
		at, catchUp, err := NextRun(testNow, p, pcg(1))
		if err != nil {
			t.Fatalf("%s: %v", d, err)
		}
		if catchUp || !at.Equal(testNow.Add(d)) {
			t.Fatalf("%s: %s, catchUp=%v; want %s", d, at, catchUp, testNow.Add(d))
		}
	}
}

func TestNextRunAllowedWindow(t *testing.T) {
	p := validPolicy()
	p.Days = []time.Weekday{time.Monday}
	p.Hours = []int{3}

	for seed := uint64(0); seed < 32; seed++ {
		at, catchUp, err := NextRun(testNow, p, pcg(seed))
		if err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		if catchUp {
			t.Fatalf("seed %d: неожиданный догоняющий запуск", seed)
		}
		if at.Weekday() != time.Monday || at.Hour() != 3 {
			t.Fatalf("seed %d: %s, want понедельник 03:xx", seed, at)
		}
		if at.Before(testNow.Add(MinInterval)) || at.After(testNow.Add(MaxInterval)) {
			t.Fatalf("seed %d: %s вне окна", seed, at)
		}
	}
}

func TestNextRunMissedWindow(t *testing.T) {
	p := validPolicy()
	p.Days = []time.Weekday{time.Friday}
	p.Hours = []int{3}

	at, catchUp, err := NextRun(testNow, p, pcg(1))
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 1, 9, 3, 0, 0, 0, time.UTC) // пятница после окна
	if !catchUp || !at.Equal(want) {
		t.Fatalf("окно пропущено: %s, catchUp=%v; want %s, true", at, catchUp, want)
	}
}

func TestNextRunCatchUp(t *testing.T) {
	p := validPolicy()
	p.NextAt = testNow.Add(-time.Hour)
	at, catchUp, err := NextRun(testNow, p, pcg(1))
	if err != nil {
		t.Fatal(err)
	}
	if !catchUp || !at.Equal(testNow) {
		t.Fatalf("пропущенный NextAt: %s, catchUp=%v; want now, true", at, catchUp)
	}

	p.NextAt = testNow.Add(72 * time.Hour)
	at, catchUp, err = NextRun(testNow, p, pcg(1))
	if err != nil {
		t.Fatal(err)
	}
	if catchUp || !at.Equal(p.NextAt) {
		t.Fatalf("будущий NextAt: %s, catchUp=%v; want %s, false", at, catchUp, p.NextAt)
	}
}

func TestNextRunDeterministic(t *testing.T) {
	p := validPolicy()
	first, _, err := NextRun(testNow, p, pcg(7))
	if err != nil {
		t.Fatal(err)
	}
	second, _, err := NextRun(testNow, p, pcg(7))
	if err != nil {
		t.Fatal(err)
	}
	if !first.Equal(second) {
		t.Fatalf("одинаковый seed дал %s и %s", first, second)
	}

	other, _, err := NextRun(testNow, p, pcg(8))
	if err != nil {
		t.Fatal(err)
	}
	if first.Equal(other) {
		t.Fatalf("разные seed дали одно время %s", first)
	}
}

func TestNextRunInvalidPolicy(t *testing.T) {
	if _, _, err := NextRun(testNow, Policy{}, pcg(1)); !errors.Is(err, ErrInvalidPreset) {
		t.Fatalf("пустая политика: %v, want ErrInvalidPreset", err)
	}
}
