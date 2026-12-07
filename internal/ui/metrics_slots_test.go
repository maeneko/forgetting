package ui

import (
	"testing"

	"github.com/maeneko/forgetting/internal/jsjson"
)

// Панель без локального VPN читает ноды и должна складывать каналы сама: старые ctrl
// (0.6.0/0.6.1) отдают в slots[] оба канала, но верхние peers — только awg1.
func TestSlotMetricSumsSlots(t *testing.T) {
	d := jsjson.Object{
		{Key: "peers", Val: jsjson.Object{{Key: "total", Val: 2.0}, {Key: "online", Val: 1.0}}},
		{Key: "rx_bytes", Val: 10.0},
		{Key: "slots", Val: []any{
			jsjson.Object{{Key: "peers", Val: jsjson.Object{{Key: "total", Val: 2.0}, {Key: "online", Val: 1.0}}}, {Key: "rx_bytes", Val: 10.0}, {Key: "up", Val: false}},
			jsjson.Object{{Key: "peers", Val: jsjson.Object{{Key: "total", Val: 5.0}, {Key: "online", Val: 3.0}}}, {Key: "rx_bytes", Val: 90.0}, {Key: "up", Val: true}},
		}},
	}
	if got := slotMetric(d,
		func(d any) any { return field(d, "peers", "total") },
		func(s any) any { return field(s, "peers", "total") }); got != 7 {
		t.Fatalf("slotMetric peers = %v, ждём 7", got)
	}
	if got := slotMetric(d,
		func(d any) any { return field(d, "peers", "online") },
		func(s any) any { return field(s, "peers", "online") }); got != 4 {
		t.Fatalf("slotMetric online = %v, ждём 4", got)
	}
	if got := slotMetric(d,
		func(d any) any { return field(d, "rx_bytes") },
		func(s any) any { return field(s, "rx_bytes") }); got != 100 {
		t.Fatalf("slotMetric rx = %v, ждём 100", got)
	}
	if !anySlotUp(d) {
		t.Fatal("anySlotUp = false, ждём true: sen0 поднят, awg1 нет")
	}
}

func TestSlotMetricFallsBackToTop(t *testing.T) {
	d := jsjson.Object{
		{Key: "peers", Val: jsjson.Object{{Key: "total", Val: 2.0}}},
		{Key: "up", Val: true},
	}
	if got := slotMetric(d,
		func(d any) any { return field(d, "peers", "total") },
		func(s any) any { return 0 }); got != 2 {
		t.Fatalf("slotMetric без slots = %v, ждём 2", got)
	}
	if !anySlotUp(d) {
		t.Fatal("anySlotUp без slots = false, ждём true")
	}
}
