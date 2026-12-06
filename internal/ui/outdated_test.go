package ui

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/maeneko/forgetting/internal/jsjson"
)

// Нода старше MinNodeVersion (или без версии) с панелью не работает: хаб отклоняет её с 4026 и
// не считает подключённой, но версию запоминает — панель показывает, до чего обновлять.
func TestOutdatedNodeRejected(t *testing.T) {
	p := newMovePanel(t, "off", "40500")
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	if _, err := p.a.db.Exec("INSERT INTO nodes (id, name, pub, created_at) VALUES (3, 'Frankfurt', ?, 1)", b64url.EncodeToString(pub)); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(p.a.nodes.serveWS))
	defer srv.Close()

	connect := func(version string) (jsjson.Object, websocket.StatusCode) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer ws.CloseNow()
		read := func() (jsjson.Object, error) {
			_, raw, err := ws.Read(ctx)
			if err != nil {
				return nil, err
			}
			v, _ := jsjson.Decode(raw)
			o, _ := v.(jsjson.Object)
			return o, nil
		}
		hello, _ := read()
		auth := jsjson.Object{{Key: "t", Val: "auth"}, {Key: "node_id", Val: 3},
			{Key: "sig", Val: b64url.EncodeToString(ed25519.Sign(priv, authMsg(hello.Get2("nonce").(string), 3)))}}
		if version != "" {
			auth = append(auth, jsjson.KV{Key: "version", Val: version})
		}
		ws.Write(ctx, websocket.MessageText, jsjson.MustMarshal(auth))
		o, err := read()
		return o, websocket.CloseStatus(err)
	}

	for _, v := range []string{"0.4.9", ""} {
		if o, code := connect(v); code != closeOutdated {
			t.Fatalf("версия %q: ждали закрытия %d, получили %v / %v", v, closeOutdated, o, code)
		}
		p.a.nodes.mu.Lock()
		_, on := p.a.nodes.conns[3]
		p.a.nodes.mu.Unlock()
		if on {
			t.Fatalf("версия %q: нода считается подключённой", v)
		}
	}
	var stored string
	p.a.db.QueryRow("SELECT COALESCE(version, '') FROM nodes WHERE id = 3").Scan(&stored)
	if stored != "" { // последняя попытка — без версии
		t.Fatalf("версия в БД: %q", stored)
	}
	if o, code := connect(MinNodeVersion); o.Get2("t") != "ready" {
		t.Fatalf("актуальная версия: %v / %v", o, code)
	}
	// Старый агент без gen: поколение неизвестно, до первого health не блокируем.
	if si := nodeInfo(t, p.a.nodes, 3); si.GenOutdated {
		t.Error("агент без gen: поколение считается известным")
	}
}

func TestCmpVersion(t *testing.T) {
	for _, c := range []struct {
		a, b string
		sign int
	}{{"0.5.0", "0.5.0", 0}, {"0.4.9", "0.5.0", -1}, {"0.10.0", "0.9.9", 1}, {"0.5", "0.5.0", 0}, {"0.5.1-beta", "0.5.1", 0}, {"Beta 0.4.7", "0.5.0", -1}} {
		got := cmpVersion(c.a, c.b)
		if (got > 0) != (c.sign > 0) || (got < 0) != (c.sign < 0) {
			t.Errorf("cmpVersion(%q, %q) = %d", c.a, c.b, got)
		}
	}
}

func TestGenAtLeast(t *testing.T) {
	for _, c := range []struct {
		gen, min string
		want     bool
	}{
		{"3.1", "3.1", true},  // ровно минимум
		{"3.2", "3.1", true},  // новее
		{"2", "3.1", false},   // 2.0 — панель не управляет
		{"2.0", "3.1", false}, // как отдаёт старый awg-ctrl
		{"3.0", "3.1", false}, // 3.1-ключей ещё нет
		{"", "3.1", true},     // неизвестно — до первого health не блокируем
		{"sen", "3.1", true},  // не номер поколения — тоже неизвестно
	} {
		if got := genAtLeast(c.gen, c.min); got != c.want {
			t.Errorf("genAtLeast(%q, %q) = %v, ожидали %v", c.gen, c.min, got, c.want)
		}
	}
}

// Нода на AmneziaWG 2.0 отклоняется с 4027, но её поколение запоминается: без health-кэша
// панель всё равно показывает gen_outdated, блокирует мутации и не берёт её по умолчанию.
func TestOutdatedGenNodeRejected(t *testing.T) {
	p := newMovePanel(t, "off", "40500")
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	addNode(t, p, 3, "Old AWG", priv)
	_, priv4, _ := ed25519.GenerateKey(rand.Reader)
	addNode(t, p, 4, "New AWG", priv4)

	srv := httptest.NewServer(http.HandlerFunc(p.a.nodes.serveWS))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	_, raw, err := ws.Read(ctx) // hello
	if err != nil {
		t.Fatal(err)
	}
	v, _ := jsjson.Decode(raw)
	hello, _ := v.(jsjson.Object)
	auth := jsjson.Object{{Key: "t", Val: "auth"}, {Key: "node_id", Val: 3},
		{Key: "sig", Val: b64url.EncodeToString(ed25519.Sign(priv, authMsg(hello.Get2("nonce").(string), 3)))},
		{Key: "version", Val: MinNodeVersion}, {Key: "gen", Val: "2"}}
	if err := ws.Write(ctx, websocket.MessageText, jsjson.MustMarshal(auth)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ws.Read(ctx); websocket.CloseStatus(err) != closeOutdatedGen {
		t.Fatalf("ждали закрытие %d, получили %v", closeOutdatedGen, err)
	}

	// Health-кэша нет — поколение должно жить в состоянии, иначе гейт откроется.
	p.a.nodes.mu.Lock()
	_, hasHealth := p.a.nodes.health[3]
	st := p.a.nodes.state[3]
	p.a.nodes.mu.Unlock()
	if hasHealth {
		t.Fatal("health-кэш появился у отклонённой ноды")
	}
	if st == nil || st.gen != "2" {
		t.Fatalf("поколение отклонённой ноды не запомнено: %+v", st)
	}

	// /ui/nodes: gen_outdated и причина отказа.
	rt := p.a.nodes.router()
	w := httptest.NewRecorder()
	rt.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	v, _ = jsjson.Decode(w.Body.Bytes())
	doc, _ := v.(jsjson.Object)
	var info any
	for _, x := range arr(doc.Get2("nodes")) {
		if numAt(t, x, "id") == 3 {
			info = x
		}
	}
	if info == nil {
		t.Fatalf("/ui/nodes: нет сервера #3: %s", w.Body)
	}
	if b, _ := field(info, "gen_outdated").(bool); !b {
		t.Errorf("gen_outdated = %v", field(info, "gen_outdated"))
	}
	if msg, _ := field(info, "last_error").(string); msg != "нужен AmneziaWG 3.1" {
		t.Errorf("last_error = %q", msg)
	}

	// Мутации — 409 даже без health; GET и обновление до 3.1 проходят (нода offline → 502).
	ctrl := p.a.nodes.CtrlFor(3)
	if r, _ := ctrl("POST", "/api/users", nil); r == nil || r.Status != 409 {
		t.Errorf("POST /api/users: %+v", r)
	}
	if r, _ := ctrl("PUT", "/api/profile", nil); r == nil || r.Status != 409 {
		t.Errorf("PUT /api/profile: %+v", r)
	}
	if r, _ := ctrl("GET", "/health", nil); r == nil || r.Status != 502 {
		t.Errorf("GET /health: %+v", r)
	}
	if r, _ := ctrl("POST", "/awg/upgrade", nil); r == nil || r.Status != 502 {
		t.Errorf("POST /awg/upgrade: %+v", r)
	}

	batch := p.a.nodes.Batch(3, []RPCRequest{
		{Method: "POST", Path: "/api/users"},
		{Method: "GET", Path: "/health"},
		{Method: "POST", Path: "/awg/upgrade"},
	})
	if len(batch) != 3 || batch[0].Status != 409 || batch[1].Status != 502 || batch[2].Status != 502 {
		t.Fatalf("Batch: %+v", batch)
	}

	// Сервер по умолчанию — совместимый #4, а не отклонённый #3.
	if got := p.a.nodes.DefaultID(); got != 4 {
		t.Errorf("DefaultID = %d, ожидали 4", got)
	}
}
