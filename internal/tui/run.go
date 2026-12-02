package tui

import (
	"context"
	"os"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/maeneko/forgetting/internal/tui/service"
)

// Run запускает TUI. В обычном терминале это Bubble Tea: он сам ловит SIGWINCH
// и присылает WindowSizeMsg, поэтому resize не сбрасывает состояние. В dumb-
// терминале — линейный режим без перерисовки и ANSI.
func Run(ctx context.Context, svc service.Service, opts Options) error {
	if ctx == nil {
		ctx = context.Background()
	}
	opts = detectOptions(opts)
	if opts.In == nil {
		opts.In = os.Stdin
	}
	if opts.Out == nil {
		opts.Out = os.Stdout
	}
	if opts.Dumb {
		return runPlain(ctx, svc, opts)
	}
	model := newModel(svc, opts)
	p := tea.NewProgram(model,
		tea.WithContext(ctx),
		tea.WithInput(opts.In),
		tea.WithOutput(opts.Out),
		tea.WithAltScreen(),
	)
	result, err := p.Run()
	if err != nil {
		// Ошибка TUI важнее действия: установщик при сбое не запускаем.
		return err
	}
	if final, ok := result.(Model); ok && final.installAction != "" && opts.Installer != nil {
		return opts.Installer(final.installAction)
	}
	return nil
}

// detectOptions — окружение важнее кода вызова: NO_COLOR и TERM=dumb не
// должны зависеть от того, передал ли --no-color будущий Main.
func detectOptions(opts Options) Options {
	if _, set := os.LookupEnv("NO_COLOR"); set || os.Getenv("TERM") == "dumb" {
		opts.NoColor = true
	}
	if os.Getenv("TERM") == "dumb" {
		opts.Dumb = true
	}
	return opts
}
