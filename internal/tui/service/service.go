// Package service — данные для TUI: снимок состояния сервера, журнал подключений
// и доступные действия обслуживания. TUI не ходит в systemctl/awg и не запускает
// install.sh: всё, что можно, приходит из локального awg-ctrl по HTTP.
package service

import (
	"context"
	"errors"
	"time"
)

// Status — состояние сервиса или проверяемой точки. Цвет в TUI — не единственный
// носитель: у каждого статуса есть слово.
type Status int

const (
	StatusUnknown Status = iota
	StatusRunning
	StatusStopped
	StatusWarning
	StatusNotConfigured
)

// Word — подпись статуса для человека.
func (s Status) Word() string {
	switch s {
	case StatusRunning:
		return "работает"
	case StatusStopped:
		return "остановлен"
	case StatusWarning:
		return "предупреждение"
	case StatusNotConfigured:
		return "не настроен"
	default:
		return "нет данных"
	}
}

// ServiceInfo — одна строка сервиса в «Обзоре».
type ServiceInfo struct {
	Name   string // ctrl | ui | agent
	Detail string // :3005, :8080, WSS
	Status Status
}

// Panel — адрес панели и её доступность.
type Panel struct {
	Configured bool
	URL        string
	Status     Status
	SecretPath bool
}

// Overview — снимок для главного экрана. Version и Brand берутся из окружения
// установки, остальное — из /health локального awg-ctrl и локальной системы.
type Overview struct {
	Brand   string
	Channel string
	Version string

	Role       string // core | node
	ServerName string
	ServerIP   string

	OSName string
	Kernel string

	Module string
	Tools  string
	Gen    string
	Peers  int

	Services []ServiceInfo
	Panel    Panel
}

// Connection — событие журнала подключений (GET /api/connlog).
type Connection struct {
	At       time.Time
	Event    string // connect | disconnect
	Name     string
	Owner    string
	IP       string
	PubKey   string
	Duration time.Duration
	Rx       int64
	Tx       int64
}

// Journal — последние события и границы хранения.
type Journal struct {
	Events   []Connection
	Since    time.Time
	KeepDays int
}

// ActionID — стабильный идентификатор действия обслуживания.
type ActionID string

const (
	// ActionRestartVPN — перезапуск интерфейса через awg-ctrl (POST /awg/restart).
	ActionRestartVPN ActionID = "vpn.restart"
)

// Action — действие, которое TUI показывает только тогда, когда сервисный слой
// действительно умеет его выполнить.
type Action struct {
	ID          ActionID
	Title       string
	Hint        string
	Confirm     string
	Destructive bool
}

// Service — всё, что TUI знает о сервере. Реализация не должна вызывать
// внешние команды; ошибки возвращаются как обычные значения.
type Service interface {
	Overview(ctx context.Context) (Overview, error)
	Journal(ctx context.Context, limit int) (Journal, error)
	Panel(ctx context.Context) (Panel, error)
	Maintenance(ctx context.Context) ([]Action, error)
	Perform(ctx context.Context, id ActionID) error

	Channels(ctx context.Context) ([]Channel, error)
	ChannelAction(ctx context.Context, name, action string) error

	Rotation(ctx context.Context, serverID int64) (RotationView, error)
	StartRotation(ctx context.Context, serverID int64, dryRun bool) (RotationStart, error)
	RotationRun(ctx context.Context, id int64) (RotationRunView, error)
	RotationAction(ctx context.Context, id int64, action string) error

	Migrations(ctx context.Context, serverID int64) ([]MigrationView, error)
	Migration(ctx context.Context, id int64) (MigrationView, error)
	CreateLegacySEN(ctx context.Context, serverID int64, toSlot string, hard bool) (int64, error)
	MigrationAction(ctx context.Context, id int64, action string) error
}

// ErrUnsupported — действие не подключено к сервисному слою. Интерфейс не
// показывает такие кнопки, но ошибка остаётся для будущих вызовов.
var ErrUnsupported = errors.New("действие не поддерживается сервисным слоем")

// ErrNoPanel — панель на этой машине не настроена: нет адреса или учётных
// данных. TUI показывает эту ошибку честно и не подставляет фиктивные данные.
var ErrNoPanel = errors.New("панель не настроена")
