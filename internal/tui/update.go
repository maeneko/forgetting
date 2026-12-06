package tui

import (
	"context"
	"encoding/base64"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/maeneko/forgetting/internal/tui/service"
)

// Update — клавиатура и загрузки. Destructive-действия проходят только через
// диалог: Enter в списке открывает его, Enter в диалоге выполняет.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		return m, nil

	case tea.KeyMsg:
		return m.updateKey(msg)

	case overviewMsg:
		m.finish()
		if msg.data.Brand != "" || msg.data.ServerName != "" || len(msg.data.Services) > 0 || m.overview == nil {
			data := msg.data
			m.overview = &data
		}
		m.setError(ScreenOverview, msg.err)
		m.setLoaded(ScreenOverview)
		return m, nil

	case journalMsg:
		m.finish()
		if msg.err == nil || m.journal == nil {
			data := msg.data
			m.journal = &data
		}
		m.setError(ScreenJournal, msg.err)
		m.setLoaded(ScreenJournal)
		return m, nil

	case recentMsg:
		m.finish()
		// Ошибка журнала остаётся подписью на «Обзоре», а не ошибкой экрана:
		// последний снимок не стирается.
		m.recentErr = msg.err
		if msg.err == nil {
			data := msg.data
			m.recent = &data
		}
		return m, nil

	case panelMsg:
		m.finish()
		if msg.data.Configured || m.panel == nil {
			data := msg.data
			m.panel = &data
		}
		m.setError(ScreenPanel, msg.err)
		m.setLoaded(ScreenPanel)
		return m, nil

	case maintenanceMsg:
		m.finish()
		if msg.err == nil && msg.data == nil {
			msg.data = []service.Action{}
		}
		// Установочные действия добавляются только к успешному списку: при
		// ошибке экран должен показать ошибку, а не подменить её кнопками.
		if msg.err == nil && m.opts.Installer != nil {
			msg.data = withInstallerActions(msg.data)
		}
		if msg.err == nil || m.actions == nil {
			m.actions = msg.data
			if m.actionAt >= len(m.actions) {
				m.actionAt = max(0, len(m.actions)-1)
			}
		}
		m.setError(ScreenMaintenance, msg.err)
		m.setLoaded(ScreenMaintenance)
		return m, nil

	case actionMsg:
		m.finish()
		if msg.err != nil {
			m.setError(ScreenMaintenance, msg.err)
			m.status = ""
		} else {
			m.setError(ScreenMaintenance, nil)
			m.status = "Готово: " + msg.action.Title
		}
		return m, tea.Batch(m.startLoad(ScreenOverview), m.startLoad(ScreenMaintenance))

	case channelsMsg:
		m.finish()
		if msg.err == nil {
			if msg.data == nil {
				msg.data = []service.Channel{}
			}
			m.channels = msg.data
			if m.channelAt >= len(m.channels) {
				m.channelAt = max(0, len(m.channels)-1)
			}
		}
		m.setError(ScreenChannels, msg.err)
		m.setLoaded(ScreenChannels)
		var cmd tea.Cmd
		if m.awaitChannels {
			m.awaitChannels = false
			if msg.err != nil {
				m.status = "Не удалось получить каналы для переноса"
			} else {
				cmd = m.openMigrationCreate()
			}
		}
		return m, cmd

	case channelActionMsg:
		m.finish()
		if msg.err != nil {
			m.setError(ScreenChannels, msg.err)
			m.status = ""
		} else {
			m.setError(ScreenChannels, nil)
			word := "поднят"
			if msg.action == "down" {
				word = "опущен"
			}
			m.status = "Канал " + msg.name + " " + word
		}
		return m, tea.Batch(m.startLoad(ScreenChannels), m.startLoad(ScreenOverview))

	case rotationMsg:
		m.finish()
		prevID := int64(0)
		if r, ok := m.selectedRotationRun(); ok {
			prevID = r.ID
		}
		if msg.err == nil {
			data := msg.data
			m.rotation = &data
			m.setRotationSelection(prevID)
			if m.rotationRun != nil {
				if r, ok := m.selectedRotationRun(); !ok || r.ID != m.rotationRun.Run.ID {
					m.rotationRun = nil
				}
			}
		}
		m.setError(ScreenRotation, msg.err)
		m.setLoaded(ScreenRotation)
		var cmds []tea.Cmd
		if msg.err == nil {
			if r, ok := m.selectedRotationRun(); ok {
				cmds = append(cmds, m.startLoadRotationRun(r.ID))
			}
			cmds = append(cmds, m.ensureRotationPoll())
		}
		return m, tea.Batch(cmds...)

	case rotationRunMsg:
		m.finish()
		// Ответ мог прийти после смены выбора: чужой прогресс не показываем.
		if r, ok := m.selectedRotationRun(); !ok || r.ID != msg.id {
			return m, nil
		}
		if msg.err == nil {
			data := msg.data
			m.rotationRun = &data
			m.setError(ScreenRotation, nil)
		} else {
			m.setError(ScreenRotation, msg.err)
		}
		return m, nil

	case rotationDryMsg:
		m.finish()
		if msg.err != nil {
			m.setError(ScreenRotation, msg.err)
			m.status = ""
			return m, nil
		}
		if !msg.data.WouldStart {
			m.setError(ScreenRotation, nil)
			m.status = "Запуск не начнётся: " + rotationBlockText(msg.data.Blocked)
			return m, nil
		}
		m.setError(ScreenRotation, nil)
		m.confirm = &confirmState{
			kind:  confirmRotationStart,
			title: "Запустить ротацию?",
			text:  rotationPlanText(msg.data.Plan),
		}
		return m, nil

	case rotationActionMsg:
		m.finish()
		if msg.err != nil {
			m.setError(ScreenRotation, msg.err)
			m.status = ""
		} else {
			m.setError(ScreenRotation, nil)
			m.status = "Готово: " + rotationActionWord(msg.action) + " · запуск #" + itoa(msg.runID)
		}
		cmds := []tea.Cmd{m.startLoad(ScreenRotation)}
		if r, ok := m.selectedRotationRun(); ok {
			cmds = append(cmds, m.startLoadRotationRun(r.ID))
		}
		return m, tea.Batch(cmds...)

	case rotationTickMsg:
		m.rotationPoll = false
		if m.plain || m.screen != ScreenRotation || !m.rotationPollNeeded() {
			return m, nil
		}
		poll := m.ensureRotationPoll()
		return m, tea.Batch(m.startLoad(ScreenRotation), poll)

	case migrationsMsg:
		m.finish()
		prevID := int64(0)
		if j, ok := m.selectedMigration(); ok {
			prevID = j.ID
		}
		if msg.err == nil {
			if msg.data == nil {
				msg.data = []service.MigrationView{}
			}
			m.migrations = msg.data
			m.setMigrationSelection(prevID)
		}
		m.setError(ScreenMigration, msg.err)
		m.setLoaded(ScreenMigration)
		if msg.err != nil {
			return m, nil
		}
		if j, ok := m.selectedMigration(); ok {
			return m, m.startLoadMigration(j.ID)
		}
		return m, nil

	case migrationMsg:
		m.finish()
		if j, ok := m.selectedMigration(); !ok || j.ID != msg.id {
			return m, nil
		}
		if msg.err == nil {
			data := msg.data
			m.migration = &data
			m.setError(ScreenMigration, nil)
		} else {
			m.setError(ScreenMigration, msg.err)
		}
		return m, nil

	case migrationCreateMsg:
		m.finish()
		if msg.err != nil {
			m.setError(ScreenMigration, msg.err)
			m.status = ""
		} else {
			m.setError(ScreenMigration, nil)
			m.status = "Создано задание переноса #" + itoa(msg.jobID) + " → " + msg.slot
		}
		return m, m.startLoad(ScreenMigration)

	case migrationActionMsg:
		m.finish()
		if msg.err != nil {
			m.setError(ScreenMigration, msg.err)
			m.status = ""
		} else {
			m.setError(ScreenMigration, nil)
			m.status = "Готово: " + migrationActionWord(msg.action) + " · задание #" + itoa(msg.id)
		}
		return m, m.startLoad(ScreenMigration)
	}
	return m, nil
}

func (m Model) updateKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	if key == "ctrl+c" {
		return m, tea.Quit
	}
	if m.confirm != nil {
		return m.updateConfirm(key)
	}
	if m.targetPick != nil {
		return m.updateTargetPick(key)
	}
	if m.help {
		switch key {
		case "esc", "?":
			m.help = false
		case "q":
			return m, tea.Quit
		}
		return m, nil
	}

	switch key {
	case "q":
		return m, tea.Quit
	case "?":
		m.help = true
		return m, nil
	case "esc":
		if m.screen != ScreenOverview {
			return m, m.switchScreen(ScreenOverview)
		}
		return m, nil
	case "1", "2", "3", "4", "5", "6", "7":
		s := Screen(int(key[0] - '1'))
		return m, m.switchScreen(s)
	case "left":
		if m.screen > ScreenOverview {
			return m, m.switchScreen(m.screen - 1)
		}
		return m, nil
	case "right":
		if m.screen < ScreenMaintenance {
			return m, m.switchScreen(m.screen + 1)
		}
		return m, nil
	case "up":
		return m.moveSelection(-1)
	case "down":
		return m.moveSelection(1)
	case "r":
		return m.refresh()
	case "enter":
		return m.activate()
	case "o":
		if m.screen == ScreenPanel {
			return m.showPanel()
		}
		return m, nil
	case "c":
		if m.screen == ScreenPanel {
			return m.copyPanel()
		}
		return m, nil
	case "u":
		return m.channelUp()
	case "d":
		return m.channelDown()
	case "s":
		switch m.screen {
		case ScreenRotation:
			return m.rotationStart()
		case ScreenMigration:
			return m.migrationCreate()
		}
		return m, nil
	case "p":
		if m.screen == ScreenRotation {
			return m.rotationAct("pause")
		}
		return m, nil
	case "R":
		if m.screen == ScreenRotation {
			return m.rotationAct("resume")
		}
		return m.restartVPN()
	case "k":
		if m.screen == ScreenRotation {
			return m.rotationAct("skip")
		}
		return m, nil
	case "a":
		switch m.screen {
		case ScreenRotation:
			return m.rotationAct("abort")
		case ScreenMigration:
			return m.migrationAbort()
		}
		return m, nil
	case "t":
		if m.screen == ScreenMigration {
			return m.migrationRetry()
		}
		return m, nil
	}
	return m, nil
}

// activate — Enter на текущем экране. Списки выполняют выбранное действие,
// «Обзор» запускает строку из быстрых действий, панель показывает адрес.
func (m Model) activate() (tea.Model, tea.Cmd) {
	switch m.screen {
	case ScreenOverview:
		return m.runQuick()
	case ScreenChannels:
		if ch, ok := m.selectedChannel(); ok {
			if ch.Up {
				return m.channelDown()
			}
			return m.channelUp()
		}
	case ScreenRotation:
		return m.rotationStart()
	case ScreenMigration:
		return m.migrationCreate()
	case ScreenPanel:
		return m.showPanel()
	case ScreenMaintenance:
		if a, ok := m.selectedAction(); ok {
			m.confirm = &confirmState{kind: confirmMaintenance, action: a, title: a.Title, text: a.Confirm}
		}
	}
	return m, nil
}

// refresh — r на любом экране. На «Обзоре» заодно перечитывает действия,
// чтобы доступность перезапуска не отставала от состояния сервиса.
func (m Model) refresh() (tea.Model, tea.Cmd) {
	if m.busy {
		return m, nil
	}
	if m.screen == ScreenOverview {
		return m, tea.Batch(
			m.startLoad(ScreenOverview),
			m.startLoad(ScreenMaintenance),
			m.startLoadRecent(),
		)
	}
	return m, m.startLoad(m.screen)
}

func (m Model) runQuick() (tea.Model, tea.Cmd) {
	acts := m.quickActions()
	if m.quickAt < 0 || m.quickAt >= len(acts) {
		m.quickAt = 0
	}
	if len(acts) == 0 {
		return m, nil
	}
	qa := acts[m.quickAt]
	switch qa.kind {
	case quickRefresh:
		return m.refresh()
	case quickRestart:
		if !qa.enabled {
			m.status = m.restartBlockedReason()
			return m, nil
		}
		return m.restartVPN()
	case quickOpen:
		if qa.screen < ScreenOverview || qa.screen > ScreenMaintenance {
			return m, nil
		}
		return m, m.switchScreen(qa.screen)
	}
	return m, nil
}

// restartVPN открывает подтверждение. Само действие остаётся прежним:
// confirmMaintenance → service.Perform(ActionRestartVPN).
func (m Model) restartVPN() (tea.Model, tea.Cmd) {
	if !m.restartAvailable() {
		m.status = m.restartBlockedReason()
		return m, nil
	}
	a, ok := m.restartAction()
	if !ok {
		m.status = m.restartBlockedReason()
		return m, nil
	}
	m.confirm = &confirmState{kind: confirmMaintenance, action: a, title: a.Title, text: a.Confirm}
	return m, nil
}

// moveSelection двигает выбор внутри экрана. На экранах без списка стрелки
// по-прежнему переключают разделы, как раньше.
func (m Model) moveSelection(delta int) (tea.Model, tea.Cmd) {
	switch m.screen {
	case ScreenOverview:
		acts := m.quickActions()
		if len(acts) > 0 {
			m.quickAt = clamp(m.quickAt+delta, 0, len(acts)-1)
		}
		return m, nil
	case ScreenChannels:
		if len(m.channels) > 0 {
			m.channelAt = clamp(m.channelAt+delta, 0, len(m.channels)-1)
		}
		return m, nil
	case ScreenRotation:
		runs := m.rotationRuns()
		if len(runs) == 0 {
			return m, nil
		}
		m.rotationAt = clamp(m.rotationAt+delta, 0, len(runs)-1)
		r, ok := m.selectedRotationRun()
		if !ok {
			return m, nil
		}
		cmd := m.startLoadRotationRun(r.ID)
		return m, cmd
	case ScreenMigration:
		if len(m.migrations) == 0 {
			return m, nil
		}
		m.migrationAt = clamp(m.migrationAt+delta, 0, len(m.migrations)-1)
		j, ok := m.selectedMigration()
		if !ok {
			return m, nil
		}
		return m, m.startLoadMigration(j.ID)
	case ScreenMaintenance:
		if len(m.actions) > 0 {
			m.actionAt = clamp(m.actionAt+delta, 0, len(m.actions)-1)
		}
		return m, nil
	}
	if delta < 0 && m.screen > ScreenOverview {
		return m, m.switchScreen(m.screen - 1)
	}
	if delta > 0 && m.screen < ScreenMaintenance {
		return m, m.switchScreen(m.screen + 1)
	}
	return m, nil
}

func (m Model) channelUp() (tea.Model, tea.Cmd) {
	if m.screen != ScreenChannels {
		return m, nil
	}
	ch, ok := m.selectedChannel()
	if !ok {
		return m, nil
	}
	if ch.Up {
		m.status = "Канал " + ch.Name + " уже поднят"
		return m, nil
	}
	m.confirm = &confirmState{
		kind:  confirmChannelUp,
		slot:  ch.Name,
		title: "Поднять канал " + ch.Name + "?",
		text:  "Интерфейс " + ch.Name + " будет поднят, пиры снова станут доступны.",
	}
	return m, nil
}

func (m Model) channelDown() (tea.Model, tea.Cmd) {
	if m.screen != ScreenChannels {
		return m, nil
	}
	ch, ok := m.selectedChannel()
	if !ok {
		return m, nil
	}
	if !ch.Up {
		m.status = "Канал " + ch.Name + " уже опущен"
		return m, nil
	}
	m.confirm = &confirmState{
		kind:  confirmChannelDown,
		slot:  ch.Name,
		title: "Опустить канал " + ch.Name + "?",
		text:  "Интерфейс " + ch.Name + " будет остановлен: подключённые клиенты потеряют связь до следующего подъёма.",
	}
	return m, nil
}

func (m Model) rotationStart() (tea.Model, tea.Cmd) {
	if m.screen != ScreenRotation {
		return m, nil
	}
	if !m.rotationStartAvailable() {
		m.status = "Запуск недоступен: нет включённой политики или уже идёт ротация"
		return m, nil
	}
	m.beginAction()
	m.status = "Проверка плана ротации…"
	svc := m.svc
	return m, func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		data, err := svc.StartRotation(ctx, defaultServerID, true)
		return rotationDryMsg{data, err}
	}
}

func (m Model) rotationAct(action string) (tea.Model, tea.Cmd) {
	if m.screen != ScreenRotation {
		return m, nil
	}
	r, ok := m.selectedRotationRun()
	if !ok || !m.rotationRunActionAvailable(action) {
		m.status = "Действие недоступно для выбранного запуска"
		return m, nil
	}
	if action == "abort" {
		m.confirm = &confirmState{
			kind:  confirmRotationAbort,
			runID: r.ID,
			title: "Прервать запуск #" + itoa(r.ID) + "?",
			text:  "Запуск будет остановлен и не продолжится. Часть устройств могла уже получить новые параметры.",
		}
		return m, nil
	}
	m.beginAction()
	m.status = rotationActionWord(action) + " · запуск #" + itoa(r.ID)
	svc := m.svc
	return m, func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return rotationActionMsg{action: action, runID: r.ID, err: svc.RotationAction(ctx, r.ID, action)}
	}
}

func (m Model) migrationCreate() (tea.Model, tea.Cmd) {
	if m.screen != ScreenMigration {
		return m, nil
	}
	if m.channels == nil {
		m.awaitChannels = true
		m.beginAction()
		m.status = "Ищем SEN-каналы для переноса…"
		return m, m.startLoad(ScreenChannels)
	}
	return m, m.openMigrationCreate()
}

func (m Model) migrationRetry() (tea.Model, tea.Cmd) {
	if m.screen != ScreenMigration {
		return m, nil
	}
	j, ok := m.selectedMigration()
	if !ok || !m.migrationRetryAvailable() {
		m.status = "Повтор доступен только для задания с ошибкой"
		return m, nil
	}
	m.beginAction()
	m.status = "Повтор задания #" + itoa(j.ID)
	svc := m.svc
	return m, func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		return migrationActionMsg{action: "retry", id: j.ID, err: svc.MigrationAction(ctx, j.ID, "retry")}
	}
}

func (m Model) migrationAbort() (tea.Model, tea.Cmd) {
	if m.screen != ScreenMigration {
		return m, nil
	}
	j, ok := m.selectedMigration()
	if !ok || !m.migrationAbortAvailable() {
		m.status = "Прерывание недоступно для завершённого задания"
		return m, nil
	}
	m.confirm = &confirmState{
		kind:  confirmMigrationAbort,
		jobID: j.ID,
		title: "Прервать перенос #" + itoa(j.ID) + "?",
		text:  "Незавершённые устройства останутся на текущем канале; задание будет закрыто.",
	}
	return m, nil
}

func (m Model) updateTargetPick(key string) (tea.Model, tea.Cmd) {
	tp := m.targetPick
	switch key {
	case "esc", "n":
		m.targetPick = nil
	case "up", "k":
		tp.at = clamp(tp.at-1, 0, len(tp.options)-1)
	case "down", "j":
		tp.at = clamp(tp.at+1, 0, len(tp.options)-1)
	case "enter":
		if len(tp.options) == 0 {
			m.targetPick = nil
			return m, nil
		}
		slot := tp.options[tp.at].slot
		m.targetPick = nil
		m.confirm = migrationCreateConfirm(slot)
	case "q":
		return m, tea.Quit
	}
	return m, nil
}

func migrationCreateConfirm(slot string) *confirmState {
	return &confirmState{
		kind:  confirmMigrationCreate,
		slot:  slot,
		title: "Создать перенос на " + slot + "?",
		text:  "Панель сначала проверит сервер, исходный канал и готовность " + slot + ". Перенос идёт мягко, через rekey, без замены ключей устройств.",
	}
}

func (m Model) updateConfirm(key string) (tea.Model, tea.Cmd) {
	c := m.confirm
	switch key {
	case "esc", "n":
		m.confirm = nil
		return m, nil
	case "left", "h":
		c.choice = 0
		return m, nil
	case "right", "l", "tab":
		c.choice = 1
		return m, nil
	case "y":
		c.choice = 1
		return m.startConfirmed()
	case "enter":
		if c.choice == 1 {
			return m.startConfirmed()
		}
		m.confirm = nil
		return m, nil
	case "q":
		return m, tea.Quit
	}
	return m, nil
}

func (m Model) startConfirmed() (tea.Model, tea.Cmd) {
	c := m.confirm
	m.confirm = nil
	switch c.kind {
	case confirmMaintenance:
		a := c.action
		if strings.HasPrefix(string(a.ID), installerActionPrefix) {
			// Установщик заменяет процесс (syscall.Exec), поэтому из event loop
			// его не запускают: выходим, а действие выполнит вызывающий.
			m.installAction = strings.TrimPrefix(string(a.ID), installerActionPrefix)
			return m, tea.Quit
		}
		m.beginAction()
		m.status = "Выполняется: " + a.Title
		svc := m.svc
		return m, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			return actionMsg{action: a, err: svc.Perform(ctx, a.ID)}
		}
	case confirmChannelUp, confirmChannelDown:
		action := "up"
		if c.kind == confirmChannelDown {
			action = "down"
		}
		m.beginAction()
		m.status = "Канал " + c.slot + ": " + map[string]string{"up": "поднимаем", "down": "опускаем"}[action] + "…"
		svc := m.svc
		return m, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			return channelActionMsg{name: c.slot, action: action, err: svc.ChannelAction(ctx, c.slot, action)}
		}
	case confirmRotationStart:
		m.beginAction()
		m.status = "Запуск ротации…"
		svc := m.svc
		return m, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			data, err := svc.StartRotation(ctx, defaultServerID, false)
			runID := int64(0)
			if data.Run != nil {
				runID = data.Run.ID
			}
			return rotationActionMsg{action: "start", runID: runID, err: err}
		}
	case confirmRotationAbort:
		m.beginAction()
		m.status = "Прерывание запуска #" + itoa(c.runID) + "…"
		svc := m.svc
		return m, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			return rotationActionMsg{action: "abort", runID: c.runID, err: svc.RotationAction(ctx, c.runID, "abort")}
		}
	case confirmMigrationCreate:
		m.beginAction()
		m.status = "Создание переноса на " + c.slot + "…"
		svc := m.svc
		return m, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			id, err := svc.CreateLegacySEN(ctx, defaultServerID, c.slot, false)
			return migrationCreateMsg{jobID: id, slot: c.slot, err: err}
		}
	case confirmMigrationAbort:
		m.beginAction()
		m.status = "Прерывание переноса #" + itoa(c.jobID) + "…"
		svc := m.svc
		return m, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			return migrationActionMsg{action: "abort", id: c.jobID, err: svc.MigrationAction(ctx, c.jobID, "abort")}
		}
	}
	return m, nil
}

func (m *Model) switchScreen(s Screen) tea.Cmd {
	if s < ScreenOverview || s > ScreenMaintenance {
		return nil
	}
	m.screen = s
	m.cursor = int(s)
	m.err = m.errs[s]
	m.status = ""
	if m.loaded[s] {
		return nil
	}
	return m.startLoad(s)
}

func (m Model) showPanel() (tea.Model, tea.Cmd) {
	if m.panel == nil || !m.panel.Configured || m.panel.URL == "" {
		m.status = "Панель на этой машине не настроена"
		return m, nil
	}
	m.panelFull = true
	m.status = "Полный адрес панели показан ниже"
	return m, nil
}

func (m Model) copyPanel() (tea.Model, tea.Cmd) {
	if m.panel == nil || !m.panel.Configured || m.panel.URL == "" {
		m.status = "Панель на этой машине не настроена"
		return m, nil
	}
	if m.opts.NoColor || m.opts.Dumb {
		m.status = "Адрес: " + m.panel.URL
		return m, nil
	}
	m.status = "Адрес панели скопирован"
	seq := "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte(m.panel.URL)) + "\a"
	return m, tea.Printf("%s", seq)
}
