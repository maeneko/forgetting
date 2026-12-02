package ui

// Endpoint-ротация: опубликованная точка входа выдаётся только когорте, retired
// откатывается на профиль, отсутствие published — окончательный отказ.

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/maeneko/forgetting/internal/jsjson"
	"github.com/maeneko/forgetting/internal/rotation"
)

// rotationRev — rev конфига устройства: меняется при любом изменении сервера.
func rotationRev(t *testing.T, s *Sub, deviceID int64) string {
	t.Helper()
	dev := s.deviceByID(s.a.db, deviceID)
	if dev == nil {
		t.Fatalf("устройство %d не найдено", deviceID)
	}
	rev, _ := field(s.buildConfig(dev, nil), "rev").(string)
	return rev
}

// rotationConfigEndpoint — endpoint сервера в конфиге устройства ("" — сервера нет).
func rotationConfigEndpoint(t *testing.T, s *Sub, deviceID int64) string {
	t.Helper()
	dev := s.deviceByID(s.a.db, deviceID)
	if dev == nil {
		t.Fatalf("устройство %d не найдено", deviceID)
	}
	cfg := s.buildConfig(dev, nil)
	servers := arr(cfg.Get2("servers"))
	if len(servers) == 0 {
		return ""
	}
	o, _ := servers[0].(jsjson.Object)
	ep, _ := o.Get2("endpoint").(string)
	return ep
}

func rotationTestEntrypoint(t *testing.T, s *Sub, host string, port int64) int64 {
	t.Helper()
	e := &entrypointRow{
		ServerID: rotationApplyServer, Slot: "sen1", Kind: "udp",
		Host: host, Port: port, State: entrypointPublished,
	}
	if err := s.saveEntrypoint(e); err != nil {
		t.Fatal(err)
	}
	return e.ID
}

// Две опубликованные точки: когорта получает стабильно первую, у остальных rev не
// меняется — ApplyEndpoint не трогает entrypoint_id вне когорты.
func TestRotationApplyEndpointOnlyCohort(t *testing.T) {
	_, s, _ := newRotationApplyFixture(t)
	applier := NewRotationApplier(s)
	ctx := context.Background()

	first := rotationTestEntrypoint(t, s, "203.0.113.9", 443)
	rotationTestEntrypoint(t, s, "203.0.113.10", 444)

	revOther := rotationRev(t, s, 2)
	if err := applier.ApplyEndpoint(ctx, rotationApplyServer, "sen1", []int64{1}); err != nil {
		t.Fatalf("ApplyEndpoint: %v", err)
	}
	if got := s.devicePeer(1, rotationApplyServer, "sen1"); got == nil {
		t.Fatal("пир устройства 1 пропал")
	}
	var ep sql.NullInt64
	if err := s.a.db.QueryRow("SELECT entrypoint_id FROM device_peers WHERE device_id = 1 AND server_id = ? AND slot = 'sen1'",
		rotationApplyServer).Scan(&ep); err != nil {
		t.Fatal(err)
	}
	if !ep.Valid || ep.Int64 != first {
		t.Fatalf("entrypoint устройства 1 = %+v, ожидали #%d", ep, first)
	}
	var other sql.NullInt64
	if err := s.a.db.QueryRow("SELECT entrypoint_id FROM device_peers WHERE device_id = 2 AND server_id = ? AND slot = 'sen1'",
		rotationApplyServer).Scan(&other); err != nil {
		t.Fatal(err)
	}
	if other.Valid {
		t.Fatalf("точка входа назначена вне когорты: %+v", other)
	}
	if got := rotationRev(t, s, 2); got != revOther {
		t.Fatalf("rev устройства вне когорты изменился: %q → %q", revOther, got)
	}
	if got := rotationConfigEndpoint(t, s, 1); got != "203.0.113.9:443" {
		t.Fatalf("endpoint когорты = %q", got)
	}
}

// Точку вывели (retired): новые назначения невозможны, но уже назначенный пир
// откатывается на адрес канала без падения запуска.
func TestRotationApplyEndpointRetiredFallback(t *testing.T) {
	_, s, _ := newRotationApplyFixture(t)
	applier := NewRotationApplier(s)
	ctx := context.Background()

	id := rotationTestEntrypoint(t, s, "203.0.113.9", 443)
	if err := applier.ApplyEndpoint(ctx, rotationApplyServer, "sen1", []int64{1, 2}); err != nil {
		t.Fatal(err)
	}
	if err := s.setEntrypointState(id, entrypointRetired); err != nil {
		t.Fatal(err)
	}
	// Пир 1 уже был на retired-точке — откат на профиль, без ошибки.
	if err := applier.ApplyEndpoint(ctx, rotationApplyServer, "sen1", []int64{1}); err != nil {
		t.Fatalf("retired fallback: %v", err)
	}
	var ep sql.NullInt64
	if err := s.a.db.QueryRow("SELECT entrypoint_id FROM device_peers WHERE device_id = 1 AND server_id = ? AND slot = 'sen1'",
		rotationApplyServer).Scan(&ep); err != nil {
		t.Fatal(err)
	}
	if ep.Valid {
		t.Fatalf("retired-точка осталась у пира: %+v", ep)
	}
	// А пир без назначения остаётся без точки — назначать нечего, это отказ.
	if err := applier.ApplyEndpoint(ctx, rotationApplyServer, "sen1", []int64{3}); !errors.Is(err, errRotationPermanent) {
		t.Fatalf("нет published: %v", err)
	}
}

// Нет ни одной опубликованной точки и назначения нет: отказ, устройства failed,
// запуск failed.
func TestRotationEndpointNoPublishedFailsRun(t *testing.T) {
	_, s, _ := newRotationApplyFixture(t)
	rotationSetComponents(t, s, []rotation.Component{rotation.CompEndpoint})
	sc := rotationTestScheduler(s)
	start := nowFn()
	_, run, err := sc.Start(start, rotationApplyServer)
	if err != nil {
		t.Fatal(err)
	}
	if err := rotationPass(s, run.ID, start); err != nil {
		t.Fatal(err)
	}
	got := rotationRunState(t, s, run.ID)
	if got.State != rotationRunFailed || got.Result != runFailed {
		t.Fatalf("без published: %+v", got)
	}
	for _, d := range rotationDevicesOf(t, s, run.ID) {
		if d.State != runDeviceFailed {
			t.Errorf("устройство %d: %s, ожидали failed", d.DeviceID, d.State)
		}
	}
}
