package tui

import (
	"context"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/maeneko/forgetting/internal/tui/service"
)

type fakeService struct {
	mu sync.Mutex

	overview    service.Overview
	overviewErr error

	journal    service.Journal
	journalErr error

	panel    service.Panel
	panelErr error

	actions    []service.Action
	actionsErr error

	performErr error
	performed  []service.ActionID

	channels      []service.Channel
	channelsErr   error
	channelCalls  []string
	channelErr    error
	rotation      service.RotationView
	rotationErr   error
	runViews      map[int64]service.RotationRunView
	runErr        error
	dryStart      service.RotationStart
	dryErr        error
	rotationCalls []string
	rotationErr2  error
	migrations    []service.MigrationView
	migrationsErr error
	migration     service.MigrationView
	migrationErr  error
	createdIDs    []string
	createErr     error
	migrationCall []string
	migrationErr2 error
}

func (f *fakeService) Overview(context.Context) (service.Overview, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.overview, f.overviewErr
}

func (f *fakeService) Journal(context.Context, int) (service.Journal, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.journal, f.journalErr
}

func (f *fakeService) Panel(context.Context) (service.Panel, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.panel, f.panelErr
}

func (f *fakeService) Maintenance(context.Context) ([]service.Action, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.actions, f.actionsErr
}

func (f *fakeService) Perform(_ context.Context, id service.ActionID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.performed = append(f.performed, id)
	return f.performErr
}

func (f *fakeService) Channels(context.Context) ([]service.Channel, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.channels, f.channelsErr
}

func (f *fakeService) ChannelAction(_ context.Context, name, action string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.channelCalls = append(f.channelCalls, name+":"+action)
	return f.channelErr
}

func (f *fakeService) Rotation(context.Context, int64) (service.RotationView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.rotation, f.rotationErr
}

func (f *fakeService) StartRotation(_ context.Context, _ int64, dryRun bool) (service.RotationStart, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if dryRun {
		return f.dryStart, f.dryErr
	}
	f.rotationCalls = append(f.rotationCalls, "start")
	return service.RotationStart{DryRun: false, Run: &service.RotationRun{ID: 7, State: "queued"}}, f.rotationErr2
}

func (f *fakeService) RotationRun(_ context.Context, id int64) (service.RotationRunView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if v, ok := f.runViews[id]; ok {
		return v, f.runErr
	}
	return service.RotationRunView{}, f.runErr
}

func (f *fakeService) RotationAction(_ context.Context, id int64, action string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rotationCalls = append(f.rotationCalls, action)
	return f.rotationErr2
}

func (f *fakeService) Migrations(context.Context, int64) ([]service.MigrationView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.migrations, f.migrationsErr
}

func (f *fakeService) Migration(context.Context, int64) (service.MigrationView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.migration, f.migrationErr
}

func (f *fakeService) CreateLegacySEN(_ context.Context, _ int64, toSlot string, _ bool) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.createdIDs = append(f.createdIDs, toSlot)
	return 42, f.createErr
}

func (f *fakeService) MigrationAction(_ context.Context, id int64, action string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.migrationCall = append(f.migrationCall, action)
	return f.migrationErr2
}

func fixtureOverview() service.Overview {
	return service.Overview{
		Brand:      "Forgetting",
		Channel:    "Beta",
		Version:    "0.6.0",
		Role:       "core",
		ServerName: "core",
		ServerIP:   "10.9.0.1",
		OSName:     "Ubuntu 24.04",
		Kernel:     "7.0.0-22-generic",
		Module:     "1.0.0",
		Tools:      "1.0.0",
		Gen:        "3.1",
		Peers:      12,
		Services: []service.ServiceInfo{
			{Name: "ctrl", Detail: ":3005", Status: service.StatusRunning},
			{Name: "ui", Detail: ":8080", Status: service.StatusRunning},
			{Name: "agent", Detail: "", Status: service.StatusNotConfigured},
		},
		Panel: service.Panel{
			Configured: true,
			URL:        "http://10.9.0.1:8080/panel-a1b2/",
			Status:     service.StatusRunning,
			SecretPath: true,
		},
	}
}

func fixtureActions() []service.Action {
	return []service.Action{{
		ID:          service.ActionRestartVPN,
		Title:       "Перезапустить VPN-интерфейс",
		Hint:        "awg1 · текущие сессии переподключатся",
		Confirm:     "Перезапустить awg1? Текущие сессии прервутся на несколько секунд.",
		Destructive: true,
	}}
}

func fixedNow() time.Time {
	return time.Date(2026, 12, 2, 12, 0, 0, 0, time.Local)
}

func fixtureChannels() []service.Channel {
	return []service.Channel{
		{
			Name: "awg1", Kind: "vpn", State: "up", Up: true, ListenPort: 51820, Subnet: "10.9",
			PublicKey: "AbCdEfGhIjKlMnOpQrStUvWxYz0123456789abcdef",
			Endpoint:  "10.9.0.1:51820", Peers: 2, PeersKnown: true,
			CreatedAt: fixedNow().Add(-30 * 24 * time.Hour),
			PeerList: []service.ChannelPeer{
				{PubKey: "peer-one-000000000000", IP: "10.9.0.7", Owner: "iPhone", Online: true, LastHandshake: fixedNow().Add(-20 * time.Second)},
				{PubKey: "peer-two-000000000000", IP: "10.9.0.8", Owner: "MacBook"},
			},
		},
		{
			Name: "sen0", Kind: "sen", State: "down", Up: false, ListenPort: 51821, Subnet: "10.10",
			PublicKey: "ZzYyXxWwVvUuTtSsRrQqPpOoNnMmLlKkJj", Endpoint: "10.9.0.1:51821",
			Peers: 0, PeersKnown: true, CreatedAt: fixedNow().Add(-7 * 24 * time.Hour),
		},
	}
}

func fixtureRotation() service.RotationView {
	policy := &service.RotationPolicy{
		ID: 1, Scope: "global", Enabled: true, Preset: "safe",
		Components:  []string{"i1", "psk", "device_key"},
		IntervalMin: 60 * time.Hour, IntervalMax: 120 * time.Hour,
		CohortTotal: 3, CohortIndex: 1, NextAt: fixedNow().Add(72 * time.Hour),
	}
	return service.RotationView{
		ServerID:    0,
		Channel:     "awg1",
		Global:      policy,
		Resolved:    policy,
		Supported:   []string{"i1", "psk", "device_key"},
		Unsupported: []string{"server_key"},
		NextAt:      policy.NextAt,
		Runs: []service.RotationRun{{
			ID: 11, PolicyID: 1, Slot: "awg1", State: "done", Result: "ok",
			Components: []string{"i1", "psk", "device_key"},
			StartedAt:  fixedNow().Add(-48 * time.Hour), FinishedAt: fixedNow().Add(-47 * time.Hour),
		}},
	}
}

func fixtureRotationRun() service.RotationRunView {
	return service.RotationRunView{
		Run: service.RotationRun{
			ID: 11, PolicyID: 1, Slot: "awg1", State: "done", Result: "ok",
			StartedAt: fixedNow().Add(-48 * time.Hour), FinishedAt: fixedNow().Add(-47 * time.Hour),
		},
		Progress: service.RotationProgress{Total: 3, Confirmed: 3},
		Devices: []service.RotationRunDevice{
			{DeviceID: "101", State: "confirmed"},
			{DeviceID: "102", State: "confirmed"},
			{DeviceID: "103", State: "confirmed"},
		},
	}
}

func fixtureMigrations() []service.MigrationView {
	return []service.MigrationView{
		{
			ID: 41, State: "running", Total: 3, Done: 1, Failed: 0,
			From: "awg1", To: "sen0", Reason: "legacy-sen",
			CreatedAt: fixedNow().Add(-10 * time.Minute),
			Moves: []service.MigrationMove{
				{ID: 1, DeviceID: "101", FromSlot: "awg1", ToSlot: "sen0", State: "confirmed"},
				{ID: 2, DeviceID: "102", FromSlot: "awg1", ToSlot: "sen0", State: "pending"},
				{ID: 3, DeviceID: "103", FromSlot: "awg1", ToSlot: "sen0", State: "pending"},
			},
		},
		{
			ID: 40, State: "done", Total: 2, Done: 2,
			From: "awg1", To: "sen0", Reason: "legacy-sen",
			CreatedAt: fixedNow().Add(-3 * time.Hour), FinishedAt: fixedNow().Add(-2 * time.Hour),
		},
	}
}

func fixtureService() *fakeService {
	rotation := fixtureRotation()
	migrations := fixtureMigrations()
	return &fakeService{
		overview: fixtureOverview(),
		journal: service.Journal{
			KeepDays: 90,
			Events: []service.Connection{
				{At: fixedNow().Add(-8 * time.Second), Event: "connect", Name: "iPhone", IP: "10.9.0.7"},
				{At: fixedNow().Add(-2 * time.Minute), Event: "disconnect", Name: "MacBook", IP: "10.9.0.8", Duration: 2 * time.Minute, Rx: 1200, Tx: 340},
			},
		},
		panel:         fixtureOverview().Panel,
		actions:       fixtureActions(),
		channels:      fixtureChannels(),
		rotation:      rotation,
		runViews:      map[int64]service.RotationRunView{11: fixtureRotationRun()},
		migrations:    migrations,
		migration:     migrations[0],
		dryStart:      service.RotationStart{DryRun: true, WouldStart: true, Plan: &service.RotationPlan{Preset: "safe", Components: []string{"i1", "psk"}, CohortIndex: 1, CohortTotal: 3}},
		migrationErr2: nil,
	}
}

func fixtureModel(t *testing.T, opts Options) Model {
	m, _ := fixtureModelSvc(t, opts)
	return m
}

func fixtureModelSvc(t *testing.T, opts Options) (Model, *fakeService) {
	t.Helper()
	if opts.Dumb {
		opts.NoColor = true
	}
	fs := fixtureService()
	m := newModel(fs, opts)
	m.width, m.height = 80, 24
	m.now = fixedNow
	m.overview = ptr(fixtureOverview())
	m.journal = ptr(service.Journal{KeepDays: 90})
	m.recent = ptr(fs.journal)
	m.panel = ptr(fixtureOverview().Panel)
	m.actions = fixtureActions()
	m.channels = fixtureChannels()
	m.rotation = ptr(fixtureRotation())
	m.rotationRun = ptr(fixtureRotationRun())
	m.migrations = fixtureMigrations()
	m.migration = ptr(fixtureMigrations()[0])
	for s := ScreenOverview; s <= ScreenMaintenance; s++ {
		m.loaded[s] = true
	}
	return m, fs
}

func ptr[T any](v T) *T { return &v }

func key(s string) tea.KeyMsg {
	switch s {
	case "enter":
		return tea.KeyMsg{Type: tea.KeyEnter}
	case "esc":
		return tea.KeyMsg{Type: tea.KeyEsc}
	case "up":
		return tea.KeyMsg{Type: tea.KeyUp}
	case "down":
		return tea.KeyMsg{Type: tea.KeyDown}
	case "left":
		return tea.KeyMsg{Type: tea.KeyLeft}
	case "right":
		return tea.KeyMsg{Type: tea.KeyRight}
	case "tab":
		return tea.KeyMsg{Type: tea.KeyTab}
	case "ctrl+c":
		return tea.KeyMsg{Type: tea.KeyCtrlC}
	default:
		return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)}
	}
}

func press(m Model, s string) (Model, bool) {
	updated, cmd := m.Update(key(s))
	return updated.(Model), cmd != nil
}

// runCmd прогоняет одну команду и доставляет её сообщение в модель.
func runCmd(t *testing.T, m Model, cmd tea.Cmd) Model {
	t.Helper()
	if cmd == nil {
		t.Fatal("команда не создана")
	}
	updated, _ := m.Update(cmd())
	return updated.(Model)
}
