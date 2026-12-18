package ui

// P4b: хранение политик ротации и планировщик запусков поверх internal/rotation.
//
// Слой ничего не применяет сам: Start выбирает когорту и пишет запуск, а реальные
// действия выполняет Applier в вызывающем слое. HTTP/UI появятся отдельно и будут
// звать эти функции.
//
// Область политики в схеме P2 — пара rotation_policy.scope_kind/scope_id. Канал
// хранится в scope_kind как "channel:<slot>", а scope_id остаётся id сервера:
// отдельной колонки для имени канала в схеме нет, а UNIQUE(scope_kind, scope_id)
// так позволяет держать политику на каждый канал отдельно.
//
// rotation_runs тоже не имеет колонки состояния. Пока запуск активен, в result
// лежит queued/running/paused; после завершения — ok/partial/failed, как в P2.
// Для структурного запуска server_state.cycle_id хранит "rotation-run:<id>": это
// маркер «на сервере уже идёт структурный цикл», переживающий перезапуск панели.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/maeneko/forgetting/internal/rotation"
)

const channelScopePrefix = "channel:"

var (
	// ErrNoRotationPolicy — для сервера нет включённой политики.
	ErrNoRotationPolicy = errors.New("rotation: политика не найдена")
	// ErrRotationRunActive — по этой политике уже идёт запуск.
	ErrRotationRunActive = errors.New("rotation: запуск уже идёт")
	// ErrRotationRunNotFound — запуска с таким id нет.
	ErrRotationRunNotFound = errors.New("rotation: запуск не найден")
	// ErrRotationNoSwitch — откатывать нечего: запуск не структурный или переключения
	// на резервный канал ещё/уже нет.
	ErrRotationNoSwitch = errors.New("rotation: переключения на резервный канал нет")
)

// Состояния запуска в хранилище. Пока запуск не завершён, они лежат в result;
// терминальные done/failed выводятся из ok/partial/failed.
const (
	rotationRunQueued  = string(rotation.RunQueued)
	rotationRunRunning = string(rotation.RunRunning)
	rotationRunPaused  = string(rotation.RunPaused)
	rotationRunSkipped = string(rotation.RunSkipped)
	rotationRunAborted = string(rotation.RunAborted)
	rotationRunDone    = string(rotation.RunDone)
	rotationRunFailed  = runFailed
)

// RotationPolicy — политика вместе с местом хранения. rotation.Policy не знает
// про канал и id строки, поэтому они лежат рядом.
type RotationPolicy struct {
	ID      int64
	ScopeID int64  // id сервера для server/channel; 0 для global
	Channel string // slot для channel
	Policy  rotation.Policy
}

// RotationRun — запись history. State — queued|running|paused|skipped|aborted|
// done|failed; Result — ok|partial|failed для завершённых (пусто для активных).
// ServerID nil — запуск старого образца или глобальная политика (шаблон).
// TargetSlot — канал, на который переключается структурный запуск (v8); пусто —
// запуск не структурный.
type RotationRun struct {
	ID          int64
	PolicyID    int64
	ServerID    *int64
	Slot        string
	TargetSlot  string
	State       string
	Result      string
	Components  []rotation.Component
	CohortIndex int
	StartedAt   time.Time
	FinishedAt  time.Time
	Error       string
}

// Состояния устройства в запуске. pending — ещё не применяли; applied — применено,
// ждём handshake; confirmed — клиент подтвердил; timeout — применено, но к дедлайну
// 24 ч handshake не появился; failed — ошибка применения.
const (
	runDevicePending   = "pending"
	runDeviceApplied   = "applied"
	runDeviceConfirmed = "confirmed"
	runDeviceTimeout   = "timeout"
	runDeviceFailed    = "failed"
)

// rotationConfirmDeadline — сколько устройство может оставаться applied. После него
// запуск завершается partial: ключ уже сменён, но подтверждения нет.
const rotationConfirmDeadline = 24 * time.Hour

// RotationRunDevice — состояние одного устройства в запуске.
type RotationRunDevice struct {
	RunID       int64
	DeviceID    int64
	State       string
	AppliedAt   time.Time
	ConfirmedAt time.Time
	LastError   string
}

// rotationRunDeviceFromRow — строка БД → устройство запуска.
func rotationRunDeviceFromRow(scan func(...any) error) (*RotationRunDevice, error) {
	var d RotationRunDevice
	var applied, confirmed sql.NullInt64
	var lastErr sql.NullString
	if err := scan(&d.RunID, &d.DeviceID, &d.State, &applied, &confirmed, &lastErr); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	if applied.Valid {
		d.AppliedAt = time.Unix(applied.Int64, 0)
	}
	if confirmed.Valid {
		d.ConfirmedAt = time.Unix(confirmed.Int64, 0)
	}
	if lastErr.Valid {
		d.LastError = lastErr.String
	}
	return &d, nil
}

// RotationDue — пора запускать ротацию сервера на канале.
type RotationDue struct {
	ServerID int64
	Channel  string
	PolicyID int64
	NextAt   time.Time
	CatchUp  bool
}

// ── Политики ────────────────────────────────────────────────────────────────

// splitScope разбирает scope_kind из БД: global, server или channel:<slot>.
func splitScope(kind string) (rotation.ScopeKind, string, error) {
	switch {
	case kind == string(rotation.ScopeGlobal):
		return rotation.ScopeGlobal, "", nil
	case kind == string(rotation.ScopeServer):
		return rotation.ScopeServer, "", nil
	case strings.HasPrefix(kind, channelScopePrefix):
		slot := strings.TrimPrefix(kind, channelScopePrefix)
		if slot == "" {
			return "", "", fmt.Errorf("rotation_policy: пустой канал в %q", kind)
		}
		return rotation.ScopeChannel, slot, nil
	default:
		return "", "", fmt.Errorf("rotation_policy: неизвестная область %q", kind)
	}
}

// scopeFor — обратное преобразование: область и id строки в БД.
func scopeFor(p *RotationPolicy) (string, int64, error) {
	switch p.Policy.Scope {
	case "", rotation.ScopeGlobal:
		return string(rotation.ScopeGlobal), 0, nil
	case rotation.ScopeServer:
		if p.ScopeID < 0 {
			return "", 0, fmt.Errorf("rotation_policy: сервер не задан")
		}
		return string(rotation.ScopeServer), p.ScopeID, nil
	case rotation.ScopeChannel:
		if p.ScopeID < 0 {
			return "", 0, fmt.Errorf("rotation_policy: сервер не задан")
		}
		if p.Channel == "" {
			return "", 0, fmt.Errorf("rotation_policy: канал не задан")
		}
		slot, err := normSlot(p.Channel)
		if err != nil {
			return "", 0, err
		}
		return channelScopePrefix + slot, p.ScopeID, nil
	default:
		return "", 0, fmt.Errorf("%w: %q", rotation.ErrInvalidScope, p.Policy.Scope)
	}
}

// inferPreset восстанавливает пресет по сохранённому списку компонентов. Пустой
// список — значение по умолчанию схемы P2 ('[]'), трактуем как safe.
func inferPreset(components []rotation.Component) rotation.Preset {
	if len(components) == 0 {
		return rotation.PresetSafe
	}
	if safe, _ := rotation.ComponentsForPreset(rotation.PresetSafe); slices.Equal(components, safe) {
		return rotation.PresetSafe
	}
	if full, _ := rotation.ComponentsForPreset(rotation.PresetFull); slices.Equal(components, full) {
		return rotation.PresetFull
	}
	return rotation.PresetCustom
}

func encodeComponents(components []rotation.Component) (string, error) {
	if components == nil {
		components = []rotation.Component{}
	}
	raw, err := json.Marshal(components)
	if err != nil {
		return "", fmt.Errorf("rotation_policy: components: %w", err)
	}
	return string(raw), nil
}

func decodeComponents(raw string) ([]rotation.Component, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "null" {
		return nil, nil
	}
	var components []rotation.Component
	if err := json.Unmarshal([]byte(raw), &components); err != nil {
		return nil, fmt.Errorf("rotation_policy: components не JSON: %w", err)
	}
	return components, nil
}

func encodeRelayIDs(ids []int64) (string, error) {
	if ids == nil {
		ids = []int64{}
	}
	raw, err := json.Marshal(ids)
	if err != nil {
		return "", fmt.Errorf("rotation_policy: relay_ids: %w", err)
	}
	return string(raw), nil
}

func decodeRelayIDs(raw string) ([]int64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "null" {
		return nil, nil
	}
	var ids []int64
	if err := json.Unmarshal([]byte(raw), &ids); err != nil {
		return nil, fmt.Errorf("rotation_policy: relay_ids не JSON: %w", err)
	}
	return ids, nil
}

// rotationPolicyFromRow — строка БД → политика. Значения по умолчанию
// (интервал, размер когорты) не подставляются: это делает rotation.Policy.
func rotationPolicyFromRow(r *rotationPolicyRow) (*RotationPolicy, error) {
	if r == nil {
		return nil, nil
	}
	scope, channel, err := splitScope(r.ScopeKind)
	if err != nil {
		return nil, err
	}
	components, err := decodeComponents(r.Components)
	if err != nil {
		return nil, err
	}
	relayIDs, err := decodeRelayIDs(r.RelayIDs)
	if err != nil {
		return nil, fmt.Errorf("rotation_policy #%d: %w", r.ID, err)
	}
	days, hours, err := parseWindow(r.Window)
	if err != nil {
		return nil, fmt.Errorf("rotation_policy #%d: %w", r.ID, err)
	}
	nextAt := time.Time{}
	if r.NextAt.Valid {
		nextAt = time.Unix(r.NextAt.Int64, 0)
	}
	p := rotation.Policy{
		Scope:       scope,
		Enabled:     r.Enabled,
		Preset:      inferPreset(components),
		Components:  components,
		RelayIDs:    relayIDs,
		IntervalMin: durationFromSeconds(r.IntervalMin),
		IntervalMax: durationFromSeconds(r.IntervalMax),
		Days:        days,
		Hours:       hours,
		CohortTotal: int(r.CohortTotal),
		CohortIndex: int(r.CohortIndex),
		NextAt:      nextAt,
	}
	scopeID := int64(0)
	if scope != rotation.ScopeGlobal {
		scopeID = r.ScopeID
	}
	return &RotationPolicy{ID: r.ID, ScopeID: scopeID, Channel: channel, Policy: p}, nil
}

func durationFromSeconds(n int64) time.Duration {
	if n <= 0 {
		return 0
	}
	return time.Duration(n) * time.Second
}

func mustJSON(components []rotation.Component) string {
	raw, err := encodeComponents(components)
	if err != nil {
		return "[]"
	}
	return raw
}

// savePolicy создаёт или обновляет политику области. Перед записью политика
// проверяется целиком; интервал хранится в секундах, окно — канонической
// строкой (см. formatWindow).
func (s *Sub) savePolicy(p *RotationPolicy) error {
	if p == nil {
		return errors.New("rotation_policy: nil")
	}
	q := p.Policy
	if q.Scope == "" {
		q.Scope = rotation.ScopeGlobal
	}
	q = q.WithDefaults()
	if err := rotation.ValidatePolicy(q); err != nil {
		return err
	}
	scopeKind, scopeID, err := scopeFor(p)
	if err != nil {
		return err
	}
	components := q.ResolvedComponents()
	q.Components = components
	relayIDs, err := encodeRelayIDs(q.RelayIDs)
	if err != nil {
		return err
	}

	nextAt := sql.NullInt64{}
	if !q.NextAt.IsZero() {
		nextAt = sql.NullInt64{Int64: q.NextAt.Unix(), Valid: true}
	}
	row := &rotationPolicyRow{
		ID:          p.ID,
		ScopeKind:   scopeKind,
		ScopeID:     scopeID,
		Components:  mustJSON(components),
		RelayIDs:    relayIDs,
		IntervalMin: int64(q.IntervalMin / time.Second),
		IntervalMax: int64(q.IntervalMax / time.Second),
		Window:      formatWindow(q),
		CohortTotal: int64(q.CohortTotal),
		CohortIndex: int64(q.CohortIndex),
		Enabled:     q.Enabled,
		NextAt:      nextAt,
	}
	if err := s.saveRotationPolicy(row); err != nil {
		return err
	}
	p.ID = row.ID
	p.ScopeID = scopeID
	p.Channel = ""
	if q.Scope == rotation.ScopeChannel {
		_, channel, _ := splitScope(scopeKind)
		p.Channel = channel
	}
	p.Policy = q
	return nil
}

// loadPolicies — три уровня для сервера и канала. Отсутствующая политика — nil,
// ошибка только у испорченной строки. Локальный сервер панели — id 0, поэтому
// серверный контекст начинается с 0; вызывающему без сервера нужен loadPolicy.
//
// Временно, до реализации канального и глобального уровней, эти политики только
// читаются для API/UI и в выборе действующей политики не участвуют: см.
// resolvePolicy. Функция сохранена как задел на будущее.
func (s *Sub) loadPolicies(serverID int64, channel string) (global, server, channelPolicy *RotationPolicy, err error) {
	if global, err = s.loadPolicy(string(rotation.ScopeGlobal), 0); err != nil {
		return nil, nil, nil, err
	}
	if serverID >= 0 {
		if server, err = s.loadPolicy(string(rotation.ScopeServer), serverID); err != nil {
			return nil, nil, nil, err
		}
	}
	if serverID >= 0 && channel != "" {
		slot, err := normSlot(channel)
		if err != nil {
			return nil, nil, nil, err
		}
		if channelPolicy, err = s.loadPolicy(channelScopePrefix+slot, serverID); err != nil {
			return nil, nil, nil, err
		}
	}
	return global, server, channelPolicy, nil
}

func (s *Sub) loadPolicy(scopeKind string, scopeID int64) (*RotationPolicy, error) {
	return rotationPolicyFromRow(s.rotationPolicy(scopeKind, scopeID))
}

func (s *Sub) rotationPolicyByID(id int64) *rotationPolicyRow {
	return scanRotationPolicy(s.a.db.QueryRow("SELECT "+rotationPolicyCols+" FROM rotation_policy WHERE id = ?", id))
}

// policyRelayIDs — выбранные в политике целевые релеи (пусто — любой подходящий).
func (s *Sub) policyRelayIDs(id int64) []int64 {
	row := s.rotationPolicyByID(id)
	if row == nil {
		return nil
	}
	ids, err := decodeRelayIDs(row.RelayIDs)
	if err != nil {
		return nil
	}
	return ids
}

// allPolicies — все политики, включая отключённые. Планировщик сам выбирает из
// них серверный уровень; канальная и глобальная сохранены для будущего.
func (s *Sub) allPolicies() ([]*RotationPolicy, error) {
	rows, err := s.a.db.Query("SELECT " + rotationPolicyCols + " FROM rotation_policy ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*RotationPolicy
	for rows.Next() {
		row := scanRotationPolicy(rows)
		if row == nil {
			continue
		}
		p, err := rotationPolicyFromRow(row)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ResolveRotationPolicy — действующая политика. Временно это только серверный
// уровень: канальный и глобальный сохранены в БД/API для будущего, но не
// применяются. Отключённая серверная политика не наследует другой уровень.
// Параметры global/channel оставлены для совместимости: когда уровни вернут,
// здесь снова будет rotation.ResolvePolicy.
func ResolveRotationPolicy(global, server, channel *RotationPolicy) *RotationPolicy {
	if server == nil || !server.Policy.Enabled {
		return nil
	}
	return server
}

// resolvePolicy — действующая политика сервера. Временно (0.6.0) канальный и
// глобальный уровни не участвуют: включённой считается только серверная политика,
// а enabled=false означает «ротации нет», без наследования. Параметр channel
// сохранён для вызывающих слоёв и будущего.
func (s *Sub) resolvePolicy(serverID int64, _ string) (*RotationPolicy, error) {
	if serverID < 0 {
		return nil, nil
	}
	server, err := s.loadPolicy(string(rotation.ScopeServer), serverID)
	if err != nil {
		return nil, err
	}
	return ResolveRotationPolicy(nil, server, nil), nil
}

// nextRotation — ближайшее сохранённое next_at действующей политики сервера.
// Если next_at ещё не назначался, время считается по NextRun, но не пишется:
// побочных эффектов у функции нет. Действует только серверная политика.
func (s *Sub) nextRotation(serverID int64) (time.Time, error) {
	policy, err := s.resolvePolicy(serverID, "")
	if err != nil || policy == nil {
		return time.Time{}, err
	}
	if !policy.Policy.NextAt.IsZero() {
		return policy.Policy.NextAt, nil
	}
	next, _, err := rotation.NextRun(nowFn(), policy.Policy, nil)
	return next, err
}

// ── Запуски ─────────────────────────────────────────────────────────────────

func rotationRunFromRow(r *rotationRunRow) (*RotationRun, error) {
	if r == nil {
		return nil, nil
	}
	components, err := decodeComponents(r.Components)
	if err != nil {
		return nil, fmt.Errorf("rotation_runs #%d: %w", r.ID, err)
	}
	state, result := runStateFromResult(r.Result)
	run := &RotationRun{
		ID:          r.ID,
		PolicyID:    r.PolicyID,
		State:       state,
		Result:      result,
		Components:  components,
		CohortIndex: int(r.CohortIndex),
		StartedAt:   time.Unix(r.StartedAt, 0),
	}
	if r.ServerID.Valid {
		id := r.ServerID.Int64
		run.ServerID = &id
	}
	if r.Slot.Valid {
		run.Slot = r.Slot.String
	}
	if r.FinishedAt.Valid {
		run.FinishedAt = time.Unix(r.FinishedAt.Int64, 0)
	}
	if r.Error.Valid {
		run.Error = r.Error.String
	}
	return run, nil
}

// runStateFromResult разворачивает result в состояние и результат. Терминальные
// ok/partial означают done, failed — failed.
func runStateFromResult(raw string) (state, result string) {
	switch raw {
	case "":
		return rotationRunQueued, ""
	case runOK, runPartial:
		return rotationRunDone, raw
	case runFailed:
		return rotationRunFailed, raw
	case rotationRunQueued, rotationRunRunning, rotationRunPaused, rotationRunSkipped, rotationRunAborted:
		return raw, ""
	default:
		return raw, ""
	}
}

func (s *Sub) runByID(id int64) (*RotationRun, error) {
	run, err := rotationRunFromRow(scanRotationRun(s.a.db.QueryRow(
		"SELECT "+rotationRunCols+" FROM rotation_runs WHERE id = ?", id)))
	if err != nil {
		return nil, err
	}
	if run == nil {
		return nil, ErrRotationRunNotFound
	}
	return s.withRunTarget(run), nil
}

// withRunTarget дочитывает rotation_runs.target_slot (схема v8) отдельным запросом:
// общий rotationRunCols/scanRotationRun живёт в networks.go, а колонка добавлена позже.
// Ошибка чтения не отменяет запуск: пустой target — прежнее поведение.
func (s *Sub) withRunTarget(run *RotationRun) *RotationRun {
	if run == nil {
		return nil
	}
	var target sql.NullString
	if err := s.a.db.QueryRow("SELECT target_slot FROM rotation_runs WHERE id = ?", run.ID).Scan(&target); err == nil {
		run.TargetSlot = target.String
	}
	return run
}

// createRun ставит запуск для когорты и сдвигает cohort_index политики. Всё одной
// транзакцией: запуск, строки устройств, маркер структурного цикла и очередь когорт не
// расходятся, даже если панель упадёт сразу после старта.
//
// serverID nil — только для глобальной политики-шаблона (запусков у неё не бывает);
// id 0 — локальный сервер панели. slot обязателен: запуск применяется к конкретному каналу.
func (s *Sub) createRun(serverID *int64, slot string, policyID int64, components []rotation.Component, cohort rotation.Cohort) (*RotationRun, error) {
	return s.createRunAt(serverID, slot, "", policyID, components, cohort, nowFn())
}

func (s *Sub) createRunAt(serverID *int64, slot, targetSlot string, policyID int64, components []rotation.Component, cohort rotation.Cohort, at time.Time) (*RotationRun, error) {
	if policyID <= 0 {
		return nil, ErrNoRotationPolicy
	}
	if cohort.Index < 0 {
		return nil, fmt.Errorf("%w: индекс %d", rotation.ErrInvalidCohort, cohort.Index)
	}
	if cohort.Total <= 0 {
		cohort.Total = 1
	}
	slot, err := normSlot(slot)
	if err != nil {
		return nil, err
	}
	if targetSlot != "" {
		if targetSlot, err = normSlot(targetSlot); err != nil {
			return nil, err
		}
		if targetSlot == slot {
			return nil, fmt.Errorf("rotation_runs: целевой канал совпадает с активным (%s)", slot)
		}
	}
	raw, err := encodeComponents(components)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(cohort.Devices))
	for _, raw := range cohort.Devices {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			return nil, fmt.Errorf("rotation_runs: устройство %q", raw)
		}
		ids = append(ids, id)
	}
	var runID int64
	err = s.a.tx(func(tx *sql.Tx) error {
		if row := scanRotationPolicy(tx.QueryRow("SELECT "+rotationPolicyCols+" FROM rotation_policy WHERE id = ?", policyID)); row == nil {
			return ErrNoRotationPolicy
		}
		var server any
		if serverID != nil {
			server = *serverID
		}
		res, err := tx.Exec(`INSERT INTO rotation_runs (policy_id, server_id, slot, target_slot, started_at, components, cohort_index, result)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, policyID, server, slot, targetSlot, at.Unix(), raw, cohort.Index, rotationRunRunning)
		if err != nil {
			// Уникальный частичный индекс — единственная защита от двух активных запусков.
			if strings.Contains(err.Error(), "UNIQUE constraint failed: rotation_runs") {
				return ErrRotationRunActive
			}
			return err
		}
		if runID, err = res.LastInsertId(); err != nil {
			return err
		}
		for _, id := range ids {
			if _, err := tx.Exec(`INSERT INTO rotation_run_devices (run_id, device_id, state)
                VALUES (?, ?, ?) ON CONFLICT(run_id, device_id) DO NOTHING`, runID, id, runDevicePending); err != nil {
				return err
			}
		}
		// Структурный маркер — только когда план действительно структурный: обычные
		// компоненты резервного канала не требуют.
		structural := false
		for _, c := range components {
			if rotation.IsStructural(c) {
				structural = true
				break
			}
		}
		if structural && serverID != nil {
			if err := s.markServerCycleQ(tx, *serverID, slot, cycleID(runID)); err != nil {
				return err
			}
		}
		next := rotation.NextCohort(cohort.Index, cohort.Total)
		if _, err := tx.Exec("UPDATE rotation_policy SET cohort_index = ? WHERE id = ?", next, policyID); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.runByID(runID)
}

// listRuns — история политики, новые сверху; limit <= 0 — последние 50.
func (s *Sub) listRuns(policyID int64, limit int) ([]*RotationRun, error) {
	return s.queryRuns("policy_id = ?", []any{policyID}, limit)
}

// listServerRuns — история всех политик сервера, новые сверху: в обзоре ротации нужен
// сервер, а не одна политика.
func (s *Sub) listServerRuns(serverID int64, limit int) ([]*RotationRun, error) {
	return s.queryRuns("server_id = ?", []any{serverID}, limit)
}

func (s *Sub) queryRuns(where string, args []any, limit int) ([]*RotationRun, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 1000 {
		limit = 1000
	}
	args = append(args, limit)
	rows, err := s.a.db.Query("SELECT "+rotationRunCols+" FROM rotation_runs WHERE "+where+
		" ORDER BY started_at DESC, id DESC LIMIT ?", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*RotationRun
	for rows.Next() {
		run, err := rotationRunFromRow(scanRotationRun(rows))
		if err != nil {
			return nil, err
		}
		if run != nil {
			out = append(out, run)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// target_slot дочитываем после закрытия курсора: вложенный QueryRow на том же
	// соединении мог бы ждать освобождения пула.
	rows.Close()
	for _, run := range out {
		s.withRunTarget(run)
	}
	return out, nil
}

// setRunState переводит запуск по state machine rotation и пишет состояние в
// result. Время завершения здесь не ставится: это делает finishRunAt.
func (s *Sub) setRunState(id int64, to rotation.RunState) error {
	run, err := s.runByID(id)
	if err != nil {
		return err
	}
	if _, err := rotation.Transition(rotation.RunState(run.State), to); err != nil {
		return err
	}
	_, err = s.a.db.Exec("UPDATE rotation_runs SET result = ? WHERE id = ?", string(to), id)
	return err
}

// transitRun — переход с удобным исключением: running можно пропустить/прервать,
// для этого он сначала переводится в paused (state machine не знает running→skipped).
func (s *Sub) transitRun(id int64, to rotation.RunState) error {
	run, err := s.runByID(id)
	if err != nil {
		return err
	}
	if run.State == rotationRunRunning && (to == rotation.RunSkipped || to == rotation.RunAborted) {
		if err := s.setRunState(id, rotation.RunPaused); err != nil {
			return err
		}
	}
	return s.setRunState(id, to)
}

// finishRunAt завершает запуск. Результат вычисляется по rotation_run_devices, а не
// принимается снаружи: вызывающий слой не может объявить ok, пока есть pending/applied.
// runErr означает ошибку применения и всегда даёт failed. Пустой вычисленный результат —
// запуск ещё идёт, завершать нечего.
func (s *Sub) finishRunAt(id int64, runErr error, at time.Time, rng *rand.Rand) (*RotationRun, error) {
	run, err := s.runByID(id)
	if err != nil {
		return nil, err
	}
	switch run.State {
	case rotationRunDone, rotationRunFailed, rotationRunSkipped, rotationRunAborted:
		return run, fmt.Errorf("rotation_runs #%d: запуск уже завершён (%s)", id, run.State)
	}

	result, err := s.rotationRunResult(id)
	if err != nil {
		return nil, err
	}
	if result == "" {
		return nil, fmt.Errorf("rotation_runs #%d: есть неподтверждённые устройства — ok объявить нельзя", id)
	}
	if runErr != nil {
		result = runFailed
	}

	if run.State == rotationRunQueued || run.State == rotationRunPaused {
		if err := s.setRunState(id, rotation.RunRunning); err != nil {
			return nil, err
		}
	}

	errText := sql.NullString{}
	if runErr != nil {
		errText = sql.NullString{String: runErr.Error(), Valid: true}
	}
	if _, err := s.a.db.Exec(`UPDATE rotation_runs SET result = ?, error = ?, finished_at = ? WHERE id = ?`,
		result, errText, at.Unix(), id); err != nil {
		return nil, err
	}
	if _, err := s.advancePolicyAt(run.PolicyID, at, rng); err != nil {
		return nil, err
	}
	return s.runByID(id)
}

// advancePolicyAt пересчитывает next_at от времени завершения. Сохранённое
// прошлое next_at сначала обнуляется, иначе NextRun вернул бы догоняющий запуск
// и он повторялся бы бесконечно.
func (s *Sub) advancePolicyAt(policyID int64, at time.Time, rng *rand.Rand) (*RotationPolicy, error) {
	row := s.rotationPolicyByID(policyID)
	if row == nil {
		return nil, ErrNoRotationPolicy
	}
	policy, err := rotationPolicyFromRow(row)
	if err != nil {
		return nil, err
	}
	p := policy.Policy
	p.NextAt = time.Time{}
	next, _, err := rotation.NextRun(at, p, rng)
	if err != nil {
		return nil, err
	}
	row.NextAt = sql.NullInt64{Int64: next.Unix(), Valid: true}
	if err := s.saveRotationPolicy(row); err != nil {
		return nil, err
	}
	return rotationPolicyFromRow(row)
}

// ── Устройства запуска ──────────────────────────────────────────────────────

const rotationRunDeviceCols = "run_id, device_id, state, applied_at, confirmed_at, last_error"

// runDevices — устройства запуска в порядке id. Пустой список — у запуска не было когорты.
func (s *Sub) runDevices(runID int64) ([]*RotationRunDevice, error) {
	rows, err := s.a.db.Query("SELECT "+rotationRunDeviceCols+" FROM rotation_run_devices WHERE run_id = ? ORDER BY device_id", runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*RotationRunDevice
	for rows.Next() {
		d, err := rotationRunDeviceFromRow(rows.Scan)
		if err != nil {
			return nil, err
		}
		if d != nil {
			out = append(out, d)
		}
	}
	return out, rows.Err()
}

// setRunDeviceState — состояние устройства запуска с временем применения/подтверждения.
// applied_at и confirmed_at ставятся один раз: повторный проход не сдвигает их, иначе
// дедлайн и сравнение handshake уезжали бы вперёд.
func (s *Sub) setRunDeviceState(runID, deviceID int64, state string, at time.Time, errText string) error {
	switch state {
	case runDevicePending, runDeviceApplied, runDeviceConfirmed, runDeviceTimeout, runDeviceFailed:
	default:
		return fmt.Errorf("rotation_run_devices: состояние %q", state)
	}
	var lastErr any
	if errText != "" {
		lastErr = moveErrorText(errText)
	}
	sqlText := "UPDATE rotation_run_devices SET state = ?, last_error = ? WHERE run_id = ? AND device_id = ?"
	args := []any{state, lastErr, runID, deviceID}
	switch state {
	case runDeviceApplied:
		sqlText = `UPDATE rotation_run_devices SET state = ?, last_error = ?,
            applied_at = COALESCE(applied_at, ?) WHERE run_id = ? AND device_id = ?`
		args = []any{state, lastErr, at.Unix(), runID, deviceID}
	case runDeviceConfirmed:
		sqlText = `UPDATE rotation_run_devices SET state = ?, last_error = ?,
            applied_at = COALESCE(applied_at, ?), confirmed_at = COALESCE(confirmed_at, ?)
            WHERE run_id = ? AND device_id = ?`
		args = []any{state, lastErr, at.Unix(), at.Unix(), runID, deviceID}
	}
	res, err := s.a.db.Exec(sqlText, args...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("rotation_run_devices: нет устройства %d в запуске #%d", deviceID, runID)
	}
	return nil
}

// rotationRunResult — результат запуска по состояниям устройств; "" — ещё идёт.
// failed, если хоть одно устройство не применилось; partial, если применено, но к
// дедлайну не подтвердилось; ok только когда подтверждены все (pending/applied и
// незнакомое состояние считаются незавершёнными).
func (s *Sub) rotationRunResult(runID int64) (string, error) {
	var active, failed, timeout int
	if err := s.a.db.QueryRow(`SELECT
            COALESCE(SUM(state NOT IN (?, ?, ?)), 0),
            COALESCE(SUM(state = ?), 0),
            COALESCE(SUM(state = ?), 0)
        FROM rotation_run_devices WHERE run_id = ?`,
		runDeviceConfirmed, runDeviceTimeout, runDeviceFailed, runDeviceFailed, runDeviceTimeout, runID).
		Scan(&active, &failed, &timeout); err != nil {
		return "", err
	}
	switch {
	case active > 0:
		return "", nil
	case failed > 0:
		return runFailed, nil
	case timeout > 0:
		return runPartial, nil
	default:
		return runOK, nil
	}
}

// activeRunFor — незавершённый запуск политики на сервере. serverID nil — глобальная
// область (для шаблона запусков не бывает, оставлено для полноты).
func (s *Sub) activeRunFor(policyID int64, serverID *int64) (*RotationRun, error) {
	var server any
	if serverID != nil {
		server = *serverID
	}
	run, err := rotationRunFromRow(scanRotationRun(s.a.db.QueryRow("SELECT "+rotationRunCols+
		` FROM rotation_runs WHERE policy_id = ? AND server_id IS ? AND result IN (?, ?, ?)
        ORDER BY id DESC LIMIT 1`, policyID, server, rotationRunQueued, rotationRunRunning, rotationRunPaused)))
	if err != nil {
		return nil, err
	}
	return s.withRunTarget(run), nil
}

// activeRunForServer — незавершённый запуск сервера по любой его политике.
func (s *Sub) activeRunForServer(serverID int64) (*RotationRun, error) {
	run, err := rotationRunFromRow(scanRotationRun(s.a.db.QueryRow("SELECT "+rotationRunCols+
		` FROM rotation_runs WHERE server_id = ? AND result IN (?, ?, ?)
        ORDER BY id DESC LIMIT 1`, serverID, rotationRunQueued, rotationRunRunning, rotationRunPaused)))
	if err != nil {
		return nil, err
	}
	return s.withRunTarget(run), nil
}

// unfinishedRuns — запуски, которые надо продолжить после старта панели. paused не
// трогаем: его приостановил пользователь.
func (s *Sub) unfinishedRuns() ([]*RotationRun, error) {
	return s.queryRuns("result IN ('queued', 'running')", nil, 1000)
}

// ── Маркер структурного цикла ───────────────────────────────────────────────

func cycleID(runID int64) string { return fmt.Sprintf("rotation-run:%d", runID) }

func (s *Sub) serverCycleActive(serverID int64) bool {
	st := s.serverState(serverID)
	return st != nil && st.CycleID.Valid && st.CycleID.String != ""
}

// markServerCycle ставит маркер структурного цикла сервера.
func (s *Sub) markServerCycle(serverID int64, id string) error {
	return s.markServerCycleQ(s.a.db, serverID, s.activeSlot(serverID), id)
}

// markServerCycleQ — то же в переданной транзакции/соединении: старт запуска пишет
// маркер вместе с самим запуском, одной транзакцией.
func (s *Sub) markServerCycleQ(q queryer, serverID int64, slot, id string) error {
	slot, err := normSlot(slot)
	if err != nil {
		return err
	}
	_, err = q.Exec(`INSERT INTO server_state (server_id, active_slot, cycle_id, updated_at)
        VALUES (?, ?, ?, ?)
        ON CONFLICT(server_id) DO UPDATE SET cycle_id = excluded.cycle_id, updated_at = excluded.updated_at`,
		serverID, slot, id, now())
	return err
}

// clearServerCycle снимает маркер по id: сервер искать не нужно, id уникален.
func (s *Sub) clearServerCycle(id string) error {
	_, err := s.a.db.Exec("UPDATE server_state SET cycle_id = NULL, updated_at = ? WHERE cycle_id = ?", now(), id)
	return err
}

// ── Устройства для когорты ──────────────────────────────────────────────────

// rotationDevices — устройства сервера на его активном канале в стабильном
// порядке id. Заблокированные и отозванные мастер-ключи не ротируются, пиры без
// ключа на сервере ещё не стоят.
func (s *Sub) rotationDevices(serverID int64) ([]string, error) {
	rows, err := s.a.db.Query(`SELECT d.id FROM devices d
        JOIN master_keys m ON m.id = d.master_id
        JOIN device_peers l ON l.device_id = d.id AND l.server_id = ?
        WHERE m.blocked_reason IS NULL AND m.revoked_at IS NULL
          AND l.peer_pub IS NOT NULL AND l.state = ?
          AND l.slot = COALESCE((SELECT ss.active_slot FROM server_state ss WHERE ss.server_id = ?), 'awg1')
        ORDER BY d.id`, serverID, peerActive, serverID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, strconv.FormatInt(id, 10))
	}
	return out, rows.Err()
}

// ── Матрица возможностей ────────────────────────────────────────────────────

// ErrUnsupportedRotationComponents — в плане есть компонент, который панель пока не
// умеет применять. Имитировать его нельзя: запуск отклоняется целиком.
var ErrUnsupportedRotationComponents = errors.New("rotation: компонент не поддерживается")

// ErrGlobalRotationPolicy — глобальная политика задаёт значения по умолчанию, но не
// запускает ротацию: нужен серверный уровень. Временно не возвращается (глобальный и
// канальный уровни отключены), оставлено для совместимости и будущего.
var ErrGlobalRotationPolicy = errors.New("rotation: глобальная политика — шаблон, задайте серверную или канальную политику")

// ErrRotationServerOffline — сервер не на связи: применять нечего.
var ErrRotationServerOffline = errors.New("rotation: сервер не в сети")

// UnsupportedComponentsError — какие именно компоненты не поддерживаются на канале.
type UnsupportedComponentsError struct {
	Components []rotation.Component
	Slot       string
}

func (e *UnsupportedComponentsError) Error() string {
	names := make([]string, 0, len(e.Components))
	for _, c := range e.Components {
		names = append(names, string(c))
	}
	return fmt.Sprintf("%s на канале %s: %s", ErrUnsupportedRotationComponents, e.Slot, strings.Join(names, ", "))
}

func (e *UnsupportedComponentsError) Is(target error) bool {
	return target == ErrUnsupportedRotationComponents
}

// RotationRunActiveError — по политике на сервере уже идёт запуск; id отдаётся в 409.
type RotationRunActiveError struct{ Run *RotationRun }

func (e *RotationRunActiveError) Error() string {
	if e.Run == nil {
		return ErrRotationRunActive.Error()
	}
	return fmt.Sprintf("%s (run_id %d)", ErrRotationRunActive, e.Run.ID)
}

func (e *RotationRunActiveError) Is(target error) bool { return target == ErrRotationRunActive }

// RotationBlock — причина, по которой запуск не начнётся. Component пуст, когда
// блокировка общая (сервер офлайн, уже идёт запуск), а не про конкретный компонент.
// Cause — исходная ошибка для ответа API; Reason — её текст.
type RotationBlock struct {
	Component rotation.Component
	Reason    string
	Cause     error
}

// RotationPreview — что именно сделает Start: план, поддержка компонентов на канале и
// причины блокировки. У Preview нет побочных эффектов: cohort_index и next_at не меняются.
type RotationPreview struct {
	ServerID    int64
	Slot        string
	TargetSlot  string
	PolicyID    int64
	PolicyScope rotation.ScopeKind
	Plan        rotation.Plan
	Supported   []rotation.Component
	Unsupported []rotation.Component
	Blocked     []RotationBlock
}

// WouldStart — нет ли причин отказа.
func (p *RotationPreview) WouldStart() bool { return len(p.Blocked) == 0 }

// ── Планировщик ─────────────────────────────────────────────────────────────

// RotationScheduler решает, что и когда запускать. Ограничители вынесены в
// функции: по умолчанию они смотрят в БД, тесты подменяют их без стенда.
type RotationScheduler struct {
	sub *Sub

	rng   *rand.Rand
	clock func() time.Time

	// ReserveReady — есть ли готовый standby-слот; ActiveCycle — идёт ли цикл
	// (server_state.cycle_id); MigrationActive — идёт ли перенос SEN; ServerOnline —
	// отвечает ли сервер сейчас.
	ReserveReady    func(serverID int64) bool
	ActiveCycle     func(serverID int64) bool
	MigrationActive func(serverID int64) bool
	ServerOnline    func(serverID int64) bool

	mu sync.Mutex
}

// NewRotationScheduler собирает планировщик с ограничителями по умолчанию.
func NewRotationScheduler(sub *Sub) *RotationScheduler {
	return &RotationScheduler{
		sub:             sub,
		clock:           nowFn,
		ReserveReady:    sub.rotationReserveReady,
		ActiveCycle:     sub.rotationCycleActive,
		MigrationActive: sub.rotationMigrationActive,
		ServerOnline:    sub.rotationServerOnline,
	}
}

func (sc *RotationScheduler) now() time.Time {
	if sc.clock != nil {
		return sc.clock()
	}
	return nowFn()
}

func (sc *RotationScheduler) reserveReady(serverID int64) bool {
	if sc.ReserveReady != nil {
		return sc.ReserveReady(serverID)
	}
	return sc.sub.rotationReserveReady(serverID)
}

func (sc *RotationScheduler) activeCycle(serverID int64) bool {
	if sc.ActiveCycle != nil {
		return sc.ActiveCycle(serverID)
	}
	return sc.sub.rotationCycleActive(serverID)
}

func (sc *RotationScheduler) migrationActive(serverID int64) bool {
	if sc.MigrationActive != nil {
		return sc.MigrationActive(serverID)
	}
	return sc.sub.rotationMigrationActive(serverID)
}

func (sc *RotationScheduler) serverOnline(serverID int64) bool {
	if sc.ServerOnline != nil {
		return sc.ServerOnline(serverID)
	}
	return sc.sub.rotationServerOnline(serverID)
}

// rotationTargetSlot — канал, на который переключается структурная ротация. awg1
// структурно не ротируется (пусто). Для SEN по умолчанию пара sen0 ↔ sen1; если в
// профиле уже есть другой не-awg1 канал, берём его — он и будет резервом.
func (s *Sub) rotationTargetSlot(serverID int64) string {
	active := s.activeSlot(serverID)
	if active == slotDefault {
		return ""
	}
	want := "sen0"
	switch active {
	case "sen0":
		want = "sen1"
	case "sen1":
		want = "sen0"
	}
	_, slots := s.profileSlots(serverID)
	for _, slot := range slots {
		if slot != active && slot != slotDefault {
			return slot
		}
	}
	return want
}

// rotationReserveReady — по умолчанию резерв готов, когда в профиле сервера есть
// канал кроме активного.
func (s *Sub) rotationReserveReady(serverID int64) bool {
	active, slots := s.profileSlots(serverID)
	for _, slot := range slots {
		if slot != active {
			return true
		}
	}
	return false
}

// rotationServerOnline — сервер есть в реестре и сейчас отвечает.
func (s *Sub) rotationServerOnline(serverID int64) bool {
	if s == nil || s.a == nil || s.a.nodes == nil {
		return false
	}
	id := int(serverID)
	return s.a.nodes.Exists(id) && s.a.nodes.IsOnline(id)
}

// rotationCycleActive — идёт структурный цикл: маркер server_state или незавершённый
// запуск сервера. Второе страхует после ручного сброса маркера.
func (s *Sub) rotationCycleActive(serverID int64) bool {
	if s.serverCycleActive(serverID) {
		return true
	}
	run, err := s.activeRunForServer(serverID)
	return err == nil && run != nil
}

// rotationMigrationActive — идёт перенос SEN: активный перенос устройства или
// задание обслуживания вида migration. Точную проверку даёт вызывающий слой
// через поле MigrationActive.
func (s *Sub) rotationMigrationActive(serverID int64) bool {
	var n int
	if err := s.a.db.QueryRow("SELECT COUNT(*) FROM device_moves WHERE server_id = ? AND state IN (?, ?)",
		serverID, movePending, moveRunning).Scan(&n); err == nil && n > 0 {
		return true
	}
	err := s.a.db.QueryRow("SELECT COUNT(*) FROM maintenance_jobs WHERE state IN (?, ?) AND kind LIKE '%migration%'",
		jobPending, jobRunning).Scan(&n)
	return err == nil && n > 0
}

// Due — серверы, у которых next_at серверной политики наступил. Канал — активный
// канал сервера. awg1 (сеть vpn) автоматически не ротируется. Канальная и
// глобальная политики временно не участвуют в выборе. Незавершённый запуск сервера
// по любой его политике исключает повторный due: политику могли сменить между
// запусками, поэтому проверяется сервер, а не пара (policy_id, server_id).
func (sc *RotationScheduler) Due(now time.Time) ([]RotationDue, error) {
	sc.mu.Lock()
	defer sc.mu.Unlock()

	policies, err := sc.sub.allPolicies()
	if err != nil {
		return nil, err
	}
	servers := map[int64]*RotationPolicy{}
	for _, p := range policies {
		if p.Policy.Scope == rotation.ScopeServer {
			servers[p.ScopeID] = p
		}
	}

	ids, err := sc.sub.rotationServerIDs()
	if err != nil {
		return nil, err
	}
	var out []RotationDue
	for _, serverID := range ids {
		slot := sc.sub.activeSlot(serverID)
		if rotationFrozenSlot(slot) {
			continue
		}
		// Временно действует только серверная политика; канальная и глобальная
		// сохранены для будущего и на автоматический запуск не влияют.
		policy := ResolveRotationPolicy(nil, servers[serverID], nil)
		if policy == nil {
			continue
		}
		if policy.Policy.NextAt.IsZero() || policy.Policy.NextAt.After(now) {
			continue
		}
		if run, err := sc.sub.activeRunForServer(serverID); err != nil || run != nil {
			continue
		}
		// Компоненты, которые панель не умеет применять, не запускаем автоматически:
		// Start вернул бы 409, и тикер повторял бы отказ каждую минуту.
		if len(unsupportedIn(policy.Policy.ResolvedComponents(), supportedComponents(slot))) > 0 {
			continue
		}
		if rotationNeeds(policy.Policy.ResolvedComponents(), rotation.CompRelay) &&
			len(rotationRelayCandidates(sc.sub, serverID, slot, policy.Policy.RelayIDs)) == 0 {
			continue
		}
		out = append(out, RotationDue{
			ServerID: serverID,
			Channel:  slot,
			PolicyID: policy.ID,
			NextAt:   policy.Policy.NextAt,
			CatchUp:  policy.Policy.NextAt.Before(now),
		})
	}
	slices.SortFunc(out, func(a, b RotationDue) int {
		if a.ServerID != b.ServerID {
			if a.ServerID < b.ServerID {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Channel, b.Channel)
	})
	return out, nil
}

// rotationFrozenSlot — vpn/awg1: автоматической ротации нет, ручной Start
// остаётся доступен.
func rotationFrozenSlot(slot string) bool { return slot == slotDefault }

// rotationServerIDs — серверы, у которых вообще может быть ротация: известные
// панели и те, на которые явно заведена политика.
func (s *Sub) rotationServerIDs() ([]int64, error) {
	rows, err := s.a.db.Query(`SELECT server_id FROM master_servers
        UNION SELECT scope_id FROM rotation_policy WHERE scope_kind = 'server' OR scope_kind LIKE 'channel:%'
        UNION SELECT server_id FROM server_state
        ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// Preview собирает план запуска без побочных эффектов: политика, когорта, поддержка
// компонентов и причины блокировки. cohort_index и next_at не меняются, запуск не
// создаётся. Действует только серверная политика: без неё (или при enabled=false) —
// ErrNoRotationPolicy, даже если заполнены канальная или глобальная. Активный запуск
// сервера (по любой политике) блокирует Preview до построения плана.
func (sc *RotationScheduler) Preview(now time.Time, serverID int64) (*RotationPreview, error) {
	slot := sc.sub.activeSlot(serverID)
	targetSlot := sc.sub.rotationTargetSlot(serverID)
	policy, err := sc.sub.resolvePolicy(serverID, slot)
	if err != nil {
		return nil, err
	}
	if policy == nil {
		return nil, ErrNoRotationPolicy
	}
	// Активный запуск блокирует сервер целиком, а не только свою политику: при смене
	// политики (канал → сервер или наоборот) у старого и нового запуска разные
	// policy_id, и уникальный индекс rotation_runs (policy_id, server_id) их не различит.
	// Проверка идёт до построения плана: конфликт важнее любой ошибки когорты.
	if run, err := sc.sub.activeRunForServer(serverID); err != nil {
		return nil, err
	} else if run != nil {
		return &RotationPreview{
			ServerID:    serverID,
			Slot:        slot,
			TargetSlot:  targetSlot,
			PolicyID:    policy.ID,
			PolicyScope: policy.Policy.Scope,
			Supported:   supportedComponents(slot),
			Unsupported: unsupportedComponents(slot),
			Blocked: []RotationBlock{{
				Reason: fmt.Sprintf("%s (run_id %d)", ErrRotationRunActive, run.ID),
				Cause:  &RotationRunActiveError{Run: run},
			}},
		}, nil
	}
	p := policy.Policy.WithDefaults()
	// I1 — операция всего канала, а не волны. Нормализуем и custom с одним i1:
	// старые политики могут хранить cohort_total=3, но менять будут всех сразу.
	if comps := p.ResolvedComponents(); len(comps) == 1 && comps[0] == rotation.CompI1 {
		p.CohortTotal, p.CohortIndex = 1, 0
	}
	devices, err := sc.sub.rotationDevices(serverID)
	if err != nil {
		return nil, err
	}
	plan, err := rotation.CyclePlan(p, devices, p.CohortIndex)
	if err != nil {
		return nil, err
	}
	supported := supportedComponents(slot)
	unsupported := unsupportedIn(plan.Components, supported)
	out := &RotationPreview{
		ServerID:    serverID,
		Slot:        slot,
		TargetSlot:  targetSlot,
		PolicyID:    policy.ID,
		PolicyScope: policy.Policy.Scope,
		Plan:        plan,
		Supported:   supported,
		Unsupported: unsupportedComponents(slot),
	}
	if len(unsupported) > 0 {
		// Причины по каждому неподдерживаемому компоненту: клиенту нужно знать, что
		// endpoint и структурные не имитируются, а i1 доступен только на awg1.
		for _, c := range unsupported {
			out.Blocked = append(out.Blocked, RotationBlock{
				Component: c,
				Reason:    unsupportedReason(c, slot),
				Cause:     &UnsupportedComponentsError{Components: []rotation.Component{c}, Slot: slot},
			})
		}
		return out, nil
	}
	if !sc.serverOnline(serverID) {
		out.Blocked = append(out.Blocked, RotationBlock{Reason: ErrRotationServerOffline.Error(), Cause: ErrRotationServerOffline})
		return out, nil
	}
	if sc.migrationActive(serverID) {
		out.Blocked = append(out.Blocked, RotationBlock{Reason: rotation.ErrMigrationActive.Error(), Cause: rotation.ErrMigrationActive})
		return out, nil
	}
	if rotationNeeds(plan.Components, rotation.CompRelay) && len(rotationRelayCandidates(sc.sub, serverID, slot, p.RelayIDs)) == 0 {
		err := relayNoCandidateErr(serverID, slot)
		out.Blocked = append(out.Blocked, RotationBlock{Component: rotation.CompRelay, Reason: err.Error(), Cause: err})
		return out, nil
	}
	if plan.HasStructural() {
		// На SEN отсутствие готового резерва не блокирует запуск: Start создаст его
		// через PrepareReserve. Проверки активного цикла и переноса остаются.
		reserve := sc.reserveReady(serverID)
		if slot != slotDefault {
			reserve = true
			if targetSlot == "" {
				reserve = false
			}
		}
		if err := rotation.CanStartStructural(reserve, sc.activeCycle(serverID), false); err != nil {
			out.Blocked = append(out.Blocked, RotationBlock{Reason: err.Error(), Cause: err})
		}
	}
	return out, nil
}

// Start проверяет ограничители и создаёт запуск одной транзакцией: строки устройств,
// маркер структурного цикла и сдвиг cohort_index уже внутри createRun. Компоненты не
// применяются — это делает worker. Структурный запуск сначала готовит резервный канал:
// если подготовка не удалась, запуск не создаётся.
func (sc *RotationScheduler) Start(now time.Time, serverID int64) (*RotationPreview, *RotationRun, error) {
	return sc.StartContext(context.Background(), now, serverID)
}

// StartContext — Start с контекстом подготовки резерва (HTTP-запрос может быть отменён).
func (sc *RotationScheduler) StartContext(ctx context.Context, now time.Time, serverID int64) (*RotationPreview, *RotationRun, error) {
	sc.mu.Lock()
	defer sc.mu.Unlock()

	preview, err := sc.Preview(now, serverID)
	if err != nil {
		return nil, nil, err
	}
	if bad := unsupportedIn(preview.Plan.Components, supportedComponents(preview.Slot)); len(bad) > 0 {
		return preview, nil, &UnsupportedComponentsError{Components: bad, Slot: preview.Slot}
	}
	if len(preview.Blocked) > 0 {
		block := preview.Blocked[0]
		if block.Cause != nil {
			return preview, nil, block.Cause
		}
		return preview, nil, errors.New(block.Reason)
	}

	target := ""
	if preview.Plan.HasStructural() {
		target = preview.TargetSlot
		if target == "" {
			return preview, nil, &UnsupportedComponentsError{Components: preview.Plan.Structural, Slot: preview.Slot}
		}
		if err := ctx.Err(); err != nil {
			return preview, nil, err
		}
		// Резерв создаётся до запуска: без него структурным компонентам некуда
		// переключаться. Уже созданные канал/пиры остаются — повтор идемпотентен.
		if err := NewRotationApplier(sc.sub).PrepareReserve(ctx, serverID, target, preview.Plan.Components); err != nil {
			return preview, nil, err
		}
	}

	server := serverID
	run, err := sc.sub.createRunAt(&server, preview.Slot, target, preview.PolicyID,
		preview.Plan.Components, preview.Plan.Cohort, now)
	if err != nil {
		return preview, nil, err
	}
	return preview, run, nil
}

// Finish завершает запуск. Результат вычисляется по устройствам: объявить ok при
// pending/applied нельзя. runErr — ошибка применения, всегда failed.
func (sc *RotationScheduler) Finish(runID int64, runErr error) error {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	if _, err := sc.sub.finishRunAt(runID, runErr, sc.now(), sc.rng); err != nil {
		return err
	}
	return sc.sub.clearServerCycle(cycleID(runID))
}

// Pause приостанавливает запуск; маркер структурного цикла остаётся, пока
// запуск не завершён.
func (sc *RotationScheduler) Pause(runID int64) error {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	return sc.sub.setRunState(runID, rotation.RunPaused)
}

// Resume продолжает приостановленный запуск.
func (sc *RotationScheduler) Resume(runID int64) error {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	return sc.sub.setRunState(runID, rotation.RunRunning)
}

// Skip помечает запуск пропущенным и сдвигает next_at: пропуск не должен
// возвращаться следующим Due.
func (sc *RotationScheduler) Skip(runID int64) error {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	return sc.stopRun(runID, rotation.RunSkipped)
}

// Abort прерывает запуск и сдвигает next_at.
func (sc *RotationScheduler) Abort(runID int64) error {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	return sc.stopRun(runID, rotation.RunAborted)
}

func (sc *RotationScheduler) stopRun(runID int64, to rotation.RunState) error {
	run, err := sc.sub.runByID(runID)
	if err != nil {
		return err
	}
	if err := sc.sub.transitRun(runID, to); err != nil {
		return err
	}
	if _, err := sc.sub.a.db.Exec("UPDATE rotation_runs SET finished_at = ? WHERE id = ? AND finished_at IS NULL",
		sc.now().Unix(), runID); err != nil {
		return err
	}
	if _, err := sc.sub.advancePolicyAt(run.PolicyID, sc.now(), sc.rng); err != nil {
		return err
	}
	return sc.sub.clearServerCycle(cycleID(runID))
}

// Rollback — явный возврат с резервного канала после структурного переключения.
// Только когда active_slot уже равен target: до switch откатывать нечего (409).
// Запуск при этом остаётся в своём состоянии: abort, как и в миграции, не откатывает.
func (sc *RotationScheduler) Rollback(runID int64) (*RotationRun, error) {
	sc.mu.Lock()
	defer sc.mu.Unlock()

	run, err := sc.sub.runByID(runID)
	if err != nil {
		return nil, err
	}
	if run.ServerID == nil || run.TargetSlot == "" {
		return nil, ErrRotationNoSwitch
	}
	serverID := *run.ServerID
	if sc.sub.activeSlot(serverID) != run.TargetSlot {
		return nil, ErrRotationNoSwitch
	}
	if err := NewRotationApplier(sc.sub).RollbackReserve(context.Background(), serverID, run.Slot, run.TargetSlot); err != nil {
		return nil, err
	}
	return sc.sub.runByID(runID)
}

// ── Окно запуска ───────────────────────────────────────────────────────────

var weekdayNames = [...]string{
	time.Sunday:    "sun",
	time.Monday:    "mon",
	time.Tuesday:   "tue",
	time.Wednesday: "wed",
	time.Thursday:  "thu",
	time.Friday:    "fri",
	time.Saturday:  "sat",
}

var weekdayByName = map[string]time.Weekday{
	"sun": time.Sunday, "sunday": time.Sunday, "вс": time.Sunday,
	"mon": time.Monday, "monday": time.Monday, "пн": time.Monday,
	"tue": time.Tuesday, "tuesday": time.Tuesday, "вт": time.Tuesday,
	"wed": time.Wednesday, "wednesday": time.Wednesday, "ср": time.Wednesday,
	"thu": time.Thursday, "thursday": time.Thursday, "чт": time.Thursday,
	"fri": time.Friday, "friday": time.Friday, "пт": time.Friday,
	"sat": time.Saturday, "saturday": time.Saturday, "сб": time.Saturday,
}

// formatWindow — каноническая строка окна: "mon,wed 03:00-06:00". Дни — короткие
// английские имена, часы — диапазоны [начало, конец) или отдельные значения.
func formatWindow(p rotation.Policy) string {
	var parts []string
	if len(p.Days) > 0 {
		days := make([]string, 0, len(p.Days))
		for _, d := range p.Days {
			if d >= time.Sunday && d <= time.Saturday {
				days = append(days, weekdayNames[d])
			}
		}
		if len(days) > 0 {
			parts = append(parts, strings.Join(days, ","))
		}
	}
	if len(p.Hours) > 0 {
		hours := append([]int(nil), p.Hours...)
		slices.Sort(hours)
		var spans []string
		for i := 0; i < len(hours); {
			j := i
			for j+1 < len(hours) && hours[j+1] == hours[j]+1 {
				j++
			}
			if j > i {
				spans = append(spans, fmt.Sprintf("%02d:00-%02d:00", hours[i], hours[j]+1))
			} else {
				spans = append(spans, fmt.Sprintf("%02d:00", hours[i]))
			}
			i = j + 1
		}
		parts = append(parts, strings.Join(spans, ","))
	}
	return strings.Join(parts, " ")
}

// parseWindow разбирает строку, записанную formatWindow, и совместимый старый
// вид "03:00-05:00". Пустая строка — любое время.
func parseWindow(raw string) ([]time.Weekday, []int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil, nil
	}
	fields := strings.Fields(raw)
	var dayPart, hourPart string
	switch len(fields) {
	case 1:
		if strings.Contains(fields[0], ":") {
			hourPart = fields[0]
		} else {
			dayPart = fields[0]
		}
	case 2:
		dayPart, hourPart = fields[0], fields[1]
	default:
		return nil, nil, fmt.Errorf("окно %q: ожидается «дни часы»", raw)
	}

	var days []time.Weekday
	if dayPart != "" {
		seen := map[time.Weekday]bool{}
		for _, name := range strings.Split(dayPart, ",") {
			d, ok := weekdayByName[strings.ToLower(strings.TrimSpace(name))]
			if !ok {
				return nil, nil, fmt.Errorf("окно %q: неизвестный день %q", raw, name)
			}
			if !seen[d] {
				seen[d] = true
				days = append(days, d)
			}
		}
	}

	var hours []int
	if hourPart != "" {
		seen := map[int]bool{}
		add := func(h int) {
			if !seen[h] {
				seen[h] = true
				hours = append(hours, h)
			}
		}
		for _, item := range strings.Split(hourPart, ",") {
			item = strings.TrimSpace(item)
			if item == "" {
				continue
			}
			if strings.Contains(item, "-") {
				from, to, err := parseHourSpan(item)
				if err != nil {
					return nil, nil, fmt.Errorf("окно %q: %w", raw, err)
				}
				if to <= from {
					for h := from; h < 24; h++ {
						add(h)
					}
					for h := 0; h < to; h++ {
						add(h)
					}
				} else {
					for h := from; h < to && h < 24; h++ {
						add(h)
					}
				}
				continue
			}
			h, err := parseHour(item)
			if err != nil {
				return nil, nil, fmt.Errorf("окно %q: %w", raw, err)
			}
			add(h)
		}
		slices.Sort(hours)
	}
	return days, hours, nil
}

func parseHourSpan(s string) (int, int, error) {
	parts := strings.Split(s, "-")
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("диапазон часов %q", s)
	}
	from, err := parseHour(parts[0])
	if err != nil {
		return 0, 0, err
	}
	to, err := parseHour(strings.TrimSpace(parts[1]))
	if err != nil {
		return 0, 0, err
	}
	if to < from {
		return 0, 0, fmt.Errorf("диапазон часов %q: конец раньше начала", s)
	}
	return from, to, nil
}

func parseHour(s string) (int, error) {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, ':'); i >= 0 {
		s = s[:i]
	}
	h, err := strconv.Atoi(s)
	if err != nil || h < 0 || h > 24 {
		return 0, fmt.Errorf("час %q", s)
	}
	return h, nil
}
