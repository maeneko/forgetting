// Package tui — терминальный интерфейс awg-control. Каркас: шапка, рельс
// разделов (на 80×24 — строка вкладок), контент и футер с клавишами. Данные
// приходят из internal/tui/service, TUI не запускает systemctl/awg/install.sh.
package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/maeneko/forgetting/internal/tui/service"
)

// Screen — раздел TUI. Порядок совпадает с цифрами 1–7 и рельсом.
type Screen int

const (
	ScreenOverview Screen = iota
	ScreenChannels
	ScreenRotation
	ScreenMigration
	ScreenJournal
	ScreenPanel
	ScreenMaintenance
)

// defaultServerID — локальный сервер панели. Панель отличает его от «сервера
// нет» по самому параметру, поэтому 0 передаётся явно.
const defaultServerID int64 = 0

type screenDef struct {
	screen Screen
	label  string
	short  string
}

var screens = []screenDef{
	{ScreenOverview, "Обзор", "Обзор"},
	{ScreenChannels, "Каналы", "Каналы"},
	{ScreenRotation, "Ротация", "Ротац."},
	{ScreenMigration, "Перенос", "Перенос"},
	{ScreenJournal, "Журнал", "Журнал"},
	{ScreenPanel, "Панель", "Панель"},
	{ScreenMaintenance, "Обслуживание", "Сервис"},
}

func screenLabel(s Screen) string {
	for _, d := range screens {
		if d.screen == s {
			return d.label
		}
	}
	return ""
}

func screenShort(s Screen) string {
	for _, d := range screens {
		if d.screen == s {
			return d.short
		}
	}
	return ""
}

// Model — состояние TUI. Данные — снимок, а не поток: каждая загрузка
// заменяет его целиком, ошибка не стирает предыдущий снимок.
type Model struct {
	svc  service.Service
	opts Options
	st   *styles

	screen Screen
	cursor int
	width  int
	height int

	busy    bool
	pending int
	err     error
	errs    map[Screen]error
	status  string

	overview  *service.Overview
	journal   *service.Journal
	recent    *service.Journal // последние 5 подключений для «Обзора»
	recentErr error
	panel     *service.Panel
	actions   []service.Action
	actionAt  int
	quickAt   int
	loaded    map[Screen]bool

	channels  []service.Channel
	channelAt int

	rotation     *service.RotationView
	rotationRun  *service.RotationRunView
	rotationAt   int
	rotationPoll bool

	migrations    []service.MigrationView
	migration     *service.MigrationView
	migrationAt   int
	awaitChannels bool
	targetPick    *targetPickState

	help          bool
	panelFull     bool
	plain         bool
	installAction string // update | reinstall | uninstall; выполняется после выхода
	confirm       *confirmState
	now           func() time.Time
}

type confirmKind int

const (
	confirmMaintenance confirmKind = iota
	confirmChannelUp
	confirmChannelDown
	confirmRotationStart
	confirmRotationAbort
	confirmMigrationCreate
	confirmMigrationAbort
)

type confirmState struct {
	kind    confirmKind
	action  service.Action // только для confirmMaintenance
	title   string
	text    string
	choice  int // 0 — отмена, 1 — подтвердить
	slot    string
	runID   int64
	jobID   int64
	migrate int64
}

// targetPickState — выбор канала-цели для переноса: маленький список поверх
// экрана, без отдельного раздела и без ввода имени руками.
type targetPickState struct {
	options []targetOption
	at      int
}

type targetOption struct {
	slot  string
	label string
}

type (
	overviewMsg struct {
		data service.Overview
		err  error
	}
	journalMsg struct {
		data service.Journal
		err  error
	}
	recentMsg struct {
		data service.Journal
		err  error
	}
	panelMsg struct {
		data service.Panel
		err  error
	}
	maintenanceMsg struct {
		data []service.Action
		err  error
	}
	actionMsg struct {
		action service.Action
		err    error
	}

	channelsMsg struct {
		data []service.Channel
		err  error
	}
	channelActionMsg struct {
		name   string
		action string
		err    error
	}

	rotationMsg struct {
		data service.RotationView
		err  error
	}
	rotationRunMsg struct {
		id   int64
		data service.RotationRunView
		err  error
	}
	rotationDryMsg struct {
		data service.RotationStart
		err  error
	}
	rotationActionMsg struct {
		action string
		runID  int64
		err    error
	}
	rotationTickMsg struct{}

	migrationsMsg struct {
		data []service.MigrationView
		err  error
	}
	migrationMsg struct {
		id   int64
		data service.MigrationView
		err  error
	}
	migrationCreateMsg struct {
		jobID int64
		slot  string
		err   error
	}
	migrationActionMsg struct {
		action string
		id     int64
		err    error
	}
)

func newModel(svc service.Service, opts Options) Model {
	if svc == nil {
		svc = service.NewLocal()
	}
	if opts.Dumb {
		opts.NoColor = true
	}
	return Model{
		svc:    svc,
		opts:   opts,
		st:     newStyles(opts.NoColor),
		screen: ScreenOverview,
		width:  80,
		height: 24,
		errs:   map[Screen]error{},
		loaded: map[Screen]bool{},
		now:    time.Now,
	}
}

// Init загружает то, что видно сразу: обзор, последние подключения, панель и
// доступные действия. Полный журнал грузится при первом переходе в раздел.
func (m Model) Init() tea.Cmd {
	return tea.Batch(
		m.load(ScreenOverview),
		m.loadRecent(),
		m.load(ScreenPanel),
		m.load(ScreenMaintenance),
	)
}

// loadRecent читает только пять последних событий для нижней части «Обзора».
// Ошибка журнала не становится ошибкой обзора: это отдельная honest-подпись.
func (m Model) loadRecent() tea.Cmd {
	svc := m.svc
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		data, err := svc.Journal(ctx, 5)
		return recentMsg{data: data, err: err}
	}
}

func (m *Model) startLoadRecent() tea.Cmd {
	m.pending++
	m.busy = true
	return m.loadRecent()
}

func (m Model) load(screen Screen) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		switch screen {
		case ScreenOverview:
			data, err := m.svc.Overview(ctx)
			return overviewMsg{data, err}
		case ScreenChannels:
			data, err := m.svc.Channels(ctx)
			return channelsMsg{data, err}
		case ScreenRotation:
			data, err := m.svc.Rotation(ctx, defaultServerID)
			return rotationMsg{data, err}
		case ScreenMigration:
			data, err := m.svc.Migrations(ctx, defaultServerID)
			return migrationsMsg{data, err}
		case ScreenJournal:
			data, err := m.svc.Journal(ctx, 50)
			return journalMsg{data, err}
		case ScreenPanel:
			data, err := m.svc.Panel(ctx)
			return panelMsg{data, err}
		default:
			data, err := m.svc.Maintenance(ctx)
			return maintenanceMsg{data, err}
		}
	}
}

// loadRotationRun читает прогресс выбранного запуска; в линейном режиме и без
// выбора команда не нужна.
func (m Model) loadRotationRun(id int64) tea.Cmd {
	svc := m.svc
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		data, err := svc.RotationRun(ctx, id)
		return rotationRunMsg{id: id, data: data, err: err}
	}
}

func (m *Model) startLoadRotationRun(id int64) tea.Cmd {
	if m.plain || id <= 0 {
		return nil
	}
	m.pending++
	m.busy = true
	return m.loadRotationRun(id)
}

func (m *Model) startLoad(screen Screen) tea.Cmd {
	m.pending++
	m.busy = true
	return m.load(screen)
}

func (m *Model) setError(screen Screen, err error) {
	m.errs[screen] = err
	if m.screen == screen {
		m.err = err
	}
}

func (m *Model) setLoaded(screen Screen) {
	m.loaded[screen] = true
}

func (m *Model) finish() {
	if m.pending > 0 {
		m.pending--
	}
	m.busy = m.pending > 0
}

func (m Model) selectedAction() (service.Action, bool) {
	if m.actionAt < 0 || m.actionAt >= len(m.actions) {
		return service.Action{}, false
	}
	return m.actions[m.actionAt], true
}

// restartAction — действие перезапуска из сервисного слоя. TUI не выдумывает
// своё: если Maintenance его не вернул, кнопка честно недоступна.
func (m Model) restartAction() (service.Action, bool) {
	for _, a := range m.actions {
		if a.ID == service.ActionRestartVPN {
			return a, true
		}
	}
	return service.Action{}, false
}

func (m Model) ctrlStatus() (service.Status, bool) {
	if m.overview == nil {
		return service.StatusUnknown, false
	}
	for _, s := range m.overview.Services {
		if s.Name == "ctrl" {
			return s.Status, true
		}
	}
	return service.StatusUnknown, false
}

// restartAvailable — перезапуск показывается рабочим только когда сервис
// ответил и сам предложил действие. Иначе это была бы кнопка в пустоту.
func (m Model) restartAvailable() bool {
	if _, ok := m.restartAction(); !ok {
		return false
	}
	if m.errs[ScreenOverview] != nil {
		return false
	}
	st, ok := m.ctrlStatus()
	return ok && (st == service.StatusRunning || st == service.StatusWarning)
}

func (m Model) restartBlockedReason() string {
	if _, ok := m.restartAction(); !ok {
		return "Перезапуск недоступен: сервисный слой не предложил действие"
	}
	if err := m.errs[ScreenOverview]; err != nil {
		return "Перезапуск недоступен: " + err.Error()
	}
	st, ok := m.ctrlStatus()
	if !ok {
		return "Перезапуск недоступен: нет данных о сервисе"
	}
	if st == service.StatusRunning || st == service.StatusWarning {
		return "Перезапуск недоступен"
	}
	return "Перезапуск недоступен: сервис " + st.Word()
}

type quickKind int

const (
	quickRefresh quickKind = iota
	quickRestart
	quickOpen
)

// quickAction — строка на «Обзоре». Это не новая логика: refresh, перезапуск
// через Maintenance/Perform и переходы в существующие разделы.
type quickAction struct {
	kind    quickKind
	screen  Screen
	label   string
	key     string
	enabled bool
}

// quickActions — только действия на главном экране. Разделы живут отдельно:
// в рельсе на широком терминале или в строке вкладок на узком.
func (m Model) quickActions() []quickAction {
	restart := m.restartAvailable()
	return []quickAction{
		{kind: quickRefresh, label: "Обновить", key: "r", enabled: true},
		{kind: quickRestart, label: "Перезапустить VPN", key: "R", enabled: restart},
	}
}

// installerActionPrefix — действия, которые TUI не выполняет сам: он выходит и
// отдаёт имя действия колбэку Options.Installer.
const installerActionPrefix = "installer."

func installerActions() []service.Action {
	return []service.Action{
		{
			ID:      installerActionPrefix + "update",
			Title:   "Обновить",
			Hint:    "новая версия; настройки, пользователи и роль сохранятся",
			Confirm: "Обновить панель? Установщик заменит файлы и перезапустит сервисы.",
		},
		{
			ID:          installerActionPrefix + "reinstall",
			Title:       "Переустановить",
			Hint:        "с нуля; данные можно будет сохранить",
			Confirm:     "Переустановить панель? Текущая установка будет заменена.",
			Destructive: true,
		},
		{
			ID:          installerActionPrefix + "uninstall",
			Title:       "Удалить",
			Hint:        "полностью: сервисы, данные, правила фаервола",
			Confirm:     "Удалить панель полностью? Это необратимо.",
			Destructive: true,
		},
	}
}

// withInstallerActions добавляет установочные действия, не дублируя уже
// пришедшие из сервисного слоя (он их не отдаёт, но порядок не должен ломаться).
func withInstallerActions(actions []service.Action) []service.Action {
	seen := make(map[service.ActionID]bool, len(actions))
	out := make([]service.Action, 0, len(actions)+3)
	for _, a := range actions {
		seen[a.ID] = true
		out = append(out, a)
	}
	for _, a := range installerActions() {
		if !seen[a.ID] {
			out = append(out, a)
		}
	}
	return out
}

// statusLine — общая строка статуса сервиса: символ, слово и техническая
// подпись. Цвет добавляется в View, но слово есть всегда.
func (m Model) statusLine(st service.Status, detail string) string {
	symbol, word := m.st.status(st)
	styled := symbol + " " + word
	switch st {
	case service.StatusRunning:
		styled = m.st.success.Render(styled)
	case service.StatusWarning, service.StatusUnknown:
		styled = m.st.warning.Render(styled)
	case service.StatusStopped:
		styled = m.st.muted.Render(styled)
	case service.StatusNotConfigured:
		styled = m.st.muted.Render(styled)
	}
	if detail != "" {
		return styled + "   " + m.st.muted.Render(detail)
	}
	return styled
}

func shortKey(pub string) string {
	if len(pub) <= 10 {
		return pub
	}
	return pub[:10] + "…"
}

func who(c service.Connection) string {
	switch {
	case c.Name != "":
		return c.Name
	case c.Owner != "":
		return c.Owner
	case c.PubKey != "":
		return "ключ " + shortKey(c.PubKey)
	default:
		return "неизвестный"
	}
}

func eventWord(e string) string {
	switch e {
	case "connect":
		return "подключился"
	case "disconnect":
		return "отключился"
	default:
		return e
	}
}

func humanBytes(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d Б", n)
	}
	units := []string{"КБ", "МБ", "ГБ", "ТБ"}
	f := float64(n)
	i := -1
	for f >= 1024 && i < len(units)-1 {
		f /= 1024
		i++
	}
	if i < 0 {
		return fmt.Sprintf("%d Б", n)
	}
	if f >= 10 {
		return fmt.Sprintf("%.0f %s", f, units[i])
	}
	return fmt.Sprintf("%.1f %s", f, units[i])
}

func humanDuration(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%d с", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%d мин", int(d.Minutes()))
	}
	h := int(d.Hours())
	mins := int(d.Minutes()) % 60
	if mins == 0 {
		return fmt.Sprintf("%d ч", h)
	}
	return fmt.Sprintf("%d ч %d мин", h, mins)
}

func (m Model) localTime(t time.Time) string {
	t = t.In(time.Local)
	if t.IsZero() {
		return ""
	}
	if t.Year() == m.now().Year() && t.YearDay() == m.now().YearDay() {
		return t.Format("15:04:05")
	}
	return t.Format("02.01 15:04")
}

func joinNonEmpty(parts ...string) string {
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if strings.TrimSpace(p) != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, " · ")
}

// beginAction отмечает действие в полёте. Вызывается на копии модели в Update,
// поэтому изменения попадают в возвращённый кадр.
func (m *Model) beginAction() {
	m.pending++
	m.busy = true
}

func (m Model) selectedChannel() (service.Channel, bool) {
	if m.channelAt < 0 || m.channelAt >= len(m.channels) {
		return service.Channel{}, false
	}
	return m.channels[m.channelAt], true
}

// rotationRuns — активный запуск первым, затем история без повторов.
func (m Model) rotationRuns() []service.RotationRun {
	if m.rotation == nil {
		return nil
	}
	out := make([]service.RotationRun, 0, len(m.rotation.Runs)+1)
	seen := map[int64]bool{}
	if m.rotation.ActiveRun != nil {
		out = append(out, *m.rotation.ActiveRun)
		seen[m.rotation.ActiveRun.ID] = true
	}
	for _, r := range m.rotation.Runs {
		if seen[r.ID] {
			continue
		}
		out = append(out, r)
	}
	return out
}

func (m Model) selectedRotationRun() (service.RotationRun, bool) {
	runs := m.rotationRuns()
	if m.rotationAt < 0 || m.rotationAt >= len(runs) {
		return service.RotationRun{}, false
	}
	return runs[m.rotationAt], true
}

// setRotationSelection выбирает запуск по id, иначе оставляет ближайший индекс.
func (m *Model) setRotationSelection(id int64) {
	runs := m.rotationRuns()
	if len(runs) == 0 {
		m.rotationAt = 0
		return
	}
	if id > 0 {
		for i, r := range runs {
			if r.ID == id {
				m.rotationAt = i
				return
			}
		}
	}
	if m.rotationAt >= len(runs) {
		m.rotationAt = len(runs) - 1
	}
	if m.rotationAt < 0 {
		m.rotationAt = 0
	}
}

func runTerminal(state string) bool {
	switch state {
	case "done", "aborted", "skipped":
		return true
	}
	return false
}

// rotationStartAvailable — запуск возможен только при включённой действующей
// политике и отсутствии незавершённого запуска.
func (m Model) rotationStartAvailable() bool {
	if m.rotation == nil || m.rotation.Resolved == nil || !m.rotation.Resolved.Enabled {
		return false
	}
	if m.rotation.ActiveRun != nil && !runTerminal(m.rotation.ActiveRun.State) {
		return false
	}
	return true
}

func (m Model) rotationRunActionAvailable(action string) bool {
	r, ok := m.selectedRotationRun()
	if !ok {
		return false
	}
	switch action {
	case "pause":
		return r.State == "running"
	case "resume":
		return r.State == "paused"
	case "skip":
		return r.State == "queued" || r.State == "paused"
	case "abort":
		return r.State == "queued" || r.State == "running" || r.State == "paused"
	}
	return false
}

func (m Model) rotationPollNeeded() bool {
	if m.rotation == nil || m.rotation.ActiveRun == nil {
		return false
	}
	return !runTerminal(m.rotation.ActiveRun.State)
}

// ensureRotationPoll запускает цепочку автообновления, если активный запуск не
// завершён. В линейном режиме таймеров нет.
func (m *Model) ensureRotationPoll() tea.Cmd {
	if m.plain || m.rotationPoll || !m.rotationPollNeeded() {
		return nil
	}
	m.rotationPoll = true
	return tea.Tick(3*time.Second, func(time.Time) tea.Msg { return rotationTickMsg{} })
}

func (m Model) selectedMigration() (service.MigrationView, bool) {
	if m.migrationAt < 0 || m.migrationAt >= len(m.migrations) {
		return service.MigrationView{}, false
	}
	return m.migrations[m.migrationAt], true
}

// migrationDetail — снимок выбранного задания; список и деталь сверяются по id,
// чтобы после обновления не показывать чужой прогресс.
func (m Model) migrationDetail() (service.MigrationView, bool) {
	sel, ok := m.selectedMigration()
	if !ok {
		return service.MigrationView{}, false
	}
	if m.migration != nil && m.migration.ID == sel.ID {
		return *m.migration, true
	}
	return sel, true
}

func (m Model) migrationAbortAvailable() bool {
	j, ok := m.selectedMigration()
	if !ok {
		return false
	}
	switch j.State {
	case "done", "failed", "cancelled":
		return false
	}
	return true
}

func (m Model) migrationRetryAvailable() bool {
	j, ok := m.selectedMigration()
	return ok && j.State == "failed"
}

// senTargets — каналы, на которые панель разрешает legacy-перенос.
func (m Model) senTargets() []targetOption {
	out := make([]targetOption, 0, len(m.channels))
	for _, ch := range m.channels {
		if ch.Kind != "sen" {
			continue
		}
		state := "опущен"
		if ch.Up {
			state = "поднят"
		}
		out = append(out, targetOption{slot: ch.Name, label: ch.Name + " · " + state})
	}
	return out
}

func channelStateWord(ch service.Channel) string {
	switch {
	case ch.Up:
		return "поднят"
	case ch.State == "up":
		return "не поднят"
	default:
		return "опущен"
	}
}

func runStateWord(state string) string {
	switch state {
	case "queued":
		return "в очереди"
	case "running":
		return "выполняется"
	case "paused":
		return "пауза"
	case "skipped":
		return "пропущен"
	case "aborted":
		return "прерван"
	case "done":
		return "завершён"
	case "":
		return "нет данных"
	}
	return state
}

func jobStateWord(state string) string {
	switch state {
	case "pending":
		return "ожидает"
	case "running":
		return "выполняется"
	case "done":
		return "завершён"
	case "failed":
		return "ошибка"
	case "cancelled":
		return "отменён"
	case "":
		return "нет данных"
	}
	return state
}

func (m Model) setMigrationSelection(id int64) {
	if len(m.migrations) == 0 {
		m.migrationAt = 0
		return
	}
	if id > 0 {
		for i, j := range m.migrations {
			if j.ID == id {
				m.migrationAt = i
				return
			}
		}
	}
	if m.migrationAt >= len(m.migrations) {
		m.migrationAt = len(m.migrations) - 1
	}
	if m.migrationAt < 0 {
		m.migrationAt = 0
	}
}

func (m *Model) startLoadMigration(id int64) tea.Cmd {
	if m.plain || id <= 0 {
		return nil
	}
	m.pending++
	m.busy = true
	svc := m.svc
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		data, err := svc.Migration(ctx, id)
		return migrationMsg{id: id, data: data, err: err}
	}
}

// openMigrationCreate выбирает цель переноса: один SEN-канал — сразу диалог,
// несколько — маленький список поверх экрана.
func (m *Model) openMigrationCreate() tea.Cmd {
	targets := m.senTargets()
	switch len(targets) {
	case 0:
		m.setError(ScreenMigration, nil)
		m.status = "Нет SEN-каналов: сначала создайте канал на экране «Каналы»"
		return nil
	case 1:
		m.confirm = migrationCreateConfirm(targets[0].slot)
		return nil
	default:
		m.targetPick = &targetPickState{options: targets}
		return nil
	}
}

func rotationBlockText(blocks []service.RotationBlock) string {
	if len(blocks) == 0 {
		return "панель не назвала причину"
	}
	parts := make([]string, 0, len(blocks))
	for _, b := range blocks {
		parts = append(parts, joinNonEmpty(b.Component, b.Reason))
	}
	return strings.Join(parts, "; ")
}

func rotationPlanText(p *service.RotationPlan) string {
	if p == nil {
		return "План не получен. Запустить ротацию?"
	}
	cohort := ""
	if p.CohortTotal > 0 {
		cohort = fmt.Sprintf("волна %d из %d", p.CohortIndex+1, p.CohortTotal)
	}
	plan := joinNonEmpty("пресет "+orDash(p.Preset), strings.Join(p.Components, ", "), cohort)
	if plan == "" {
		plan = "план без компонентов"
	}
	return "Пробный прогон разрешил запуск: " + plan + ". Устройства получат новые параметры и переподключатся."
}

func rotationActionWord(action string) string {
	switch action {
	case "pause":
		return "пауза"
	case "resume":
		return "продолжение"
	case "skip":
		return "пропуск"
	case "abort":
		return "прерывание"
	case "start":
		return "запуск"
	}
	return action
}

func migrationActionWord(action string) string {
	switch action {
	case "retry":
		return "повтор"
	case "abort":
		return "отмена"
	case "start":
		return "запуск"
	}
	return action
}

func itoa(v int64) string { return fmt.Sprintf("%d", v) }

func clamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func moveStateWord(state string) string {
	switch state {
	case "pending":
		return "ожидает"
	case "running":
		return "переносится"
	case "confirmed":
		return "подтверждён"
	case "failed":
		return "ошибка"
	case "cancelled":
		return "отменён"
	case "":
		return "нет данных"
	}
	return state
}
