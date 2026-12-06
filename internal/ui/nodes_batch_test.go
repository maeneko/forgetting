package ui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/maeneko/forgetting/internal/jsjson"
)

// req_batch панели: один кадр, массив ответов в порядке запросов. Проверяем
// контракт без настоящей ноды — websocket-сервер отвечает так же, как агент.
func TestNodesBatchOverWSS(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		_, raw, err := ws.Read(r.Context())
		if err != nil {
			return
		}
		v, _ := jsjson.Decode(raw)
		m, _ := v.(jsjson.Object)
		if m.Get2("t") != "req_batch" {
			t.Errorf("получено %#v", m)
			return
		}
		items, _ := m.Get2("items").([]any)
		out := make([]any, len(items))
		for i := range items {
			out[i] = jsjson.Object{{Key: "status", Val: 200}, {Key: "data", Val: jsjson.Object{{Key: "i", Val: i}}}}
		}
		ws.Write(r.Context(), websocket.MessageText, jsjson.MustMarshal(jsjson.Object{
			{Key: "t", Val: "res_batch"}, {Key: "id", Val: m.Get2("id")}, {Key: "items", Val: out},
		}))
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()

	conn := &nodeConn{ws: ws, alive: true, pending: map[int64]*pending{}, batch: map[int64]*pendingBatch{}}
	n := &Nodes{conns: map[int64]*nodeConn{1: conn}, noBatch: map[int64]bool{}}
	go func() {
		_, raw, err := ws.Read(ctx)
		if err != nil {
			return
		}
		v, _ := jsjson.Decode(raw)
		m, _ := v.(jsjson.Object)
		rid := int64(m.Get2("id").(float64))
		items, _ := m.Get2("items").([]any)
		out := make([]*CtrlResp, 0, len(items))
		for _, item := range items {
			o, _ := item.(jsjson.Object)
			out = append(out, &CtrlResp{Status: int(o.Get2("status").(float64)), Data: o.Get2("data")})
		}
		conn.mu.Lock()
		p := conn.batch[rid]
		delete(conn.batch, rid)
		conn.mu.Unlock()
		if p != nil && p.timer.Stop() {
			p.ch <- out
		}
	}()
	out := n.Batch(1, []RPCRequest{
		{Method: "GET", Path: "/health"},
		{Method: "GET", Path: "/api/users"},
		{Method: "GET", Path: "/api/users/stats"},
	})
	if len(out) != 3 {
		t.Fatalf("ответов %d", len(out))
	}
	for i, r := range out {
		if r.Status != 200 {
			t.Fatalf("out[%d].status=%d", i, r.Status)
		}
		obj, _ := r.Data.(jsjson.Object)
		if obj.Get2("i") != float64(i) {
			t.Fatalf("out[%d]=%#v", i, r.Data)
		}
	}
}
