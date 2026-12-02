package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// panelStub — панель с логином и подменой ответов по пути.
type panelStub struct {
	t       *testing.T
	logins  atomic.Int32
	handler func(w http.ResponseWriter, r *http.Request, body []byte)
}

func newPanelStub(t *testing.T, handler func(w http.ResponseWriter, r *http.Request, body []byte)) (*httptest.Server, *panelStub) {
	t.Helper()
	stub := &panelStub{t: t, handler: handler}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/login" {
			stub.logins.Add(1)
			json.NewEncoder(w).Encode(map[string]any{"token": "panel-token"})
			return
		}
		if r.Header.Get("Authorization") != "Bearer panel-token" {
			w.WriteHeader(http.StatusUnauthorized)
			json.NewEncoder(w).Encode(map[string]any{"error": "unauthorized"})
			return
		}
		if stub.handler != nil {
			stub.handler(w, r, body)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, stub
}

func panelService(url string) *LocalService {
	return NewLocalWith(LocalConfig{
		CtrlURL:   "http://127.0.0.1:1",
		AuthToken: "test-token",
		PanelURL:  url,
		PanelUser: "admin",
		PanelPass: "secret",
	})
}

func TestChannelsParsesSlotsAndPeers(t *testing.T) {
	ctrl := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/slots":
			json.NewEncoder(w).Encode(map[string]any{"slots": []map[string]any{{
				"name": "awg1", "kind": "vpn", "listen_port": 51820, "subnet": "10.9",
				"public_key": "pub-awg1", "state": "up", "up": true, "peers": 2,
				"created_at": 1700000000, "endpoint": "10.9.0.1:51820",
			}}})
		case "/api/peers":
			if got := r.URL.Query().Get("slot"); got != "awg1" {
				t.Errorf("slot = %q", got)
			}
			json.NewEncoder(w).Encode(map[string]any{"peers": []map[string]any{
				{"pub_key": "peer-a", "ip": "10.9.0.7", "owner": "iPhone", "online": true, "lastHandshake": 1700000100, "rx": 100, "tx": 50},
				{"pub_key": "peer-b", "ip": "10.9.0.8", "online": false},
			}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer ctrl.Close()

	s := NewLocalWith(LocalConfig{CtrlURL: ctrl.URL, AuthToken: "test-token"})
	channels, err := s.Channels(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(channels) != 1 {
		t.Fatalf("каналы: %+v", channels)
	}
	ch := channels[0]
	if ch.Name != "awg1" || ch.Kind != "vpn" || !ch.Up || ch.ListenPort != 51820 || ch.Peers != 2 {
		t.Fatalf("канал: %+v", ch)
	}
	if ch.PublicKey != "pub-awg1" || ch.Endpoint != "10.9.0.1:51820" {
		t.Fatalf("ключ/endpoint: %+v", ch)
	}
	if !ch.PeersKnown || len(ch.PeerList) != 2 || ch.PeerList[0].Owner != "iPhone" || !ch.PeerList[0].Online {
		t.Fatalf("пиры: %+v", ch.PeerList)
	}
	if ch.PeerList[0].LastHandshake.IsZero() {
		t.Fatal("handshake не разобран")
	}
}

func TestChannelsUnauthorized(t *testing.T) {
	ctrl := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		json.NewEncoder(w).Encode(map[string]any{"error": "unauthorized"})
	}))
	defer ctrl.Close()

	s := NewLocalWith(LocalConfig{CtrlURL: ctrl.URL, AuthToken: "bad"})
	if _, err := s.Channels(context.Background()); err == nil {
		t.Fatal("401 не вернул ошибку")
	}
}

func TestChannelAction(t *testing.T) {
	var calls atomic.Int32
	ctrl := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("метод %s", r.Method)
		}
		if r.URL.Path != "/api/slots/sen0/down" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		calls.Add(1)
		json.NewEncoder(w).Encode(map[string]any{"name": "sen0", "state": "down"})
	}))
	defer ctrl.Close()

	s := NewLocalWith(LocalConfig{CtrlURL: ctrl.URL, AuthToken: "test-token"})
	if err := s.ChannelAction(context.Background(), "sen0", "down"); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatalf("вызовов %d", calls.Load())
	}
	if err := s.ChannelAction(context.Background(), "sen0", "sideways"); err == nil {
		t.Fatal("неизвестное действие принято")
	}
	if err := s.ChannelAction(context.Background(), "nope", "up"); err == nil {
		t.Fatal("404 не вернул ошибку")
	}
}

func TestRotationParsesOverview(t *testing.T) {
	srv, stub := newPanelStub(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
		if r.URL.Path != "/ui/rotation" {
			http.NotFound(w, r)
			return
		}
		if got := r.URL.Query().Get("server"); got != "0" {
			t.Errorf("server = %q", got)
		}
		json.NewEncoder(w).Encode(map[string]any{
			"server_id": 0, "channel": "awg1",
			"policies": map[string]any{
				"global": map[string]any{
					"id": 1, "scope": "global", "enabled": true, "preset": "safe",
					"components": []string{"i1", "psk"}, "interval_min_hours": 60,
					"interval_max_hours": 120, "cohort_total": 3, "cohort_index": 1,
					"next_at": 1700000000,
				},
				"server": nil, "channel": nil,
			},
			"resolved": map[string]any{
				"id": 1, "scope": "global", "enabled": true, "preset": "safe",
				"components": []string{"i1", "psk"}, "interval_min_hours": 60,
				"interval_max_hours": 120, "cohort_total": 3, "cohort_index": 1,
				"next_at": 1700000000,
			},
			"next_at":                1700000000,
			"supported_components":   []string{"i1", "psk"},
			"unsupported_components": []string{"server_key"},
			"active_run":             nil,
			"runs": []map[string]any{{
				"id": 11, "policy_id": 1, "slot": "awg1", "state": "done", "result": "ok",
				"components": []string{"i1"}, "started_at": 1699990000, "finished_at": 1699993600,
				"error": "", "notes": []string{"канал перезапущен"},
			}},
		})
	})
	defer srv.Close()

	s := panelService(srv.URL)
	view, err := s.Rotation(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if view.ServerID != 0 || view.Channel != "awg1" {
		t.Fatalf("обзор: %+v", view)
	}
	if view.Resolved == nil || !view.Resolved.Enabled || view.Resolved.Preset != "safe" {
		t.Fatalf("resolved: %+v", view.Resolved)
	}
	if view.Resolved.IntervalMin != 60*time.Hour || view.Resolved.NextAt.IsZero() {
		t.Fatalf("интервал/next: %+v", view.Resolved)
	}
	if len(view.Runs) != 1 || view.Runs[0].ID != 11 || len(view.Runs[0].Notes) != 1 {
		t.Fatalf("запуски: %+v", view.Runs)
	}
	if view.NextAt.IsZero() || len(view.Unsupported) != 1 {
		t.Fatalf("next/unsupported: %+v", view)
	}
	if stub.logins.Load() != 1 {
		t.Fatalf("логинов %d", stub.logins.Load())
	}
}

func TestRotationUnauthorized(t *testing.T) {
	var logins atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/login" {
			logins.Add(1)
			json.NewEncoder(w).Encode(map[string]any{"token": "panel-token"})
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		json.NewEncoder(w).Encode(map[string]any{"error": "unauthorized"})
	}))
	defer srv.Close()

	s := panelService(srv.URL)
	_, err := s.Rotation(context.Background(), 0)
	if err == nil {
		t.Fatal("401 не вернул ошибку")
	}
	if !strings.Contains(err.Error(), "UI_USER") {
		t.Fatalf("ошибка без подсказки: %v", err)
	}
	if logins.Load() != 2 {
		t.Fatalf("логинов %d, ожидалось 2 (повтор после 401)", logins.Load())
	}
}

func TestRotationServerError(t *testing.T) {
	srv, _ := newPanelStub(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]any{"error": "boom"})
	})
	defer srv.Close()

	s := panelService(srv.URL)
	if _, err := s.Rotation(context.Background(), 0); err == nil {
		t.Fatal("500 не вернул ошибку")
	}
}

func TestRotationRunAndActions(t *testing.T) {
	var pauseCalls atomic.Int32
	srv, _ := newPanelStub(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/ui/rotation/runs/12":
			json.NewEncoder(w).Encode(map[string]any{
				"run": map[string]any{"id": 12, "policy_id": 1, "state": "running", "slot": "awg1"},
				"devices": []map[string]any{
					{"device_id": "1", "state": "confirmed"},
					{"device_id": "2", "state": "pending"},
				},
				"progress": map[string]any{"total": 2, "pending": 1, "applied": 0, "confirmed": 1, "timeout": 0, "failed": 0},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/ui/rotation/runs/12/pause":
			pauseCalls.Add(1)
			json.NewEncoder(w).Encode(map[string]any{"ok": true})
		default:
			http.NotFound(w, r)
		}
	})
	defer srv.Close()

	s := panelService(srv.URL)
	run, err := s.RotationRun(context.Background(), 12)
	if err != nil {
		t.Fatal(err)
	}
	if run.Run.ID != 12 || run.Progress.Total != 2 || run.Progress.Confirmed != 1 || len(run.Devices) != 2 {
		t.Fatalf("прогресс: %+v", run)
	}
	if err := s.RotationAction(context.Background(), 12, "pause"); err != nil {
		t.Fatal(err)
	}
	if pauseCalls.Load() != 1 {
		t.Fatalf("pause вызван %d раз", pauseCalls.Load())
	}
	if err := s.RotationAction(context.Background(), 12, "delete"); err == nil {
		t.Fatal("неизвестное действие принято")
	}
}

func TestStartRotationDryRunBody(t *testing.T) {
	var body atomic.Value
	srv, _ := newPanelStub(t, func(w http.ResponseWriter, r *http.Request, raw []byte) {
		if r.Method != http.MethodPost || r.URL.Path != "/ui/rotation/start" {
			http.NotFound(w, r)
			return
		}
		body.Store(string(raw))
		json.NewEncoder(w).Encode(map[string]any{
			"plan": map[string]any{
				"preset": "safe", "components": []string{"i1", "psk"},
				"cohort":    map[string]any{"index": 0, "total": 3, "devices": []string{"1", "2"}},
				"supported": []string{"i1", "psk"}, "unsupported": []string{"server_key"},
			},
			"would_start": true,
			"blocked":     []any{},
		})
	})
	defer srv.Close()

	s := panelService(srv.URL)
	start, err := s.StartRotation(context.Background(), 0, true)
	if err != nil {
		t.Fatal(err)
	}
	if !start.WouldStart || start.Plan == nil || start.Plan.CohortTotal != 3 || len(start.Plan.Devices) != 2 {
		t.Fatalf("старт: %+v", start)
	}
	raw, _ := body.Load().(string)
	if !strings.Contains(raw, `"dry_run":true`) || !strings.Contains(raw, `"server_id":0`) {
		t.Fatalf("тело запроса: %s", raw)
	}
}

func TestMigrationsParsesJobs(t *testing.T) {
	srv, _ := newPanelStub(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
		if r.Method == http.MethodGet && r.URL.Path == "/ui/migrations" {
			if got := r.URL.Query().Get("server"); got != "0" {
				t.Errorf("server = %q", got)
			}
			json.NewEncoder(w).Encode(map[string]any{"jobs": []map[string]any{{
				"id": 41, "server_id": 0, "state": "running", "total": 2, "done": 1, "failed": 0,
				"from": "awg1", "to": "sen0", "reason": "legacy-sen", "hard": false,
				"created_at": 1700000000, "finished_at": nil,
				"moves": []map[string]any{{
					"id": 1, "device_id": 101, "from_slot": "awg1", "to_slot": "sen0",
					"state": "confirmed", "attempts": 1, "last_error": nil,
					"created_at": 1700000000, "updated_at": 1700000100,
					"started_at": 1700000050, "confirmed_at": 1700000100,
				}},
			}}})
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/ui/migrations/41" {
			json.NewEncoder(w).Encode(map[string]any{
				"id": 41, "server_id": 0, "state": "running", "total": 2, "done": 1,
				"from": "awg1", "to": "sen0", "moves": []any{},
			})
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/ui/migrations/legacy-sen" {
			json.NewEncoder(w).Encode(map[string]any{"job_id": 42, "total": 3})
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/ui/migrations/42/retry" {
			json.NewEncoder(w).Encode(map[string]any{"ok": true})
			return
		}
		http.NotFound(w, r)
	})
	defer srv.Close()

	s := panelService(srv.URL)
	jobs, err := s.Migrations(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 || jobs[0].ID != 41 || jobs[0].State != "running" || jobs[0].Done != 1 {
		t.Fatalf("задания: %+v", jobs)
	}
	if len(jobs[0].Moves) != 1 || jobs[0].Moves[0].DeviceID != "101" || jobs[0].Moves[0].State != "confirmed" {
		t.Fatalf("переносы: %+v", jobs[0].Moves)
	}
	if jobs[0].CreatedAt.IsZero() {
		t.Fatal("created_at не разобран")
	}

	one, err := s.Migration(context.Background(), 41)
	if err != nil || one.ID != 41 || one.To != "sen0" {
		t.Fatalf("задание: %+v, %v", one, err)
	}

	id, err := s.CreateLegacySEN(context.Background(), 0, "sen0", false)
	if err != nil || id != 42 {
		t.Fatalf("создание: id=%d, %v", id, err)
	}
	if err := s.MigrationAction(context.Background(), 42, "retry"); err != nil {
		t.Fatal(err)
	}
	if err := s.MigrationAction(context.Background(), 42, "explode"); err == nil {
		t.Fatal("неизвестное действие принято")
	}
}

func TestMigrationsUnauthorized(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/login" {
			json.NewEncoder(w).Encode(map[string]any{"token": "panel-token"})
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		json.NewEncoder(w).Encode(map[string]any{"error": "unauthorized"})
	}))
	defer srv.Close()

	s := panelService(srv.URL)
	if _, err := s.Migrations(context.Background(), 0); err == nil {
		t.Fatal("401 не вернул ошибку")
	}
}

func TestPanelEndpointsNotConfigured(t *testing.T) {
	ctx := context.Background()
	if _, err := NewLocalWith(LocalConfig{}).Rotation(ctx, 0); !errors.Is(err, ErrNoPanel) {
		t.Fatalf("без адреса: %v", err)
	}
	if _, err := NewLocalWith(LocalConfig{PanelURL: "http://127.0.0.1:1/"}).Migrations(ctx, 0); !errors.Is(err, ErrNoPanel) {
		t.Fatalf("без учётных данных: %v", err)
	}
	if _, err := NewLocalWith(LocalConfig{PanelURL: "http://127.0.0.1:1/"}).CreateLegacySEN(ctx, 0, "sen0", false); !errors.Is(err, ErrNoPanel) {
		t.Fatalf("создание без панели: %v", err)
	}
}
