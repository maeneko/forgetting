package ui

// P4c-backend: HTTP-слой политик и истории ротации поверх rotation_jobs.go.
//
// Слой только читает состояние, сохраняет политику и управляет уже существующими
// запусками (pause/resume/skip/abort). Запуска ротации здесь нет: Start выбирает
// когорту и сдвигает next_at, а применение компонентов появится отдельным этапом.
//
// Политика адресуется областью global|server|channel, а не id строки: PUT — это
// полная замена политики области, id и накопленное состояние (cohort_index,
// next_at) сохраняются от прежней записи, иначе правка интервала сбрасывала бы
// цикл когорт. Часы в API — часы, интервалы и время запуска — time.Duration и
// unix внутри; дни недели — короткие sun…sat.

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/maeneko/forgetting/internal/jsjson"
	"github.com/maeneko/forgetting/internal/rotation"
)

// ── JSON-представление ─────────────────────────────────────────────────────

// unixOrNull — время в unix-секундах; нулевое время — null (next_at ещё не назначен).
func unixOrNull(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.Unix()
}

// rotationDaysJSON — дни недели короткими именами; недопустимые значения не выдумываются.
func rotationDaysJSON(days []time.Weekday) []any {
	out := make([]any, 0, len(days))
	for _, d := range days {
		if d >= time.Sunday && d <= time.Saturday {
			out = append(out, weekdayNames[d])
		}
	}
	return out
}

// rotationComponentsJSON — компоненты строками; nil превращается в [] (не null).
func rotationComponentsJSON(components []rotation.Component) []any {
	out := make([]any, 0, len(components))
	for _, c := range components {
		out = append(out, string(c))
	}
	return out
}

// rotationHoursJSON — часы окна; nil — [].
func rotationHoursJSON(hours []int) []any {
	out := make([]any, 0, len(hours))
	for _, h := range hours {
		out = append(out, h)
	}
	return out
}

// rotationPolicyJSON — политика в контракте API. Компоненты — итоговые: у safe/full
// они выводятся из пресета, поэтому в ответе всегда реальный набор.
// rotationInt64JSON — список id релеев; nil превращается в [].
func rotationInt64JSON(ids []int64) []any {
	out := make([]any, 0, len(ids))
	for _, id := range ids {
		out = append(out, id)
	}
	return out
}

func rotationPolicyJSON(p *RotationPolicy) any {
	if p == nil {
		return nil
	}
	q := p.Policy
	return jsjson.Object{
		{Key: "id", Val: p.ID},
		{Key: "scope", Val: string(q.Scope)},
		{Key: "server_id", Val: p.ScopeID},
		{Key: "channel", Val: p.Channel},
		{Key: "enabled", Val: q.Enabled},
		{Key: "preset", Val: string(q.Preset)},
		{Key: "components", Val: rotationComponentsJSON(q.ResolvedComponents())},
		{Key: "relay_ids", Val: rotationInt64JSON(q.RelayIDs)},
		{Key: "interval_min_hours", Val: q.IntervalMin.Hours()},
		{Key: "interval_max_hours", Val: q.IntervalMax.Hours()},
		{Key: "days", Val: rotationDaysJSON(q.Days)},
		{Key: "hours", Val: rotationHoursJSON(q.Hours)},
		{Key: "cohort_total", Val: q.CohortTotal},
		{Key: "cohort_index", Val: q.CohortIndex},
		{Key: "next_at", Val: unixOrNull(q.NextAt)},
	}
}

// rotationRunJSON — запуск в контракте API. Компоненты — те, что выбрал план.
// server_id null — запуск старого образца; notes — честные оговорки канальных операций.
func rotationRunJSON(r *RotationRun) any {
	if r == nil {
		return nil
	}
	var server any
	if r.ServerID != nil {
		server = *r.ServerID
	}
	return jsjson.Object{
		{Key: "id", Val: r.ID},
		{Key: "policy_id", Val: r.PolicyID},
		{Key: "server_id", Val: server},
		{Key: "slot", Val: r.Slot},
		{Key: "target_slot", Val: r.TargetSlot},
		{Key: "state", Val: r.State},
		{Key: "result", Val: r.Result},
		{Key: "components", Val: rotationComponentsJSON(r.Components)},
		{Key: "cohort_index", Val: r.CohortIndex},
		{Key: "started_at", Val: unixOrNull(r.StartedAt)},
		{Key: "finished_at", Val: unixOrNull(r.FinishedAt)},
		{Key: "error", Val: r.Error},
		{Key: "notes", Val: rotationNotesJSON(rotationNotes(r))},
	}
}

// rotationNotesJSON — строки оговорок; nil превращается в [].
func rotationNotesJSON(notes []string) []any {
	out := make([]any, 0, len(notes))
	for _, n := range notes {
		out = append(out, n)
	}
	return out
}

func rotationRunsJSON(runs []*RotationRun) []any {
	out := make([]any, 0, len(runs))
	for _, r := range runs {
		if r != nil {
			out = append(out, rotationRunJSON(r))
		}
	}
	return out
}

// ── GET /ui/rotation ───────────────────────────────────────────────────────

// rotationOverview — действующая политика сервера, политики трёх уровней,
// ближайший запуск, матрица компонентов и последние 20 запусков сервера (всех его
// политик). Временно resolved/next_at строятся только по серверной политике;
// policies.global/channel отдаются для совместимости. Без server — только глобальная
// политика: серверных уровней и запусков нет.
func (a *App) rotationOverview(c *Ctx) bool {
	if a.sub == nil {
		return c.Error(500, "Internal server error")
	}
	query := c.R.URL.Query()
	serverID := int64(0)
	// server=0 — локальный сервер панели, а не «сервера нет»: отличаем по самому
	// параметру, иначе ротация на сервере панели была бы невидима.
	hasServer := false
	if raw := query.Get("server"); raw != "" {
		id, ok := paramID(raw)
		if !ok || id < 0 {
			return c.Error(400, "Неверный id сервера")
		}
		serverID, hasServer = id, true
	}
	channel := query.Get("channel")
	if channel != "" {
		slot, err := normSlot(channel)
		if err != nil {
			return c.Error(400, err.Error())
		}
		channel = slot
	}
	// Канал по умолчанию — активный канал сервера, как у планировщика.
	if channel == "" && hasServer {
		channel = a.sub.activeSlot(serverID)
	}

	var global, server, channelPolicy *RotationPolicy
	var err error
	if hasServer {
		global, server, channelPolicy, err = a.sub.loadPolicies(serverID, channel)
	} else {
		// Без сервера серверных уровней нет: только глобальная политика.
		global, err = a.sub.loadPolicy(string(rotation.ScopeGlobal), 0)
	}
	if err != nil {
		return c.Error(500, "Internal server error")
	}
	var resolved *RotationPolicy
	var runs []*RotationRun
	var active *RotationRun
	var nextAt any
	supported, unsupported := supportedComponents(channel), unsupportedComponents(channel)
	if hasServer {
		// Временно действует только серверная политика: канальная и глобальная
		// остаются в policies для совместимости, но resolved/next_at — серверные.
		resolved = ResolveRotationPolicy(global, server, channelPolicy)
		if runs, err = a.sub.listServerRuns(serverID, 20); err != nil {
			return c.Error(500, "Internal server error")
		}
		if active, err = a.sub.activeRunForServer(serverID); err != nil {
			return c.Error(500, "Internal server error")
		}
		next, err := a.sub.nextRotation(serverID)
		if err != nil {
			return c.Error(500, "Internal server error")
		}
		nextAt = unixOrNull(next)
	}

	return c.JSON(200, jsjson.Object{
		{Key: "server_id", Val: serverID},
		{Key: "channel", Val: channel},
		// Глобальный выключатель: false — ротация выключена целиком, политика при
		// этом остаётся как была.
		{Key: "enabled", Val: a.rotationEnabled()},
		{Key: "resolved", Val: rotationPolicyJSON(resolved)},
		{Key: "policies", Val: jsjson.Object{
			{Key: "global", Val: rotationPolicyJSON(global)},
			{Key: "server", Val: rotationPolicyJSON(server)},
			{Key: "channel", Val: rotationPolicyJSON(channelPolicy)},
		}},
		{Key: "next_at", Val: nextAt},
		{Key: "supported_components", Val: rotationComponentsJSON(supported)},
		{Key: "unsupported_components", Val: rotationComponentsJSON(unsupported)},
		{Key: "active_run", Val: rotationRunJSON(active)},
		{Key: "runs", Val: rotationRunsJSON(runs)},
	})
}

// ── PUT /ui/rotation/policy ────────────────────────────────────────────────

// rotationHoursField — интервал в часах из тела. Отсутствие — 0 (значения по
// умолчанию подставит rotation.Policy), не число или минус — ошибка.
func rotationHoursDuration(b jsjson.Object, key string) (time.Duration, error) {
	v, ok := b.Get(key)
	if !ok || v == nil {
		return 0, nil
	}
	f, isNum := v.(float64)
	if !isNum {
		return 0, fmt.Errorf("%s: нужно число часов", key)
	}
	if f < 0 {
		return 0, fmt.Errorf("%s: отрицательное значение", key)
	}
	return time.Duration(f * float64(time.Hour)), nil
}

// rotationIntField — целое поле тела; given=false, если поля нет.
func rotationIntField(b jsjson.Object, key string) (n int, given bool, err error) {
	v, ok := b.Get(key)
	if !ok || v == nil {
		return 0, false, nil
	}
	f, isNum := v.(float64)
	if !isNum || f != float64(int64(f)) {
		return 0, true, fmt.Errorf("%s: нужно целое число", key)
	}
	return int(f), true, nil
}

// rotationDaysField — дни недели короткими именами (плюс синонимы weekdayByName).
func rotationDaysField(b jsjson.Object) ([]time.Weekday, error) {
	v, ok := b.Get("days")
	if !ok || v == nil {
		return nil, nil
	}
	list, isArr := v.([]any)
	if !isArr {
		return nil, fmt.Errorf("days: нужен массив дней")
	}
	days := make([]time.Weekday, 0, len(list))
	for _, item := range list {
		name, isStr := item.(string)
		if !isStr {
			return nil, fmt.Errorf("days: нужны короткие имена sun…sat")
		}
		d, known := weekdayByName[name]
		if !known {
			return nil, fmt.Errorf("days: неизвестный день %q", name)
		}
		days = append(days, d)
	}
	return days, nil
}

// rotationHoursListField — часы окна, 0…23 (диапазон проверяет ValidatePolicy).
func rotationHoursListField(b jsjson.Object) ([]int, error) {
	v, ok := b.Get("hours")
	if !ok || v == nil {
		return nil, nil
	}
	list, isArr := v.([]any)
	if !isArr {
		return nil, fmt.Errorf("hours: нужен массив часов")
	}
	hours := make([]int, 0, len(list))
	for _, item := range list {
		f, isNum := item.(float64)
		if !isNum || f != float64(int64(f)) {
			return nil, fmt.Errorf("hours: нужны целые часы 0–23")
		}
		hours = append(hours, int(f))
	}
	return hours, nil
}

// rotationComponentsField — компоненты custom-политики строками.
func rotationComponentsField(b jsjson.Object) ([]rotation.Component, error) {
	v, ok := b.Get("components")
	if !ok || v == nil {
		return nil, nil
	}
	list, isArr := v.([]any)
	if !isArr {
		return nil, fmt.Errorf("components: нужен массив компонентов")
	}
	components := make([]rotation.Component, 0, len(list))
	for _, item := range list {
		name, isStr := item.(string)
		if !isStr || name == "" {
			return nil, fmt.Errorf("components: нужны имена компонентов")
		}
		components = append(components, rotation.Component(name))
	}
	return components, nil
}

// rotationRelayIDsField — выбранные целевые релеи (id строк nodes); пусто — любой.
func rotationRelayIDsField(b jsjson.Object) ([]int64, error) {
	v, ok := b.Get("relay_ids")
	if !ok || v == nil {
		return nil, nil
	}
	list, isArr := v.([]any)
	if !isArr {
		return nil, fmt.Errorf("relay_ids: нужен массив id релеев")
	}
	ids := make([]int64, 0, len(list))
	for _, item := range list {
		f, isNum := item.(float64)
		if !isNum || f != float64(int64(f)) {
			return nil, fmt.Errorf("relay_ids: нужны целые id релеев")
		}
		ids = append(ids, int64(f))
	}
	return ids, nil
}

// rotationPolicyPut — сохранить политику области. Для global server_id
// игнорируется, для server нужен сервер, для channel — сервер и канал.
// Ответ — сохранённая политика; невалидная политика — 400 с текстом
// rotation.ValidatePolicy.
func (a *App) rotationPolicyPut(c *Ctx) bool {
	if a.sub == nil {
		return c.Error(500, "Internal server error")
	}
	b := c.Obj()

	scopeRaw, isStr := b.Get2("scope").(string)
	scope := rotation.ScopeKind(scopeRaw)
	if !isStr || !scope.Valid() {
		return c.Error(400, "scope: global, server или channel")
	}

	serverRaw, given, err := rotationIntField(b, "server_id")
	if err != nil {
		return c.Error(400, err.Error())
	}
	serverID := int64(serverRaw)
	// Локальный сервер панели — id 0, поэтому допустим и ноль; важно лишь, что поле
	// передано явно. Для global server_id не имеет смысла и игнорируется.
	if scope == rotation.ScopeGlobal {
		serverID = 0
	} else if !given || serverID < 0 {
		return c.Error(400, "server_id: нужен сервер")
	}

	channel := ""
	if scope == rotation.ScopeChannel {
		raw, _ := b.Get2("channel").(string)
		if raw == "" {
			return c.Error(400, "channel: нужен канал")
		}
		slot, err := normSlot(raw)
		if err != nil {
			return c.Error(400, err.Error())
		}
		channel = slot
	}

	enabled := true
	if v, ok := b.Get("enabled"); ok && v != nil {
		flag, isBool := v.(bool)
		if !isBool {
			return c.Error(400, "enabled: true или false")
		}
		enabled = flag
	}

	presetRaw, isStr := b.Get2("preset").(string)
	if !isStr || presetRaw == "" {
		return c.Error(400, "preset: safe, full или custom")
	}
	preset := rotation.Preset(presetRaw)

	components, err := rotationComponentsField(b)
	if err != nil {
		return c.Error(400, err.Error())
	}
	relayIDs, err := rotationRelayIDsField(b)
	if err != nil {
		return c.Error(400, err.Error())
	}
	days, err := rotationDaysField(b)
	if err != nil {
		return c.Error(400, err.Error())
	}
	hours, err := rotationHoursListField(b)
	if err != nil {
		return c.Error(400, err.Error())
	}
	intervalMin, err := rotationHoursDuration(b, "interval_min_hours")
	if err != nil {
		return c.Error(400, err.Error())
	}
	intervalMax, err := rotationHoursDuration(b, "interval_max_hours")
	if err != nil {
		return c.Error(400, err.Error())
	}
	cohortTotal, _, err := rotationIntField(b, "cohort_total")
	if err != nil {
		return c.Error(400, err.Error())
	}

	// Накопленное состояние области не теряется при правке политики: иначе
	// сохранение интервала сбрасывало бы очередь когорт и назначенный запуск.
	p := &RotationPolicy{ScopeID: serverID, Channel: channel, Policy: rotation.Policy{
		Scope:       scope,
		Enabled:     enabled,
		Preset:      preset,
		Components:  components,
		RelayIDs:    relayIDs,
		IntervalMin: intervalMin,
		IntervalMax: intervalMax,
		Days:        days,
		Hours:       hours,
		CohortTotal: cohortTotal,
	}}
	if err := a.carryRotationState(p); err != nil {
		return c.Error(500, "Internal server error")
	}

	if err := rotation.ValidatePolicy(p.Policy); err != nil {
		return c.Error(400, err.Error())
	}
	if err := a.sub.savePolicy(p); err != nil {
		return c.Error(500, "Internal server error")
	}
	return c.JSON(200, rotationPolicyJSON(p))
}

// carryRotationState переносит в новую политику то, что не задаётся телом:
// cohort_index и next_at прежней записи той же области. Если прежний индекс не
// влезает в новый размер когорты, цикл начинается заново с нуля.
func (a *App) carryRotationState(p *RotationPolicy) error {
	probe := &RotationPolicy{ScopeID: p.ScopeID, Channel: p.Channel, Policy: rotation.Policy{Scope: p.Policy.Scope}}
	scopeKind, scopeID, err := scopeFor(probe)
	if err != nil {
		return err
	}
	existing, err := a.sub.loadPolicy(scopeKind, scopeID)
	if err != nil {
		return err
	}
	if existing == nil {
		return nil
	}
	p.Policy.NextAt = existing.Policy.NextAt
	p.Policy.CohortIndex = existing.Policy.CohortIndex
	// safe теперь меняет I1 на всём канале: старый индекс волны не переносим.
	if p.Policy.Preset == rotation.PresetSafe {
		p.Policy.CohortIndex = 0
	}
	if p.Policy.CohortTotal > 0 && p.Policy.CohortIndex >= p.Policy.CohortTotal {
		p.Policy.CohortIndex = 0
	}
	return nil
}

// ── GET /ui/rotation/runs ──────────────────────────────────────────────────

// rotationRunsList — история политики: limit 1…100, по умолчанию 20, новые сверху.
func (a *App) rotationRunsList(c *Ctx) bool {
	if a.sub == nil {
		return c.Error(500, "Internal server error")
	}
	query := c.R.URL.Query()
	raw := query.Get("policy_id")
	if raw == "" {
		return c.Error(400, "policy_id обязателен")
	}
	policyID, ok := paramID(raw)
	if !ok || policyID <= 0 {
		return c.Error(400, "Неверный policy_id")
	}
	limit := 20
	if raw := query.Get("limit"); raw != "" {
		n, ok := paramID(raw)
		if !ok || n < 1 || n > 100 {
			return c.Error(400, "limit: от 1 до 100")
		}
		limit = int(n)
	}
	runs, err := a.sub.listRuns(policyID, limit)
	if err != nil {
		return c.Error(500, "Internal server error")
	}
	return c.JSON(200, jsjson.Object{{Key: "runs", Val: rotationRunsJSON(runs)}})
}

// ── POST /ui/rotation/start ────────────────────────────────────────────────

// rotationPlanJSON — план запуска в контракте API: пресет, компоненты, когорта и
// поддержка компонентов на канале.
func rotationPlanJSON(p *RotationPreview) any {
	if p == nil {
		return nil
	}
	devices := make([]any, 0, len(p.Plan.Cohort.Devices))
	for _, id := range p.Plan.Cohort.Devices {
		devices = append(devices, id)
	}
	return jsjson.Object{
		{Key: "preset", Val: string(p.Plan.Preset)},
		{Key: "target_slot", Val: p.TargetSlot},
		{Key: "components", Val: rotationComponentsJSON(p.Plan.Components)},
		{Key: "cohort", Val: jsjson.Object{
			{Key: "index", Val: p.Plan.Cohort.Index},
			{Key: "total", Val: p.Plan.Cohort.Total},
			{Key: "devices", Val: devices},
		}},
		{Key: "supported", Val: rotationComponentsJSON(p.Supported)},
		{Key: "unsupported", Val: rotationComponentsJSON(p.Unsupported)},
	}
}

// rotationBlockedJSON — причины отказа в формате API.
func rotationBlockedJSON(blocks []RotationBlock) []any {
	out := make([]any, 0, len(blocks))
	for _, b := range blocks {
		out = append(out, jsjson.Object{
			{Key: "component", Val: string(b.Component)},
			{Key: "reason", Val: b.Reason},
		})
	}
	return out
}

// rotationStartError — отказ Start в HTTP-код. Конфликты (политика, занятость,
// неподдерживаемый компонент) — 409; всё остальное — 500.
func (a *App) rotationStartError(c *Ctx, err error) bool {
	var active *RotationRunActiveError
	var unsupported *UnsupportedComponentsError
	switch {
	case errors.Is(err, ErrNoRotationPolicy):
		return c.Error(409, "Нет включённой политики ротации для этого сервера")
	case errors.Is(err, ErrGlobalRotationPolicy):
		return c.Error(409, err.Error())
	case errors.As(err, &active):
		body := jsjson.Object{{Key: "error", Val: ErrRotationRunActive.Error()}}
		if active.Run != nil {
			body = append(body, jsjson.KV{Key: "run_id", Val: active.Run.ID})
		}
		return c.JSON(409, body)
	case errors.Is(err, ErrRotationRunActive):
		// Гонка: индекс отклонил вставку раньше, чем удалось прочитать активный запуск.
		return c.Error(409, ErrRotationRunActive.Error())
	case errors.As(err, &unsupported):
		return c.JSON(409, jsjson.Object{
			{Key: "error", Val: unsupported.Error()},
			{Key: "unsupported_components", Val: rotationComponentsJSON(unsupported.Components)},
		})
	case errors.Is(err, ErrRotationServerOffline):
		return c.Error(409, "Сервер не в сети")
	case errors.Is(err, rotation.ErrMigrationActive):
		return c.Error(409, "Идёт перенос SEN")
	case errors.Is(err, rotation.ErrStructuralCycleActive):
		return c.Error(409, "Идёт структурный цикл ротации")
	case errors.Is(err, rotation.ErrReserveNotReady):
		return c.Error(409, "Резервный канал не готов")
	case errors.Is(err, errRotationPermanent):
		// Подготовка резерва упёрлась в ограничение ctrl (занят порт/подсеть, пиры в
		// канале): запуск не создан, повторять бессмысленно.
		return c.Error(409, strings.TrimPrefix(err.Error(), "rotation: применить нельзя: "))
	case errors.Is(err, errRotationTransient):
		// Сервер не ответил — запуск не создан, можно повторить позже.
		return c.Error(502, "Сервер не ответил при подготовке резервного канала")
	default:
		return c.Error(500, "Internal server error")
	}
}

// rotationStart — POST /ui/rotation/start {"server_id":N,"dry_run":bool}. Dry-run не
// создаёт запуск и не двигает cohort_index/next_at; ответ описывает, что было бы.
func (a *App) rotationStart(c *Ctx) bool {
	if a.sub == nil {
		return c.Error(500, "Internal server error")
	}
	// Выключено целиком — и dry-run, и реальный запуск: запуск не создаётся.
	if !a.rotationEnabled() {
		return c.Error(409, rotationDisabledMessage)
	}
	b := c.Obj()
	raw, given, err := rotationIntField(b, "server_id")
	if err != nil {
		return c.Error(400, err.Error())
	}
	// server_id обязателен: 0 — локальный сервер панели, а не «сервер не выбран».
	if !given || raw < 0 {
		return c.Error(400, "server_id: нужен сервер")
	}
	serverID := int64(raw)
	if a.nodes == nil || !a.nodes.Exists(int(serverID)) {
		return c.Error(404, "Сервер не найден")
	}
	dryRun := false
	if v, ok := b.Get("dry_run"); ok && v != nil {
		flag, isBool := v.(bool)
		if !isBool {
			return c.Error(400, "dry_run: true или false")
		}
		dryRun = flag
	}

	sc := NewRotationScheduler(a.sub)
	if dryRun {
		preview, err := sc.Preview(nowFn(), serverID)
		if err != nil {
			return a.rotationStartError(c, err)
		}
		return c.JSON(200, jsjson.Object{
			{Key: "plan", Val: rotationPlanJSON(preview)},
			{Key: "would_start", Val: preview.WouldStart()},
			{Key: "blocked", Val: rotationBlockedJSON(preview.Blocked)},
		})
	}
	preview, run, err := sc.StartContext(c.R.Context(), nowFn(), serverID)
	if err != nil {
		return a.rotationStartError(c, err)
	}
	if run == nil {
		return c.Error(500, "Internal server error")
	}
	a.launchRotationWorker(run.ID)
	return c.JSON(202, jsjson.Object{
		{Key: "ok", Val: true},
		{Key: "run", Val: rotationRunJSON(run)},
		{Key: "plan", Val: rotationPlanJSON(preview)},
	})
}

// ── GET /ui/rotation/runs/:id ──────────────────────────────────────────────

// rotationRunDeviceJSON — состояние устройства запуска.
func rotationRunDeviceJSON(d *RotationRunDevice) any {
	if d == nil {
		return nil
	}
	return jsjson.Object{
		{Key: "device_id", Val: d.DeviceID},
		{Key: "state", Val: d.State},
		{Key: "applied_at", Val: unixOrNull(d.AppliedAt)},
		{Key: "confirmed_at", Val: unixOrNull(d.ConfirmedAt)},
		{Key: "last_error", Val: d.LastError},
	}
}

// rotationRunDetail — прогресс запуска по устройствам: что уже подтвердилось, что
// ждёт handshake, что просрочено к дедлайну.
func (a *App) rotationRunDetail(c *Ctx) bool {
	if a.sub == nil {
		return c.Error(500, "Internal server error")
	}
	id, ok := paramID(c.Params["id"])
	if !ok || id <= 0 {
		return c.Error(400, "Неверный id запуска")
	}
	run, err := a.sub.runByID(id)
	if err != nil {
		if errors.Is(err, ErrRotationRunNotFound) {
			return c.Error(404, "Запуск не найден")
		}
		return c.Error(500, "Internal server error")
	}
	devices, err := a.sub.runDevices(id)
	if err != nil {
		return c.Error(500, "Internal server error")
	}
	list := make([]any, 0, len(devices))
	counts := map[string]int{runDevicePending: 0, runDeviceApplied: 0, runDeviceConfirmed: 0, runDeviceTimeout: 0, runDeviceFailed: 0}
	for _, d := range devices {
		counts[d.State]++
		list = append(list, rotationRunDeviceJSON(d))
	}
	return c.JSON(200, jsjson.Object{
		{Key: "run", Val: rotationRunJSON(run)},
		{Key: "devices", Val: list},
		{Key: "progress", Val: jsjson.Object{
			{Key: "total", Val: len(devices)},
			{Key: "pending", Val: counts[runDevicePending]},
			{Key: "applied", Val: counts[runDeviceApplied]},
			{Key: "confirmed", Val: counts[runDeviceConfirmed]},
			{Key: "timeout", Val: counts[runDeviceTimeout]},
			{Key: "failed", Val: counts[runDeviceFailed]},
		}},
	})
}

// ── POST /ui/rotation/runs/:id/rollback ───────────────────────────────────

// rotationRollback — явный возврат с резервного канала после структурного
// переключения. 202 — откатили, 409 — переключения нет (не structural/ещё не switch/
// уже откатили), 404 — запуска нет. Автоматически отката не бывает: abort оставляет
// target активным.
func (a *App) rotationRollback(c *Ctx) bool {
	if a.sub == nil {
		return c.Error(500, "Internal server error")
	}
	id, ok := paramID(c.Params["id"])
	if !ok || id <= 0 {
		return c.Error(400, "Неверный id запуска")
	}
	// Проход не должен применять компоненты параллельно с обратным переключением.
	a.cancelRotationWorker(id)
	run, err := NewRotationScheduler(a.sub).Rollback(id)
	switch {
	case err == nil:
	case errors.Is(err, ErrRotationRunNotFound):
		return c.Error(404, "Запуск не найден")
	case errors.Is(err, ErrRotationNoSwitch):
		return c.Error(409, "Переключения на резервный канал нет")
	default:
		return c.Error(500, "Internal server error")
	}
	return c.JSON(202, jsjson.Object{
		{Key: "ok", Val: true},
		{Key: "run", Val: rotationRunJSON(run)},
	})
}

// ── POST /ui/rotation/runs/:id/{pause,resume,skip,abort} ──────────────────

// rotationRunAction — управление существующим запуском через планировщик без
// Applier: компоненты не применяются, меняется только состояние. 404 — запуска
// нет, 409 — переход недопустим (например, resume уже идущего).
func (a *App) rotationRunAction(action string) handler {
	return func(c *Ctx) bool {
		if a.sub == nil {
			return c.Error(500, "Internal server error")
		}
		id, ok := paramID(c.Params["id"])
		if !ok || id <= 0 {
			return c.Error(400, "Неверный id запуска")
		}
		scheduler := NewRotationScheduler(a.sub)
		var err error
		switch action {
		case "pause":
			// Сначала фиксируем паузу в БД, затем отменяем проход: worker проверяет
			// состояние запуска перед каждым применением и не продолжит после паузы.
			err = scheduler.Pause(id)
			if err == nil {
				a.cancelRotationWorker(id)
			}
		case "resume":
			err = scheduler.Resume(id)
			if err == nil {
				a.launchRotationWorker(id)
			}
		case "skip":
			err = scheduler.Skip(id)
			if err == nil {
				a.cancelRotationWorker(id)
			}
		case "abort":
			err = scheduler.Abort(id)
			if err == nil {
				a.cancelRotationWorker(id)
			}
		default:
			return c.Error(500, "Internal server error")
		}
		switch {
		case err == nil:
		case errors.Is(err, ErrRotationRunNotFound):
			return c.Error(404, "Запуск не найден")
		case errors.Is(err, rotation.ErrInvalidTransition):
			return c.Error(409, err.Error())
		default:
			return c.Error(500, "Internal server error")
		}
		run, err := a.sub.runByID(id)
		if err != nil {
			if errors.Is(err, ErrRotationRunNotFound) {
				return c.Error(404, "Запуск не найден")
			}
			return c.Error(500, "Internal server error")
		}
		return c.JSON(200, jsjson.Object{
			{Key: "ok", Val: true},
			{Key: "run", Val: rotationRunJSON(run)},
		})
	}
}
