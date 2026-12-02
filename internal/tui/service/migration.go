package service

// Перенос SEN: TUI читает задания /ui/migrations и управляет ими через панель.
// Ключи устройств и PSK панель наружу не отдаёт, поэтому и TUI их не увидит.

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// MigrationMove — перенос одного устройства.
type MigrationMove struct {
	ID          int64
	DeviceID    string
	FromSlot    string
	ToSlot      string
	State       string
	Attempts    int
	LastError   string
	CreatedAt   time.Time
	UpdatedAt   time.Time
	StartedAt   time.Time
	ConfirmedAt time.Time
}

// MigrationView — задание переноса legacy-SEN.
type MigrationView struct {
	ID         int64
	ServerID   int64
	State      string
	Total      int
	Done       int
	Failed     int
	From       string
	To         string
	Reason     string
	Error      string
	Hard       bool
	CreatedAt  time.Time
	FinishedAt time.Time
	Moves      []MigrationMove
}

func migrationFromJSON(body *struct {
	ID         int64  `json:"id"`
	ServerID   int64  `json:"server_id"`
	State      string `json:"state"`
	Total      int    `json:"total"`
	Done       int    `json:"done"`
	Failed     int    `json:"failed"`
	From       string `json:"from"`
	To         string `json:"to"`
	Reason     string `json:"reason"`
	Hard       bool   `json:"hard"`
	Error      string `json:"error"`
	CreatedAt  *int64 `json:"created_at"`
	FinishedAt *int64 `json:"finished_at"`
	Moves      []struct {
		ID          int64   `json:"id"`
		DeviceID    int64   `json:"device_id"`
		FromSlot    *string `json:"from_slot"`
		ToSlot      string  `json:"to_slot"`
		State       string  `json:"state"`
		Attempts    int     `json:"attempts"`
		LastError   *string `json:"last_error"`
		CreatedAt   *int64  `json:"created_at"`
		UpdatedAt   *int64  `json:"updated_at"`
		StartedAt   *int64  `json:"started_at"`
		ConfirmedAt *int64  `json:"confirmed_at"`
	} `json:"moves"`
}) MigrationView {
	v := MigrationView{
		ID:         body.ID,
		ServerID:   body.ServerID,
		State:      body.State,
		Total:      body.Total,
		Done:       body.Done,
		Failed:     body.Failed,
		From:       body.From,
		To:         body.To,
		Reason:     body.Reason,
		Hard:       body.Hard,
		Error:      body.Error,
		CreatedAt:  unixTime(body.CreatedAt),
		FinishedAt: unixTime(body.FinishedAt),
		Moves:      make([]MigrationMove, 0, len(body.Moves)),
	}
	for _, m := range body.Moves {
		move := MigrationMove{
			ID:          m.ID,
			DeviceID:    fmt.Sprintf("%d", m.DeviceID),
			ToSlot:      m.ToSlot,
			State:       m.State,
			Attempts:    m.Attempts,
			CreatedAt:   unixTime(m.CreatedAt),
			UpdatedAt:   unixTime(m.UpdatedAt),
			StartedAt:   unixTime(m.StartedAt),
			ConfirmedAt: unixTime(m.ConfirmedAt),
		}
		if m.FromSlot != nil {
			move.FromSlot = *m.FromSlot
		}
		if m.LastError != nil {
			move.LastError = *m.LastError
		}
		v.Moves = append(v.Moves, move)
	}
	return v
}

// migrationJobBody — общий разбор для списка и одного задания панели.
type migrationJobBody = struct {
	ID         int64  `json:"id"`
	ServerID   int64  `json:"server_id"`
	State      string `json:"state"`
	Total      int    `json:"total"`
	Done       int    `json:"done"`
	Failed     int    `json:"failed"`
	From       string `json:"from"`
	To         string `json:"to"`
	Reason     string `json:"reason"`
	Hard       bool   `json:"hard"`
	Error      string `json:"error"`
	CreatedAt  *int64 `json:"created_at"`
	FinishedAt *int64 `json:"finished_at"`
	Moves      []struct {
		ID          int64   `json:"id"`
		DeviceID    int64   `json:"device_id"`
		FromSlot    *string `json:"from_slot"`
		ToSlot      string  `json:"to_slot"`
		State       string  `json:"state"`
		Attempts    int     `json:"attempts"`
		LastError   *string `json:"last_error"`
		CreatedAt   *int64  `json:"created_at"`
		UpdatedAt   *int64  `json:"updated_at"`
		StartedAt   *int64  `json:"started_at"`
		ConfirmedAt *int64  `json:"confirmed_at"`
	} `json:"moves"`
}

// Migrations читает GET /ui/migrations?server=<id>. serverID 0 — все серверы
// (так это поле понимает панель).
func (s *LocalService) Migrations(ctx context.Context, serverID int64) ([]MigrationView, error) {
	c, err := s.panelClient()
	if err != nil {
		return nil, err
	}
	raw, err := c.Migrations(ctx, serverID)
	if err != nil {
		return nil, panelError(err)
	}
	var body struct {
		Jobs []migrationJobBody `json:"jobs"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, fmt.Errorf("перенос: не удалось разобрать список заданий: %w", err)
	}
	out := make([]MigrationView, 0, len(body.Jobs))
	for i := range body.Jobs {
		out = append(out, migrationFromJSON(&body.Jobs[i]))
	}
	return out, nil
}

// Migration читает одно задание с переносами устройств.
func (s *LocalService) Migration(ctx context.Context, id int64) (MigrationView, error) {
	if id <= 0 {
		return MigrationView{}, fmt.Errorf("перенос: неверный id задания")
	}
	c, err := s.panelClient()
	if err != nil {
		return MigrationView{}, err
	}
	raw, err := c.Migration(ctx, id)
	if err != nil {
		return MigrationView{}, panelError(err)
	}
	var body migrationJobBody
	if err := json.Unmarshal(raw, &body); err != nil {
		return MigrationView{}, fmt.Errorf("перенос: не удалось разобрать задание: %w", err)
	}
	return migrationFromJSON(&body), nil
}

// CreateLegacySEN ставит задание переноса. Панель сама делает preflight и
// возвращает существующее задание при повторе с той же целью.
func (s *LocalService) CreateLegacySEN(ctx context.Context, serverID int64, toSlot string, hard bool) (int64, error) {
	if toSlot == "" {
		return 0, fmt.Errorf("перенос: не выбран целевой канал")
	}
	c, err := s.panelClient()
	if err != nil {
		return 0, err
	}
	raw, err := c.CreateLegacySEN(ctx, serverID, toSlot, hard)
	if err != nil {
		return 0, panelError(err)
	}
	var body struct {
		JobID int64 `json:"job_id"`
		Total int   `json:"total"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return 0, fmt.Errorf("перенос: не удалось разобрать ответ панели: %w", err)
	}
	if body.JobID <= 0 {
		return 0, fmt.Errorf("перенос: панель не вернула id задания")
	}
	return body.JobID, nil
}

// MigrationAction управляет заданием: start, retry, abort.
func (s *LocalService) MigrationAction(ctx context.Context, id int64, action string) error {
	switch action {
	case "start", "retry", "abort":
	default:
		return fmt.Errorf("перенос: неизвестное действие %q", action)
	}
	if id <= 0 {
		return fmt.Errorf("перенос: неверный id задания")
	}
	c, err := s.panelClient()
	if err != nil {
		return err
	}
	if _, err := c.MigrationAction(ctx, id, action); err != nil {
		return panelError(err)
	}
	return nil
}
