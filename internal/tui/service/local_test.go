package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestPanelURLKeepsSecretPath(t *testing.T) {
	env := map[string]string{"UI_PORT": "8080", "SERVER_IP": "10.9.0.1", "UI_PREFIX": "panel-a1b2"}
	if got, want := panelURL(env), "http://10.9.0.1:8080/panel-a1b2/"; got != want {
		t.Fatalf("panelURL = %q, want %q", got, want)
	}
}

func TestOverviewJournalAndRestart(t *testing.T) {
	var restarted atomic.Int32
	ctrl := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			json.NewEncoder(w).Encode(map[string]any{
				"status": "ok", "server": "core", "ip": "10.9.0.1", "gen": "3.1",
				"awg": map[string]any{"status": "ok", "peers": 12, "module": "1.0.0", "tools": "1.0.0"},
			})
		case "/api/connlog":
			if r.Header.Get("Authorization") != "Bearer test-token" {
				w.WriteHeader(401)
				json.NewEncoder(w).Encode(map[string]any{"error": "unauthorized"})
				return
			}
			json.NewEncoder(w).Encode(map[string]any{
				"events": []map[string]any{
					{"at": 1700000000, "event": "connect", "pub_key": "abcdefghijklmnop", "name": "iPhone", "ip": "10.9.0.7"},
					{"at": 1699999800, "event": "disconnect", "pub_key": "abcdefghijklmnop", "name": "iPhone", "ip": "10.9.0.7", "duration": 120, "rx": 1234, "tx": 567},
				},
				"since": 1690000000, "keep_days": 90,
			})
		case "/awg/restart":
			if r.Method != http.MethodPost {
				t.Errorf("restart: метод %s", r.Method)
			}
			restarted.Add(1)
			json.NewEncoder(w).Encode(map[string]any{"success": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer ctrl.Close()

	panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer panel.Close()

	s := NewLocalWith(LocalConfig{
		CtrlURL:         ctrl.URL,
		AuthToken:       "test-token",
		PanelURL:        "http://10.9.0.1:8080/panel-a1b2/",
		PanelProbeURL:   panel.URL,
		PanelPort:       "8080",
		PanelSecret:     true,
		ServerName:      "core",
		ServerIP:        "10.9.0.1",
		Role:            "core",
		OSName:          "Ubuntu 24.04",
		Kernel:          "7.0.0-22",
		Brand:           "Forgetting",
		Channel:         "Beta",
		Version:         "0.6.0",
		AgentConfigured: false,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	ov, err := s.Overview(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if ov.ServerName != "core" || ov.ServerIP != "10.9.0.1" || ov.Peers != 12 || ov.Module != "1.0.0" {
		t.Fatalf("обзор: %+v", ov)
	}
	if len(ov.Services) != 3 {
		t.Fatalf("сервисы: %+v", ov.Services)
	}
	if ov.Services[0].Status != StatusRunning || ov.Services[1].Status != StatusRunning || ov.Services[2].Status != StatusNotConfigured {
		t.Fatalf("статусы: %+v", ov.Services)
	}
	if ov.Panel.Status != StatusRunning || !ov.Panel.SecretPath {
		t.Fatalf("панель: %+v", ov.Panel)
	}

	j, err := s.Journal(ctx, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(j.Events) != 2 {
		t.Fatalf("события: %+v", j.Events)
	}
	if j.Events[0].Name != "iPhone" || j.Events[0].Event != "connect" {
		t.Fatalf("первое событие: %+v", j.Events[0])
	}
	if j.Events[1].Duration != 2*time.Minute || j.Events[1].Rx != 1234 {
		t.Fatalf("второе событие: %+v", j.Events[1])
	}
	if j.KeepDays != 90 || j.Since.IsZero() {
		t.Fatalf("журнал: %+v", j)
	}

	actions, err := s.Maintenance(ctx)
	if err != nil || len(actions) != 1 || actions[0].ID != ActionRestartVPN {
		t.Fatalf("действия: %+v, %v", actions, err)
	}
	if err := s.Perform(ctx, ActionRestartVPN); err != nil {
		t.Fatal(err)
	}
	if restarted.Load() != 1 {
		t.Fatalf("restart вызван %d раз", restarted.Load())
	}
	if err := s.Perform(ctx, "unknown"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("неизвестное действие: %v", err)
	}
}

func TestOverviewDegraded(t *testing.T) {
	ctrl := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			w.WriteHeader(http.StatusServiceUnavailable)
			json.NewEncoder(w).Encode(map[string]any{
				"status": "degraded", "server": "core", "ip": "10.9.0.1",
				"awg": map[string]any{"status": "down", "module": "1.0.0"},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer ctrl.Close()

	s := NewLocalWith(LocalConfig{CtrlURL: ctrl.URL, Role: "core"})
	ov, err := s.Overview(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if ov.Services[0].Status != StatusWarning {
		t.Fatalf("ctrl: %+v", ov.Services[0])
	}
}

func TestPanelNotConfigured(t *testing.T) {
	s := NewLocalWith(LocalConfig{})
	p, err := s.Panel(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if p.Configured || p.Status != StatusNotConfigured {
		t.Fatalf("панель: %+v", p)
	}
}
