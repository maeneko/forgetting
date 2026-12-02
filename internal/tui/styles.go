package tui

import (
	"io"

	"github.com/charmbracelet/lipgloss"
	"github.com/maeneko/forgetting/internal/tui/service"
	"github.com/muesli/termenv"
)

// Options — переключатели, которые важнее окружения: --no-color и TERM=dumb.
type Options struct {
	NoColor bool
	Dumb    bool
	In      io.Reader
	Out     io.Writer

	// Installer — необязательный колбэк установщика. TUI сам не запускает
	// install.sh и не делает syscall.Exec: по подтверждению он выходит из
	// alt-screen и отдаёт действие вызывающему. nil — установочных действий нет.
	Installer func(action string) error
}

// styles — вся палитра в одном месте. Renderer локальный, а не глобальный:
// тесты и два TUI в одном процессе не перекрашивают друг друга.
type styles struct {
	r *lipgloss.Renderer

	accent  lipgloss.Style
	primary lipgloss.Style
	muted   lipgloss.Style
	success lipgloss.Style
	warning lipgloss.Style
	danger  lipgloss.Style

	accentBold  lipgloss.Style
	primaryBold lipgloss.Style
}

func newStyles(noColor bool) *styles {
	r := lipgloss.NewRenderer(io.Discard)
	profile := termenv.ANSI256
	if noColor {
		profile = termenv.Ascii
	} else if termenv.EnvColorProfile() == termenv.TrueColor {
		// truecolor — только если терминал сам его заявил; иначе 256-цветный fallback.
		profile = termenv.TrueColor
	}
	r.SetColorProfile(profile)

	color := func(hex string) lipgloss.Style {
		return r.NewStyle().Foreground(lipgloss.Color(hex))
	}
	return &styles{
		r:       r,
		accent:  color("#a96bff"),
		primary: color("#6a45b8"),
		muted:   color("#5a4a3a"),
		success: color("#639922"),
		warning: color("#e08a2c"),
		danger:  color("#ba1a1a"),

		accentBold:  color("#a96bff").Bold(true),
		primaryBold: color("#6a45b8").Bold(true),
	}
}

func (s *styles) bold(v string) string { return s.r.NewStyle().Bold(true).Render(v) }

func (s *styles) status(st service.Status) (symbol, word string) {
	switch st {
	case service.StatusRunning:
		return "●", "работает"
	case service.StatusStopped:
		return "○", "остановлен"
	case service.StatusWarning:
		return "⚠", "предупреждение"
	case service.StatusNotConfigured:
		return "○", "не настроен"
	default:
		return "⚠", "нет данных"
	}
}
