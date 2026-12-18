package ui

// P4d: проход ротации — применение, подтверждение, дедлайн и завершение.

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/maeneko/forgetting/internal/rotation"
)

func rotationSetComponents(t *testing.T, s *Sub, comps []rotation.Component) {
	t.Helper()
	mustExec(t, s.a.db, "UPDATE rotation_policy SET components = ? WHERE scope_kind = 'server' AND scope_id = ?",
		mustJSON(comps), rotationApplyServer)
}

// rotationPass — один проход runner'а в заданное время.
func rotationPass(s *Sub, runID int64, at time.Time) error {
	runner := NewRotationRunner(s, NewRotationApplier(s))
	runner.clock = func() time.Time { return at }
	return runner.Run(context.Background(), runID)
}

func rotationRunState(t *testing.T, s *Sub, runID int64) *RotationRun {
	t.Helper()
	run, err := s.runByID(runID)
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func rotationDevicesOf(t *testing.T, s *Sub, runID int64) []*RotationRunDevice {
	t.Helper()
	devices, err := s.runDevices(runID)
	if err != nil {
		t.Fatal(err)
	}
	return devices
}

func TestRotationWorkerPSKBatchOK(t *testing.T) {
	_, s, fake := newRotationApplyFixture(t)
	rotationSetComponents(t, s, []rotation.Component{rotation.CompPSK})
	handshake := nowFn().Unix() + 300
	for id := int64(1); id <= 5; id++ {
		fake.setPeer("sen1", "PUB"+string(rune('0'+id)), handshake)
	}

	sc := rotationTestScheduler(s)
	_, run, err := sc.Start(nowFn(), rotationApplyServer)
	if err != nil {
		t.Fatal(err)
	}
	if err := rotationPass(s, run.ID, nowFn()); err != nil {
		t.Fatal(err)
	}
	got := rotationRunState(t, s, run.ID)
	if got.State != rotationRunDone || got.Result != runOK {
		t.Fatalf("запуск: %+v", got)
	}
	devices := rotationDevicesOf(t, s, run.ID)
	if len(devices) == 0 {
		t.Fatal("в запуске нет устройств")
	}
	for _, d := range devices {
		if d.State != runDeviceConfirmed {
			t.Errorf("устройство %d: %s", d.DeviceID, d.State)
		}
	}
	// PSK сменён один раз на когорту, только на активном канале.
	if calls := fake.pskFor("sen1"); len(calls) != len(devices) {
		t.Fatalf("PSK-вызовов %d на %d устройств: %v", len(calls), len(devices), calls)
	}
	if calls := fake.pskFor("awg1"); len(calls) != 0 {
		t.Fatalf("PSK тронул awg1: %v", calls)
	}
}

func TestRotationWorkerOKImpossibleWithoutHandshake(t *testing.T) {
	_, s, _ := newRotationApplyFixture(t)
	rotationSetComponents(t, s, []rotation.Component{rotation.CompPSK})
	sc := rotationTestScheduler(s)
	_, run, err := sc.Start(nowFn(), rotationApplyServer)
	if err != nil {
		t.Fatal(err)
	}
	if err := rotationPass(s, run.ID, nowFn()); err != nil {
		t.Fatal(err)
	}
	got := rotationRunState(t, s, run.ID)
	if got.State != rotationRunRunning || got.Result != "" {
		t.Fatalf("без handshake запуск завершился: %+v", got)
	}
	for _, d := range rotationDevicesOf(t, s, run.ID) {
		if d.State != runDeviceApplied {
			t.Errorf("устройство %d: %s, ожидали applied", d.DeviceID, d.State)
		}
	}
	if err := sc.Finish(run.ID, nil); err == nil {
		t.Fatal("Finish объявил ok без подтверждений")
	}
	if result, err := s.rotationRunResult(run.ID); err != nil || result != "" {
		t.Fatalf("результат недоделанного запуска: %q (%v)", result, err)
	}
}

// Устаревшая причина последней ошибки (например, временный 502 при опросе пиров)
// очищается, когда следующий проход успешно получил список пиров и просто ждёт handshake.
func TestRotationWorkerClearsStaleLastError(t *testing.T) {
	_, s, _ := newRotationApplyFixture(t)
	rotationSetComponents(t, s, []rotation.Component{rotation.CompPSK})
	sc := rotationTestScheduler(s)
	start := nowFn()
	_, run, err := sc.Start(start, rotationApplyServer)
	if err != nil {
		t.Fatal(err)
	}
	if err := rotationPass(s, run.ID, start); err != nil {
		t.Fatal(err)
	}
	mustExec(t, s.a.db, "UPDATE rotation_run_devices SET last_error = ? WHERE run_id = ?",
		"rotation: применение отложено: GET /api/peers?slot=sen1: 502 Сервер недоступен", run.ID)
	if err := rotationPass(s, run.ID, start.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := rotationRunState(t, s, run.ID); got.State != rotationRunRunning {
		t.Fatalf("запуск без handshake: %+v", got)
	}
	for _, d := range rotationDevicesOf(t, s, run.ID) {
		if d.State != runDeviceApplied || d.LastError != "" {
			t.Errorf("устройство %d: state=%s last_error=%q", d.DeviceID, d.State, d.LastError)
		}
	}
}

func TestRotationWorkerOfflinePartialThenNextRun(t *testing.T) {
	_, s, fake := newRotationApplyFixture(t)
	rotationSetComponents(t, s, []rotation.Component{rotation.CompPSK})
	sc := rotationTestScheduler(s)

	start := nowFn()
	_, run, err := sc.Start(start, rotationApplyServer)
	if err != nil {
		t.Fatal(err)
	}
	if err := rotationPass(s, run.ID, start); err != nil {
		t.Fatal(err)
	}
	// Офлайн-клиент: handshake не появляется, через 24 ч — partial.
	late := start.Add(25 * time.Hour)
	if err := rotationPass(s, run.ID, late); err != nil {
		t.Fatal(err)
	}
	got := rotationRunState(t, s, run.ID)
	if got.State != rotationRunDone || got.Result != runPartial {
		t.Fatalf("просроченный запуск: %+v", got)
	}
	for _, d := range rotationDevicesOf(t, s, run.ID) {
		if d.State != runDeviceTimeout {
			t.Errorf("устройство %d: %s, ожидали timeout", d.DeviceID, d.State)
		}
	}

	// Клиент вернулся: следующий запуск (следующая когорта) подтверждается.
	handshake := late.Unix() + 300
	for id := int64(1); id <= 5; id++ {
		fake.setPeer("sen1", "PUB"+string(rune('0'+id)), handshake)
	}
	_, run2, err := sc.Start(late.Add(time.Minute), rotationApplyServer)
	if err != nil {
		t.Fatal(err)
	}
	if err := rotationPass(s, run2.ID, late.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	got2 := rotationRunState(t, s, run2.ID)
	if got2.State != rotationRunDone || got2.Result != runOK {
		t.Fatalf("добор на следующем запуске: %+v", got2)
	}
	// Первый запуск остался partial: поздний handshake его не переписывает.
	if again := rotationRunState(t, s, run.ID); again.Result != runPartial {
		t.Fatalf("старый запуск переписан: %+v", again)
	}
}

func TestRotationWorkerDeviceKeyNeedsNewKey(t *testing.T) {
	_, s, fake := newRotationApplyFixture(t)
	rotationSetComponents(t, s, []rotation.Component{rotation.CompDeviceKey})
	sc := rotationTestScheduler(s)
	start := nowFn()
	_, run, err := sc.Start(start, rotationApplyServer)
	if err != nil {
		t.Fatal(err)
	}
	if err := rotationPass(s, run.ID, start); err != nil {
		t.Fatal(err)
	}
	if got := rotationRunState(t, s, run.ID); got.State != rotationRunRunning || got.Result != "" {
		t.Fatalf("device_key без нового ключа завершился: %+v", got)
	}
	for _, d := range rotationDevicesOf(t, s, run.ID) {
		if d.State != runDeviceApplied {
			t.Errorf("устройство %d: %s", d.DeviceID, d.State)
		}
	}

	// Клиент прислал новый ключ и подключился.
	for _, d := range rotationDevicesOf(t, s, run.ID) {
		pub := "NEW" + itoa(d.DeviceID)
		mustExec(t, s.a.db, "UPDATE devices SET pub_key = ?, rekey_requested = 0 WHERE id = ?", pub, d.DeviceID)
		fake.setPeer("sen1", pub, start.Unix()+300)
	}
	if err := rotationPass(s, run.ID, start.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := rotationRunState(t, s, run.ID); got.State != rotationRunDone || got.Result != runOK {
		t.Fatalf("после нового ключа: %+v", got)
	}
}

func TestRotationWorkerI1IsChannelWide(t *testing.T) {
	_, s, fake := newRotationApplyFixture(t)
	rotationSetComponents(t, s, []rotation.Component{rotation.CompI1})
	mustExec(t, s.a.db, "UPDATE server_state SET active_slot = 'awg1' WHERE server_id = ?", rotationApplyServer)
	sc := rotationTestScheduler(s)
	start := nowFn()
	_, run, err := sc.Start(start, rotationApplyServer)
	if err != nil {
		t.Fatal(err)
	}
	if err := rotationPass(s, run.ID, start); err != nil {
		t.Fatal(err)
	}
	if got := rotationRunState(t, s, run.ID); got.State != rotationRunDone || got.Result != runOK {
		t.Fatalf("i1-запуск: %+v", got)
	}
	if got := fake.maskedSlots(); !slices.Equal(got, []string{"awg1"}) {
		t.Fatalf("masking: %v", got)
	}
	notes := rotationNotes(rotationRunState(t, s, run.ID))
	if len(notes) == 0 {
		t.Fatal("в отчёте нет оговорки про всех клиентов канала")
	}
}

// cancelAfterPSK — Applier, который рвёт контекст сразу после успешного применения PSK:
// проверяем, что прерывание посреди прохода не откатывает уже сделанное и не даёт ok.
type cancelAfterPSK struct {
	Applier
	cancel context.CancelFunc
}

func (c cancelAfterPSK) ApplyPSK(ctx context.Context, serverID int64, slot string, devices []int64) error {
	if err := c.Applier.ApplyPSK(ctx, serverID, slot, devices); err != nil {
		return err
	}
	c.cancel()
	return nil
}

// Ручной запуск с ожиданием handshake продолжается фоновым sweep даже при выключенном
// ROTATION_SCHEDULER (автозапуск по расписанию при этом не включается).
func TestRotationSweepContinuesUnfinishedWithoutScheduler(t *testing.T) {
	t.Setenv("ROTATION_SCHEDULER", "off")
	_, s, fake := newRotationApplyFixture(t)
	rotationSetComponents(t, s, []rotation.Component{rotation.CompPSK})
	sc := rotationTestScheduler(s)

	start := nowFn()
	_, run, err := sc.Start(start, rotationApplyServer)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := rotationPass(s, run.ID, start); err != nil {
		t.Fatalf("rotationPass: %v", err)
	}
	if got := rotationRunState(t, s, run.ID); got.State != rotationRunRunning || got.Result != "" {
		t.Fatalf("без handshake запуск завершился: %+v", got)
	}

	// Клиенты подключились: фоновый sweep должен сам довести запуск до ok.
	handshake := start.Unix() + 300
	for id := int64(1); id <= 5; id++ {
		fake.setPeer("sen1", "PUB"+string(rune('0'+id)), handshake)
	}
	a := s.a
	a.sweepRotation()

	deadline := time.Now().Add(2 * time.Second)
	for {
		got := rotationRunState(t, s, run.ID)
		if got.State == rotationRunDone && got.Result == runOK {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("sweep не довёл ручной запуск до ok: %+v", got)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRotationWorkerAbortKeepsAppliedAndNoOK(t *testing.T) {
	_, s, _ := newRotationApplyFixture(t)
	rotationSetComponents(t, s, []rotation.Component{rotation.CompPSK})
	sc := rotationTestScheduler(s)

	// Пауза и abort после применения: состояния устройств не откатываются.
	start := nowFn()
	_, run, err := sc.Start(start, rotationApplyServer)
	if err != nil {
		t.Fatal(err)
	}
	if err := rotationPass(s, run.ID, start); err != nil {
		t.Fatal(err)
	}
	if err := sc.Pause(run.ID); err != nil {
		t.Fatal(err)
	}
	if err := rotationPass(s, run.ID, start.Add(time.Minute)); err != nil {
		t.Fatalf("проход по paused: %v", err)
	}
	if err := sc.Abort(run.ID); err != nil {
		t.Fatal(err)
	}
	got := rotationRunState(t, s, run.ID)
	if got.State != rotationRunAborted || got.Result != "" {
		t.Fatalf("abort: %+v", got)
	}
	for _, d := range rotationDevicesOf(t, s, run.ID) {
		if d.State != runDeviceApplied {
			t.Errorf("применённое устройство %d откатили: %s", d.DeviceID, d.State)
		}
	}
	if err := sc.Finish(run.ID, nil); err == nil {
		t.Fatal("abort-запуск принял finish")
	}

	// Прерывание контекста ровно после ApplyPSK: PSK в БД уже новый, applied_at нет,
	// запуск не завершён.
	_, run2, err := sc.Start(start.Add(2*time.Minute), rotationApplyServer)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	runner := NewRotationRunner(s, cancelAfterPSK{Applier: NewRotationApplier(s), cancel: cancel})
	if err := runner.Run(ctx, run2.ID); !errors.Is(err, context.Canceled) {
		t.Fatalf("прерванный проход: %v", err)
	}
	if got := rotationRunState(t, s, run2.ID); got.State != rotationRunRunning || got.Result != "" {
		t.Fatalf("после отмены: %+v", got)
	}
	for _, d := range rotationDevicesOf(t, s, run2.ID) {
		if d.State != runDeviceApplied {
			t.Errorf("устройство %d: %s, ожидали applied (PSK применён, подтверждение не проверялось)", d.DeviceID, d.State)
		}
		if d.AppliedAt.IsZero() {
			t.Errorf("устройство %d без applied_at", d.DeviceID)
		}
	}
	if err := sc.Abort(run2.ID); err != nil {
		t.Fatal(err)
	}
	if got := rotationRunState(t, s, run2.ID); got.Result != "" {
		t.Fatalf("abort дал результат: %+v", got)
	}
}

func TestRotationRunScopedToServer(t *testing.T) {
	_, s, _ := newRotationApplyFixture(t)
	sc := rotationTestScheduler(s)
	if _, run, err := sc.Start(nowFn(), rotationApplyServer); err != nil || run == nil {
		t.Fatalf("старт: %v", err)
	}
	policy := s.rotationPolicy("server", rotationApplyServer)
	if policy == nil {
		t.Fatal("нет политики")
	}
	other := int64(rotationApplyServer + 1)
	serverA := int64(rotationApplyServer)
	runA, err := s.activeRunFor(policy.ID, &serverA)
	if err != nil || runA == nil {
		t.Fatalf("запуск сервера A не найден: %v", err)
	}
	if runB, err := s.activeRunFor(policy.ID, &other); err != nil || runB != nil {
		t.Fatalf("запуск A виден серверу B: %+v (%v)", runB, err)
	}
	if runB, err := s.activeRunForServer(other); err != nil || runB != nil {
		t.Fatalf("activeRunForServer(B): %+v (%v)", runB, err)
	}
	runsB, err := s.listServerRuns(other, 0)
	if err != nil || len(runsB) != 0 {
		t.Fatalf("список запусков B: %+v (%v)", runsB, err)
	}
	runsA, err := s.listServerRuns(rotationApplyServer, 0)
	if err != nil || len(runsA) != 1 {
		t.Fatalf("список запусков A: %+v (%v)", runsA, err)
	}
}
