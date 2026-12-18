package ui

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/maeneko/forgetting/internal/jsjson"
)

func panelReq(t *testing.T, h http.Handler, method, path, tok string) (int, jsjson.Object) {
	t.Helper()
	r := httptest.NewRequest(method, path, nil)
	if tok != "" {
		r.Header.Set("Authorization", "Bearer "+tok)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	v, _ := jsjson.Decode(w.Body.Bytes())
	o, _ := v.(jsjson.Object)
	return w.Code, o
}

func TestPanelUpdateEndpoint(t *testing.T) {
	oldAvail, oldStart := selfUpdateAvailable, selfUpdateStart
	t.Cleanup(func() {
		selfUpdateAvailable, selfUpdateStart = oldAvail, oldStart
		panelUpdateMu.Lock()
		panelUpdateAt = time.Time{}
		panelUpdateMu.Unlock()
	})

	p := newMovePanel(t, "on", "")
	p.a.version = "0.6.3"
	p.a.jwtSecret = []byte("test-secret")
	tok := p.a.sign()
	rt := p.a.routes()

	calls := 0
	var startErr error
	selfUpdateAvailable = func() bool { return true }
	selfUpdateStart = func() error { calls++; return startErr }

	// Возможность видна и в /ui/brand (для core без VPN), и у локального сервера #0 (standalone).
	if code, o := panelReq(t, rt, "GET", "/ui/brand", tok); code != 200 || field(o, "can_update") != true {
		t.Fatalf("brand: %d %v", code, o)
	}
	var localCan bool
	for _, si := range p.a.nodes.List() {
		if si.ID == 0 {
			localCan = si.CanUpdate
		}
	}
	if !localCan {
		t.Fatal("локальный сервер #0: can_update не выставлен")
	}

	if code, _ := panelReq(t, rt, "POST", "/ui/panel/update", ""); code != 401 {
		t.Fatalf("без токена: код %d, ожидали 401", code)
	}
	code, o := panelReq(t, rt, "POST", "/ui/panel/update", tok)
	if code != 202 || field(o, "ok") != true || field(o, "updating") != true || calls != 1 {
		t.Fatalf("запуск обновления: %d %v, вызовов %d", code, o, calls)
	}
	// Повторный запрос, пока идёт обновление, второй установщик не запускает.
	if code, o := panelReq(t, rt, "POST", "/ui/panel/update", tok); code != 409 || !strings.Contains(fieldStr(o, "error"), "уже запущено") || calls != 1 {
		t.Fatalf("повторный запуск: %d %v, вызовов %d", code, o, calls)
	}

	// Ошибка запуска: 500 с текстом, отметка занятости сбрасывается — можно повторить.
	panelUpdateMu.Lock()
	panelUpdateAt = time.Time{}
	panelUpdateMu.Unlock()
	startErr = errors.New("systemd-run упал")
	if code, o := panelReq(t, rt, "POST", "/ui/panel/update", tok); code != 500 || !strings.Contains(fieldStr(o, "error"), "systemd-run упал") {
		t.Fatalf("ошибка запуска: %d %v", code, o)
	}
	startErr = nil
	if code, _ := panelReq(t, rt, "POST", "/ui/panel/update", tok); code != 202 {
		t.Fatalf("повтор после ошибки: код %d, ожидали 202", code)
	}

	// Недоступно (не root / контейнер / не Linux): кнопки нет, запрос отклоняется.
	panelUpdateMu.Lock()
	panelUpdateAt = time.Time{}
	panelUpdateMu.Unlock()
	selfUpdateAvailable = func() bool { return false }
	if code, _ := panelReq(t, rt, "POST", "/ui/panel/update", tok); code != 409 {
		t.Fatalf("недоступное обновление: код %d, ожидали 409", code)
	}
	if code, o := panelReq(t, rt, "GET", "/ui/brand", tok); code != 200 || field(o, "can_update") != false {
		t.Fatalf("brand без обновления: %d %v", code, o)
	}
	if si := p.a.nodes.List(); len(si) == 0 || si[0].CanUpdate {
		t.Fatalf("локальный сервер #0: can_update должен быть false: %+v", si)
	}
}
