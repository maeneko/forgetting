package tui

import (
	"bufio"
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/maeneko/forgetting/internal/tui/service"
)

// runPlain — режим для TERM=dumb и pipe: один и тот же View, но без
// перерисовки и без управляющих последовательностей. Ввод — строки и короткие
// команды; стрелки в dumb-терминале обычно недоступны.
func runPlain(ctx context.Context, svc service.Service, opts Options) error {
	m := newModel(svc, opts)
	m.plain = true
	m.width, m.height = 80, 24
	m = m.reloadPlain(ctx)
	// Действия нужны «Обзору» для честной доступности перезапуска.
	m = m.reloadPlainFor(ctx, ScreenMaintenance)
	m = m.reloadRecentPlain(ctx)

	scanner := bufio.NewScanner(opts.In)
	for {
		fmt.Fprintln(opts.Out, m.View())
		fmt.Fprintln(opts.Out)
		fmt.Fprint(opts.Out, "› ")
		if !scanner.Scan() {
			return scanner.Err()
		}
		cmd := strings.TrimSpace(scanner.Text())
		var quit bool
		m, quit = m.plainCommand(ctx, cmd)
		if quit {
			break
		}
	}
	// Установщик — уже после выхода из линейного цикла: он может заменить процесс.
	if m.installAction != "" && opts.Installer != nil {
		return opts.Installer(m.installAction)
	}
	return nil
}

func (m Model) plainCommand(ctx context.Context, cmd string) (Model, bool) {
	if m.confirm != nil {
		switch cmd {
		case "y", "yes", "да":
			m = m.plainConfirmed(ctx)
			return m, m.installAction != ""
		case "n", "no", "нет", "esc":
			m.confirm = nil
			return m, false
		default:
			matched := false
			if m.confirm.kind == confirmMaintenance {
				for _, a := range m.actions {
					if strings.EqualFold(cmd, string(a.ID)) {
						m.confirm = &confirmState{kind: confirmMaintenance, action: a, title: a.Title, text: a.Confirm}
						matched = true
					}
				}
			}
			if !matched {
				m.status = "Ответьте y или n"
			}
			return m, false
		}
	}
	if m.targetPick != nil {
		return m.plainTarget(ctx, cmd), false
	}

	switch cmd {
	case "q", "quit", "выход":
		return m, true
	case "?":
		m.help = !m.help
		return m, false
	case "esc", "0", "назад":
		if m.help {
			m.help = false
			return m, false
		}
		if m.screen != ScreenOverview {
			m = m.plainScreen(ctx, ScreenOverview)
		}
		return m, false
	case "1", "2", "3", "4", "5", "6", "7":
		return m.plainScreen(ctx, Screen(int(cmd[0]-'1'))), false
	case "r", "обновить":
		m.loaded[m.screen] = false
		m.loaded[ScreenChannels] = false
		screen := m.screen
		m = m.reloadPlain(ctx)
		if screen == ScreenOverview {
			m = m.reloadPlainFor(ctx, ScreenMaintenance)
			m = m.reloadRecentPlain(ctx)
		}
		return m, false
	case "j", "down", "вниз":
		return m.plainMove(ctx, 1), false
	case "up", "вверх":
		return m.plainMove(ctx, -1), false
	case "k":
		if m.screen == ScreenRotation {
			updated, c := m.rotationAct("skip")
			return updated.(Model).runPlainCmd(ctx, c), false
		}
		return m.plainMove(ctx, -1), false
	case "", "enter", "⏎":
		updated, cmd := m.activate()
		return updated.(Model).runPlainCmd(ctx, cmd), false
	case "u", "поднять":
		updated, c := m.channelUp()
		return updated.(Model).runPlainCmd(ctx, c), false
	case "d", "опустить":
		updated, c := m.channelDown()
		return updated.(Model).runPlainCmd(ctx, c), false
	case "s", "запустить", "создать":
		return m.plainAction(ctx), false
	case "p", "пауза":
		if m.screen == ScreenRotation {
			updated, c := m.rotationAct("pause")
			return updated.(Model).runPlainCmd(ctx, c), false
		}
	case "R", "продолжить":
		if m.screen == ScreenRotation {
			updated, c := m.rotationAct("resume")
			return updated.(Model).runPlainCmd(ctx, c), false
		}
		updated, c := m.restartVPN()
		return updated.(Model).runPlainCmd(ctx, c), false
	case "t", "повторить":
		if m.screen == ScreenMigration {
			updated, c := m.migrationRetry()
			return updated.(Model).runPlainCmd(ctx, c), false
		}
	case "a", "прервать":
		switch m.screen {
		case ScreenRotation:
			updated, c := m.rotationAct("abort")
			return updated.(Model).runPlainCmd(ctx, c), false
		case ScreenMigration:
			updated, c := m.migrationAbort()
			return updated.(Model).runPlainCmd(ctx, c), false
		}
	case "o", "открыть":
		if m.screen == ScreenPanel {
			m.panelFull = true
			m.status = "Полный адрес панели показан ниже"
		}
		return m, false
	case "c", "копировать":
		if m.screen == ScreenPanel && m.panel != nil && m.panel.URL != "" {
			m.status = "Адрес: " + m.panel.URL
		}
		return m, false
	}
	return m, false
}

// plainAction — буква s на экранах с действиями: запуск ротации или создание
// переноса. В линейном режиме команда выполняется тут же.
func (m Model) plainAction(ctx context.Context) Model {
	var cmd tea.Cmd
	switch m.screen {
	case ScreenRotation:
		updated, c := m.rotationStart()
		m, cmd = updated.(Model), c
	case ScreenMigration:
		updated, c := m.migrationCreate()
		m, cmd = updated.(Model), c
	}
	return m.runPlainCmd(ctx, cmd)
}

func (m Model) plainTarget(ctx context.Context, cmd string) Model {
	tp := m.targetPick
	n, err := strconv.Atoi(cmd)
	if err != nil || n < 1 || n > len(tp.options) {
		m.targetPick = nil
		return m
	}
	slot := tp.options[n-1].slot
	m.targetPick = nil
	m.confirm = migrationCreateConfirm(slot)
	return m
}

func (m Model) plainMove(ctx context.Context, delta int) Model {
	// На экранах без списка j/k листают разделы, как раньше.
	switch m.screen {
	case ScreenChannels, ScreenRotation, ScreenMigration, ScreenMaintenance:
		updated, cmd := m.moveSelection(delta)
		return updated.(Model).runPlainCmd(ctx, cmd)
	}
	if delta < 0 && m.screen > ScreenOverview {
		return m.plainScreen(ctx, m.screen-1)
	}
	if delta > 0 && m.screen < ScreenMaintenance {
		return m.plainScreen(ctx, m.screen+1)
	}
	return m
}

func (m Model) plainConfirmed(ctx context.Context) Model {
	c := m.confirm
	m.confirm = nil
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	switch c.kind {
	case confirmMaintenance:
		if strings.HasPrefix(string(c.action.ID), installerActionPrefix) {
			m.installAction = strings.TrimPrefix(string(c.action.ID), installerActionPrefix)
			return m
		}
		m.status = "Выполняется: " + c.action.Title
		if err := m.svc.Perform(ctx, c.action.ID); err != nil {
			m.setError(ScreenMaintenance, err)
			m.status = ""
		} else {
			m.setError(ScreenMaintenance, nil)
			m.status = "Готово: " + c.action.Title
		}
	case confirmChannelUp, confirmChannelDown:
		action := "up"
		if c.kind == confirmChannelDown {
			action = "down"
		}
		if err := m.svc.ChannelAction(ctx, c.slot, action); err != nil {
			m.setError(ScreenChannels, err)
		} else {
			m.setError(ScreenChannels, nil)
			m.status = "Канал " + c.slot + ": готово"
		}
	case confirmRotationStart:
		data, err := m.svc.StartRotation(ctx, defaultServerID, false)
		if err != nil {
			m.setError(ScreenRotation, err)
		} else {
			m.setError(ScreenRotation, nil)
			id := int64(0)
			if data.Run != nil {
				id = data.Run.ID
			}
			m.status = "Ротация запущена · #" + itoa(id)
		}
	case confirmRotationAbort:
		if err := m.svc.RotationAction(ctx, c.runID, "abort"); err != nil {
			m.setError(ScreenRotation, err)
		} else {
			m.setError(ScreenRotation, nil)
			m.status = "Запуск #" + itoa(c.runID) + " прерван"
		}
	case confirmMigrationCreate:
		id, err := m.svc.CreateLegacySEN(ctx, defaultServerID, c.slot, false)
		if err != nil {
			m.setError(ScreenMigration, err)
		} else {
			m.setError(ScreenMigration, nil)
			m.status = "Создано задание переноса #" + itoa(id) + " → " + c.slot
		}
	case confirmMigrationAbort:
		if err := m.svc.MigrationAction(ctx, c.jobID, "abort"); err != nil {
			m.setError(ScreenMigration, err)
		} else {
			m.setError(ScreenMigration, nil)
			m.status = "Перенос #" + itoa(c.jobID) + " прерван"
		}
	}
	m.loaded[m.screen] = false
	m.loaded[ScreenChannels] = false
	m.loaded[ScreenOverview] = false
	return m.reloadPlain(ctx)
}

func (m Model) plainScreen(ctx context.Context, s Screen) Model {
	if s < ScreenOverview || s > ScreenMaintenance {
		return m
	}
	m.screen = s
	m.cursor = int(s)
	m.err = m.errs[s]
	m.status = ""
	if !m.loaded[s] {
		m = m.reloadPlain(ctx)
	}
	if s == ScreenOverview {
		m = m.reloadRecentPlain(ctx)
	}
	return m
}

// reloadRecentPlain читает пять последних событий для «Обзора» синхронно.
func (m Model) reloadRecentPlain(ctx context.Context) Model {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	data, err := m.svc.Journal(ctx, 5)
	updated, _ := m.Update(recentMsg{data: data, err: err})
	return updated.(Model)
}

// reloadPlain выполняет загрузку синхронно: в линейном режиме нет event loop,
// который доставил бы tea.Cmd.
func (m Model) reloadPlain(ctx context.Context) Model {
	return m.reloadPlainFor(ctx, m.screen)
}

// reloadPlainFor читает конкретный экран, не меняя текущий. Так «Обзор» в
// линейном режиме получает список действий для доступности перезапуска.
func (m Model) reloadPlainFor(ctx context.Context, screen Screen) Model {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var msg any
	switch screen {
	case ScreenOverview:
		data, err := m.svc.Overview(ctx)
		msg = overviewMsg{data, err}
	case ScreenChannels:
		data, err := m.svc.Channels(ctx)
		msg = channelsMsg{data, err}
	case ScreenRotation:
		data, err := m.svc.Rotation(ctx, defaultServerID)
		msg = rotationMsg{data, err}
	case ScreenMigration:
		data, err := m.svc.Migrations(ctx, defaultServerID)
		msg = migrationsMsg{data, err}
	case ScreenJournal:
		data, err := m.svc.Journal(ctx, 50)
		msg = journalMsg{data, err}
	case ScreenPanel:
		data, err := m.svc.Panel(ctx)
		msg = panelMsg{data, err}
	case ScreenMaintenance:
		data, err := m.svc.Maintenance(ctx)
		msg = maintenanceMsg{data, err}
	}
	updated, _ := m.Update(msg)
	return updated.(Model)
}

// runPlainCmd доводит команду до сообщений: в линейном режиме нет цикла,
// который сделал бы это за нас. Вложенные Batch тоже разворачиваются.
func (m Model) runPlainCmd(ctx context.Context, cmd tea.Cmd) Model {
	if cmd == nil {
		return m
	}
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, c := range batch {
			m = m.runPlainCmd(ctx, c)
		}
		return m
	}
	updated, next := m.Update(msg)
	m = updated.(Model)
	return m.runPlainCmd(ctx, next)
}
