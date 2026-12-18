package ui

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestUpdateCheckEndpoint(t *testing.T) {
	var tag, htmlURL string
	var code int
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if code != 0 {
			w.WriteHeader(code)
			return
		}
		fmt.Fprintf(w, `{"tag_name":%q,"html_url":%q}`, tag, htmlURL)
	}))
	defer srv.Close()
	t.Setenv("UPDATE_CHECK_URL", srv.URL)

	p := newMovePanel(t, "off", "")
	p.a.version = "0.6.3"
	p.a.jwtSecret = []byte("test-secret")
	tok := p.a.sign()
	rt := p.a.routes()

	if c, _ := panelReq(t, rt, "GET", "/ui/update-check", ""); c != 401 {
		t.Fatalf("без токена: код %d, ожидали 401", c)
	}

	// Новая версия есть: тег с v нормализуется, available=true, ссылка на релиз.
	tag, htmlURL, code = "v9.9.9", "https://github.com/maeneko/forgetting/releases/tag/v9.9.9", 0
	c, o := panelReq(t, rt, "GET", "/ui/update-check", tok)
	if c != 200 || field(o, "current") != "0.6.3" || field(o, "latest") != "9.9.9" ||
		field(o, "available") != true || field(o, "url") != htmlURL || calls != 1 {
		t.Fatalf("проверка обновления: %d %v, вызовов %d", c, o, calls)
	}
	// Второй запрос берёт кэш и не дёргает внешний сервис.
	if c, _ := panelReq(t, rt, "GET", "/ui/update-check", tok); c != 200 || calls != 1 {
		t.Fatalf("кэш: код %d, вызовов %d", c, calls)
	}

	// Та же версия: available=false.
	tag, htmlURL = "v0.6.3", ""
	p.a.updateMu.Lock()
	p.a.updateCache.at = time.Now().Add(-time.Hour)
	p.a.updateMu.Unlock()
	c, o = panelReq(t, rt, "GET", "/ui/update-check", tok)
	if c != 200 || field(o, "available") != false || field(o, "latest") != "0.6.3" ||
		field(o, "url") != "https://github.com/maeneko/forgetting/releases/tag/v0.6.3" || calls != 2 {
		t.Fatalf("актуальная версия: %d %v, вызовов %d", c, o, calls)
	}

	// Ошибка сети/сервиса: прошлый успешный ответ не прячем, но кэш ошибки короткий.
	tag, htmlURL, code = "v1.0.0", "", 500
	p.a.updateMu.Lock()
	p.a.updateCache.at = time.Now().Add(-time.Hour)
	p.a.updateMu.Unlock()
	c, o = panelReq(t, rt, "GET", "/ui/update-check", tok)
	if c != 200 || field(o, "available") != false || calls != 3 {
		t.Fatalf("ошибка сервиса (прошлый ответ): %d %v, вызовов %d", c, o, calls)
	}

	// Непонятный тег не считается обновлением.
	code = 0
	tag, htmlURL = "latest", ""
	p.a.updateMu.Lock()
	p.a.updateCache.at = time.Now().Add(-time.Hour)
	p.a.updateMu.Unlock()
	c, o = panelReq(t, rt, "GET", "/ui/update-check", tok)
	if c != 200 || field(o, "available") != false || field(o, "latest") != nil || calls != 4 {
		t.Fatalf("кривой тег: %d %v, вызовов %d", c, o, calls)
	}

	// Свежая панель при недоступном сервисе: available=false, latest=null.
	p2 := newMovePanel(t, "off", "")
	p2.a.version = "0.6.3"
	p2.a.jwtSecret = []byte("test-secret")
	tok2 := p2.a.sign()
	code = 500
	c, o = panelReq(t, p2.a.routes(), "GET", "/ui/update-check", tok2)
	if c != 200 || field(o, "available") != false || field(o, "latest") != nil || field(o, "url") != nil {
		t.Fatalf("сервис недоступен: %d %v", c, o)
	}
}

func TestNormalizeVersion(t *testing.T) {
	for in, want := range map[string]string{"v0.6.4": "0.6.4", " V1.2.3 ": "1.2.3", "0.6.3": "0.6.3"} {
		if got := normalizeVersion(in); got != want {
			t.Errorf("normalizeVersion(%q) = %q, ожидали %q", in, got, want)
		}
	}
}
