package ui

import (
	"testing"

	"github.com/maeneko/forgetting/internal/jsjson"
)

// /ui/overview — один запрос панели вместо трёх: health, users и stats приходят
// вложенными объектами со своими status. Локальный awg-ctrl вызывается параллельно,
// к ноде уходит req_batch; здесь проверяем контракт для локального сервера.
func TestOverviewLocal(t *testing.T) {
	a, _, _, awg := newUsageTest(t, 1)
	app := a.routes()

	code, out := usageCall(t, app, "GET", "/ui/overview", a.sign(), "")
	if code != 200 {
		t.Fatalf("GET /ui/overview: %d", code)
	}
	if got := field(out, "server_id"); got != float64(0) {
		t.Fatalf("server_id: %v", got)
	}
	for _, name := range []string{"health", "users", "stats"} {
		part, ok := field(out, name).(jsjson.Object)
		if !ok {
			t.Fatalf("%s: не объект: %#v", name, field(out, name))
		}
		if st := part.Get2("status"); st != float64(200) {
			t.Fatalf("%s.status: %#v", name, st)
		}
		if part.Get2("data") == nil {
			t.Fatalf("%s.data пуст", name)
		}
	}
	if got := len(awg.lastCalls()); got != 3 {
		t.Fatalf("awg-ctrl получил %d запросов, ожидали 3: %v", got, awg.lastCalls())
	}
}
