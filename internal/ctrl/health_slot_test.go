package ctrl

import (
	"testing"

	"github.com/maeneko/forgetting/internal/jsjson"
)

// /health и /awg/status принимают slot: SEN без интерфейса отвечает, а не падает, и
// называет канал; awg1 без slot сохраняет прежний ответ.
func TestHealthAndAwgStatusPerSlot(t *testing.T) {
	s, tok := slotsAuthServer(t)
	if _, err := s.upsertSlot("sen0", slotSEN, 51821, "10.10"); err != nil {
		t.Fatal(err)
	}

	// awg1 без slot — прежние поля и прежний 503 (интерфейса на тестовой машине нет).
	code, resp := apiDo(t, s, tok, "GET", "/health", "")
	if code != 503 {
		t.Fatalf("GET /health: код %d, ждём 503 (awg1 down)", code)
	}
	if resp.Get2("status") != "degraded" {
		t.Fatalf("GET /health без slot: %s", string(jsjson.MustMarshal(resp)))
	}
	if _, ok := resp.Get("slot"); ok {
		t.Fatalf("GET /health без slot добавил slot (старый контракт): %s", string(jsjson.MustMarshal(resp)))
	}
	for _, k := range []string{"server", "ip", "gen", "awg"} {
		if _, ok := resp.Get(k); !ok {
			t.Fatalf("GET /health потерял поле %q: %s", k, string(jsjson.MustMarshal(resp)))
		}
	}
	if awg, _ := resp.Get2("awg").(jsjson.Object); awg.Get2("status") != "down" {
		t.Fatalf("GET /health: awg.status = %v, ждём down", awg.Get2("status"))
	}

	// Явный slot=awg1 — тот же канал, но ответ называет его.
	code, resp = apiDo(t, s, tok, "GET", "/health?slot=awg1", "")
	if code != 503 || resp.Get2("slot") != "awg1" {
		t.Fatalf("GET /health?slot=awg1: код %d, %s", code, string(jsjson.MustMarshal(resp)))
	}

	// SEN-канала нет в ядре — 503, но ответ JSON и с именем канала, без паники.
	code, resp = apiDo(t, s, tok, "GET", "/health?slot=sen0", "")
	if code != 503 {
		t.Fatalf("GET /health?slot=sen0: код %d, ждём 503", code)
	}
	if resp.Get2("slot") != "sen0" {
		t.Fatalf("GET /health?slot=sen0: slot = %v", resp.Get2("slot"))
	}
	if awg, _ := resp.Get2("awg").(jsjson.Object); awg == nil {
		t.Fatalf("GET /health?slot=sen0: нет awg: %s", string(jsjson.MustMarshal(resp)))
	}

	code, resp = apiDo(t, s, tok, "GET", "/awg/status", "")
	if code != 200 {
		t.Fatalf("GET /awg/status: код %d", code)
	}
	if _, ok := resp.Get("slot"); ok {
		t.Fatalf("GET /awg/status без slot добавил slot (старый контракт): %s", string(jsjson.MustMarshal(resp)))
	}
	if resp.Get2("up") != false {
		t.Fatalf("GET /awg/status без slot: %s", string(jsjson.MustMarshal(resp)))
	}
	for _, k := range []string{"peers", "publicKey"} {
		if _, ok := resp.Get(k); !ok {
			t.Fatalf("GET /awg/status потерял поле %q: %s", k, string(jsjson.MustMarshal(resp)))
		}
	}

	code, resp = apiDo(t, s, tok, "GET", "/awg/status?slot=sen0", "")
	if code != 200 {
		t.Fatalf("GET /awg/status?slot=sen0: код %d", code)
	}
	if resp.Get2("slot") != "sen0" || resp.Get2("up") != false {
		t.Fatalf("GET /awg/status?slot=sen0: %s", string(jsjson.MustMarshal(resp)))
	}

	// Неизвестный канал — 404, в том числе в теле /awg/restart.
	if code, _ := apiDo(t, s, tok, "GET", "/health?slot=bogus", ""); code != 404 {
		t.Fatalf("GET /health?slot=bogus: код %d, ждём 404", code)
	}
	if code, _ := apiDo(t, s, tok, "GET", "/awg/status?slot=bogus", ""); code != 404 {
		t.Fatalf("GET /awg/status?slot=bogus: код %d, ждём 404", code)
	}
	if code, _ := apiDo(t, s, tok, "POST", "/awg/restart", `{"slot":"bogus"}`); code != 404 {
		t.Fatalf("POST /awg/restart slot=bogus: код %d, ждём 404", code)
	}
}

// /api/shaping и /api/torrent принимают slot и не смешивают каналы в ответе.
func TestShapingTorrentStatusPerSlot(t *testing.T) {
	s, tok := slotsAuthServer(t)
	if _, err := s.upsertSlot("sen0", slotSEN, 51821, "10.10"); err != nil {
		t.Fatal(err)
	}

	code, resp := apiDo(t, s, tok, "GET", "/api/shaping?slot=sen0", "")
	if code != 200 {
		t.Fatalf("GET /api/shaping?slot=sen0: код %d", code)
	}
	if resp.Get2("slot") != "sen0" {
		t.Fatalf("shaping sen0: slot = %v", resp.Get2("slot"))
	}

	code, resp = apiDo(t, s, tok, "GET", "/api/torrent?slot=sen0", "")
	if code != 200 {
		t.Fatalf("GET /api/torrent?slot=sen0: код %d", code)
	}
	if resp.Get2("slot") != "sen0" {
		t.Fatalf("torrent sen0: slot = %v", resp.Get2("slot"))
	}

	if code, _ := apiDo(t, s, tok, "GET", "/api/shaping?slot=bogus", ""); code != 404 {
		t.Fatalf("GET /api/shaping?slot=bogus: код %d, ждём 404", code)
	}
	if code, _ := apiDo(t, s, tok, "GET", "/api/torrent?slot=bogus", ""); code != 404 {
		t.Fatalf("GET /api/torrent?slot=bogus: код %d, ждём 404", code)
	}
}
