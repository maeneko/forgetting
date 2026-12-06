package cli

// Команда rotate — политика и запуски ротации SEN через панель.
//
// Панель адресует политику областью global|server|channel; PUT — полная замена
// области. Чтобы правка одного поля не сбрасывала остальные, CLI читает
// текущую политику области и накладывает флаги поверх неё.
//
// Временно (0.6.0) действует только серверная политика: канальная и глобальная
// сохраняются и читаются для совместимости, но не участвуют в запуске. CLI-
// контракт не меняется — флаги --global/--channel по-прежнему сохраняют политику.
//
// Внимание: GET /ui/rotation/runs требует policy_id (не только limit),
// поэтому `runs` без --policy берёт id действующей политики из overview.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/maeneko/forgetting/internal/jsjson"
	"github.com/maeneko/forgetting/internal/panelapi"
	rot "github.com/maeneko/forgetting/internal/rotation"
)

const rotationUsage = "Usage: awg-control rotate [show [--server N]|policy [--global|--server N|--channel имя] [флаги]|start [--server N] [--dry-run]|runs [--server N] [--policy ID] [--limit N]|run <id>|pause|resume|skip|abort <id>] [--json]"

func (c *CLI) rotateCmd(args []string) {
	sub, rest := "show", args
	if len(args) > 0 && !strings.HasPrefix(args[0], "--") {
		sub, rest = args[0], args[1:]
	}
	var err error
	switch sub {
	case "show":
		err = c.rotateShow(rest)
	case "policy":
		err = c.rotatePolicy(rest)
	case "start":
		err = c.rotateStart(rest)
	case "runs":
		err = c.rotateRuns(rest)
	case "run":
		err = c.rotateRun(rest)
	case "pause", "resume", "skip", "abort":
		err = c.rotateAction(sub, rest)
	default:
		err = fmt.Errorf("неизвестное действие %q\n  %s", sub, rotationUsage)
	}
	if err != nil {
		errorf("  %v", err)
		os.Exit(1)
	}
}

// serverFlag — --server N; по умолчанию 0 (локальный сервер панели).
func serverFlag(f *cliArgs) (int64, error) {
	n, err := f.intFlag("server", 0)
	if err != nil {
		return 0, err
	}
	if n < 0 {
		return 0, fmt.Errorf("--server: id сервера не может быть отрицательным")
	}
	return n, nil
}

func (c *CLI) rotateShow(args []string) error {
	f, err := parseCLIArgs(args, []string{"server"}, []string{"json"})
	if err != nil {
		return err
	}
	if len(f.pos) != 0 {
		return fmt.Errorf("лишний аргумент %q\n  %s", f.pos[0], rotationUsage)
	}
	serverID, err := serverFlag(f)
	if err != nil {
		return err
	}
	raw, err := mustPanel().Rotation(context.Background(), serverID, "")
	if err != nil {
		return err
	}
	if f.flag("json") {
		printJSON(raw)
		return nil
	}
	v, err := jsjson.Decode(raw)
	if err != nil {
		return fmt.Errorf("разбор ответа ротации: %w", err)
	}
	printRotationOverview(v)
	return nil
}

func (c *CLI) rotatePolicy(args []string) error {
	f, err := parseCLIArgs(args,
		[]string{"server", "channel", "preset", "components", "interval-min", "interval-max", "days", "hours", "cohorts"},
		[]string{"global", "enabled", "disabled", "json"})
	if err != nil {
		return err
	}
	if len(f.pos) != 0 {
		return fmt.Errorf("лишний аргумент %q\n  %s", f.pos[0], rotationUsage)
	}
	scope, serverID, channel, err := rotationScope(f)
	if err != nil {
		return err
	}
	cl := mustPanel()
	raw, err := cl.Rotation(context.Background(), serverID, channel)
	if err != nil {
		return err
	}
	if !rotationEditing(f) {
		if f.flag("json") {
			printJSON(raw)
			return nil
		}
		v, err := jsjson.Decode(raw)
		if err != nil {
			return fmt.Errorf("разбор ответа ротации: %w", err)
		}
		printPolicyOverview(v, scope, serverID, channel)
		return nil
	}
	v, err := jsjson.Decode(raw)
	if err != nil {
		return fmt.Errorf("разбор ответа ротации: %w", err)
	}
	base := policyBase(v, scope)
	pol, err := rotationPolicyFromFlags(base, f)
	if err != nil {
		return err
	}
	body := rotationPolicyBody(scope, serverID, channel, pol)
	saved, err := cl.PutRotationPolicy(context.Background(), body)
	if err != nil {
		return err
	}
	if f.flag("json") {
		printJSON(saved)
		return nil
	}
	sv, err := jsjson.Decode(saved)
	if err != nil {
		return fmt.Errorf("разбор ответа политики: %w", err)
	}
	fmt.Println()
	fmt.Printf("  %s Политика %s сохранена: %s\n\n", green("✓"), rotationScopeLabel(scope, serverID, channel), policyText(sv))
	return nil
}

func (c *CLI) rotateStart(args []string) error {
	f, err := parseCLIArgs(args, []string{"server"}, []string{"dry-run", "json"})
	if err != nil {
		return err
	}
	if len(f.pos) != 0 {
		return fmt.Errorf("лишний аргумент %q\n  %s", f.pos[0], rotationUsage)
	}
	serverID, err := serverFlag(f)
	if err != nil {
		return err
	}
	raw, err := mustPanel().StartRotation(context.Background(), serverID, f.flag("dry-run"))
	if err != nil {
		return err
	}
	if f.flag("json") {
		printJSON(raw)
		return nil
	}
	v, err := jsjson.Decode(raw)
	if err != nil {
		return fmt.Errorf("разбор ответа запуска: %w", err)
	}
	printRotationStart(v, f.flag("dry-run"))
	return nil
}

func (c *CLI) rotateRuns(args []string) error {
	f, err := parseCLIArgs(args, []string{"server", "policy", "limit"}, []string{"json"})
	if err != nil {
		return err
	}
	if len(f.pos) != 0 {
		return fmt.Errorf("лишний аргумент %q\n  %s", f.pos[0], rotationUsage)
	}
	serverID, err := serverFlag(f)
	if err != nil {
		return err
	}
	limit, err := f.intFlag("limit", 20)
	if err != nil {
		return err
	}
	if limit < 1 || limit > 100 {
		return fmt.Errorf("--limit: от 1 до 100")
	}
	ctx := context.Background()
	cl := mustPanel()
	policyID, err := rotationPolicyID(ctx, cl, f, serverID)
	if err != nil {
		return err
	}
	path := fmt.Sprintf("/ui/rotation/runs?policy_id=%d&limit=%d", policyID, limit)
	var raw json.RawMessage
	if err := cl.Do(ctx, "GET", path, nil, &raw); err != nil {
		return err
	}
	if f.flag("json") {
		printJSON(raw)
		return nil
	}
	v, err := jsjson.Decode(raw)
	if err != nil {
		return fmt.Errorf("разбор списка запусков: %w", err)
	}
	printRotationRuns(v)
	return nil
}

// rotationPolicyID — id для runs: явный --policy или действующая политика сервера.
func rotationPolicyID(ctx context.Context, cl *panelapi.Client, f *cliArgs, serverID int64) (int64, error) {
	if f.has("policy") {
		n, err := f.intFlag("policy", 0)
		if err != nil {
			return 0, err
		}
		if n <= 0 {
			return 0, fmt.Errorf("--policy: нужен id политики больше нуля")
		}
		return n, nil
	}
	raw, err := cl.Rotation(ctx, serverID, "")
	if err != nil {
		return 0, err
	}
	v, err := jsjson.Decode(raw)
	if err != nil {
		return 0, fmt.Errorf("разбор ответа ротации: %w", err)
	}
	if id, ok := get(v, "resolved", "id").(float64); ok && id > 0 {
		return int64(id), nil
	}
	return 0, fmt.Errorf("у сервера %d нет действующей политики — укажите --policy ID", serverID)
}

func (c *CLI) rotateRun(args []string) error {
	f, err := parseCLIArgs(args, nil, []string{"json"})
	if err != nil {
		return err
	}
	id, err := oneID(f, "запуска")
	if err != nil {
		return err
	}
	raw, err := mustPanel().RotationRun(context.Background(), id)
	if err != nil {
		return err
	}
	if f.flag("json") {
		printJSON(raw)
		return nil
	}
	v, err := jsjson.Decode(raw)
	if err != nil {
		return fmt.Errorf("разбор запуска: %w", err)
	}
	printRotationRun(v)
	return nil
}

func (c *CLI) rotateAction(action string, args []string) error {
	f, err := parseCLIArgs(args, nil, []string{"json"})
	if err != nil {
		return err
	}
	id, err := oneID(f, "запуска")
	if err != nil {
		return err
	}
	raw, err := mustPanel().RotationRunAction(context.Background(), id, action)
	if err != nil {
		return err
	}
	if f.flag("json") {
		printJSON(raw)
		return nil
	}
	v, err := jsjson.Decode(raw)
	if err != nil {
		return fmt.Errorf("разбор ответа: %w", err)
	}
	run := get(v, "run")
	if run == nil {
		run = v
	}
	fmt.Printf("\n  %s Запуск #%d: %s\n\n", green("✓"), id, runState(run))
	return nil
}

// oneID — единственный позиционный аргумент-идентификатор.
func oneID(f *cliArgs, what string) (int64, error) {
	if len(f.pos) != 1 {
		return 0, fmt.Errorf("нужен id %s\n  %s", what, rotationUsage)
	}
	n, err := strconv.ParseInt(f.pos[0], 10, 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("id %s: положительное целое число", what)
	}
	return n, nil
}

// ── Политика: область, флаги, тело ──────────────────────────────────────────

// rotationScope — область политики из флагов. --channel требует --server;
// --global несовместим с ними.
func rotationScope(f *cliArgs) (rot.ScopeKind, int64, string, error) {
	if f.flag("global") && (f.has("server") || f.has("channel")) {
		return "", 0, "", fmt.Errorf("--global несовместим с --server и --channel")
	}
	if f.has("channel") {
		if !f.has("server") {
			return "", 0, "", fmt.Errorf("для политики канала нужен --server и --channel")
		}
		serverID, err := serverFlag(f)
		if err != nil {
			return "", 0, "", err
		}
		channel := strings.TrimSpace(f.value("channel"))
		if !reCtrlSlotName.MatchString(channel) || len(channel) > 15 {
			return "", 0, "", fmt.Errorf("--channel: имя канала до 15 символов, буквы, цифры, _ и -")
		}
		return rot.ScopeChannel, serverID, channel, nil
	}
	if f.has("server") {
		serverID, err := serverFlag(f)
		if err != nil {
			return "", 0, "", err
		}
		return rot.ScopeServer, serverID, "", nil
	}
	return rot.ScopeGlobal, 0, "", nil
}

// rotationEditing — задан хотя бы один параметр политики (иначе — только показ).
func rotationEditing(f *cliArgs) bool {
	for _, n := range []string{"preset", "components", "interval-min", "interval-max", "days", "hours", "cohorts", "enabled", "disabled"} {
		if f.has(n) {
			return true
		}
	}
	return false
}

// policyBase — текущая политика области; для новой области — действующая
// (resolved) или значения по умолчанию.
func policyBase(v any, scope rot.ScopeKind) rot.Policy {
	if p := policyFromJSON(get(v, "policies", string(scope))); p.Preset != "" {
		return p
	}
	if p := policyFromJSON(get(v, "resolved")); p.Preset != "" {
		return p
	}
	return rot.DefaultPolicy()
}

// policyFromJSON — политика из ответа панели (rotationPolicyJSON).
func policyFromJSON(v any) rot.Policy {
	p := rot.Policy{}
	if _, ok := v.(jsjson.Object); !ok {
		return p
	}
	p.Enabled, _ = get(v, "enabled").(bool)
	if s, ok := get(v, "preset").(string); ok {
		p.Preset = rot.Preset(s)
	}
	if list, ok := get(v, "components").([]any); ok {
		for _, item := range list {
			if s, ok := item.(string); ok {
				p.Components = append(p.Components, rot.Component(s))
			}
		}
	}
	if n, ok := get(v, "interval_min_hours").(float64); ok && n >= 0 {
		p.IntervalMin = time.Duration(n * float64(time.Hour))
	}
	if n, ok := get(v, "interval_max_hours").(float64); ok && n >= 0 {
		p.IntervalMax = time.Duration(n * float64(time.Hour))
	}
	if list, ok := get(v, "days").([]any); ok {
		for _, item := range list {
			if s, ok := item.(string); ok {
				if d, known := rotationDayByName[s]; known {
					p.Days = append(p.Days, d)
				}
			}
		}
	}
	if list, ok := get(v, "hours").([]any); ok {
		for _, item := range list {
			if n, ok := item.(float64); ok {
				p.Hours = append(p.Hours, int(n))
			}
		}
	}
	if n, ok := get(v, "cohort_total").(float64); ok {
		p.CohortTotal = int(n)
	}
	return p
}

// rotationPolicyFromFlags накладывает флаги на base и валидирует результат.
func rotationPolicyFromFlags(base rot.Policy, f *cliArgs) (rot.Policy, error) {
	p := base
	if f.has("enabled") && f.has("disabled") {
		return p, fmt.Errorf("--enabled и --disabled взаимоисключающие")
	}
	switch {
	case f.has("enabled"):
		p.Enabled = true
	case f.has("disabled"):
		p.Enabled = false
	}
	if f.has("preset") {
		switch preset := rot.Preset(f.value("preset")); preset {
		case rot.PresetSafe, rot.PresetFull, rot.PresetCustom:
			p.Preset = preset
		default:
			return p, fmt.Errorf("--preset: safe, full или custom")
		}
	}
	if f.has("components") {
		comps, err := parseComponentList(f.value("components"))
		if err != nil {
			return p, err
		}
		if p.Preset != rot.PresetCustom {
			return p, fmt.Errorf("--components используется только с --preset custom")
		}
		p.Components = comps
	}
	if f.has("interval-min") {
		d, err := parseHoursDuration("--interval-min", f.value("interval-min"))
		if err != nil {
			return p, err
		}
		p.IntervalMin = d
	}
	if f.has("interval-max") {
		d, err := parseHoursDuration("--interval-max", f.value("interval-max"))
		if err != nil {
			return p, err
		}
		p.IntervalMax = d
	}
	if f.has("days") {
		days, err := parseDayList(f.value("days"))
		if err != nil {
			return p, err
		}
		p.Days = days
	}
	if f.has("hours") {
		hours, err := parseHourList(f.value("hours"))
		if err != nil {
			return p, err
		}
		p.Hours = hours
	}
	if f.has("cohorts") {
		n, err := f.intFlag("cohorts", 0)
		if err != nil {
			return p, err
		}
		if n < 1 {
			return p, fmt.Errorf("--cohorts: целое число больше нуля")
		}
		p.CohortTotal = int(n)
	}
	p = p.WithDefaults()
	if err := rot.ValidatePolicy(p); err != nil {
		return p, fmt.Errorf("политика: %w", err)
	}
	return p, nil
}

// rotationPolicyBody — тело PUT /ui/rotation/policy: полная замена области.
func rotationPolicyBody(scope rot.ScopeKind, serverID int64, channel string, p rot.Policy) jsjson.Object {
	components := make([]any, 0, len(p.ResolvedComponents()))
	for _, c := range p.ResolvedComponents() {
		components = append(components, string(c))
	}
	days := make([]any, 0, len(p.Days))
	for _, d := range p.Days {
		days = append(days, rotationDayName(d))
	}
	hours := make([]any, 0, len(p.Hours))
	for _, h := range p.Hours {
		hours = append(hours, h)
	}
	body := jsjson.Object{
		{Key: "scope", Val: string(scope)},
		{Key: "server_id", Val: serverID},
		{Key: "enabled", Val: p.Enabled},
		{Key: "preset", Val: string(p.Preset)},
		{Key: "components", Val: components},
		{Key: "interval_min_hours", Val: p.IntervalMin.Hours()},
		{Key: "interval_max_hours", Val: p.IntervalMax.Hours()},
		{Key: "days", Val: days},
		{Key: "hours", Val: hours},
		{Key: "cohort_total", Val: p.CohortTotal},
	}
	if scope == rot.ScopeChannel {
		body = append(body, jsjson.KV{Key: "channel", Val: channel})
	}
	return body
}

func parseHoursDuration(flag, raw string) (time.Duration, error) {
	n, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%s: число часов", flag)
	}
	return time.Duration(n * float64(time.Hour)), nil
}

func parseComponentList(raw string) ([]rot.Component, error) {
	items := stringList(raw)
	if len(items) == 0 {
		return nil, fmt.Errorf("--components: нужен список компонентов")
	}
	out := make([]rot.Component, 0, len(items))
	for _, s := range items {
		out = append(out, rot.Component(s))
	}
	return out, nil
}

var rotationDayByName = map[string]time.Weekday{
	"sun": time.Sunday, "sunday": time.Sunday, "вс": time.Sunday,
	"mon": time.Monday, "monday": time.Monday, "пн": time.Monday,
	"tue": time.Tuesday, "tuesday": time.Tuesday, "вт": time.Tuesday,
	"wed": time.Wednesday, "wednesday": time.Wednesday, "ср": time.Wednesday,
	"thu": time.Thursday, "thursday": time.Thursday, "чт": time.Thursday,
	"fri": time.Friday, "friday": time.Friday, "пт": time.Friday,
	"sat": time.Saturday, "saturday": time.Saturday, "сб": time.Saturday,
}

var rotationDayNames = map[time.Weekday]string{
	time.Sunday: "sun", time.Monday: "mon", time.Tuesday: "tue", time.Wednesday: "wed",
	time.Thursday: "thu", time.Friday: "fri", time.Saturday: "sat",
}

func rotationDayName(d time.Weekday) string {
	if s, ok := rotationDayNames[d]; ok {
		return s
	}
	return "?"
}

func parseDayList(raw string) ([]time.Weekday, error) {
	items := stringList(raw)
	out := make([]time.Weekday, 0, len(items))
	for _, s := range items {
		d, ok := rotationDayByName[strings.ToLower(s)]
		if !ok {
			return nil, fmt.Errorf("--days: неизвестный день %q (sun…sat)", s)
		}
		out = append(out, d)
	}
	return out, nil
}

func parseHourList(raw string) ([]int, error) {
	items := stringList(raw)
	out := make([]int, 0, len(items))
	for _, s := range items {
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 || n > 23 {
			return nil, fmt.Errorf("--hours: целые часы 0–23, а не %q", s)
		}
		out = append(out, n)
	}
	return out, nil
}

// ── Вывод ───────────────────────────────────────────────────────────────────

func rotationScopeLabel(scope rot.ScopeKind, serverID int64, channel string) string {
	switch scope {
	case rot.ScopeServer:
		return fmt.Sprintf("сервера %d", serverID)
	case rot.ScopeChannel:
		return fmt.Sprintf("канала %s (сервер %d)", channel, serverID)
	}
	return "глобальная"
}

// policyText — одна строка политики из ответа панели.
func policyText(v any) string {
	if _, ok := v.(jsjson.Object); !ok {
		return dim("не задана")
	}
	state := dim("выкл")
	if on, _ := get(v, "enabled").(bool); on {
		state = green("вкл")
	}
	preset := strOr(get(v, "preset"), "?")
	comps := joinAnyList(get(v, "components"))
	window := policyWindow(get(v, "days"), get(v, "hours"))
	cohort := ""
	if total, ok := get(v, "cohort_total").(float64); ok && total > 0 {
		idx, _ := get(v, "cohort_index").(float64)
		cohort = fmt.Sprintf(" · когорта %d/%d", int(idx), int(total))
	}
	next := " · следующий: —"
	if ts, ok := get(v, "next_at").(float64); ok && ts > 0 {
		next = " · следующий: " + when(int64(ts))
	}
	interval := ""
	if a, ok := get(v, "interval_min_hours").(float64); ok {
		if b, ok2 := get(v, "interval_max_hours").(float64); ok2 {
			interval = fmt.Sprintf(" · %s–%s ч", hoursText(a), hoursText(b))
		}
	}
	return fmt.Sprintf("%s · %s · %s · %s%s%s%s", state, preset, comps, window, interval, cohort, next)
}

func hoursText(h float64) string { return strconv.FormatFloat(h, 'g', -1, 64) }

func joinAnyList(v any) string {
	list, _ := v.([]any)
	out := make([]string, 0, len(list))
	for _, item := range list {
		switch x := item.(type) {
		case string:
			out = append(out, x)
		case float64:
			out = append(out, hoursText(x))
		}
	}
	if len(out) == 0 {
		return "—"
	}
	return strings.Join(out, ",")
}

func policyWindow(days, hours any) string {
	d := joinAnyList(days)
	h := joinAnyList(hours)
	switch {
	case d == "—" && h == "—":
		return "любое время"
	case d == "—":
		return "часы " + h
	case h == "—":
		return "дни " + d
	}
	return d + " " + h
}

func printRotationOverview(v any) {
	server, _ := get(v, "server_id").(float64)
	fmt.Println()
	fmt.Printf("  Ротация · сервер %d · канал %s\n\n", int(server), strOr(get(v, "channel"), "—"))
	for _, scope := range []string{"global", "server", "channel"} {
		fmt.Printf("  %s %s\n", pad(scope, 9), policyText(get(v, "policies", scope)))
	}
	fmt.Printf("\n  %s %s\n", pad("действует", 9), policyText(get(v, "resolved")))
	if ts, ok := get(v, "next_at").(float64); ok && ts > 0 {
		fmt.Printf("  %s %s\n", pad("запуск", 9), when(int64(ts)))
	} else {
		fmt.Printf("  %s %s\n", pad("запуск", 9), dim("не назначен"))
	}
	if run := get(v, "active_run"); run != nil {
		fmt.Printf("  %s #%s %s\n", pad("активный", 9), jsNumber(run, "id"), runState(run))
	}
	fmt.Println()
}

func printPolicyOverview(v any, scope rot.ScopeKind, serverID int64, channel string) {
	fmt.Println()
	fmt.Printf("  Политики ротации · %s\n\n", rotationScopeLabel(scope, serverID, channel))
	for _, s := range []string{"global", "server", "channel"} {
		fmt.Printf("  %s %s\n", pad(s, 9), policyText(get(v, "policies", s)))
	}
	fmt.Println()
}

func printRotationStart(v any, dryRun bool) {
	plan := get(v, "plan")
	fmt.Println()
	if dryRun {
		fmt.Printf("  План%s\n", rotationPlanText(plan))
		if start, _ := get(v, "would_start").(bool); start {
			fmt.Printf("  %s Запуск начнётся\n", green("✓"))
		} else {
			fmt.Printf("  %s Запуск не начнётся\n", yellow("⚠"))
		}
		if list, ok := get(v, "blocked").([]any); ok {
			for _, b := range list {
				fmt.Printf("    · %s: %s\n", strOr(get(b, "component"), "?"), strOr(get(b, "reason"), "причина не указана"))
			}
		}
		fmt.Println()
		return
	}
	run := get(v, "run")
	fmt.Printf("  %s Запуск #%s · %s%s\n", green("✓"), jsNumber(run, "id"), runState(run), rotationPlanText(plan))
	fmt.Println()
}

// rotationPlanText — « · safe · i1,endpoint · когорта 0/3 (2 устройства)».
func rotationPlanText(plan any) string {
	if _, ok := plan.(jsjson.Object); !ok {
		return ""
	}
	preset := strOr(get(plan, "preset"), "?")
	comps := joinAnyList(get(plan, "components"))
	cohort := ""
	if total, ok := get(plan, "cohort", "total").(float64); ok {
		idx, _ := get(plan, "cohort", "index").(float64)
		devices := 0
		if list, ok := get(plan, "cohort", "devices").([]any); ok {
			devices = len(list)
		}
		cohort = fmt.Sprintf(" · когорта %d/%d (%d устр.)", int(idx), int(total), devices)
	}
	return " · " + preset + " · " + comps + cohort
}

func runState(v any) string {
	state := strOr(get(v, "state"), "?")
	if errText := strOr(get(v, "error"), ""); errText != "" {
		state += " (" + errText + ")"
	}
	return state
}

func printRotationRuns(v any) {
	list, _ := get(v, "runs").([]any)
	fmt.Println()
	for _, run := range list {
		fmt.Printf("  #%-5s %s %s %s\n", jsNumber(run, "id"), pad(runState(run), 16),
			pad(strOr(get(run, "slot"), "—"), 8), startedText(run))
	}
	if len(list) == 0 {
		fmt.Println("  " + dim("Запусков нет"))
	}
	fmt.Println()
}

func startedText(v any) string {
	if ts, ok := get(v, "started_at").(float64); ok && ts > 0 {
		return when(int64(ts))
	}
	return dim("не начат")
}

func printRotationRun(v any) {
	run := get(v, "run")
	fmt.Println()
	fmt.Printf("  Запуск #%s · %s · канал %s\n", jsNumber(run, "id"), runState(run), strOr(get(run, "slot"), "—"))
	if result := strOr(get(run, "result"), ""); result != "" {
		fmt.Printf("  %s\n", dim("результат: "+result))
	}
	fmt.Printf("  %s\n", dim("начат: "+startedText(run)))
	if prog, ok := get(v, "progress").(jsjson.Object); ok {
		fmt.Printf("\n  Всего %s · ждут %s · применено %s · подтверждено %s · просрочено %s · ошибок %s\n",
			jsNumber(prog, "total"), jsNumber(prog, "pending"), jsNumber(prog, "applied"),
			jsNumber(prog, "confirmed"), jsNumber(prog, "timeout"), jsNumber(prog, "failed"))
	}
	if list, ok := get(v, "devices").([]any); ok && len(list) > 0 {
		fmt.Println()
		for _, d := range list {
			tail := ""
			if e := strOr(get(d, "last_error"), ""); e != "" {
				tail = " · " + e
			}
			fmt.Printf("  %s %s%s\n", pad(strOr(get(d, "device_id"), "?"), 12), pad(strOr(get(d, "state"), "?"), 12), dim(tail))
		}
	}
	fmt.Println()
}

// jsNumber — число из JSON-объекта строкой; отсутствие — «?».
func jsNumber(v any, keys ...string) string {
	n, ok := get(v, keys...).(float64)
	if !ok {
		return "?"
	}
	if n == float64(int64(n)) {
		return strconv.FormatInt(int64(n), 10)
	}
	return strconv.FormatFloat(n, 'g', -1, 64)
}
