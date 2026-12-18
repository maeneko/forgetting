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

type updateWS struct {
	ws   *websocket.Conn
	ctx  context.Context
	priv ed25519.PrivateKey
}

// connectUpdateNode — WS-клиент, как агент: hello → auth (с capabilities) → ready.
func connectUpdateNode(t *testing.T, srvURL string, id int64, priv ed25519.PrivateKey, caps []any) *updateWS {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srvURL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ws.CloseNow() })
	read := func() jsjson.Object {
		_, raw, err := ws.Read(ctx)
		if err != nil {
			t.Fatalf("кадр от хаба: %v", err)
		}
		v, _ := jsjson.Decode(raw)
		o, _ := v.(jsjson.Object)
		return o
	}
	hello := read()
	auth := jsjson.Object{{Key: "t", Val: "auth"}, {Key: "node_id", Val: id},
		{Key: "sig", Val: b64url.EncodeToString(ed25519.Sign(priv, authMsg(hello.Get2("nonce").(string), id)))},
		{Key: "version", Val: MinNodeVersion}, {Key: "gen", Val: "3.1"}}
	if caps != nil {
		auth = append(auth, jsjson.KV{Key: "capabilities", Val: caps})
	}
	if err := ws.Write(ctx, websocket.MessageText, jsjson.MustMarshal(auth)); err != nil {
		t.Fatal(err)
	}
	if ready := read(); ready.Get2("t") != "ready" {
		t.Fatalf("ждали ready, получили %v", ready)
	}
	return &updateWS{ws: ws, ctx: ctx, priv: priv}
}

func postUpdate(t *testing.T, rt http.Handler, id string) (int, jsjson.Object) {
	t.Helper()
	w := httptest.NewRecorder()
	rt.ServeHTTP(w, httptest.NewRequest("POST", "/"+id+"/update", nil))
	v, _ := jsjson.Decode(w.Body.Bytes())
	o, _ := v.(jsjson.Object)
	return w.Code, o
}

// relayCanUpdate достаёт can_update релея из RelayList (GET /ui/relays).
func relayCanUpdate(t *testing.T, n *Nodes, id int64) bool {
	t.Helper()
	for _, r := range n.RelayList() {
		var got float64
		switch x := field(r, "id").(type) {
		case float64:
			got = x
		case int64:
			got = float64(x)
		}
		if got == float64(id) {
			v, _ := field(r, "can_update").(bool)
			return v
		}
	}
	t.Fatalf("релея #%d нет в RelayList()", id)
	return false
}

func TestRelayUpdateCapabilityAndCommand(t *testing.T) {
	p := newMovePanel(t, "off", "")
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	pub := priv.Public().(ed25519.PublicKey)
	if _, err := p.a.db.Exec("INSERT INTO nodes (id, name, pub, role, created_at) VALUES (7, 'Релей', ?, 'relay', 1)",
		b64url.EncodeToString(pub)); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(p.a.nodes.serveWS))
	defer srv.Close()
	rt := p.a.nodes.router()

	// Старый агент релея без capability: обновление по сети недоступно.
	old := connectUpdateNode(t, srv.URL, 7, priv, nil)
	if !waitNodeOnline(p.a.nodes, 7, true) {
		t.Fatal("релей не подключился")
	}
	if relayCanUpdate(t, p.a.nodes, 7) {
		t.Fatal("can_update релея без capability")
	}
	if code, o := postUpdate(t, rt, "7"); code != 409 || !strings.Contains(fieldStr(o, "error"), "релея не поддерживает") {
		t.Fatalf("обновление старого агента релея: %d %v", code, o)
	}
	old.ws.Close(websocket.StatusNormalClosure, "")
	if !waitNodeOnline(p.a.nodes, 7, false) {
		t.Fatal("релей не отключился")
	}
	if relayCanUpdate(t, p.a.nodes, 7) {
		t.Fatal("can_update офлайн-релея")
	}
	if code, o := postUpdate(t, rt, "7"); code != 409 || !strings.Contains(fieldStr(o, "error"), "Релей не в сети") {
		t.Fatalf("офлайн-релей: %d %v", code, o)
	}

	// Новый агент релея: capability есть, команда update доходит и подтверждается update_res.
	nw := connectUpdateNode(t, srv.URL, 7, priv, []any{"update"})
	if !waitNodeOnline(p.a.nodes, 7, true) {
		t.Fatal("новый релей не подключился")
	}
	if !relayCanUpdate(t, p.a.nodes, 7) {
		t.Fatal("can_update релея не выставлен")
	}
	done := make(chan struct {
		code int
		body jsjson.Object
	}, 1)
	go func() {
		code, body := postUpdate(t, rt, "7")
		done <- struct {
			code int
			body jsjson.Object
		}{code, body}
	}()
	frame := readUpdateFrame(t, nw)
	rid, _ := frame.Get2("id").(float64)
	if rid == 0 {
		t.Fatalf("id команды релею: %v", frame)
	}
	nw.ws.Write(nw.ctx, websocket.MessageText, jsjson.MustMarshal(jsjson.Object{
		{Key: "t", Val: "update_res"}, {Key: "id", Val: rid}, {Key: "ok", Val: true}}))
	res := <-done
	if res.code != 202 || field(res.body, "ok") != true || field(res.body, "updating") != true {
		t.Fatalf("ответ обновления релея: %d %v", res.code, res.body)
	}
}

func TestNodeUpdateCapabilityAndCommand(t *testing.T) {
	p := newMovePanel(t, "off", "")
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	addNode(t, p, 3, "Frankfurt", priv)
	srv := httptest.NewServer(http.HandlerFunc(p.a.nodes.serveWS))
	defer srv.Close()
	rt := p.a.nodes.router()

	// Старый агент без capability: обновление по сети недоступно, /ui/nodes это показывает.
	old := connectUpdateNode(t, srv.URL, 3, priv, nil)
	if !waitNodeOnline(p.a.nodes, 3, true) {
		t.Fatal("старая нода не подключилась")
	}
	if si := nodeInfo(t, p.a.nodes, 3); si.CanUpdate {
		t.Fatal("can_update без capability")
	}
	if code, o := postUpdate(t, rt, "3"); code != 409 || !strings.Contains(fieldStr(o, "error"), "не поддерживает") {
		t.Fatalf("обновление старого агента: %d %v", code, o)
	}
	old.ws.Close(websocket.StatusNormalClosure, "")
	if !waitNodeOnline(p.a.nodes, 3, false) {
		t.Fatal("старая нода не отключилась")
	}
	if code, _ := postUpdate(t, rt, "3"); code != 409 {
		t.Fatalf("офлайн-нода: код %d, ожидали 409", code)
	}

	// Новый агент: capability есть, команда update доходит и подтверждается update_res.
	nw := connectUpdateNode(t, srv.URL, 3, priv, []any{"update"})
	if !waitNodeOnline(p.a.nodes, 3, true) {
		t.Fatal("новая нода не подключилась")
	}
	if si := nodeInfo(t, p.a.nodes, 3); !si.CanUpdate {
		t.Fatal("can_update не выставлен")
	}
	done := make(chan struct {
		code int
		body jsjson.Object
	}, 1)
	go func() {
		code, body := postUpdate(t, rt, "3")
		done <- struct {
			code int
			body jsjson.Object
		}{code, body}
	}()
	frame := readUpdateFrame(t, nw)
	rid, _ := frame.Get2("id").(float64)
	if rid == 0 {
		t.Fatalf("id команды: %v", frame)
	}
	nw.ws.Write(nw.ctx, websocket.MessageText, jsjson.MustMarshal(jsjson.Object{
		{Key: "t", Val: "update_res"}, {Key: "id", Val: rid}, {Key: "ok", Val: true}}))
	res := <-done
	if res.code != 202 || field(res.body, "ok") != true || field(res.body, "updating") != true {
		t.Fatalf("ответ обновления: %d %v", res.code, res.body)
	}

	// Агент не смог запустить (например, нет root) — 409 с его текстом ошибки.
	go func() {
		code, body := postUpdate(t, rt, "3")
		done <- struct {
			code int
			body jsjson.Object
		}{code, body}
	}()
	frame = readUpdateFrame(t, nw)
	rid, _ = frame.Get2("id").(float64)
	nw.ws.Write(nw.ctx, websocket.MessageText, jsjson.MustMarshal(jsjson.Object{
		{Key: "t", Val: "update_res"}, {Key: "id", Val: rid}, {Key: "ok", Val: false}, {Key: "error", Val: "нет root"}}))
	res = <-done
	if res.code != 409 || fieldStr(res.body, "error") != "нет root" {
		t.Fatalf("ошибка агента: %d %v", res.code, res.body)
	}

	if code, _ := postUpdate(t, rt, "99"); code != 404 {
		t.Errorf("неизвестная нода: код %d, ожидали 404", code)
	}
	// n.idOf допускает id 0 только у удалённого core; в этом сценарии его нет.
	if code, _ := postUpdate(t, rt, "0"); code != 404 {
		t.Errorf("id 0 без core: код %d, ожидали 404", code)
	}
}

// readUpdateFrame читает кадры хаба, пока не придёт команда update (пропуская health-RPC).
func readUpdateFrame(t *testing.T, nw *updateWS) jsjson.Object {
	t.Helper()
	for {
		_, raw, err := nw.ws.Read(nw.ctx)
		if err != nil {
			t.Fatalf("кадр update: %v", err)
		}
		v, _ := jsjson.Decode(raw)
		frame, _ := v.(jsjson.Object)
		if frame.Get2("t") == "update" {
			return frame
		}
	}
}

func fieldStr(o jsjson.Object, key string) string {
	s, _ := field(o, key).(string)
	return s
}
