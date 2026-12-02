package panelapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// recorded — один запрос, увиденный тестовым сервером.
type recorded struct {
	method      string
	path        string
	query       string
	auth        string
	contentType string
	body        []byte
}

// recorder собирает запросы и считает входы в панель.
type recorder struct {
	mu     sync.Mutex
	reqs   []recorded
	logins int
}

func (r *recorder) add(req *http.Request) {
	body, _ := io.ReadAll(req.Body)
	if strings.HasSuffix(req.URL.Path, "/login") {
		r.logins++
	}
	r.reqs = append(r.reqs, recorded{
		method:      req.Method,
		path:        req.URL.Path,
		query:       req.URL.RawQuery,
		auth:        req.Header.Get("Authorization"),
		contentType: req.Header.Get("Content-Type"),
		body:        body,
	})
	req.Body = io.NopCloser(bytes.NewReader(body))
}

func (r *recorder) snapshot() []recorded {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]recorded, len(r.reqs))
	copy(out, r.reqs)
	return out
}

func (r *recorder) loginCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.logins
}

// serve поднимает httptest-сервер с записью всех запросов.
func serve(t *testing.T, fn http.HandlerFunc) (*httptest.Server, *recorder) {
	t.Helper()
	rec := &recorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.mu.Lock()
		rec.add(r)
		rec.mu.Unlock()
		fn(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, rec
}

func isLogin(r *http.Request) bool {
	return strings.HasSuffix(r.URL.Path, "/login")
}

func writeJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	io.WriteString(w, body)
}

func TestLoginBearerAndCache(t *testing.T) {
	srv, rec := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if isLogin(r) {
			var creds struct {
				User string `json:"user"`
				Pass string `json:"pass"`
			}
			if err := json.NewDecoder(r.Body).Decode(&creds); err != nil {
				t.Errorf("тело логина не JSON: %v", err)
			}
			if creds.User != "admin" || creds.Pass != "s3cret" {
				writeJSON(w, 401, `{"error":"Неверный логин или пароль"}`)
				return
			}
			writeJSON(w, 200, `{"token":"tok-1"}`)
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer tok-1" {
			writeJSON(w, 401, `{"error":"Unauthorized"}`)
			return
		}
		writeJSON(w, 200, `{"multi_network":true}`)
	})

	c := New(Config{BaseURL: srv.URL, User: "admin", Pass: "s3cret"})
	ctx := context.Background()
	caps, err := c.Capabilities(ctx)
	if err != nil {
		t.Fatalf("Capabilities: %v", err)
	}
	if caps["multi_network"] != true {
		t.Fatalf("ответ capabilities = %#v", caps)
	}
	if _, err := c.Capabilities(ctx); err != nil {
		t.Fatalf("повторный Capabilities: %v", err)
	}
	if got := rec.loginCount(); got != 1 {
		t.Fatalf("логинов %d, ожидался 1 (токен должен кэшироваться)", got)
	}

	reqs := rec.snapshot()
	if reqs[0].method != http.MethodPost || reqs[0].path != "/login" {
		t.Fatalf("первый запрос = %s %s", reqs[0].method, reqs[0].path)
	}
	if reqs[0].contentType != "application/json" {
		t.Fatalf("Content-Type логина = %q", reqs[0].contentType)
	}
	if reqs[1].auth != "Bearer tok-1" {
		t.Fatalf("Authorization запроса = %q", reqs[1].auth)
	}
}

func TestReloginAfterUnauthorized(t *testing.T) {
	var issued int32
	srv, rec := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if isLogin(r) {
			n := atomic.AddInt32(&issued, 1)
			writeJSON(w, 200, fmt.Sprintf(`{"token":"tok-%d"}`, n))
			return
		}
		switch r.Header.Get("Authorization") {
		case "Bearer tok-1":
			writeJSON(w, 401, `{"error":"Unauthorized"}`)
		case "Bearer tok-2":
			writeJSON(w, 200, `{"ok":true}`)
		default:
			writeJSON(w, 401, `{"error":"Unauthorized"}`)
		}
	})

	c := New(Config{BaseURL: srv.URL, User: "u", Pass: "p"})
	var out struct {
		OK bool `json:"ok"`
	}
	if err := c.Do(context.Background(), http.MethodGet, "/ui/capabilities", nil, &out); err != nil {
		t.Fatalf("Do после 401: %v", err)
	}
	if !out.OK {
		t.Fatalf("ответ после повтора = %#v", out)
	}
	if got := rec.loginCount(); got != 2 {
		t.Fatalf("логинов %d, ожидалось 2 (первый вход и повтор после 401)", got)
	}
	reqs := rec.snapshot()
	if len(reqs) != 4 {
		t.Fatalf("запросов %d, ожидалось 4: %+v", len(reqs), reqs)
	}
	if reqs[3].auth != "Bearer tok-2" {
		t.Fatalf("повторный запрос ушёл с %q", reqs[3].auth)
	}
}

func TestSecretPrefix(t *testing.T) {
	srv, rec := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if isLogin(r) {
			writeJSON(w, 200, `{"token":"tok"}`)
			return
		}
		writeJSON(w, 200, `{}`)
	})

	// Хвостовой "/" должен отбрасываться, секретный префикс — сохраняться.
	c := New(Config{BaseURL: srv.URL + "/secret/", User: "u", Pass: "p"})
	ctx := context.Background()
	if _, err := c.Networks(ctx, 7); err != nil {
		t.Fatalf("Networks: %v", err)
	}
	if _, err := c.Rotation(ctx, 7, "awg1"); err != nil {
		t.Fatalf("Rotation: %v", err)
	}

	reqs := rec.snapshot()
	if got := reqs[0].path; got != "/secret/login" {
		t.Fatalf("путь логина = %q", got)
	}
	if got := reqs[1].path; got != "/secret/ui/networks" {
		t.Fatalf("путь networks = %q", got)
	}
	if got := reqs[1].query; got != "server=7" {
		t.Fatalf("query networks = %q", got)
	}
	if got := reqs[2].path; got != "/secret/ui/rotation" {
		t.Fatalf("путь rotation = %q", got)
	}
	q, _ := url.ParseQuery(reqs[2].query)
	if q.Get("server") != "7" || q.Get("channel") != "awg1" {
		t.Fatalf("query rotation = %q", reqs[2].query)
	}

	// Экранированный секретный префикс не должен переэкранироваться.
	c2 := New(Config{BaseURL: srv.URL + "/sec%20ret/", User: "u", Pass: "p"})
	if _, err := c2.Networks(ctx, 1); err != nil {
		t.Fatalf("Networks с экранированным префиксом: %v", err)
	}
	reqs = rec.snapshot()
	if got := reqs[len(reqs)-1].path; got != "/sec ret/ui/networks" {
		t.Fatalf("путь с экранированным префиксом = %q", got)
	}
}

func TestEndpointsMethodsPathsAndBodies(t *testing.T) {
	const rawAnswer = `{"id":7,"extra":{"nested":true},"unknown":[1,2,3]}`
	srv, rec := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if isLogin(r) {
			writeJSON(w, 200, `{"token":"tok"}`)
			return
		}
		writeJSON(w, 200, rawAnswer)
	})
	c := New(Config{BaseURL: srv.URL, User: "u", Pass: "p"})
	ctx := context.Background()
	if err := c.Login(ctx); err != nil {
		t.Fatalf("Login: %v", err)
	}

	cases := []struct {
		name       string
		call       func() error
		wantMethod string
		wantPath   string
		wantQuery  map[string]string
		wantBody   string
	}{
		{
			name:       "capabilities",
			call:       func() error { _, err := c.Capabilities(ctx); return err },
			wantMethod: http.MethodGet, wantPath: "/ui/capabilities",
		},
		{
			name:       "networks",
			call:       func() error { _, err := c.Networks(ctx, 5); return err },
			wantMethod: http.MethodGet, wantPath: "/ui/networks",
			wantQuery: map[string]string{"server": "5"},
		},
		{
			name:       "rotation",
			call:       func() error { _, err := c.Rotation(ctx, 5, "awg1"); return err },
			wantMethod: http.MethodGet, wantPath: "/ui/rotation",
			wantQuery: map[string]string{"server": "5", "channel": "awg1"},
		},
		{
			name: "put-policy",
			call: func() error {
				_, err := c.PutRotationPolicy(ctx, map[string]any{"scope": "global"})
				return err
			},
			wantMethod: http.MethodPut, wantPath: "/ui/rotation/policy",
			wantBody: `{"scope":"global"}`,
		},
		{
			name:       "start-rotation",
			call:       func() error { _, err := c.StartRotation(ctx, 5, true); return err },
			wantMethod: http.MethodPost, wantPath: "/ui/rotation/start",
			wantBody: `{"server_id":5,"dry_run":true}`,
		},
		{
			name:       "rotation-run",
			call:       func() error { _, err := c.RotationRun(ctx, 12); return err },
			wantMethod: http.MethodGet, wantPath: "/ui/rotation/runs/12",
		},
		{
			name:       "rotation-action",
			call:       func() error { _, err := c.RotationRunAction(ctx, 12, "skip"); return err },
			wantMethod: http.MethodPost, wantPath: "/ui/rotation/runs/12/skip",
		},
		{
			name:       "migrations",
			call:       func() error { _, err := c.Migrations(ctx, 5); return err },
			wantMethod: http.MethodGet, wantPath: "/ui/migrations",
			wantQuery: map[string]string{"server": "5"},
		},
		{
			name:       "create-legacy-sen",
			call:       func() error { _, err := c.CreateLegacySEN(ctx, 5, "sen0", true); return err },
			wantMethod: http.MethodPost, wantPath: "/ui/migrations/legacy-sen",
			wantBody: `{"server_id":5,"to_slot":"sen0","hard":true}`,
		},
		{
			name:       "migration",
			call:       func() error { _, err := c.Migration(ctx, 12); return err },
			wantMethod: http.MethodGet, wantPath: "/ui/migrations/12",
		},
		{
			name:       "migration-action",
			call:       func() error { _, err := c.MigrationAction(ctx, 12, "retry"); return err },
			wantMethod: http.MethodPost, wantPath: "/ui/migrations/12/retry",
		},
	}

	for _, tc := range cases {
		before := len(rec.snapshot())
		if err := tc.call(); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		reqs := rec.snapshot()
		if len(reqs) != before+1 {
			t.Fatalf("%s: запросов %d, ожидался один новый", tc.name, len(reqs)-before)
		}
		got := reqs[len(reqs)-1]
		if got.method != tc.wantMethod || got.path != tc.wantPath {
			t.Errorf("%s: %s %s, ожидалось %s %s", tc.name, got.method, got.path, tc.wantMethod, tc.wantPath)
		}
		if got.auth != "Bearer tok" {
			t.Errorf("%s: Authorization = %q", tc.name, got.auth)
		}
		q, _ := url.ParseQuery(got.query)
		for k, v := range tc.wantQuery {
			if q.Get(k) != v {
				t.Errorf("%s: query %s = %q, ожидалось %q", tc.name, k, q.Get(k), v)
			}
		}
		if tc.wantBody != "" {
			if string(got.body) != tc.wantBody {
				t.Errorf("%s: тело %s, ожидалось %s", tc.name, got.body, tc.wantBody)
			}
			if got.contentType != "application/json" {
				t.Errorf("%s: Content-Type = %q", tc.name, got.contentType)
			}
		}
	}

	// RawMessage возвращается как есть: незнакомые поля не теряются.
	raw, err := c.Migration(ctx, 12)
	if err != nil {
		t.Fatalf("Migration: %v", err)
	}
	if string(raw) != rawAnswer {
		t.Fatalf("RawMessage = %s, ожидалось %s", raw, rawAnswer)
	}
}

func TestHTTPError(t *testing.T) {
	srv, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if isLogin(r) {
			writeJSON(w, 200, `{"token":"secret-token"}`)
			return
		}
		writeJSON(w, 404, `{"error":"Задание не найдено"}`)
	})
	c := New(Config{BaseURL: srv.URL, User: "u", Pass: "p"})
	_, err := c.Migration(context.Background(), 9)
	if err == nil {
		t.Fatal("ожидалась ошибка на 404")
	}
	var pe *Error
	if !errors.As(err, &pe) {
		t.Fatalf("ошибка %T, ожидался *Error: %v", err, err)
	}
	if pe.Status != 404 || pe.Method != http.MethodGet || pe.Path != "/ui/migrations/9" {
		t.Fatalf("*Error = %+v", pe)
	}
	if !strings.Contains(pe.Body, "Задание не найдено") {
		t.Fatalf("тело ошибки = %q", pe.Body)
	}
	if !strings.Contains(err.Error(), "404") || !strings.Contains(err.Error(), "не найдено") {
		t.Fatalf("текст ошибки = %q", err.Error())
	}
	if strings.Contains(err.Error(), "secret-token") || strings.Contains(err.Error(), "pass") {
		t.Fatalf("ошибка раскрывает секрет: %q", err.Error())
	}
}

func TestEmptyBodyOK(t *testing.T) {
	srv, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if isLogin(r) {
			writeJSON(w, 200, `{"token":"tok"}`)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	c := New(Config{BaseURL: srv.URL, User: "u", Pass: "p"})
	ctx := context.Background()
	raw, err := c.StartRotation(ctx, 0, true)
	if err != nil {
		t.Fatalf("StartRotation на 204: %v", err)
	}
	if raw != nil {
		t.Fatalf("тело 204 = %s, ожидался nil", raw)
	}
	var out map[string]any
	if err := c.Do(ctx, http.MethodPost, "/ui/rotation/start", map[string]any{"x": 1}, &out); err != nil {
		t.Fatalf("Do с out на 204: %v", err)
	}
	if out != nil {
		t.Fatalf("out на 204 = %#v", out)
	}
}

func TestNoCredentials(t *testing.T) {
	var hits int32
	srv, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		writeJSON(w, 200, `{}`)
	})
	c := New(Config{BaseURL: srv.URL})
	_, err := c.Capabilities(context.Background())
	if !errors.Is(err, ErrNoCredentials) {
		t.Fatalf("ошибка = %v, ожидалась ErrNoCredentials", err)
	}
	if err := c.Login(context.Background()); !errors.Is(err, ErrNoCredentials) {
		t.Fatalf("Login = %v, ожидалась ErrNoCredentials", err)
	}
	if got := atomic.LoadInt32(&hits); got != 0 {
		t.Fatalf("без учётных данных ушло %d запросов", got)
	}
}

func TestInvalidActions(t *testing.T) {
	c := New(Config{BaseURL: "http://127.0.0.1:1"})
	ctx := context.Background()
	for _, action := range []string{"", "stop", "PAUSE", "explode"} {
		if _, err := c.RotationRunAction(ctx, 1, action); err == nil || !strings.Contains(err.Error(), "недопустимое действие ротации") {
			t.Errorf("RotationRunAction(%q) = %v", action, err)
		}
	}
	for _, action := range []string{"", "pause", "explode"} {
		if _, err := c.MigrationAction(ctx, 1, action); err == nil || !strings.Contains(err.Error(), "недопустимое действие переноса") {
			t.Errorf("MigrationAction(%q) = %v", action, err)
		}
	}
}

func TestConcurrentFirstCalls(t *testing.T) {
	srv, rec := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if isLogin(r) {
			// Пауза расширяет окно гонки: без мьютекса было бы несколько логинов.
			time.Sleep(5 * time.Millisecond)
			writeJSON(w, 200, `{"token":"tok"}`)
			return
		}
		if r.Header.Get("Authorization") != "Bearer tok" {
			writeJSON(w, 401, `{"error":"Unauthorized"}`)
			return
		}
		writeJSON(w, 200, `{"ok":true}`)
	})

	c := New(Config{BaseURL: srv.URL, User: "u", Pass: "p"})
	const workers = 20
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			caps, err := c.Capabilities(context.Background())
			if err != nil {
				errs <- err
				return
			}
			if caps["ok"] != true {
				errs <- fmt.Errorf("ответ = %#v", caps)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("параллельный вызов: %v", err)
	}
	if got := rec.loginCount(); got != 1 {
		t.Fatalf("логинов %d, ожидался 1", got)
	}
}
