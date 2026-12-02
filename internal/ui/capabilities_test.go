package ui

// GET /ui/capabilities — возможности установки для интерфейса. Харнесс как у /ui/tabs:
// настоящая ui.db и полный a.routes() с JWT, поэтому проверяются и маршрут, и охрана.
// Значение берётся из MULTI_NETWORK на каждый запрос: t.Setenv меняет его без пересборки App.

import (
	"io"
	"net/http/httptest"
	"testing"
)

func capabilitiesCall(t *testing.T, app *Router, token string) (int, string) {
	t.Helper()
	r := httptest.NewRequest("GET", "/ui/capabilities", nil)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	app.ServeHTTP(w, r)
	raw, _ := io.ReadAll(w.Body)
	return w.Code, string(raw)
}

func TestCapabilitiesDefaultOff(t *testing.T) {
	a, _, _, _ := newUsageTest(t, 1)
	app := a.routes()

	// Без JWT — 401, как у остальных /ui/*: по ответу нельзя опознать панель.
	if code, _ := capabilitiesCall(t, app, ""); code != 401 {
		t.Fatalf("GET без токена: %d", code)
	}

	// Переменная не задана — мультисети нет, старый режим.
	t.Setenv("MULTI_NETWORK", "")
	code, raw := capabilitiesCall(t, app, a.sign())
	if code != 200 || raw != `{"multi_network":false}` {
		t.Fatalf("по умолчанию: %d %s", code, raw)
	}
}

func TestCapabilitiesMultiNetworkOn(t *testing.T) {
	a, _, _, _ := newUsageTest(t, 1)
	app := a.routes()

	for _, v := range []string{"1", "true", "TRUE", "yes", "on", " on "} {
		t.Setenv("MULTI_NETWORK", v)
		code, raw := capabilitiesCall(t, app, a.sign())
		if code != 200 || raw != `{"multi_network":true}` {
			t.Fatalf("MULTI_NETWORK=%q: %d %s", v, code, raw)
		}
	}
}

func TestCapabilitiesUnknownValueOff(t *testing.T) {
	a, _, _, _ := newUsageTest(t, 1)
	app := a.routes()

	// Непонятное значение не включает экспериментальный режим.
	for _, v := range []string{"0", "false", "no", "off", "включено"} {
		t.Setenv("MULTI_NETWORK", v)
		code, raw := capabilitiesCall(t, app, a.sign())
		if code != 200 || raw != `{"multi_network":false}` {
			t.Fatalf("MULTI_NETWORK=%q: %d %s", v, code, raw)
		}
	}
}
