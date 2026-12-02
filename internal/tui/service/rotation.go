package service

// Ротация: TUI читает политику, историю и прогресс через panelapi. Никаких
// собственных вычислений — только контракт /ui/rotation*, чтобы экран не
// расходился с панелью.

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// RotationPolicy — политика одного уровня (global/server/channel).
type RotationPolicy struct {
	ID          int64
	Scope       string
	ServerID    int64
	Channel     string
	Enabled     bool
	Preset      string
	Components  []string
	IntervalMin time.Duration
	IntervalMax time.Duration
	Days        []string
	Hours       []int
	CohortTotal int
	CohortIndex int
	NextAt      time.Time
}

// RotationRun — запуск ротации в истории или активный.
type RotationRun struct {
	ID          int64
	PolicyID    int64
	ServerID    *int64
	Slot        string
	State       string
	Result      string
	Components  []string
	CohortIndex int
	StartedAt   time.Time
	FinishedAt  time.Time
	Error       string
	Notes       []string
}

// RotationBlock — причина, по которой запуск не начнётся.
type RotationBlock struct {
	Component string
	Reason    string
}

// RotationPlan — что именно сделал бы запуск (dry-run или реальный).
type RotationPlan struct {
	Preset      string
	Components  []string
	CohortIndex int
	CohortTotal int
	Devices     []string
	Supported   []string
	Unsupported []string
}

// RotationView — экран целиком: три уровня политики, resolved, поддержка
// компонентов, ближайший запуск, активный запуск и последние 20.
type RotationView struct {
	ServerID    int64
	Channel     string
	Global      *RotationPolicy
	Server      *RotationPolicy
	ChannelPol  *RotationPolicy
	Resolved    *RotationPolicy
	NextAt      time.Time
	Supported   []string
	Unsupported []string
	ActiveRun   *RotationRun
	Runs        []RotationRun
}

// RotationStart — результат POST /ui/rotation/start. Для dry-run заполнены
// Plan/WouldStart/Blocked, для реального — Run.
type RotationStart struct {
	DryRun     bool
	WouldStart bool
	Plan       *RotationPlan
	Blocked    []RotationBlock
	Run        *RotationRun
}

// RotationProgress — счётчики устройств запуска.
type RotationProgress struct {
	Total     int
	Pending   int
	Applied   int
	Confirmed int
	Timeout   int
	Failed    int
}

// RotationRunDevice — состояние одного устройства в запуске.
type RotationRunDevice struct {
	DeviceID    string
	State       string
	AppliedAt   time.Time
	ConfirmedAt time.Time
	LastError   string
}

// RotationRunView — прогресс конкретного запуска.
type RotationRunView struct {
	Run      RotationRun
	Devices  []RotationRunDevice
	Progress RotationProgress
}

// ── разбор JSON панели ─────────────────────────────────────────────────────

type rotationPolicyJSON struct {
	ID               int64    `json:"id"`
	Scope            string   `json:"scope"`
	ServerID         int64    `json:"server_id"`
	Channel          string   `json:"channel"`
	Enabled          bool     `json:"enabled"`
	Preset           string   `json:"preset"`
	Components       []string `json:"components"`
	IntervalMinHours float64  `json:"interval_min_hours"`
	IntervalMaxHours float64  `json:"interval_max_hours"`
	Days             []string `json:"days"`
	Hours            []int    `json:"hours"`
	CohortTotal      int      `json:"cohort_total"`
	CohortIndex      int      `json:"cohort_index"`
	NextAt           *int64   `json:"next_at"`
}

type rotationRunJSON struct {
	ID          int64    `json:"id"`
	PolicyID    int64    `json:"policy_id"`
	ServerID    *int64   `json:"server_id"`
	Slot        string   `json:"slot"`
	State       string   `json:"state"`
	Result      string   `json:"result"`
	Components  []string `json:"components"`
	CohortIndex int      `json:"cohort_index"`
	StartedAt   *int64   `json:"started_at"`
	FinishedAt  *int64   `json:"finished_at"`
	Error       string   `json:"error"`
	Notes       []string `json:"notes"`
}

type rotationPlanJSON struct {
	Preset     string   `json:"preset"`
	Components []string `json:"components"`
	Cohort     struct {
		Index   int      `json:"index"`
		Total   int      `json:"total"`
		Devices []string `json:"devices"`
	} `json:"cohort"`
	Supported   []string `json:"supported"`
	Unsupported []string `json:"unsupported"`
}

type rotationBlockJSON struct {
	Component string `json:"component"`
	Reason    string `json:"reason"`
}

func unixTime(v *int64) time.Time {
	if v == nil || *v <= 0 {
		return time.Time{}
	}
	return time.Unix(*v, 0)
}

func stringsOrEmpty(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

func policyFromJSON(p *rotationPolicyJSON) *RotationPolicy {
	if p == nil {
		return nil
	}
	return &RotationPolicy{
		ID:          p.ID,
		Scope:       p.Scope,
		ServerID:    p.ServerID,
		Channel:     p.Channel,
		Enabled:     p.Enabled,
		Preset:      p.Preset,
		Components:  stringsOrEmpty(p.Components),
		IntervalMin: time.Duration(p.IntervalMinHours * float64(time.Hour)),
		IntervalMax: time.Duration(p.IntervalMaxHours * float64(time.Hour)),
		Days:        stringsOrEmpty(p.Days),
		Hours:       append([]int(nil), p.Hours...),
		CohortTotal: p.CohortTotal,
		CohortIndex: p.CohortIndex,
		NextAt:      unixTime(p.NextAt),
	}
}

func runFromJSON(r *rotationRunJSON) *RotationRun {
	if r == nil {
		return nil
	}
	return &RotationRun{
		ID:          r.ID,
		PolicyID:    r.PolicyID,
		ServerID:    r.ServerID,
		Slot:        r.Slot,
		State:       r.State,
		Result:      r.Result,
		Components:  stringsOrEmpty(r.Components),
		CohortIndex: r.CohortIndex,
		StartedAt:   unixTime(r.StartedAt),
		FinishedAt:  unixTime(r.FinishedAt),
		Error:       r.Error,
		Notes:       stringsOrEmpty(r.Notes),
	}
}

func planFromJSON(p *rotationPlanJSON) *RotationPlan {
	if p == nil {
		return nil
	}
	return &RotationPlan{
		Preset:      p.Preset,
		Components:  stringsOrEmpty(p.Components),
		CohortIndex: p.Cohort.Index,
		CohortTotal: p.Cohort.Total,
		Devices:     append([]string(nil), p.Cohort.Devices...),
		Supported:   stringsOrEmpty(p.Supported),
		Unsupported: stringsOrEmpty(p.Unsupported),
	}
}

// ── методы ─────────────────────────────────────────────────────────────────

// Rotation собирает экран ротации. Без панели или её учётных данных возвращает
// ErrNoPanel: выдумывать политику и запуски нельзя.
func (s *LocalService) Rotation(ctx context.Context, serverID int64) (RotationView, error) {
	c, err := s.panelClient()
	if err != nil {
		return RotationView{}, err
	}
	raw, err := c.Rotation(ctx, serverID, "")
	if err != nil {
		return RotationView{}, panelError(err)
	}
	var body struct {
		ServerID int64               `json:"server_id"`
		Channel  string              `json:"channel"`
		Resolved *rotationPolicyJSON `json:"resolved"`
		Policies struct {
			Global  *rotationPolicyJSON `json:"global"`
			Server  *rotationPolicyJSON `json:"server"`
			Channel *rotationPolicyJSON `json:"channel"`
		} `json:"policies"`
		NextAt      *int64            `json:"next_at"`
		Supported   []string          `json:"supported_components"`
		Unsupported []string          `json:"unsupported_components"`
		ActiveRun   *rotationRunJSON  `json:"active_run"`
		Runs        []rotationRunJSON `json:"runs"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return RotationView{}, fmt.Errorf("ротация: не удалось разобрать ответ панели: %w", err)
	}
	view := RotationView{
		ServerID:    body.ServerID,
		Channel:     body.Channel,
		Global:      policyFromJSON(body.Policies.Global),
		Server:      policyFromJSON(body.Policies.Server),
		ChannelPol:  policyFromJSON(body.Policies.Channel),
		Resolved:    policyFromJSON(body.Resolved),
		NextAt:      unixTime(body.NextAt),
		Supported:   stringsOrEmpty(body.Supported),
		Unsupported: stringsOrEmpty(body.Unsupported),
		ActiveRun:   runFromJSON(body.ActiveRun),
		Runs:        make([]RotationRun, 0, len(body.Runs)),
	}
	for i := range body.Runs {
		if run := runFromJSON(&body.Runs[i]); run != nil {
			view.Runs = append(view.Runs, *run)
		}
	}
	return view, nil
}

// StartRotation запускает пробный или настоящий прогон. dryRun=true ничего не
// меняет: ответ описывает план и причины отказа.
func (s *LocalService) StartRotation(ctx context.Context, serverID int64, dryRun bool) (RotationStart, error) {
	c, err := s.panelClient()
	if err != nil {
		return RotationStart{}, err
	}
	raw, err := c.StartRotation(ctx, serverID, dryRun)
	if err != nil {
		return RotationStart{}, panelError(err)
	}
	var body struct {
		WouldStart bool                `json:"would_start"`
		Plan       *rotationPlanJSON   `json:"plan"`
		Blocked    []rotationBlockJSON `json:"blocked"`
		Run        *rotationRunJSON    `json:"run"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return RotationStart{}, fmt.Errorf("ротация: не удалось разобрать ответ панели: %w", err)
	}
	start := RotationStart{
		DryRun:     dryRun,
		WouldStart: body.WouldStart,
		Plan:       planFromJSON(body.Plan),
		Blocked:    make([]RotationBlock, 0, len(body.Blocked)),
		Run:        runFromJSON(body.Run),
	}
	for _, b := range body.Blocked {
		start.Blocked = append(start.Blocked, RotationBlock{Component: b.Component, Reason: b.Reason})
	}
	return start, nil
}

// RotationRun читает прогресс запуска: счётчики и устройства.
func (s *LocalService) RotationRun(ctx context.Context, id int64) (RotationRunView, error) {
	if id <= 0 {
		return RotationRunView{}, fmt.Errorf("ротация: неверный id запуска")
	}
	c, err := s.panelClient()
	if err != nil {
		return RotationRunView{}, err
	}
	raw, err := c.RotationRun(ctx, id)
	if err != nil {
		return RotationRunView{}, panelError(err)
	}
	var body struct {
		Run     *rotationRunJSON `json:"run"`
		Devices []struct {
			DeviceID    string `json:"device_id"`
			State       string `json:"state"`
			AppliedAt   *int64 `json:"applied_at"`
			ConfirmedAt *int64 `json:"confirmed_at"`
			LastError   string `json:"last_error"`
		} `json:"devices"`
		Progress struct {
			Total     int `json:"total"`
			Pending   int `json:"pending"`
			Applied   int `json:"applied"`
			Confirmed int `json:"confirmed"`
			Timeout   int `json:"timeout"`
			Failed    int `json:"failed"`
		} `json:"progress"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return RotationRunView{}, fmt.Errorf("ротация: не удалось разобрать прогресс: %w", err)
	}
	run := runFromJSON(body.Run)
	if run == nil {
		return RotationRunView{}, fmt.Errorf("ротация: панель не вернула запуск #%d", id)
	}
	view := RotationRunView{
		Run:     *run,
		Devices: make([]RotationRunDevice, 0, len(body.Devices)),
		Progress: RotationProgress{
			Total:     body.Progress.Total,
			Pending:   body.Progress.Pending,
			Applied:   body.Progress.Applied,
			Confirmed: body.Progress.Confirmed,
			Timeout:   body.Progress.Timeout,
			Failed:    body.Progress.Failed,
		},
	}
	for _, d := range body.Devices {
		view.Devices = append(view.Devices, RotationRunDevice{
			DeviceID:    d.DeviceID,
			State:       d.State,
			AppliedAt:   unixTime(d.AppliedAt),
			ConfirmedAt: unixTime(d.ConfirmedAt),
			LastError:   d.LastError,
		})
	}
	return view, nil
}

// RotationAction управляет запуском: pause, resume, skip, abort.
func (s *LocalService) RotationAction(ctx context.Context, id int64, action string) error {
	switch action {
	case "pause", "resume", "skip", "abort":
	default:
		return fmt.Errorf("ротация: неизвестное действие %q", action)
	}
	c, err := s.panelClient()
	if err != nil {
		return err
	}
	if _, err := c.RotationRunAction(ctx, id, action); err != nil {
		return panelError(err)
	}
	return nil
}
