package ui

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// TestRefreshHealthPeersSumsSlots — счётчик пееров сервера в панели (/ui/nodes health.peers)
// должен учитывать все каналы: /health без slot отдаёт только awg1, поэтому панель берёт
// разбивку по каналам из /api/slots и суммирует peers. Старый awg-ctrl без /api/slots —
// откат на awg.peers из /health.
func TestRefreshHealthPeersSumsSlots(t *testing.T) {
	var mu sync.Mutex
	mode := "slots"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		m := mode
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "GET" && r.URL.Path == "/health":
			w.Write([]byte(`{"status":"ok","server":"local","ip":"203.0.113.7","gen":"3.1",` +
				`"awg":{"status":"ok","peers":1,"module":"3.0.1","tools":"1.0.0"}}`))
		case r.Method == "GET" && r.URL.Path == "/api/slots":
			switch m {
			case "slots":
				w.Write([]byte(`{"slots":[{"name":"awg1","peers":1},{"name":"sen0","peers":2},{"name":"sen1","peers":0}]}`))
			case "empty":
				w.Write([]byte(`{"slots":[]}`))
			default:
				http.NotFound(w, r)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	a, _, _, _ := newUsageTest(t, 1)
	a.ctrlURL = ts.URL
	a.httpLocal = ts.Client()

	setMode := func(v string) {
		mu.Lock()
		mode = v
		mu.Unlock()
	}

	setMode("slots")
	a.nodes.refreshHealth(0)
	h := a.nodes.health[0]
	if h == nil || h.Peers != 3.0 {
		t.Fatalf("сумма пиров по слотам: %+v (ждали 3)", h)
	}

	setMode("empty")
	a.nodes.refreshHealth(0)
	if h = a.nodes.health[0]; h == nil || h.Peers != 1.0 {
		t.Fatalf("пустые слоты: %+v (ждали fallback 1)", h)
	}

	setMode("missing")
	a.nodes.refreshHealth(0)
	if h = a.nodes.health[0]; h == nil || h.Peers != 1.0 {
		t.Fatalf("нет /api/slots: %+v (ждали fallback 1)", h)
	}
}
