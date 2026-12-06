package tui

import (
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/maeneko/forgetting/internal/tui/service"
)

var updateGolden = flag.Bool("update", false, "перезаписать golden-кадры")

func goldenModel(t *testing.T, screen Screen, w, h int) Model {
	t.Helper()
	m := fixtureModel(t, Options{NoColor: true})
	m.screen, m.cursor = screen, int(screen)
	m.width, m.height = w, h
	return m
}

func errorModel(t *testing.T, w, h int) Model {
	t.Helper()
	m := fixtureModel(t, Options{NoColor: true})
	m.screen, m.cursor = ScreenOverview, 0
	m.width, m.height = w, h
	m.overview = nil
	m.panel = nil
	m.actions = nil
	m.channels = nil
	m.rotation = nil
	m.rotationRun = nil
	m.migrations = nil
	m.migration = nil
	m.err = errors.New("awg-ctrl не отвечает: connection refused")
	m.errs[ScreenOverview] = m.err
	return m
}

func emptyJournalModel(t *testing.T, w, h int) Model {
	t.Helper()
	m := goldenModel(t, ScreenJournal, w, h)
	m.journal = &service.Journal{KeepDays: 90}
	return m
}

func TestGolden(t *testing.T) {
	cases := []struct {
		name string
		m    func(*testing.T, int, int) Model
		w, h int
	}{
		{"overview_80x24", func(t *testing.T, w, h int) Model { return goldenModel(t, ScreenOverview, w, h) }, 80, 24},
		{"overview_120x40", func(t *testing.T, w, h int) Model { return goldenModel(t, ScreenOverview, w, h) }, 120, 40},
		{"journal_empty_80x24", emptyJournalModel, 80, 24},
		{"journal_empty_120x40", emptyJournalModel, 120, 40},
		{"channels_80x24", func(t *testing.T, w, h int) Model { return goldenModel(t, ScreenChannels, w, h) }, 80, 24},
		{"channels_120x40", func(t *testing.T, w, h int) Model { return goldenModel(t, ScreenChannels, w, h) }, 120, 40},
		{"rotation_80x24", func(t *testing.T, w, h int) Model { return goldenModel(t, ScreenRotation, w, h) }, 80, 24},
		{"rotation_120x40", func(t *testing.T, w, h int) Model { return goldenModel(t, ScreenRotation, w, h) }, 120, 40},
		{"migration_80x24", func(t *testing.T, w, h int) Model { return goldenModel(t, ScreenMigration, w, h) }, 80, 24},
		{"migration_120x40", func(t *testing.T, w, h int) Model { return goldenModel(t, ScreenMigration, w, h) }, 120, 40},
		{"panel_80x24", func(t *testing.T, w, h int) Model { return goldenModel(t, ScreenPanel, w, h) }, 80, 24},
		{"panel_120x40", func(t *testing.T, w, h int) Model { return goldenModel(t, ScreenPanel, w, h) }, 120, 40},
		{"maintenance_80x24", func(t *testing.T, w, h int) Model { return goldenModel(t, ScreenMaintenance, w, h) }, 80, 24},
		{"maintenance_120x40", func(t *testing.T, w, h int) Model { return goldenModel(t, ScreenMaintenance, w, h) }, 120, 40},
		{"error_80x24", errorModel, 80, 24},
		{"error_120x40", errorModel, 120, 40},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.m(t, tc.w, tc.h).View()
			assertFrame(t, got, tc.w, tc.h)
			path := filepath.Join("testdata", "golden", tc.name+".golden")
			if *updateGolden {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if got != string(want) {
				t.Fatalf("кадр %s не совпал\n--- got ---\n%s\n--- want ---\n%s", tc.name, got, want)
			}
		})
	}
}

func TestFramesFitAndNoANSI(t *testing.T) {
	for _, opts := range []Options{{NoColor: true}, {Dumb: true}, {Dumb: true, NoColor: true}} {
		m := fixtureModel(t, opts)
		for _, size := range [][2]int{{60, 20}, {80, 24}, {100, 30}, {120, 40}} {
			m.width, m.height = size[0], size[1]
			for s := ScreenOverview; s <= ScreenMaintenance; s++ {
				m.screen, m.cursor = s, int(s)
				view := m.View()
				assertFrame(t, view, size[0], size[1])
				if strings.Contains(view, "\x1b") {
					t.Fatalf("ANSI при NoColor=%v Dumb=%v, экран %s", opts.NoColor, opts.Dumb, screenLabel(s))
				}
			}
		}
	}
}

func TestNarrowTabsUseShortLabels(t *testing.T) {
	m := fixtureModel(t, Options{NoColor: true})
	m.width, m.height = 60, 20
	m.screen, m.cursor = ScreenRotation, int(ScreenRotation)
	view := m.View()
	assertFrame(t, view, 60, 20)
	if !strings.Contains(view, "Ротац.") {
		t.Fatal("узкие вкладки не сокращены")
	}
	if !strings.Contains(view, "Ротация") {
		t.Fatal("полное имя раздела пропало из шапки")
	}
}

func TestColorFrameFits(t *testing.T) {
	m := fixtureModel(t, Options{})
	if !strings.Contains(m.View(), "\x1b[") {
		t.Fatal("цветной режим не содержит ANSI-стилей")
	}
	assertFrame(t, m.View(), 80, 24)
}

func TestDetectOptions(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	t.Setenv("TERM", "xterm-256color")
	if opts := detectOptions(Options{}); !opts.NoColor {
		t.Fatal("NO_COLOR не отключил цвет")
	}
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "dumb")
	opts := detectOptions(Options{})
	if !opts.Dumb || !opts.NoColor {
		t.Fatalf("TERM=dumb: Dumb=%v NoColor=%v", opts.Dumb, opts.NoColor)
	}
}

func TestResizeKeepsScreenAndFrame(t *testing.T) {
	m := fixtureModel(t, Options{NoColor: true})
	m.screen, m.cursor = ScreenMaintenance, int(ScreenMaintenance)

	updated, _ := m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	m = updated.(Model)
	assertFrame(t, m.View(), 80, 24)
	if m.screen != ScreenMaintenance {
		t.Fatal("resize сбросил экран")
	}

	updated, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	m = updated.(Model)
	assertFrame(t, m.View(), 120, 40)
	if m.width != 120 || m.height != 40 {
		t.Fatalf("размер не сохранился: %dx%d", m.width, m.height)
	}

	updated, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	m = updated.(Model)
	assertFrame(t, m.View(), 80, 24)
}

func assertFrame(t *testing.T, view string, w, h int) {
	t.Helper()
	lines := strings.Split(view, "\n")
	if len(lines) != h {
		t.Fatalf("строк %d, ожидалось %d", len(lines), h)
	}
	for i, line := range lines {
		if got := ansi.StringWidth(line); got > w {
			t.Fatalf("строка %d шире %d: %d — %q", i+1, w, got, line)
		}
	}
}
