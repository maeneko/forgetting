package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"github.com/maeneko/forgetting/internal/tui/service"
)

const (
	cardPrefix = "  ┃ "
	cardWidth  = 4
)

type layout struct {
	railW   int
	mainW   int
	detailW int
	wide    bool
}

func (m Model) layout() layout {
	w := m.width
	if w < 20 {
		w = 20
	}
	l := layout{}
	if w >= 100 {
		l.railW = 20
	}
	area := w - l.railW
	l.mainW = area - cardWidth
	if w >= 110 {
		l.detailW = 28
		l.mainW = area - cardWidth - l.detailW - 2 - cardWidth
		if l.mainW < 40 {
			l.detailW = 0
			l.mainW = area - cardWidth
		}
	}
	if l.mainW > 88 {
		l.mainW = 88
	}
	if l.mainW < 12 {
		l.mainW = 12
	}
	l.wide = l.railW > 0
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
		if top := (m.height - len(header) - len(body) - 1) / 2; top > 0 {
			body = append(make([]string, top), body...)
		}
		return m.frame(header, body, []string{m.cardLine(m.st.muted.Render("← → выбор · ⏎ подтвердить · Esc отмена"))})
	case m.targetPick != nil:
		body := m.targetPickBody()
		if top := (m.height - len(header) - len(body) - 1) / 2; top > 0 {
			body = append(make([]string, top), body...)
		}
		return m.frame(header, body, []string{m.cardLine(m.st.muted.Render("↑ ↓ цель · ⏎ далее · Esc отмена"))})
	case m.help:
		return m.frame(header, m.helpBody(), []string{m.cardLine(m.st.muted.Render("Esc закрыть · ? закрыть"))})
	default:
		return m.frame(header, m.bodyRows(), m.footerLines())
	}
}

func (m Model) headerLines() []string {
	w := m.width - cardWidth
	if w < 1 {
		w = 1
	}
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
	left := m.st.accentBold.Render("◆") + " " + m.st.bold(brand)
	if sub := joinNonEmpty(channel, version); sub != "" {
		left += "  " + m.st.muted.Render(sub)
	}
	tabs, short := m.tabsLine(w)
	if short {
		// Вкладки сокращены — полное имя раздела остаётся в шапке.
		left += "  " + m.st.muted.Render("· "+screenLabel(m.screen))
	}
	line1 := m.cardLine(twoCols(left, m.st.muted.Render(right), w))
	line2 := m.cardLine(m.st.muted.Render(strings.Repeat("─", w)))
	lines := []string{line1}
	if !m.layout().wide {
		lines = append(lines, m.cardLine(fit(tabs, w)))
	}
	return append(lines, line2)
}

func (m Model) bodyRows() []string {
	l := m.layout()
	main := m.contentLines()
	detail := m.detailLines()
	if l.detailW > 0 && len(detail) == 0 {
		l.detailW = 0
		l.mainW = m.width - l.railW - cardWidth
		if l.mainW > 88 {
			l.mainW = 88
		}
	}

	if !l.wide {
		rows := make([]string, 0, len(main))
		for _, line := range main {
			rows = append(rows, m.cardLine(fit(line, l.mainW)))
		}
		return rows
	}

	n := max(len(main), len(detail), len(screens))
	rows := make([]string, n)
	rail := m.railLines(n)
	for i := 0; i < n; i++ {
		var line string
		if i < len(rail) {
			line = padRight(fit(rail[i], l.railW), l.railW)
		} else {
			line = strings.Repeat(" ", l.railW)
		}
		text := ""
		if i < len(main) {
			text = main[i]
		}
		line += cardPrefix + padRight(fit(text, l.mainW), l.mainW)
		if l.detailW > 0 {
			d := ""
			if i < len(detail) {
				d = detail[i]
			}
			line += "  " + cardPrefix + fit(d, l.detailW)
		}
		rows[i] = line
	}
	return rows
}

func (m Model) railLines(n int) []string {
	lines := make([]string, n)
	for i, d := range screens {
		if i >= n {
			break
		}
		if d.screen == m.screen {
			lines[i] = "  " + m.st.accentBold.Render("▌ ") + m.st.primaryBold.Render(d.label)
		} else {
			lines[i] = "  " + m.st.muted.Render(d.label)
		}
	}
	return lines
}

// tabsLine собирает вкладки полными подписями, если они влезают, иначе —
// сокращёнными. Второе значение — были ли подписи сокращены.
func (m Model) tabsLine(w int) (string, bool) {
	build := func(short bool) string {
		parts := make([]string, 0, len(screens))
		for _, d := range screens {
			label := d.label
			if short {
				label = d.short
			}
			if d.screen == m.screen {
				parts = append(parts, m.st.accentBold.Render("▌ "+label))
			} else {
				parts = append(parts, m.st.muted.Render(label))
			}
		}
		return strings.Join(parts, "  ")
	}
	full := build(false)
	if ansi.StringWidth(full) <= w {
		return full, false
	}
	return build(true), true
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

func (m Model) overviewLines() []string {
	if m.overview == nil {
		if m.err != nil {
			return m.errorLines("Обзор", m.err)
		}
		return m.loadingLines("Обзор")
	}
	ov := m.overview
	lines := []string{
		m.st.bold("Обзор"),
		"",
		m.st.bold("Сервер"),
		"  " + joinNonEmpty(ov.ServerName, ov.ServerIP, ov.OSName, "ядро "+orDash(ov.Kernel)),
		"",
		m.st.bold("Сервисы"),
	}
	for _, s := range ov.Services {
		lines = append(lines, "  "+padRight(s.Name, 8)+" "+m.statusLine(s.Status, s.Detail))
	}
	lines = append(lines, "",
		m.st.bold("AmneziaWG"),
		"  "+joinNonEmpty("модуль "+orDash(ov.Module), "tools "+orDash(ov.Tools), "поколение "+orDash(ov.Gen), fmt.Sprintf("пиров %d", ov.Peers)),
		"",
		m.st.bold("Панель"),
	)
	if ov.Panel.Configured {
		lines = append(lines, "  "+m.st.muted.Render(ov.Panel.URL))
	} else {
		lines = append(lines, "  "+m.st.muted.Render("не настроена (UI_PORT пуст)"))
	}
	return lines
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
	title := m.st.bold("Каналы")
	if n := len(m.channels); n > 0 {
		title = twoCols(title, m.st.muted.Render(fmt.Sprintf("%d", n)), m.layout().mainW)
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
			marker = m.st.accentBold.Render("▌ ")
			name = m.st.primaryBold.Render(padRight(ch.Name, 10))
		}
		line := "  " + marker + name + "  " + m.st.muted.Render(padRight(ch.Kind, 4)) + " " +
			padRight(m.channelStatus(ch), 12) + " " +
			m.st.muted.Render(padRight(fmt.Sprintf("%d", ch.ListenPort), 6)+padRight(orDash(ch.Subnet), 8)) +
			m.st.muted.Render(fmt.Sprintf("%d п.", ch.Peers))
		lines = append(lines, line)
	}
	if !m.layout().wide {
		lines = append(lines, "")
		lines = append(lines, m.channelDetailLines()...)
	}
	lines = append(lines, "", "  "+m.st.muted.Render(strings.Join(m.channelHints(), " · ")))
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

func (m Model) channelHints() []string {
	var parts []string
	if ch, ok := m.selectedChannel(); ok {
		if ch.Up {
			parts = append(parts, "d опустить")
		} else {
			parts = append(parts, "u поднять")
		}
	}
	return append(parts, "r обновить")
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
		cohort = fmt.Sprintf(" · когорта %d/%d", p.CohortIndex+1, p.CohortTotal)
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
	v := m.rotation
	title := m.st.bold("Ротация")
	sub := joinNonEmpty(fmt.Sprintf("сервер %d", v.ServerID), v.Channel)
	if sub != "" {
		title = twoCols(title, m.st.muted.Render(sub), m.layout().mainW)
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
			"  "+m.st.muted.Render(padRight("компоненты", 10))+" "+fit(strings.Join(v.Resolved.Components, ", "), m.layout().mainW-14),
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
		marker := "  "
		head := m.st.muted.Render("#" + itoa(r.ID))
		if i == m.rotationAt {
			marker = m.st.accentBold.Render("▌ ")
			head = m.st.primaryBold.Render("#" + itoa(r.ID))
		}
		line := "  " + marker + head + "  " + padRight(m.runStateMark(r.State), 13)
		details := []string{}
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
	if m.rotationRun != nil && !m.layout().wide {
		// В широком режиме прогресс живёт в правой колонке и не дублируется.
		lines = append(lines, "", "  "+m.st.muted.Render("прогресс")+"  "+m.rotationProgressText(m.rotationRun.Progress))
	}
	lines = append(lines, "", "  "+m.st.muted.Render(strings.Join(m.rotationHints(), " · ")))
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

func (m Model) rotationHints() []string {
	var parts []string
	if m.rotationStartAvailable() {
		parts = append(parts, "s запустить")
	}
	for _, a := range []struct {
		key, action, label string
	}{
		{"p", "pause", "пауза"},
		{"R", "resume", "продолжить"},
		{"k", "skip", "пропустить"},
		{"a", "abort", "прервать"},
	} {
		if m.rotationRunActionAvailable(a.action) {
			parts = append(parts, a.key+" "+a.label)
		}
	}
	return append(parts, "r обновить")
}

func (m Model) migrationLines() []string {
	if m.migrations == nil {
		if m.err != nil {
			return m.errorLines("Перенос", m.err)
		}
		return m.loadingLines("Перенос")
	}
	title := m.st.bold("Перенос SEN")
	if n := len(m.migrations); n > 0 {
		title = twoCols(title, m.st.muted.Render(fmt.Sprintf("заданий %d", n)), m.layout().mainW)
	}
	lines := []string{title, ""}
	if len(m.migrations) == 0 {
		lines = append(lines,
			"  "+m.st.muted.Render("Заданий переноса нет."),
			"  "+m.st.muted.Render("s создаст перенос устройств на SEN-канал."),
		)
		lines = append(lines, "", "  "+m.st.muted.Render(strings.Join(m.migrationHints(), " · ")))
		return lines
	}
	for i, j := range m.migrations {
		marker, head := "  ", m.st.muted.Render("#"+itoa(j.ID))
		if i == m.migrationAt {
			marker = m.st.accentBold.Render("▌ ")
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
	if !m.layout().wide {
		lines = append(lines, "")
		lines = append(lines, m.migrationDetailLines()...)
	}
	lines = append(lines, "", "  "+m.st.muted.Render(strings.Join(m.migrationHints(), " · ")))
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

func (m Model) migrationHints() []string {
	parts := []string{"s создать"}
	if m.migrationRetryAvailable() {
		parts = append(parts, "t повторить")
	}
	if m.migrationAbortAvailable() {
		parts = append(parts, "a прервать")
	}
	return append(parts, "r обновить")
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
		out = append(out, strings.Repeat(" ", pad)+m.st.muted.Render("┃")+" "+fit(line, width))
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
	title := m.st.bold("Журнал")
	if n := len(m.journal.Events); n > 0 {
		title = twoCols(title, m.st.muted.Render(fmt.Sprintf("последние %d", n)), m.layout().mainW)
	}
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
	lines = append(lines, "  "+m.statusLine(p.Status, ""), "",
		m.st.muted.Render("Адрес"),
	)
	width := m.layout().mainW - 2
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
	lines = append(lines, "  "+m.st.muted.Render("⏎ показать полностью · c скопировать"))
	return lines
}

func (m Model) maintenanceLines() []string {
	if m.actions == nil {
		if m.err != nil {
			return m.errorLines("Обслуживание", m.err)
		}
		return m.loadingLines("Обслуживание")
	}
	lines := []string{m.st.bold("Обслуживание"), ""}
	if len(m.actions) == 0 {
		lines = append(lines, "  "+m.st.muted.Render("Нет действий, доступных через сервисный слой."))
		return lines
	}
	for i, a := range m.actions {
		marker, title := "  ", m.st.muted.Render(a.Title)
		if i == m.actionAt {
			marker, title = m.st.accentBold.Render("▌ "), m.st.primaryBold.Render(a.Title)
		}
		lines = append(lines, "  "+marker+title)
		if a.Hint != "" {
			lines = append(lines, "    "+m.st.muted.Render(a.Hint))
		}
		lines = append(lines, "")
	}
	lines = append(lines, m.st.muted.Render("⏎ выполнить · действие подтверждается отдельно"))
	return lines
}

func (m Model) detailLines() []string {
	if !m.layout().wide {
		return nil
	}
	switch m.screen {
	case ScreenChannels:
		if m.channels == nil {
			return nil
		}
		return m.channelDetailLines()
	case ScreenRotation:
		if m.rotation == nil {
			return nil
		}
		if m.rotationRun == nil {
			return []string{m.st.bold("Прогресс"), "", m.st.muted.Render("Выберите запуск стрелками.")}
		}
		w := m.layout().detailW - 2
		if w < 12 {
			w = 12
		}
		lines := []string{m.st.bold("Прогресс"), ""}
		for _, part := range wrapText(m.rotationProgressText(m.rotationRun.Progress), w) {
			lines = append(lines, part)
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
	case ScreenMigration:
		if m.migrations == nil {
			return nil
		}
		return m.migrationDetailLines()
	case ScreenOverview:
		if m.overview == nil {
			return nil
		}
		ov := m.overview
		return []string{
			m.st.bold("Детали"), "",
			m.st.muted.Render("роль"), "  " + orDash(ov.Role),
			m.st.muted.Render("адрес"), "  " + orDash(ov.ServerIP),
			m.st.muted.Render("ОС"), "  " + orDash(ov.OSName),
			m.st.muted.Render("ядро"), "  " + orDash(ov.Kernel),
			"",
			m.st.muted.Render("модуль"), "  " + orDash(ov.Module),
			m.st.muted.Render("tools"), "  " + orDash(ov.Tools),
			m.st.muted.Render("пиров"), "  " + fmt.Sprintf("%d", ov.Peers),
		}
	case ScreenJournal:
		if m.journal == nil {
			return nil
		}
		return []string{
			m.st.bold("Хранение"), "",
			m.st.muted.Render("дней"), "  " + fmt.Sprintf("%d", m.journal.KeepDays),
			m.st.muted.Render("событий"), "  " + fmt.Sprintf("%d", len(m.journal.Events)),
		}
	case ScreenPanel:
		if m.panel == nil {
			return nil
		}
		return []string{
			m.st.bold("Состояние"), "",
			m.st.muted.Render("UI_PORT"), "  " + orDash(portFromURL(m.panel.URL)),
		}
	case ScreenMaintenance:
		if m.actions == nil {
			return nil
		}
		return []string{
			m.st.bold("Действия"), "",
			m.st.muted.Render("доступно"), "  " + fmt.Sprintf("%d", len(m.actions)),
		}
	}
	return nil
}

func (m Model) errorLines(title string, err error) []string {
	width := m.layout().mainW - 2
	if width < 12 {
		width = 12
	}
	lines := []string{
		m.st.bold(title),
		"",
		"  " + m.st.danger.Render("✗ Не удалось получить данные"),
	}
	for _, part := range wrapText(err.Error(), width) {
		lines = append(lines, "  "+part)
	}
	lines = append(lines, "", "  "+m.st.muted.Render("r повторить"))
	return lines
}

func (m Model) loadingLines(title string) []string {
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
		out = append(out, strings.Repeat(" ", pad)+m.st.muted.Render("┃")+" "+fit(line, width))
	}
	return out
}

func (m Model) helpBody() []string {
	l := m.layout()
	lines := []string{
		m.st.bold("Помощь"),
		"",
		"  ↑ ↓      выбор в списке",
		"  ← →      раздел",
		"  ⏎        открыть / выполнить",
		"  1–7      раздел",
		"  u d      поднять / опустить канал",
		"  s        запуск ротации / перенос",
		"  p R k a  пауза / продолжить / пропуск / прервать",
		"  t        повторить перенос",
		"  r        обновить",
		"  ?        помощь",
		"  Esc      назад",
		"  q        выход",
	}
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		out = append(out, m.cardLine(fit(line, l.mainW)))
	}
	return out
}

func (m Model) footerLines() []string {
	out := make([]string, 0, 3)
	if m.status != "" {
		out = append(out, m.cardLine(m.st.muted.Render(m.status)))
	}
	if m.err != nil {
		out = append(out, m.cardLine(m.st.danger.Render("✗ ")+fit(m.err.Error(), m.width-cardWidth-2)))
	}
	hint := m.hints()
	if m.busy {
		hint = m.st.accent.Render("◐ обновление") + "  " + hint
	}
	out = append(out, m.cardLine(m.st.muted.Render(hint)))
	return out
}

func (m Model) hints() string {
	if m.width < 90 {
		return "↑↓ · ⏎ · 1–7 · ? · q"
	}
	switch m.screen {
	case ScreenOverview:
		return "↑↓ раздел · 1–7 · r обновить · ? помощь · q выход"
	case ScreenChannels:
		return "↑↓ канал · " + strings.Join(m.channelHints(), " · ") + " · ? · q"
	case ScreenRotation:
		return "↑↓ запуск · " + strings.Join(m.rotationHints(), " · ") + " · ? · q"
	case ScreenMigration:
		return "↑↓ задание · " + strings.Join(m.migrationHints(), " · ") + " · ? · q"
	case ScreenJournal:
		return "↑↓ раздел · r обновить · 1–7 · ? помощь · q выход"
	case ScreenPanel:
		return "⏎ показать · c скопировать · 1–7 · ? помощь · q выход"
	case ScreenMaintenance:
		return "↑↓ действие · ⏎ выполнить · 1–7 · ? помощь · q выход"
	}
	return "↑↓ · 1–7 · r · ? · q"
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

func (m Model) cardLine(text string) string { return cardPrefix + text }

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
