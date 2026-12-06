package tui

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/maeneko/forgetting/internal/tui/service"
)

func TestScreenKeys(t *testing.T) {
	m := fixtureModel(t, Options{NoColor: true})

	m, _ = press(m, "5")
	if m.screen != ScreenJournal {
		t.Fatalf("5 открыл %s", screenLabel(m.screen))
	}
	m, _ = press(m, "7")
	if m.screen != ScreenMaintenance {
		t.Fatalf("7 открыл %s", screenLabel(m.screen))
	}
	m, _ = press(m, "esc")
	if m.screen != ScreenOverview {
		t.Fatalf("Esc вернул %s", screenLabel(m.screen))
	}

	m, _ = press(m, "?")
	if !m.help {
		t.Fatal("? не открыл помощь")
	}
	if !strings.Contains(m.View(), "Помощь") {
		t.Fatal("в кадре нет помощи")
	}
	m, _ = press(m, "esc")
	if m.help {
		t.Fatal("Esc не закрыл помощь")
	}
}

func TestMaintenanceConfirmation(t *testing.T) {
	m, fs := fixtureModelSvc(t, Options{NoColor: true})
	m.screen, m.cursor = ScreenMaintenance, int(ScreenMaintenance)

	m, _ = press(m, "enter")
	if m.confirm == nil {
		t.Fatal("Enter не открыл подтверждение")
	}
	m, _ = press(m, "esc")
	if m.confirm != nil {
		t.Fatal("Esc не закрыл подтверждение")
	}

	m, _ = press(m, "enter")
	m, _ = press(m, "right")
	updated, cmd := m.Update(key("enter"))
	if cmd == nil {
		t.Fatal("подтверждение не запустило действие")
	}
	msg := cmd()
	updated, _ = updated.Update(msg)
	m = updated.(Model)

	fs.mu.Lock()
	performed := append([]service.ActionID(nil), fs.performed...)
	fs.mu.Unlock()
	if len(performed) != 1 || performed[0] != service.ActionRestartVPN {
		t.Fatalf("выполнено %v", performed)
	}
	if !strings.Contains(m.status, "Готово") {
		t.Fatalf("статус после действия: %q", m.status)
	}
}

func TestWideOverviewHasRailQuickColumnAndContent(t *testing.T) {
	m := fixtureModel(t, Options{NoColor: true})
	m.screen, m.cursor = ScreenOverview, int(ScreenOverview)
	m.width, m.height = 120, 40

	view := m.View()
	if !strings.Contains(view, "Быстрые действия") {
		t.Fatal("нет колонки «Быстрые действия»")
	}
	if strings.Contains(view, "Разделы") {
		t.Fatal("правая колонка «Разделы» вернулась")
	}
	if !strings.Contains(view, "▌ 1 Обзор") {
		t.Fatal("на «Обзоре» нет левого рельса разделов")
	}
	if strings.Contains(view, "Детали") {
		t.Fatal("на «Обзоре» появилась колонка «Детали»")
	}
	if !strings.Contains(view, "Последние подключения") {
		t.Fatal("на «Обзоре» нет последних подключений")
	}
	if !strings.Contains(view, "› Обновить") {
		t.Fatal("курсор не виден в колонке быстрых действий")
	}

	m, _ = press(m, "down")
	if m.quickAt != 1 {
		t.Fatalf("стрелка не сдвинула выбор: %d", m.quickAt)
	}
	if !strings.Contains(m.View(), "› Перезапустить VPN") {
		t.Fatal("курсор не перешёл на вторую строку")
	}
	m, _ = press(m, "down")
	if m.quickAt != 1 {
		t.Fatalf("курсор вышел за два быстрых действия: %d", m.quickAt)
	}
	if strings.Contains(m.View(), "› Каналы") {
		t.Fatal("курсор попал в разделы вместо быстрых действий")
	}
}

func TestNarrowOverviewHasQuickActionsAboveContent(t *testing.T) {
	m := fixtureModel(t, Options{NoColor: true})
	m.screen, m.cursor = ScreenOverview, int(ScreenOverview)
	m.width, m.height = 80, 24

	view := m.View()
	if !strings.Contains(view, "Быстрые действия") {
		t.Fatal("на 80×24 нет блока быстрых действий")
	}
	if strings.Contains(view, "Разделы") {
		t.Fatal("на 80×24 появился отдельный блок «Разделы»")
	}
	if !strings.Contains(view, "Обновить") || !strings.Contains(view, "Перезапустить VPN") {
		t.Fatal("на 80×24 потерялись быстрые действия")
	}
	for _, label := range []string{"Каналы", "Ротация", "Перенос", "Журнал", "Панель", "Обслуживание"} {
		if !strings.Contains(view, label) {
			t.Fatalf("на 80×24 потерялся раздел %q", label)
		}
	}
	if strings.Index(view, "Быстрые действия") > strings.Index(view, "Сервисы") {
		t.Fatal("блок быстрых действий должен стоять до статуса")
	}
}

func TestOverviewRestartUsesServiceAction(t *testing.T) {
	m, fs := fixtureModelSvc(t, Options{NoColor: true})
	m.screen, m.cursor = ScreenOverview, int(ScreenOverview)
	m.width, m.height = 80, 24

	m, _ = press(m, "R")
	if m.confirm == nil || m.confirm.kind != confirmMaintenance {
		t.Fatalf("R не открыл подтверждение перезапуска: %+v", m.confirm)
	}
	m, _ = press(m, "right")
	updated, cmd := m.Update(key("enter"))
	m = updated.(Model)
	m = runCmd(t, m, cmd)

	fs.mu.Lock()
	performed := append([]service.ActionID(nil), fs.performed...)
	fs.mu.Unlock()
	if len(performed) != 1 || performed[0] != service.ActionRestartVPN {
		t.Fatalf("перезапуск не выполнен через Maintenance: %v", performed)
	}
	if !strings.Contains(m.status, "Готово") {
		t.Fatalf("статус после перезапуска: %q", m.status)
	}
}

func TestOverviewRestartUnavailableWhenServiceStopped(t *testing.T) {
	m := fixtureModel(t, Options{NoColor: true})
	m.screen, m.cursor = ScreenOverview, int(ScreenOverview)
	m.width, m.height = 80, 24
	m.overview.Services[0].Status = service.StatusStopped

	if m.restartAvailable() {
		t.Fatal("перезапуск доступен при остановленном сервисе")
	}
	m, _ = press(m, "R")
	if m.confirm != nil {
		t.Fatal("открылось подтверждение недоступного действия")
	}
	if !strings.Contains(m.status, "недоступен") {
		t.Fatalf("статус без причины: %q", m.status)
	}
	if !strings.Contains(m.View(), "R недоступен") {
		t.Fatal("нижняя панель не показывает недоступность R")
	}
}

func TestRecentJournalErrorIsNotOverviewError(t *testing.T) {
	m := fixtureModel(t, Options{NoColor: true})
	m.screen, m.cursor = ScreenOverview, int(ScreenOverview)
	m.width, m.height = 80, 24
	m.recent = nil
	updated, _ := m.Update(recentMsg{err: errUnavailable})
	m = updated.(Model)

	if m.err != nil || m.errs[ScreenOverview] != nil {
		t.Fatal("ошибка журнала стала ошибкой обзора")
	}
	if !strings.Contains(m.View(), "журнал недоступен") {
		t.Fatal("нет честной подписи о недоступном журнале")
	}
}

func TestRefreshAndQuit(t *testing.T) {
	m := fixtureModel(t, Options{NoColor: true})
	if _, busy := press(m, "r"); !busy {
		t.Fatal("r не вернул команду загрузки")
	}
	if _, busy := press(m, "q"); !busy {
		t.Fatal("q не вернул команду выхода")
	}
	if _, busy := press(m, "ctrl+c"); !busy {
		t.Fatal("Ctrl+C не вернул команду выхода")
	}
}

func TestInstallerActionsInMaintenance(t *testing.T) {
	m := fixtureModel(t, Options{NoColor: true, Installer: func(string) error { return nil }})
	updated, _ := m.Update(maintenanceMsg{data: fixtureActions()})
	m = updated.(Model)

	if len(m.actions) != 4 {
		t.Fatalf("действий %d, ожидалось 4: %+v", len(m.actions), m.actions)
	}
	if m.actions[0].ID != service.ActionRestartVPN {
		t.Fatalf("перезапуск VPN пропал: %+v", m.actions[0])
	}
	want := map[service.ActionID]bool{
		"installer.update":    false,
		"installer.reinstall": false,
		"installer.uninstall": false,
	}
	for _, a := range m.actions[1:] {
		if _, ok := want[a.ID]; ok {
			want[a.ID] = true
		}
	}
	for id, seen := range want {
		if !seen {
			t.Fatalf("нет действия %s", id)
		}
	}
	if !m.actions[2].Destructive || m.actions[1].Destructive {
		t.Fatalf("destructive проставлен неверно: %+v", m.actions[1:])
	}

	// Повторная загрузка не должна дублировать установочные действия.
	updated, _ = m.Update(maintenanceMsg{data: fixtureActions()})
	m = updated.(Model)
	if len(m.actions) != 4 {
		t.Fatalf("действия продублированы: %+v", m.actions)
	}
}

func TestInstallerActionQuitsBeforePerform(t *testing.T) {
	m, fs := fixtureModelSvc(t, Options{NoColor: true, Installer: func(string) error { return nil }})
	updated, _ := m.Update(maintenanceMsg{data: fixtureActions()})
	m = updated.(Model)
	m.screen, m.cursor = ScreenMaintenance, int(ScreenMaintenance)
	for i, a := range m.actions {
		if a.ID == "installer.update" {
			m.actionAt = i
		}
	}

	m, _ = press(m, "enter")
	if m.confirm == nil {
		t.Fatal("Enter не открыл подтверждение")
	}
	m, _ = press(m, "right")
	updated, cmd := m.Update(key("enter"))
	m = updated.(Model)
	if cmd == nil {
		t.Fatal("установочное действие не завершило TUI")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatal("установочное действие не вернуло tea.Quit")
	}
	if m.installAction != "update" {
		t.Fatalf("installAction = %q", m.installAction)
	}
	fs.mu.Lock()
	performed := len(fs.performed)
	fs.mu.Unlock()
	if performed != 0 {
		t.Fatal("Perform вызван для установочного действия")
	}
}

func TestNoInstallerActionsWithoutCallback(t *testing.T) {
	m := fixtureModel(t, Options{NoColor: true})
	updated, _ := m.Update(maintenanceMsg{data: fixtureActions()})
	m = updated.(Model)
	if len(m.actions) != 1 || m.actions[0].ID != service.ActionRestartVPN {
		t.Fatalf("без колбэка список изменился: %+v", m.actions)
	}
}

func TestPlainInstallerRunsAfterExit(t *testing.T) {
	var got string
	var out bytes.Buffer
	opts := Options{
		Dumb: true, NoColor: true, In: strings.NewReader("7\nj\n\ny\n"), Out: &out,
		Installer: func(action string) error {
			got = action
			return nil
		},
	}
	if err := Run(context.Background(), fixtureService(), opts); err != nil {
		t.Fatal(err)
	}
	if got != "update" {
		t.Fatalf("колбэк получил %q", got)
	}
	if !strings.Contains(out.String(), "Обновить") {
		t.Fatal("в линейном режиме нет установочных действий")
	}
}

func TestPanelShowAndCopyWithoutANSI(t *testing.T) {
	m := fixtureModel(t, Options{NoColor: true})
	m.screen, m.cursor = ScreenPanel, int(ScreenPanel)

	m, _ = press(m, "enter")
	if !m.panelFull {
		t.Fatal("Enter не показал полный адрес")
	}
	m, _ = press(m, "c")
	if !strings.Contains(m.status, "Адрес:") {
		t.Fatalf("без цвета копирование должно показать адрес: %q", m.status)
	}
	if strings.Contains(m.View(), "\x1b") {
		t.Fatal("View с NoColor содержит ANSI")
	}
}

var errUnavailable = errors.New("awg-ctrl не отвечает: connection refused")

func TestRefreshErrorKeepsSnapshot(t *testing.T) {
	m := fixtureModel(t, Options{NoColor: true})
	before := *m.overview
	updated, _ := m.Update(overviewMsg{err: errUnavailable})
	m = updated.(Model)
	if m.overview == nil || m.overview.ServerName != before.ServerName {
		t.Fatal("ошибка стёрла последний снимок")
	}
	if m.err == nil {
		t.Fatal("ошибка не попала в модель")
	}
	if !strings.Contains(m.View(), "connection refused") {
		t.Fatal("ошибка не видна в кадре")
	}
}

func TestConfirmFrameFits(t *testing.T) {
	for _, size := range [][2]int{{80, 24}, {120, 40}} {
		m := fixtureModel(t, Options{NoColor: true})
		m.screen, m.cursor = ScreenMaintenance, int(ScreenMaintenance)
		m.width, m.height = size[0], size[1]
		m, _ = press(m, "enter")
		if m.confirm == nil {
			t.Fatal("подтверждение не открылось")
		}
		assertFrame(t, m.View(), size[0], size[1])
	}
}

func TestChannelDownNeedsConfirmation(t *testing.T) {
	m, fs := fixtureModelSvc(t, Options{NoColor: true})
	m.screen, m.cursor = ScreenChannels, int(ScreenChannels)
	m.channelAt = 0 // awg1 поднят

	m, _ = press(m, "d")
	if m.confirm == nil || m.confirm.kind != confirmChannelDown || m.confirm.slot != "awg1" {
		t.Fatalf("подтверждение не открылось: %+v", m.confirm)
	}
	m, _ = press(m, "esc")
	if m.confirm != nil {
		t.Fatal("Esc не закрыл подтверждение")
	}

	m, _ = press(m, "d")
	m, _ = press(m, "right")
	updated, cmd := m.Update(key("enter"))
	m = updated.(Model)
	m = runCmd(t, m, cmd)

	fs.mu.Lock()
	calls := append([]string(nil), fs.channelCalls...)
	fs.mu.Unlock()
	if len(calls) != 1 || calls[0] != "awg1:down" {
		t.Fatalf("вызовы: %v", calls)
	}
	if !strings.Contains(m.status, "awg1") {
		t.Fatalf("статус: %q", m.status)
	}
}

func TestChannelUpHiddenWhenAlreadyUp(t *testing.T) {
	m := fixtureModel(t, Options{NoColor: true})
	m.screen, m.cursor = ScreenChannels, int(ScreenChannels)
	m.channelAt = 0
	if strings.Contains(m.View(), "u поднять") {
		t.Fatal("кнопка подъёма видна для поднятого канала")
	}
	if !strings.Contains(m.View(), "d опустить") {
		t.Fatal("нет доступного действия опускания")
	}
	m.channelAt = 1 // sen0 опущен
	if strings.Contains(m.View(), "d опустить") {
		t.Fatal("кнопка опускания видна для опущенного канала")
	}
	if !strings.Contains(m.View(), "u поднять") {
		t.Fatal("нет доступного действия подъёма")
	}
}

func TestRotationConfirmStartsRun(t *testing.T) {
	m, fs := fixtureModelSvc(t, Options{NoColor: true})
	m.screen, m.cursor = ScreenRotation, int(ScreenRotation)
	m.rotationAt = 0

	_, cmd := m.Update(key("s"))
	m = runCmd(t, m, cmd)
	if m.confirm == nil || m.confirm.kind != confirmRotationStart {
		t.Fatalf("подтверждение запуска не открылось: %+v", m.confirm)
	}
	m, _ = press(m, "right")
	updated, start := m.Update(key("enter"))
	m = updated.(Model)
	m = runCmd(t, m, start)

	fs.mu.Lock()
	calls := append([]string(nil), fs.rotationCalls...)
	fs.mu.Unlock()
	if len(calls) != 1 || calls[0] != "start" {
		t.Fatalf("вызовы ротации: %v", calls)
	}
	if !strings.Contains(m.status, "запуск") {
		t.Fatalf("статус: %q", m.status)
	}
}

func TestRotationBlockedDryRunDoesNotConfirm(t *testing.T) {
	m, fs := fixtureModelSvc(t, Options{NoColor: true})
	fs.dryStart = service.RotationStart{DryRun: true, WouldStart: false, Blocked: []service.RotationBlock{{Component: "server_key", Reason: "не поддержан"}}}
	m.screen, m.cursor = ScreenRotation, int(ScreenRotation)
	m.rotationAt = 0

	_, cmd := m.Update(key("s"))
	m = runCmd(t, m, cmd)
	if m.confirm != nil {
		t.Fatal("подтверждение открылось при запрете запуска")
	}
	if !strings.Contains(m.status, "server_key") {
		t.Fatalf("статус без причины: %q", m.status)
	}
}

func TestRotationPollsWhileActive(t *testing.T) {
	m := fixtureModel(t, Options{NoColor: true})
	m.screen, m.cursor = ScreenRotation, int(ScreenRotation)
	view := fixtureRotation()
	view.ActiveRun = &service.RotationRun{ID: 12, State: "running"}
	updated, cmd := m.Update(rotationMsg{data: view})
	m = updated.(Model)
	if cmd == nil || !m.rotationPoll {
		t.Fatalf("активный запуск не включил автообновление: cmd=%v poll=%v", cmd != nil, m.rotationPoll)
	}

	view.ActiveRun.State = "done"
	updated, _ = m.Update(rotationMsg{data: view})
	m = updated.(Model)
	updated, cmd = m.Update(rotationTickMsg{})
	m = updated.(Model)
	if cmd != nil || m.rotationPoll {
		t.Fatalf("завершённый запуск продолжил опрос: cmd=%v poll=%v", cmd != nil, m.rotationPoll)
	}
}

func TestRotationErrorKeepsSnapshot(t *testing.T) {
	m := fixtureModel(t, Options{NoColor: true})
	m.screen, m.cursor = ScreenRotation, int(ScreenRotation)
	before := m.rotation.ServerID
	updated, _ := m.Update(rotationMsg{err: errUnavailable})
	m = updated.(Model)
	if m.rotation == nil || m.rotation.ServerID != before {
		t.Fatal("ошибка стёрла снимок ротации")
	}
	if !strings.Contains(m.View(), "connection refused") {
		t.Fatal("ошибка не видна в кадре")
	}
}

func TestMigrationCreateWithSingleTarget(t *testing.T) {
	m, fs := fixtureModelSvc(t, Options{NoColor: true})
	m.screen, m.cursor = ScreenMigration, int(ScreenMigration)
	m.migrationAt = 0

	m, _ = press(m, "s")
	if m.confirm == nil || m.confirm.kind != confirmMigrationCreate || m.confirm.slot != "sen0" {
		t.Fatalf("подтверждение переноса: %+v", m.confirm)
	}
	m, _ = press(m, "right")
	updated, cmd := m.Update(key("enter"))
	m = updated.(Model)
	m = runCmd(t, m, cmd)

	fs.mu.Lock()
	created := append([]string(nil), fs.createdIDs...)
	fs.mu.Unlock()
	if len(created) != 1 || created[0] != "sen0" {
		t.Fatalf("созданные переносы: %v", created)
	}
}

func TestMigrationTargetPicker(t *testing.T) {
	m := fixtureModel(t, Options{NoColor: true})
	m.screen, m.cursor = ScreenMigration, int(ScreenMigration)
	m.channels = append(m.channels, service.Channel{Name: "sen1", Kind: "sen", Subnet: "10.11"})

	m, _ = press(m, "s")
	if m.targetPick == nil || len(m.targetPick.options) != 2 {
		t.Fatalf("выбор цели не открылся: %+v", m.targetPick)
	}
	assertFrame(t, m.View(), 80, 24)

	m, _ = press(m, "down")
	m, _ = press(m, "enter")
	if m.targetPick != nil {
		t.Fatal("Enter не закрыл выбор цели")
	}
	if m.confirm == nil || m.confirm.slot != "sen1" {
		t.Fatalf("цель не выбрана: %+v", m.confirm)
	}
	assertFrame(t, m.View(), 80, 24)
}

func TestMigrationActionAvailability(t *testing.T) {
	m := fixtureModel(t, Options{NoColor: true})
	m.screen, m.cursor = ScreenMigration, int(ScreenMigration)

	m.migrationAt = 0 // running
	if !m.migrationAbortAvailable() || m.migrationRetryAvailable() {
		t.Fatal("для running доступен только abort")
	}
	m.migrations[0].State = "failed"
	if !m.migrationRetryAvailable() || m.migrationAbortAvailable() {
		t.Fatal("для failed доступен только retry")
	}
	m.migrations[0].State = "done"
	if m.migrationRetryAvailable() || m.migrationAbortAvailable() {
		t.Fatal("завершённое задание не должно предлагать действия")
	}
}

func TestPlainModeHasNoANSI(t *testing.T) {
	var out bytes.Buffer
	in := strings.NewReader("5\n?\nesc\nq\n")
	opts := Options{Dumb: true, NoColor: true, In: in, Out: &out}
	if err := Run(context.Background(), fixtureService(), opts); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if got == "" {
		t.Fatal("dumb-режим ничего не вывел")
	}
	if strings.Contains(got, "\x1b") {
		t.Fatalf("dumb-режим содержит ANSI:\n%q", got)
	}
	if !strings.Contains(got, "Журнал") {
		t.Fatal("dumb-режим не открыл журнал")
	}
}
