package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"github.com/maeneko/forgetting/internal/tui/service"
)

const (
	padX       = 2  // поля слева и справа от всего кадра
	railWidth  = 20 // рельс разделов на широком терминале
	colGap     = 2  // зазор между рельсом и контентом
	detailGap  = 3  // зазор перед правой колонкой
	factLabelW = 11 // подписи в компактном статусе
)

type layout struct {
	railW   int
	quickW  int
	mainW   int
	detailW int
	wide    bool
	quick   bool // отдельная колонка быстрых действий на «Обзоре»
	detail  bool
	width   int // доступная ширина без внешних полей
}

// layout растягивает контент на всю доступную ширину. Жёсткого потолка в 88
// колонок нет; правая колонка появляется только там, где для выбранного
// элемента действительно есть данные.
func (m Model) layout() layout {
	w := m.width
	if w < 20 {
		w = 20
	}
	l := layout{width: w - 2*padX}
	if l.width < 1 {
		l.width = 1
	}

	if w >= 96 {
		l.railW = railWidth
	}

	avail := l.width - l.railW
	if avail < 12 {
		avail = 12
	}

	// «Обзор» на широком терминале: рельс разделов, отдельная узкая колонка
	// быстрых действий и основной контент правее.
	if m.screen == ScreenOverview && w >= 120 {
		l.quick = true
		l.quickW = 22
		l.mainW = avail - colGap - l.quickW - detailGap
	} else if m.detailAvailable() && w >= 112 {
		l.detail = true
		l.detailW = clamp(avail/3, 26, 38)
		l.mainW = avail - l.detailW - detailGap
		if l.mainW < 46 {
			l.detail = false
			l.detailW = 0
			l.mainW = avail
		}
	} else {
		l.mainW = avail
	}
	if l.mainW < 12 {
		l.mainW = 12
	}
	l.wide = l.railW > 0 || l.detail || l.quick
	return l
}

func (m Model) View() string {
	if m.width < 1 || m.height < 1 {
		return ""
	}
	header := m.headerLines()
	switch {
	case m.confirm != nil:
		body := m.confirmBody()
		if top := (m.height - len(header) - len(body) - 2) / 2; top > 0 {
			body = append(make([]string, top), body...)
		}
		return m.frame(header, body, []string{
			m.ruleLine(),
			strings.Repeat(" ", padX) + m.st.muted.Render("← → выбор · ⏎ подтвердить · Esc отмена"),
		})
	case m.targetPick != nil:
		body := m.targetPickBody()
		if top := (m.height - len(header) - len(body) - 2) / 2; top > 0 {
			body = append(make([]string, top), body...)
		}
		return m.frame(header, body, []string{
			m.ruleLine(),
			strings.Repeat(" ", padX) + m.st.muted.Render("↑ ↓ цель · ⏎ далее · Esc отмена"),
		})
	case m.help:
		return m.frame(header, m.helpBody(), []string{
			m.ruleLine(),
			strings.Repeat(" ", padX) + m.st.muted.Render("Esc назад · ? закрыть"),
		})
	default:
		return m.frame(header, m.bodyRows(), m.footerLines())
	}
}

func (m Model) headerLines() []string {
	l := m.layout()
	w := l.width

	brand := "Forgetting"
	channel, version := "", ""
	right := ""
	if m.overview != nil {
		if m.overview.Brand != "" {
			brand = m.overview.Brand
		}
		channel, version = m.overview.Channel, m.overview.Version
		right = joinNonEmpty(m.overview.Role, m.overview.ServerIP)
		if right == "" {
			right = m.overview.ServerName
		}
	}

	tabs, short := m.tabsLine(w)
	left := m.st.accentBold.Render("◆") + " " + m.st.bold(brand)
	if sub := joinNonEmpty(channel, version); sub != "" {
		left += "  " + m.st.muted.Render(sub)
	}
	if short {
		// Вкладки сокращены — полное имя раздела остаётся в шапке.
		left += "  " + m.st.muted.Render("· "+screenLabel(m.screen))
	}

	lines := []string{strings.Repeat(" ", padX) + twoCols(left, m.st.muted.Render(right), w)}
	if !l.wide {
		lines = append(lines, strings.Repeat(" ", padX)+fit(tabs, w))
	}
	lines = append(lines, m.ruleLine())
	return lines
}

func (m Model) bodyRows() []string {
	l := m.layout()
	main := m.contentLines()
	var detail []string
	if l.detail {
		detail = m.detailLines()
		if len(detail) == 0 {
			l.detail = false
			l.detailW = 0
			l.mainW = l.width - l.railW
			if l.mainW < 12 {
				l.mainW = 12
			}
		}
	}

	if !l.wide {
		rows := make([]string, 0, len(main))
		for _, line := range main {
			rows = append(rows, strings.Repeat(" ", padX)+fit(line, l.mainW))
		}
		return rows
	}

	var quick []string
	if l.quick {
		quick = m.actionBlockLines(l.quickW, false)
	}

	n := max(len(main), len(detail))
	if l.railW > 0 {
		n = max(n, len(screens))
	}
	if l.quick {
		n = max(n, len(quick))
	}
	rows := make([]string, 0, n)
	var rail []string
	if l.railW > 0 {
		rail = m.railLines(n)
	}
	for i := 0; i < n; i++ {
		line := strings.Repeat(" ", padX)
		if l.railW > 0 {
			r := ""
			if i < len(rail) {
				r = rail[i]
			}
			line += padRight(fit(r, l.railW), l.railW) + strings.Repeat(" ", colGap)
		}
		if l.quick {
			q := ""
			if i < len(quick) {
				q = quick[i]
			}
			line += padRight(fit(q, l.quickW), l.quickW) + strings.Repeat(" ", detailGap)
		}

		text := ""
		if i < len(main) {
			text = main[i]
		}
		if l.detail {
			line += padRight(fit(text, l.mainW), l.mainW)
			d := ""
			if i < len(detail) {
				d = detail[i]
			}
			line += strings.Repeat(" ", detailGap) + fit(d, l.detailW)
		} else {
			line += fit(text, l.mainW)
		}
		rows = append(rows, line)
	}
	return rows
}

func (m Model) railLines(n int) []string {
	lines := make([]string, n)
	for i, d := range screens {
		if i >= n {
			break
		}
		num := fmt.Sprintf("%d %s", i+1, d.label)
		if d.screen == m.screen {
			lines[i] = m.st.accentBold.Render("▌") + " " + m.st.primaryBold.Render(num)
		} else {
			lines[i] = "  " + m.st.muted.Render(num)
		}
	}
	return lines
}

// tabsLine собирает вкладки полными подписями, если они влезают, иначе —
// сокращёнными. Второе значение — были ли подписи сокращены.
func (m Model) tabsLine(w int) (string, bool) {
	build := func(short, numbered bool, sep string) string {
		parts := make([]string, 0, len(screens))
		for i, d := range screens {
			label := d.label
			if short {
				label = d.short
			}
			if numbered {
				label = fmt.Sprintf("%d %s", i+1, label)
			}
			if d.screen == m.screen {
				parts = append(parts, m.st.accentBold.Render("▌")+" "+m.st.primaryBold.Render(label))
			} else {
				parts = append(parts, m.st.muted.Render(label))
			}
		}
		return strings.Join(parts, sep)
	}
	candidates := []struct {
		short, numbered bool
		sep             string
	}{
		{false, true, "  "},
		{false, true, " "},
		{true, true, "  "},
		{true, false, "  "},
	}
	for _, c := range candidates {
		line := build(c.short, c.numbered, c.sep)
		if ansi.StringWidth(line) <= w {
			return line, c.short
		}
	}
	return build(true, false, "  "), true
}

func (m Model) contentLines() []string {
	switch m.screen {
	case ScreenOverview:
		return m.overviewLines()
	case ScreenChannels:
		return m.channelLines()
	case ScreenRotation:
		return m.rotationLines()
	case ScreenMigration:
		return m.migrationLines()
	case ScreenJournal:
		return m.journalLines()
	case ScreenPanel:
		return m.panelLines()
	case ScreenMaintenance:
		return m.maintenanceLines()
	}
	return nil
}

func (m Model) fact(label, value string) string {
	return "  " + m.st.muted.Render(padRight(label, factLabelW)) + value
}

func (m Model) overviewLines() []string {
	l := m.layout()

	// На узком экране быстрые действия стоят под вкладками, до статуса.
	// На широком они живут отдельной колонкой между рельсом и контентом.
	var lines []string
	if !l.quick {
		lines = append(lines, m.actionBlockLines(l.mainW, true)...)
		lines = append(lines, "")
	}

	if m.overview == nil {
		if m.err != nil {
			return append(lines, m.errorLines("Обзор", m.err)...)
		}
		return append(lines, m.loadingLines("Обзор")...)
	}
	ov := m.overview

	st := service.StatusUnknown
	for _, s := range ov.Services {
		if s.Name == "ctrl" {
			st = s.Status
			break
		}
	}
	summary := joinNonEmpty(ov.ServerName, ov.ServerIP)
	if summary == "" {
		summary = ov.Role
	}
	lines = append(lines, "  "+m.statusLine(st, summary))

	valueW := l.mainW - padX - factLabelW
	full := m.servicesInline(ov)
	switch {
	case full == "":
		lines = append(lines, m.fact("Сервисы", m.st.muted.Render("нет данных")))
	case ansi.StringWidth(full) <= valueW:
		lines = append(lines, m.fact("Сервисы", full))
	default:
		// На узкой колонке порты не влезают в одну строку. Каждый сервис
		// остаётся отдельной строкой, а подпись занимает первую из них.
		for i, s := range ov.Services {
			label := "  " + strings.Repeat(" ", factLabelW)
			if i == 0 {
				label = m.fact("Сервисы", "")
			}
			lines = append(lines, label+padRight(s.Name, 6)+" "+m.statusLine(s.Status, s.Detail))
		}
	}

	awg := joinNonEmpty(
		"поколение "+orDash(ov.Gen),
		fmt.Sprintf("пиров %d", ov.Peers),
		withPrefix("модуль ", ov.Module),
		withPrefix("tools ", ov.Tools),
	)
	lines = append(lines, m.fact("AmneziaWG", awg))

	panel := m.st.muted.Render("не настроена · UI_PORT пуст")
	if ov.Panel.Configured {
		panel = m.statusLine(ov.Panel.Status, ov.Panel.URL)
	}
	lines = append(lines, m.fact("Панель", panel))
	lines = append(lines, "")
	lines = append(lines, m.recentLines()...)
	return lines
}

// actionBlockLines — «Быстрые действия»: только refresh и перезапуск.
// showKeys=false — узкая колонка, где клавиши уже видны в нижней панели.
func (m Model) actionBlockLines(w int, showKeys bool) []string {
	lines := []string{m.st.bold("Быстрые действия")}
	acts := m.quickActions()
	for i := 0; i < len(acts); i++ {
		lines = append(lines, m.quickActionLine(acts[i], i == m.quickAt, w, showKeys))
	}
	return lines
}

// recentLines — последние подключения под быстрыми действиями. Журнал здесь
// вспомогательный: его ошибка не превращает обзор в экран ошибки.
func (m Model) recentLines() []string {
	lines := []string{"  " + m.st.bold("Последние подключения")}
	switch {
	case m.recent == nil && m.recentErr != nil:
		return append(lines, "  "+m.st.muted.Render("журнал недоступен: "+m.recentErr.Error()))
	case m.recent == nil:
		return append(lines, "  "+m.st.muted.Render("загрузка…"))
	case len(m.recent.Events) == 0:
		return append(lines, "  "+m.st.muted.Render("пока нет событий"))
	}
	for _, e := range m.recent.Events {
		line := "  " + m.localTime(e.At) + "  " + eventWord(e.Event) + "  " + who(e)
		if e.IP != "" {
			line += " · " + e.IP
		}
		if e.Event == "disconnect" {
			var details []string
			if e.Duration > 0 {
				details = append(details, humanDuration(e.Duration))
			}
			if e.Rx+e.Tx > 0 {
				details = append(details, fmt.Sprintf("↓ %s ↑ %s", humanBytes(e.Rx), humanBytes(e.Tx)))
			}
			if len(details) > 0 {
				line += " · " + strings.Join(details, " · ")
			}
		}
		lines = append(lines, line)
	}
	return lines
}

func (m Model) servicesInline(ov *service.Overview) string {
	parts := make([]string, 0, len(ov.Services))
	for _, s := range ov.Services {
		parts = append(parts, padRight(s.Name, 5)+" "+m.statusLine(s.Status, s.Detail))
	}
	return strings.Join(parts, "   ")
}

func (m Model) quickActionLine(qa quickAction, selected bool, w int, showKey bool) string {
	marker := "  "
	label := qa.label
	if selected {
		marker = m.st.accentBold.Render("›") + " "
	}
	switch {
	case qa.enabled && selected:
		label = m.st.primaryBold.Render(label)
	case qa.enabled:
		label = m.st.bold(label)
	default:
		if qa.kind == quickRestart {
			if w < 40 {
				label = "Перезапуск: нет"
			} else {
				label = "Перезапуск недоступен"
			}
		} else {
			label += " · недоступно"
		}
		label = m.st.muted.Render(label)
	}
	left := "  " + marker + label
	if !showKey {
		return fit(left, w)
	}
	key := qa.key
	if !qa.enabled {
		key = m.st.muted.Render(key)
	} else if selected {
		key = m.st.accentBold.Render(key)
	} else {
		key = m.st.muted.Render(key)
	}
	return twoCols(left, key, w)
}

func (m Model) channelStatus(ch service.Channel) string {
	word := channelStateWord(ch)
	switch {
	case ch.Up:
		return m.st.success.Render("● " + word)
	case ch.State == "up":
		return m.st.warning.Render("⚠ " + word)
	default:
		return m.st.muted.Render("○ " + word)
	}
}

func (m Model) channelLines() []string {
	if m.channels == nil {
		if m.err != nil {
			return m.errorLines("Каналы", m.err)
		}
		return m.loadingLines("Каналы")
	}
	l := m.layout()
	title := m.st.bold("Каналы")
	if n := len(m.channels); n > 0 {
		title = twoCols(title, m.st.muted.Render(fmt.Sprintf("%d", n)), l.mainW)
	}
	lines := []string{title, ""}
	if len(m.channels) == 0 {
		lines = append(lines,
			"  "+m.st.muted.Render("Каналов нет."),
			"  "+m.st.muted.Render("awg-ctrl не вернул ни одного канала."),
		)
		return lines
	}
	for i, ch := range m.channels {
		marker, name := "  ", m.st.muted.Render(padRight(ch.Name, 10))
		if i == m.channelAt {
			marker = m.st.accentBold.Render("›") + " "
			name = m.st.primaryBold.Render(padRight(ch.Name, 10))
		}
		row := "  " + marker + name + " " +
			m.st.muted.Render(padRight(ch.Kind, 4)) + " " +
			padRight(m.channelStatus(ch), 12) + " " +
			m.st.muted.Render(fmt.Sprintf(":%d", ch.ListenPort))
		if ch.Peers > 0 {
			row += "  " + m.st.muted.Render(fmt.Sprintf("%d п.", ch.Peers))
		}
		lines = append(lines, row)
	}
	if !l.detail {
		lines = append(lines, "")
		lines = append(lines, m.channelDetailLines()...)
	}
	return lines
}

func (m Model) channelDetailLines() []string {
	ch, ok := m.selectedChannel()
	if !ok {
		return nil
	}
	key := orDash(ch.PublicKey)
	if len(key) > 16 {
		key = key[:16] + "…"
	}
	state := channelStateWord(ch)
	lines := []string{
		m.st.bold("Канал " + ch.Name), "",
		"  " + m.st.muted.Render(padRight("ключ", 10)) + key,
		"  " + m.st.muted.Render(padRight("kind", 10)) + orDash(ch.Kind),
		"  " + m.st.muted.Render(padRight("состояние", 10)) + state,
		"  " + m.st.muted.Render(padRight("порт", 10)) + fmt.Sprintf("%d", ch.ListenPort),
		"  " + m.st.muted.Render(padRight("подсеть", 10)) + orDash(ch.Subnet),
		"  " + m.st.muted.Render(padRight("endpoint", 10)) + orDash(ch.Endpoint),
		"  " + m.st.muted.Render(padRight("пиры", 10)) + fmt.Sprintf("%d", ch.Peers),
	}
	if !ch.PeersKnown {
		if ch.Peers > 0 {
			lines = append(lines, "  "+m.st.muted.Render("список пиров недоступен"))
		}
		return lines
	}
	for i, p := range ch.PeerList {
		if i == 6 {
			lines = append(lines, "  "+m.st.muted.Render(fmt.Sprintf("… ещё %d", len(ch.PeerList)-i)))
			break
		}
		mark := m.st.muted.Render("○")
		if p.Online {
			mark = m.st.success.Render("●")
		}
		name := joinNonEmpty(p.Owner, p.IP)
		if name == "" {
			name = shortKey(p.PubKey)
		}
		lines = append(lines, "    "+mark+" "+name)
	}
	return lines
}

func (m Model) policySummary(p *service.RotationPolicy) string {
	if p == nil {
		return m.st.muted.Render("не задана")
	}
	state := "выкл"
	if p.Enabled {
		state = "вкл"
	}
	cohort := ""
	if p.CohortTotal > 0 {
		cohort = fmt.Sprintf(" · волна %d/%d", p.CohortIndex+1, p.CohortTotal)
	}
	return joinNonEmpty(state, orDash(p.Preset),
		fmt.Sprintf("%.0f–%.0f ч", p.IntervalMin.Hours(), p.IntervalMax.Hours())) + cohort
}

func (m Model) rotationLines() []string {
	if m.rotation == nil {
		if m.err != nil {
			return m.errorLines("Ротация", m.err)
		}
		return m.loadingLines("Ротация")
	}
	l := m.layout()
	v := m.rotation
	title := m.st.bold("Ротация")
	sub := joinNonEmpty(fmt.Sprintf("сервер %d", v.ServerID), v.Channel)
	if sub != "" {
		title = twoCols(title, m.st.muted.Render(sub), l.mainW)
	}
	lines := []string{title, "", m.st.bold("Политики")}
	for _, row := range []struct {
		label string
		p     *service.RotationPolicy
	}{
		{"global", v.Global},
		{"server", v.Server},
		{"channel", v.ChannelPol},
	} {
		lines = append(lines, "  "+m.st.muted.Render(padRight(row.label, 8))+" "+m.policySummary(row.p))
	}
	if v.Resolved == nil {
		lines = append(lines, "", "  "+m.st.warning.Render("⚠ политика не задана — запуск недоступен"))
	} else {
		lines = append(lines,
			"",
			"  "+m.st.muted.Render(padRight("действует", 10))+" "+m.policySummary(v.Resolved),
			"  "+m.st.muted.Render(padRight("компоненты", 10))+" "+fit(strings.Join(v.Resolved.Components, ", "), max(12, l.mainW-14)),
		)
	}
	if len(v.Unsupported) > 0 {
		lines = append(lines, "  "+m.st.warning.Render(padRight("не поддержаны", 10))+" "+strings.Join(v.Unsupported, ", "))
	}
	next := "не назначен"
	if !v.NextAt.IsZero() {
		next = m.localTime(v.NextAt)
	}
	lines = append(lines, "  "+m.st.muted.Render(padRight("следующий", 10))+" "+next, "")

	runs := m.rotationRuns()
	lines = append(lines, m.st.bold("Запуски"))
	if len(runs) == 0 {
		lines = append(lines, "  "+m.st.muted.Render("История запусков пуста."))
	}
	for i, r := range runs {
		marker, head := "  ", m.st.muted.Render("#"+itoa(r.ID))
		if i == m.rotationAt {
			marker = m.st.accentBold.Render("›") + " "
			head = m.st.primaryBold.Render("#" + itoa(r.ID))
		}
		line := "  " + marker + head + "  " + padRight(m.runStateMark(r.State), 13)
		var details []string
		if v.ActiveRun != nil && r.ID == v.ActiveRun.ID {
			details = append(details, "активный")
		}
		if r.Slot != "" {
			details = append(details, r.Slot)
		}
		if !r.StartedAt.IsZero() {
			details = append(details, "начат "+m.localTime(r.StartedAt))
		}
		if r.Error != "" {
			details = append(details, r.Error)
		}
		if len(details) > 0 {
			line += m.st.muted.Render(strings.Join(details, " · "))
		}
		lines = append(lines, line)
	}
	if m.rotationRun != nil && !l.detail {
		lines = append(lines, "", "  "+m.st.muted.Render("прогресс")+"  "+m.rotationProgressText(m.rotationRun.Progress))
	}
	return lines
}

func (m Model) runStateMark(state string) string {
	word := runStateWord(state)
	switch state {
	case "running":
		return m.st.success.Render("● " + word)
	case "paused", "queued":
		return m.st.warning.Render("⚠ " + word)
	case "aborted":
		return m.st.danger.Render("✗ " + word)
	default:
		return m.st.muted.Render("○ " + word)
	}
}

func (m Model) rotationProgressText(p service.RotationProgress) string {
	out := fmt.Sprintf("%d/%d подтверждено · %d ожидает · %d просрочено · %d ошибок",
		p.Confirmed, p.Total, p.Pending, p.Timeout, p.Failed)
	if p.Applied > 0 {
		out += fmt.Sprintf(" · %d применено", p.Applied)
	}
	return out
}

func (m Model) rotationDeviceLines() []string {
	if m.rotationRun == nil {
		return nil
	}
	lines := make([]string, 0, len(m.rotationRun.Devices)+1)
	lines = append(lines, m.st.bold("Устройства"))
	for i, d := range m.rotationRun.Devices {
		if i == 6 {
			lines = append(lines, "  "+m.st.muted.Render(fmt.Sprintf("… ещё %d", len(m.rotationRun.Devices)-i)))
			break
		}
		line := "  " + padRight(d.DeviceID, 8) + " " + moveStateWord(d.State)
		if d.LastError != "" {
			line += " · " + d.LastError
		}
		lines = append(lines, line)
	}
	return lines
}

func (m Model) migrationLines() []string {
	if m.migrations == nil {
		if m.err != nil {
			return m.errorLines("Перенос", m.err)
		}
		return m.loadingLines("Перенос")
	}
	l := m.layout()
	title := m.st.bold("Перенос SEN")
	if n := len(m.migrations); n > 0 {
		title = twoCols(title, m.st.muted.Render(fmt.Sprintf("заданий %d", n)), l.mainW)
	}
	lines := []string{title, ""}
	if len(m.migrations) == 0 {
		lines = append(lines,
			"  "+m.st.muted.Render("Заданий переноса нет."),
			"  "+m.st.muted.Render("⏎ создаст перенос устройств на SEN-канал."),
		)
		return lines
	}
	for i, j := range m.migrations {
		marker, head := "  ", m.st.muted.Render("#"+itoa(j.ID))
		if i == m.migrationAt {
			marker = m.st.accentBold.Render("›") + " "
			head = m.st.primaryBold.Render("#" + itoa(j.ID))
		}
		line := "  " + marker + head + "  " + padRight(m.jobStateMark(j.State), 14) +
			m.st.muted.Render(fmt.Sprintf("%d/%d", j.Done, j.Total))
		if j.From != "" || j.To != "" {
			line += "  " + m.st.muted.Render(joinNonEmpty(orDash(j.From)+" → "+orDash(j.To)))
		}
		if !j.CreatedAt.IsZero() {
			line += "  " + m.st.muted.Render(m.localTime(j.CreatedAt))
		}
		lines = append(lines, line)
	}
	if !l.detail {
		lines = append(lines, "")
		lines = append(lines, m.migrationDetailLines()...)
	}
	return lines
}

func (m Model) jobStateMark(state string) string {
	word := jobStateWord(state)
	switch state {
	case "running":
		return m.st.success.Render("● " + word)
	case "pending", "failed":
		return m.st.warning.Render("⚠ " + word)
	case "cancelled":
		return m.st.danger.Render("✗ " + word)
	default:
		return m.st.muted.Render("○ " + word)
	}
}

func (m Model) migrationDetailLines() []string {
	j, ok := m.migrationDetail()
	if !ok {
		return nil
	}
	lines := []string{
		m.st.bold("Задание #" + itoa(j.ID)), "",
		"  " + m.st.muted.Render(padRight("состояние", 10)) + jobStateWord(j.State),
		"  " + m.st.muted.Render(padRight("готово", 10)) + fmt.Sprintf("%d из %d", j.Done, j.Total),
		"  " + m.st.muted.Render(padRight("ошибок", 10)) + fmt.Sprintf("%d", j.Failed),
		"  " + m.st.muted.Render(padRight("каналы", 10)) + orDash(j.From) + " → " + orDash(j.To),
	}
	if j.Reason != "" {
		lines = append(lines, "  "+m.st.muted.Render(padRight("причина", 10))+j.Reason)
	}
	if j.Error != "" {
		lines = append(lines, "  "+m.st.danger.Render(padRight("ошибка", 10))+j.Error)
	}
	if len(j.Moves) > 0 {
		lines = append(lines, "", m.st.bold("Устройства"))
		for i, mv := range j.Moves {
			if i == 6 {
				lines = append(lines, "  "+m.st.muted.Render(fmt.Sprintf("… ещё %d", len(j.Moves)-i)))
				break
			}
			line := "  " + padRight(mv.DeviceID, 8) + " " + moveStateWord(mv.State)
			if mv.LastError != "" {
				line += " · " + mv.LastError
			}
			lines = append(lines, line)
		}
	}
	return lines
}

func (m Model) targetPickBody() []string {
	width := m.layout().mainW
	if width > 60 {
		width = 60
	}
	if width < 20 {
		width = 20
	}
	body := []string{"", m.st.bold("Цель переноса"), ""}
	for i, opt := range m.targetPick.options {
		line := "  " + opt.label
		if i == m.targetPick.at {
			line = m.st.accentBold.Render("› ") + opt.label
		}
		body = append(body, fit(line, width))
	}
	body = append(body, "", m.st.muted.Render("Мягкий перенос через rekey, без замены ключей."))
	if len(body) > m.height-4 {
		body = body[:max(0, m.height-4)]
	}
	pad := max(2, (m.width-width-4)/2)
	out := make([]string, 0, len(body))
	for _, line := range body {
		out = append(out, strings.Repeat(" ", pad)+m.st.muted.Render("│")+" "+fit(line, width))
	}
	return out
}

func (m Model) journalLines() []string {
	if m.journal == nil {
		if m.err != nil {
			return m.errorLines("Журнал", m.err)
		}
		return m.loadingLines("Журнал")
	}
	l := m.layout()
	title := m.st.bold("Журнал")
	meta := fmt.Sprintf("последние %d", len(m.journal.Events))
	if m.journal.KeepDays > 0 {
		meta += fmt.Sprintf(" · хранение %d дн", m.journal.KeepDays)
	}
	title = twoCols(title, m.st.muted.Render(meta), l.mainW)
	lines := []string{title, ""}
	if len(m.journal.Events) == 0 {
		lines = append(lines,
			"  "+m.st.muted.Render("Журнал пока пуст."),
			"  "+m.st.muted.Render("Подключения появятся после первого handshake."),
		)
		return lines
	}
	for _, e := range m.journal.Events {
		line := "  " + m.localTime(e.At) + "  " + eventWord(e.Event) + "  " + who(e)
		if e.IP != "" {
			line += " · " + e.IP
		}
		if e.Event == "disconnect" {
			var details []string
			if e.Duration > 0 {
				details = append(details, humanDuration(e.Duration))
			}
			if e.Rx+e.Tx > 0 {
				details = append(details, fmt.Sprintf("↓ %s ↑ %s", humanBytes(e.Rx), humanBytes(e.Tx)))
			}
			if len(details) > 0 {
				line += " · " + strings.Join(details, " · ")
			}
		}
		lines = append(lines, line)
	}
	return lines
}

func (m Model) panelLines() []string {
	if m.panel == nil {
		if m.err != nil {
			return m.errorLines("Панель", m.err)
		}
		return m.loadingLines("Панель")
	}
	p := m.panel
	lines := []string{m.st.bold("Панель"), ""}
	if !p.Configured {
		lines = append(lines,
			"  "+m.st.muted.Render("Панель на этой машине не настроена."),
			"  "+m.st.muted.Render("UI_PORT пуст — это установка без панели."),
		)
		return lines
	}
	lines = append(lines, "  "+m.statusLine(p.Status, ""), "", m.st.muted.Render("  Адрес"))

	width := m.layout().mainW - padX
	if width < 12 {
		width = 12
	}
	if m.panelFull {
		for _, part := range wrapText(p.URL, width) {
			lines = append(lines, "  "+m.st.muted.Render(part))
		}
	} else {
		lines = append(lines, "  "+m.st.muted.Render(fit(p.URL, width)))
	}
	lines = append(lines, "")
	if p.SecretPath {
		lines = append(lines, "  "+m.st.muted.Render("секретный путь задан"))
	} else {
		lines = append(lines, "  "+m.st.warning.Render("⚠ секретный путь не задан"))
	}
	return lines
}

func (m Model) maintenanceLines() []string {
	if m.actions == nil {
		if m.err != nil {
			return m.errorLines("Обслуживание", m.err)
		}
		return m.loadingLines("Обслуживание")
	}
	l := m.layout()
	title := m.st.bold("Обслуживание")
	if n := len(m.actions); n > 0 {
		title = twoCols(title, m.st.muted.Render(fmt.Sprintf("действий %d", n)), l.mainW)
	}
	lines := []string{title, ""}
	if len(m.actions) == 0 {
		lines = append(lines, "  "+m.st.muted.Render("Нет действий, доступных через сервисный слой."))
		return lines
	}
	for i, a := range m.actions {
		marker, head := "  ", m.st.muted.Render(a.Title)
		if i == m.actionAt {
			marker, head = m.st.accentBold.Render("›")+" ", m.st.primaryBold.Render(a.Title)
		}
		lines = append(lines, "  "+marker+head)
		if a.Hint != "" {
			lines = append(lines, "    "+m.st.muted.Render(a.Hint))
		}
		lines = append(lines, "")
	}
	return lines
}

func (m Model) detailAvailable() bool {
	switch m.screen {
	case ScreenChannels:
		return len(m.channels) > 0
	case ScreenRotation:
		return m.rotation != nil && m.rotationRun != nil
	case ScreenMigration:
		return len(m.migrations) > 0
	}
	return false
}

func (m Model) detailLines() []string {
	switch m.screen {
	case ScreenChannels:
		return m.channelDetailLines()
	case ScreenRotation:
		return m.rotationDetailLines()
	case ScreenMigration:
		return m.migrationDetailLines()
	}
	return nil
}

func (m Model) rotationDetailLines() []string {
	if m.rotationRun == nil {
		return nil
	}
	p := m.rotationRun.Progress
	lines := []string{m.st.bold("Прогресс"), ""}
	for _, row := range []struct {
		label string
		value int
	}{
		{"подтверждено", p.Confirmed},
		{"ожидает", p.Pending},
		{"просрочено", p.Timeout},
		{"ошибок", p.Failed},
	} {
		lines = append(lines, m.st.muted.Render(padRight(row.label, 12))+" "+fmt.Sprintf("%d", row.value))
	}
	lines = append(lines, m.st.muted.Render(padRight("всего", 12))+" "+fmt.Sprintf("%d", p.Total))
	if p.Applied > 0 {
		lines = append(lines, m.st.muted.Render(padRight("применено", 12))+" "+fmt.Sprintf("%d", p.Applied))
	}
	lines = append(lines, "")
	lines = append(lines, m.rotationDeviceLines()...)
	if m.rotationRun.Run.Error != "" {
		lines = append(lines, "", m.st.danger.Render(m.rotationRun.Run.Error))
	}
	for _, note := range m.rotationRun.Run.Notes {
		lines = append(lines, m.st.muted.Render(note))
	}
	return lines
}

func (m Model) errorLines(title string, err error) []string {
	width := m.layout().mainW - padX
	if width < 12 {
		width = 12
	}
	var lines []string
	// С рельсом раздел уже назван слева — второй заголовок не дублируем.
	if !m.layout().wide && title != "" {
		lines = append(lines, m.st.bold(title), "")
	}
	lines = append(lines, "  "+m.st.danger.Render("✗ Не удалось получить данные"))
	for _, part := range wrapText(err.Error(), width) {
		lines = append(lines, "  "+part)
	}
	return lines
}

func (m Model) loadingLines(title string) []string {
	if m.layout().wide && title != "" {
		return []string{"  " + m.st.muted.Render("Загрузка…")}
	}
	return []string{m.st.bold(title), "", "  " + m.st.muted.Render("Загрузка…")}
}

func (m Model) confirmBody() []string {
	c := m.confirm
	width := m.layout().mainW
	if width > 60 {
		width = 60
	}
	if width < 20 {
		width = 20
	}
	body := []string{"", m.st.bold("Подтверждение"), "", m.st.bold(c.title), ""}
	for _, line := range wrapText(c.text, width) {
		body = append(body, line)
	}
	body = append(body, "")
	cancel, confirm := "  Отмена", "  Подтвердить"
	if m.confirm.choice == 0 {
		cancel = m.st.accentBold.Render("› Отмена")
	} else {
		confirm = m.st.accentBold.Render("› Подтвердить")
	}
	body = append(body, cancel+"      "+confirm)
	if len(body) > m.height-4 {
		body = body[:max(0, m.height-4)]
	}
	pad := max(2, (m.width-width-4)/2)
	out := make([]string, 0, len(body))
	for _, line := range body {
		out = append(out, strings.Repeat(" ", pad)+m.st.muted.Render("│")+" "+fit(line, width))
	}
	return out
}

func (m Model) helpBody() []string {
	rows := []struct{ key, text string }{
		{"↑ ↓", "выбор в списке"},
		{"← →", "раздел"},
		{"1–7", "раздел"},
		{"⏎", "открыть / выполнить"},
		{"Esc", "назад / закрыть"},
		{"r", "обновить"},
		{"R", "перезапустить VPN (на «Ротации» — продолжить)"},
		{"u d", "поднять / опустить канал"},
		{"s", "запуск ротации / создать перенос"},
		{"p R k a", "пауза / продолжить / пропуск / прервать"},
		{"t", "повторить перенос"},
		{"?", "помощь"},
		{"q", "выход"},
	}
	w := m.layout().width
	lines := []string{m.st.bold("Помощь"), ""}
	for _, row := range rows {
		lines = append(lines, "  "+m.st.muted.Render(padRight(row.key, 9))+row.text)
	}
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		out = append(out, strings.Repeat(" ", padX)+fit(line, w))
	}
	return out
}

type actionHint struct {
	key     string
	label   string
	enabled bool
}

func (m Model) actionHints() []actionHint {
	nav := func(list bool) []actionHint {
		if !list {
			return []actionHint{{"←→", "раздел", true}}
		}
		if m.width >= 96 {
			return []actionHint{{"↑↓", "выбор", true}, {"←→", "раздел", true}}
		}
		// На 80 колонок нижняя панель должна остаться одной строкой: стрелки
		// вверх/вниз видны, а разделы и так подписаны цифрами сверху.
		return []actionHint{{"↑↓", "выбор", true}}
	}
	last := []actionHint{{"?", "Помощь", true}, {"q", "Выход", true}}

	switch m.screen {
	case ScreenOverview:
		var h []actionHint
		if m.overview == nil {
			// Списка ещё нет: не обещаем Enter и стрелки по пустому экрану.
			h = append(h, actionHint{"r", "Обновить", true}, actionHint{"R", "недоступен", false})
			return append(h, last...)
		}
		h = nav(true)
		h = append(h, actionHint{"⏎", "открыть", true}, actionHint{"r", "Обновить", true})
		if m.restartAvailable() {
			h = append(h, actionHint{"R", "Перезапустить VPN", true})
		} else {
			h = append(h, actionHint{"R", "недоступен", false})
		}
		return append(h, last...)

	case ScreenChannels:
		h := nav(true)
		if ch, ok := m.selectedChannel(); ok {
			if ch.Up {
				h = append(h, actionHint{"⏎", "опустить", true}, actionHint{"d", "опустить", true})
			} else {
				h = append(h, actionHint{"⏎", "поднять", true}, actionHint{"u", "поднять", true})
			}
		}
		h = append(h, actionHint{"r", "Обновить", true})
		return append(h, last...)

	case ScreenRotation:
		h := nav(true)
		if m.rotationStartAvailable() {
			h = append(h, actionHint{"⏎", "запустить", true})
		} else {
			h = append(h, actionHint{"⏎", "запуск недоступен", false})
		}
		for _, a := range []struct {
			key, action, label string
		}{
			{"p", "pause", "пауза"},
			{"R", "resume", "продолжить"},
			{"k", "skip", "пропуск"},
			{"a", "abort", "прервать"},
		} {
			if m.rotationRunActionAvailable(a.action) {
				h = append(h, actionHint{a.key, a.label, true})
			}
		}
		h = append(h, actionHint{"r", "Обновить", true})
		return append(h, last...)

	case ScreenMigration:
		h := nav(true)
		h = append(h, actionHint{"⏎", "создать", true})
		if m.migrationRetryAvailable() {
			h = append(h, actionHint{"t", "повторить", true})
		}
		if m.migrationAbortAvailable() {
			h = append(h, actionHint{"a", "прервать", true})
		}
		h = append(h, actionHint{"r", "Обновить", true})
		return append(h, last...)

	case ScreenJournal:
		return append(append(nav(false), actionHint{"r", "Обновить", true}), last...)

	case ScreenPanel:
		h := nav(false)
		h = append(h, actionHint{"⏎", "показать", true}, actionHint{"c", "копировать", true},
			actionHint{"r", "Обновить", true})
		return append(h, last...)

	case ScreenMaintenance:
		h := nav(true)
		h = append(h, actionHint{"⏎", "выполнить", true}, actionHint{"r", "Обновить", true})
		return append(h, last...)
	}
	return append(nav(false), last...)
}

func (m Model) renderHint(h actionHint) string {
	if !h.enabled {
		return m.st.muted.Render(h.key + " " + h.label)
	}
	return m.st.accentBold.Render(h.key) + " " + h.label
}

func (m Model) actionBarLines() []string {
	w := m.layout().width
	const sep = "   "
	var lines []string
	cur, curW := "", 0
	add := func(tok string) {
		tw := ansi.StringWidth(tok)
		if cur == "" {
			cur, curW = tok, tw
			return
		}
		if curW+len(sep)+tw > w {
			lines = append(lines, strings.Repeat(" ", padX)+cur)
			cur, curW = tok, tw
			return
		}
		cur += sep + tok
		curW += len(sep) + tw
	}
	for _, h := range m.actionHints() {
		add(m.renderHint(h))
	}
	if cur != "" {
		lines = append(lines, strings.Repeat(" ", padX)+cur)
	}
	return lines
}

func (m Model) footerLines() []string {
	out := []string{m.ruleLine()}
	w := m.layout().width
	if m.busy {
		out = append(out, strings.Repeat(" ", padX)+m.st.accent.Render("◐ обновление"))
	}
	if m.status != "" {
		out = append(out, strings.Repeat(" ", padX)+fit(m.st.muted.Render(m.status), w))
	}
	if m.err != nil {
		out = append(out, strings.Repeat(" ", padX)+m.st.danger.Render("✗ ")+fit(m.err.Error(), w-2))
	}
	out = append(out, m.actionBarLines()...)
	return out
}

func (m Model) ruleLine() string {
	return strings.Repeat(" ", padX) + m.st.muted.Render(strings.Repeat("─", m.layout().width))
}

func (m Model) frame(header, body, footer []string) string {
	w, h := m.width, m.height
	if w < 1 {
		w = 1
	}
	if h < 1 {
		h = 1
	}
	maxBody := h - len(header) - len(footer)
	if maxBody < 0 {
		maxBody = 0
	}
	body = clipLines(body, maxBody)
	for len(body) < maxBody {
		body = append(body, "")
	}
	all := make([]string, 0, h)
	all = append(all, header...)
	all = append(all, body...)
	all = append(all, footer...)
	if len(all) > h {
		all = all[:h]
	}
	for len(all) < h {
		all = append(all, "")
	}
	for i := range all {
		all[i] = fit(all[i], w)
	}
	return strings.Join(all, "\n")
}

func clipLines(lines []string, n int) []string {
	if n <= 0 {
		return nil
	}
	if len(lines) > n {
		return lines[:n]
	}
	return lines
}

func fit(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if ansi.StringWidth(s) <= w {
		return s
	}
	return ansi.Truncate(s, w, "…")
}

func padRight(s string, w int) string {
	n := w - ansi.StringWidth(s)
	if n <= 0 {
		return s
	}
	return s + strings.Repeat(" ", n)
}

func twoCols(left, right string, w int) string {
	if right == "" {
		return fit(left, w)
	}
	rw := ansi.StringWidth(right)
	if rw+1 >= w {
		return fit(left, w)
	}
	lw := w - rw - 1
	left = fit(left, lw)
	return padRight(left, lw) + " " + right
}

func wrapText(s string, w int) []string {
	if w < 4 {
		w = 4
	}
	words := strings.Fields(s)
	if len(words) == 0 {
		return []string{""}
	}
	var lines []string
	cur := ""
	curW := 0
	flush := func() {
		if cur != "" {
			lines = append(lines, cur)
			cur, curW = "", 0
		}
	}
	for _, word := range words {
		for len([]rune(word)) > w {
			flush()
			r := []rune(word)
			lines = append(lines, string(r[:w]))
			word = string(r[w:])
		}
		ww := len([]rune(word))
		if cur == "" {
			cur, curW = word, ww
			continue
		}
		if curW+1+ww <= w {
			cur += " " + word
			curW += 1 + ww
		} else {
			flush()
			cur, curW = word, ww
		}
	}
	flush()
	if len(lines) == 0 {
		return []string{""}
	}
	return lines
}

func orDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "—"
	}
	return s
}

func withPrefix(prefix, value string) string {
	if strings.TrimSpace(value) == "" {
		return ""
	}
	return prefix + value
}

func portFromURL(raw string) string {
	if i := strings.LastIndex(raw, ":"); i >= 0 {
		port := strings.TrimRight(raw[i+1:], "/")
		if j := strings.IndexByte(port, '/'); j >= 0 {
			port = port[:j]
		}
		return port
	}
	return ""
}
