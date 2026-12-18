package ui

// P4b/P4d: политики, планировщик и история запусков ротации.

import (
	"database/sql"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/maeneko/forgetting/internal/rotation"
)

const rotationTestServer int64 = 7

// newRotationFixture — сервер 7 на sen1 с пятью устройствами и пирами. Онлайн и
// отсутствие переноса подменяются полями планировщика: стенд нод здесь не нужен.
func newRotationFixture(t *testing.T) (*Sub, *sql.DB, *RotationScheduler) {
	t.Helper()
	// Прежние тесты планировщика используют psk/device_key/endpoint/структурные:
	// возвращаем старый набор компонентов; новые тесты по умолчанию выключают флаг сами.
	t.Setenv("ROTATION_LEGACY_COMPONENTS", "on")
	s, db := newNetworksSub(t)
	seedDevice(t, db) // мастер 1, устройства 1 и 2
	for id := int64(3); id <= 5; id++ {
		mustExec(t, db, `INSERT INTO devices (id, master_id, device_id, pub_key, auth_pub, created_at)
            VALUES (?, 1, ?, ?, ?, 1)`, id, "device-"+string(rune('0'+id)), "PUB"+string(rune('0'+id)), "AUTH"+string(rune('0'+id)))
	}
	for id := int64(1); id <= 5; id++ {
		mustExec(t, db, `INSERT INTO device_peers (device_id, server_id, slot, peer_pub, ip, psk)
            VALUES (?, ?, 'sen1', ?, ?, 'PSK')`, id, rotationTestServer, "PEER"+string(rune('0'+id)), "10.0.0."+string(rune('0'+id)))
	}
	mustExec(t, db, "INSERT INTO master_servers (master_id, server_id) VALUES (1, ?)", rotationTestServer)
	mustExec(t, db, "INSERT INTO server_state (server_id, active_slot, updated_at) VALUES (?, 'sen1', 1)", rotationTestServer)

	sc := NewRotationScheduler(s)
	sc.ServerOnline = func(int64) bool { return true }
	sc.ReserveReady = func(int64) bool { return false }
	sc.ActiveCycle = func(int64) bool { return false }
	sc.MigrationActive = func(int64) bool { return false }
	return s, db, sc
}

func saveRotationTestPolicy(t *testing.T, s *Sub, p *RotationPolicy) {
	t.Helper()
	if err := s.savePolicy(p); err != nil {
		t.Fatalf("savePolicy: %v", err)
	}
}

// serverRotationPolicy — серверная политика с поддерживаемыми компонентами: глобальная
// теперь только шаблон, а safe/full содержат endpoint и структурные.
func serverRotationPolicy(cohortTotal int) *RotationPolicy {
	return &RotationPolicy{ScopeID: rotationTestServer, Policy: rotation.Policy{
		Scope: rotation.ScopeServer, Enabled: true, Preset: rotation.PresetCustom,
		Components:  []rotation.Component{rotation.CompPSK, rotation.CompDeviceKey},
		CohortTotal: cohortTotal,
	}}
}

func rotationPolicyByID(t *testing.T, s *Sub, id int64) *RotationPolicy {
	t.Helper()
	p, err := rotationPolicyFromRow(s.rotationPolicyByID(id))
	if err != nil || p == nil {
		t.Fatalf("политика #%d: %v", id, err)
	}
	return p
}

func latestRun(t *testing.T, s *Sub, policyID int64) *RotationRun {
	t.Helper()
	runs, err := s.listRuns(policyID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) == 0 {
		t.Fatal("нет запусков")
	}
	return runs[0]
}

// confirmRunDevices — отметить все устройства запуска подтверждёнными, чтобы Finish
// мог вычислить ok. В настоящем проходе это делает handshake.
func confirmRunDevices(t *testing.T, s *Sub, runID int64) {
	t.Helper()
	devices, err := s.runDevices(runID)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range devices {
		if err := s.setRunDeviceState(runID, d.DeviceID, runDeviceConfirmed, time.Unix(1_000, 0), ""); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRotationPolicyScopes(t *testing.T) {
	s, _, _ := newRotationFixture(t)

	global := &RotationPolicy{Policy: rotation.Policy{
		Enabled: true, Preset: rotation.PresetSafe,
		Days: []time.Weekday{time.Monday, time.Wednesday}, Hours: []int{3, 4, 5},
		CohortTotal: 3,
	}}
	saveRotationTestPolicy(t, s, global)
	if global.ID == 0 || global.Policy.Scope != rotation.ScopeGlobal {
		t.Fatalf("глобальная политика: %+v", global)
	}

	server := &RotationPolicy{ScopeID: rotationTestServer, Policy: rotation.Policy{
		Scope: rotation.ScopeServer, Enabled: true, Preset: rotation.PresetFull, CohortTotal: 2,
	}}
	saveRotationTestPolicy(t, s, server)

	channel := &RotationPolicy{ScopeID: rotationTestServer, Channel: "sen2", Policy: rotation.Policy{
		Scope: rotation.ScopeChannel, Enabled: true, Preset: rotation.PresetCustom,
		Components: []rotation.Component{rotation.CompPSK, rotation.CompDeviceKey}, CohortTotal: 2,
	}}
	saveRotationTestPolicy(t, s, channel)

	if s.rotationPolicy("channel:sen2", rotationTestServer) == nil {
		t.Fatal("канальная политика не сохранена в области channel:<slot>")
	}

	g, sv, ch, err := s.loadPolicies(rotationTestServer, "sen2")
	if err != nil {
		t.Fatal(err)
	}
	if g == nil || sv == nil || ch == nil {
		t.Fatalf("уровни: global=%v server=%v channel=%v", g, sv, ch)
	}
	if !slices.Equal(g.Policy.Days, []time.Weekday{time.Monday, time.Wednesday}) ||
		!slices.Equal(g.Policy.Hours, []int{3, 4, 5}) {
		t.Fatalf("окно глобальной политики: дни %v часы %v", g.Policy.Days, g.Policy.Hours)
	}
	if g.Policy.IntervalMin != rotation.MinInterval || g.Policy.IntervalMax != rotation.MaxInterval {
		t.Fatalf("интервал по умолчанию: %s–%s", g.Policy.IntervalMin, g.Policy.IntervalMax)
	}
	if ch.Policy.Preset != rotation.PresetCustom ||
		!slices.Equal(ch.Policy.Components, []rotation.Component{rotation.CompPSK, rotation.CompDeviceKey}) {
		t.Fatalf("канальная политика: %+v", ch.Policy)
	}

	// Временно действует только серверная политика: заполненный канал её не
	// перекрывает, но политика канала по-прежнему хранится и читается.
	if got := ResolveRotationPolicy(g, sv, ch); got != sv {
		t.Fatalf("действующая политика должна быть серверной: %+v", got)
	}
	if got, err := s.resolvePolicy(rotationTestServer, "sen2"); err != nil || got == nil || got.ID != sv.ID {
		t.Fatalf("resolvePolicy при заполненном канале: %+v (%v)", got, err)
	}

	// Канал sen1 не перекрыт — работает серверная политика.
	g2, sv2, ch2, err := s.loadPolicies(rotationTestServer, "sen1")
	if err != nil {
		t.Fatal(err)
	}
	if ch2 != nil {
		t.Fatalf("канал sen1 получил чужую политику: %+v", ch2)
	}
	if got := ResolveRotationPolicy(g2, sv2, ch2); got != sv2 {
		t.Fatalf("приоритет сервера: %+v", got)
	}

	ch.Policy.Enabled = false
	saveRotationTestPolicy(t, s, ch)
	g3, sv3, ch3, err := s.loadPolicies(rotationTestServer, "sen2")
	if err != nil {
		t.Fatal(err)
	}
	if got := ResolveRotationPolicy(g3, sv3, ch3); got != sv3 {
		t.Fatalf("отключённый канал не должен влиять: %+v", got)
	}

	// enabled=false серверной политики — это «ротации нет», без наследования от
	// глобальной или канальной.
	server.Policy.Enabled = false
	saveRotationTestPolicy(t, s, server)
	g4, sv4, ch4, err := s.loadPolicies(rotationTestServer, "sen2")
	if err != nil {
		t.Fatal(err)
	}
	if got := ResolveRotationPolicy(g4, sv4, ch4); got != nil {
		t.Fatalf("отключённая серверная политика не должна наследовать другой уровень: %+v", got)
	}
	if got, err := s.resolvePolicy(rotationTestServer, "sen2"); err != nil || got != nil {
		t.Fatalf("resolvePolicy при enabled=false: %+v (%v)", got, err)
	}
	if got := ResolveRotationPolicy(nil, nil, nil); got != nil {
		t.Fatalf("пустой набор уровней: %+v", got)
	}
}

func TestRotationNextAtWindowAndPurity(t *testing.T) {
	s, _, _ := newRotationFixture(t)
	now := time.Date(2026, time.March, 2, 12, 0, 0, 0, time.UTC)
	old := nowFn
	nowFn = func() time.Time { return now }
	t.Cleanup(func() { nowFn = old })

	p := serverRotationPolicy(2)
	p.Policy.Hours = []int{3}
	saveRotationTestPolicy(t, s, p)

	next, err := s.nextRotation(rotationTestServer)
	if err != nil {
		t.Fatal(err)
	}
	if next.Before(now.Add(rotation.MinInterval)) || next.After(now.Add(rotation.MaxInterval)) {
		t.Fatalf("next_at %s вне 2.5–5 дней от %s", next, now)
	}
	if next.Hour() != 3 {
		t.Fatalf("next_at %s не попал в разрешённый час 3", next)
	}
	if row := s.rotationPolicyByID(p.ID); row.NextAt.Valid {
		t.Fatal("nextRotation записал next_at: побочный эффект")
	}

	past := now.Add(-96 * time.Hour)
	p.Policy.NextAt = past
	saveRotationTestPolicy(t, s, p)
	for i := 0; i < 2; i++ {
		got, err := s.nextRotation(rotationTestServer)
		if err != nil {
			t.Fatal(err)
		}
		if !got.Equal(past) {
			t.Fatalf("сохранённый next_at: got %s want %s", got, past)
		}
	}
	if row := s.rotationPolicyByID(p.ID); !row.NextAt.Valid || time.Unix(row.NextAt.Int64, 0).Unix() != past.Unix() {
		t.Fatalf("next_at изменился после чтения: %+v", row.NextAt)
	}

	future := now.Add(30 * time.Hour)
	p.Policy.NextAt = future
	saveRotationTestPolicy(t, s, p)
	if got, _ := s.nextRotation(rotationTestServer); !got.Equal(future) {
		t.Fatalf("будущий next_at: got %s want %s", got, future)
	}
}

func TestRotationDueCatchUpOnceAndFinishMovesNextAt(t *testing.T) {
	s, _, sc := newRotationFixture(t)
	now := time.Date(2026, time.March, 2, 12, 0, 0, 0, time.UTC)

	p := serverRotationPolicy(2)
	p.Policy.NextAt = now.Add(-96 * time.Hour)
	saveRotationTestPolicy(t, s, p)

	due, err := sc.Due(now)
	if err != nil {
		t.Fatal(err)
	}
	if len(due) != 1 {
		t.Fatalf("due: %+v", due)
	}
	if due[0].ServerID != rotationTestServer || due[0].Channel != "sen1" || due[0].PolicyID != p.ID || !due[0].CatchUp {
		t.Fatalf("догоняющий due: %+v", due[0])
	}

	preview, run, err := sc.Start(now, rotationTestServer)
	if err != nil {
		t.Fatal(err)
	}
	if preview.Plan.Cohort.Index != 0 || preview.Plan.Cohort.Total != 2 {
		t.Fatalf("когорта запуска: %+v", preview.Plan.Cohort)
	}
	if run == nil || run.State != rotationRunRunning || run.ServerID == nil || *run.ServerID != rotationTestServer || run.Slot != "sen1" {
		t.Fatalf("запуск: %+v", run)
	}
	latestRun(t, s, p.ID)

	// Пока запуск идёт, тот же пропуск не догоняется второй раз.
	if again, err := sc.Due(now.Add(time.Minute)); err != nil || len(again) != 0 {
		t.Fatalf("повторный due: %+v (%v)", again, err)
	}

	// Без подтверждений Finish не имеет права объявить ok.
	if err := sc.Finish(run.ID, nil); err == nil {
		t.Fatal("Finish при pending устройствах не должен завершать запуск")
	}
	confirmRunDevices(t, s, run.ID)

	finishAt := now.Add(time.Hour)
	sc.clock = func() time.Time { return finishAt }
	if err := sc.Finish(run.ID, nil); err != nil {
		t.Fatal(err)
	}
	got := rotationPolicyByID(t, s, p.ID)
	if !got.Policy.NextAt.After(finishAt) {
		t.Fatalf("next_at не сдвинулся: %s", got.Policy.NextAt)
	}
	if got.Policy.NextAt.Before(finishAt.Add(rotation.MinInterval)) ||
		got.Policy.NextAt.After(finishAt.Add(rotation.MaxInterval)) {
		t.Fatalf("новый next_at %s вне 2.5–5 дней от %s", got.Policy.NextAt, finishAt)
	}
	if due, err := sc.Due(finishAt.Add(time.Minute)); err != nil || len(due) != 0 {
		t.Fatalf("due после завершения: %+v (%v)", due, err)
	}
}

// Канальная и глобальная политики — задел на будущее: Due их пропускает, Start
// отказывается, пока нет серверной. Включённая серверная политика не нужна — при
// её отсутствии действующей политики нет.
func TestRotationGlobalPolicyIsTemplate(t *testing.T) {
	s, _, sc := newRotationFixture(t)
	now := time.Date(2026, time.March, 2, 12, 0, 0, 0, time.UTC)
	g := &RotationPolicy{Policy: rotation.Policy{
		Enabled: true, Preset: rotation.PresetSafe, CohortTotal: 1, NextAt: now.Add(-time.Hour),
	}}
	saveRotationTestPolicy(t, s, g)

	if due, err := sc.Due(now); err != nil || len(due) != 0 {
		t.Fatalf("глобальная политика попала в due: %+v (%v)", due, err)
	}
	if _, _, err := sc.Start(now, rotationTestServer); !errors.Is(err, ErrNoRotationPolicy) {
		t.Fatalf("Start по глобальной политике: %v", err)
	}
	if runs, err := s.listRuns(g.ID, 0); err != nil || len(runs) != 0 {
		t.Fatalf("запуск по глобальной политике создан: %+v (%v)", runs, err)
	}

	ch := &RotationPolicy{ScopeID: rotationTestServer, Channel: "sen1", Policy: rotation.Policy{
		Scope: rotation.ScopeChannel, Enabled: true, Preset: rotation.PresetCustom,
		Components: []rotation.Component{rotation.CompPSK}, CohortTotal: 1,
	}}
	saveRotationTestPolicy(t, s, ch)

	if due, err := sc.Due(now); err != nil || len(due) != 0 {
		t.Fatalf("канальная политика попала в due без серверной: %+v (%v)", due, err)
	}
	if _, _, err := sc.Start(now, rotationTestServer); !errors.Is(err, ErrNoRotationPolicy) {
		t.Fatalf("Start по канальной политике без серверной: %v", err)
	}
	if runs, err := s.listRuns(ch.ID, 0); err != nil || len(runs) != 0 {
		t.Fatalf("запуск по канальной политике создан: %+v (%v)", runs, err)
	}
}

func TestRotationDueSkipsFrozenAwg1(t *testing.T) {
	s, db, sc := newRotationFixture(t)
	now := time.Date(2026, time.March, 2, 12, 0, 0, 0, time.UTC)
	mustExec(t, db, "UPDATE server_state SET active_slot = 'awg1' WHERE server_id = ?", rotationTestServer)

	p := serverRotationPolicy(1)
	p.Policy.NextAt = now.Add(-time.Hour)
	saveRotationTestPolicy(t, s, p)

	if due, err := sc.Due(now); err != nil || len(due) != 0 {
		t.Fatalf("awg1 попал в автоматическую ротацию: %+v (%v)", due, err)
	}
	// Ручной запуск на awg1 не запрещён: заморожен только автоматический. psk и
	// device_key на awg1 поддерживаются.
	if _, _, err := sc.Start(now, rotationTestServer); err != nil {
		t.Fatalf("ручной старт на awg1: %v", err)
	}
}

func TestRotationCohortCycle(t *testing.T) {
	s, _, sc := newRotationFixture(t)
	now := time.Date(2026, time.March, 2, 12, 0, 0, 0, time.UTC)

	p := serverRotationPolicy(3)
	saveRotationTestPolicy(t, s, p)

	want := [][]string{{"1", "4"}, {"2", "5"}, {"3"}}
	for i, devices := range want {
		preview, run, err := sc.Start(now.Add(time.Duration(i)*time.Minute), rotationTestServer)
		if err != nil {
			t.Fatalf("старт #%d: %v", i, err)
		}
		if preview.Plan.Cohort.Index != i || !slices.Equal(preview.Plan.Cohort.Devices, devices) {
			t.Fatalf("когорта #%d: %+v, ожидали %v", i, preview.Plan.Cohort, devices)
		}
		got := rotationPolicyByID(t, s, p.ID)
		if got.Policy.CohortIndex != (i+1)%3 {
			t.Fatalf("cohort_index после #%d: %d", i, got.Policy.CohortIndex)
		}
		confirmRunDevices(t, s, run.ID)
		if err := sc.Finish(run.ID, nil); err != nil {
			t.Fatalf("финиш #%d: %v", i, err)
		}
	}
}

// На awg1 структурные компоненты по-прежнему не поддержаны (нет резервного канала):
// запуск отклоняется целиком, не создавая строку и не ставя маркер цикла.
func TestRotationUnsupportedPresetsOnAwg1Rejected(t *testing.T) {
	now := time.Date(2026, time.March, 2, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		preset rotation.Preset
		comps  []rotation.Component
	}{
		{"full", rotation.PresetFull, nil},
		{"server_key custom", rotation.PresetCustom, []rotation.Component{rotation.CompPSK, rotation.CompServerKey}},
		{"identity custom", rotation.PresetCustom, []rotation.Component{
			rotation.CompServerKey, rotation.CompListenPort, rotation.CompSubnet, rotation.CompIdentity}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, db, sc := newRotationFixture(t)
			mustExec(t, db, "UPDATE server_state SET active_slot = 'awg1' WHERE server_id = ?", rotationTestServer)
			p := &RotationPolicy{ScopeID: rotationTestServer, Policy: rotation.Policy{
				Scope: rotation.ScopeServer, Enabled: true, Preset: tc.preset,
				Components: tc.comps, CohortTotal: 1,
			}}
			saveRotationTestPolicy(t, s, p)
			_, _, err := sc.Start(now, rotationTestServer)
			var unsup *UnsupportedComponentsError
			if !errors.As(err, &unsup) || len(unsup.Components) == 0 {
				t.Fatalf("ожидали UnsupportedComponentsError, получили %v", err)
			}
			if runs, _ := s.listRuns(p.ID, 0); len(runs) != 0 {
				t.Fatalf("запуск создан при неподдерживаемом плане: %+v", runs)
			}
			if s.serverCycleActive(rotationTestServer) {
				t.Fatal("маркер структурного цикла поставлен отклонённому запуску")
			}
		})
	}
}

// Без резерва SEN-запуск не блокируется: Start сам создаёт канал (PrepareReserve).
// Здесь проверяем Preview: would_start не из-за ErrReserveNotReady.
func TestRotationPreviewSENStructuralWithoutReserve(t *testing.T) {
	rotationStructuralOn(t)
	s, _, sc := newRotationFixture(t)
	now := time.Date(2026, time.March, 2, 12, 0, 0, 0, time.UTC)
	p := &RotationPolicy{ScopeID: rotationTestServer, Policy: rotation.Policy{
		Scope: rotation.ScopeServer, Enabled: true, Preset: rotation.PresetCustom,
		Components:  []rotation.Component{rotation.CompPSK, rotation.CompServerKey},
		CohortTotal: 1,
	}}
	saveRotationTestPolicy(t, s, p)
	preview, err := sc.Preview(now, rotationTestServer)
	if err != nil {
		t.Fatal(err)
	}
	if preview.TargetSlot != "sen0" {
		t.Fatalf("target = %q, ожидали sen0", preview.TargetSlot)
	}
	if !preview.WouldStart() {
		t.Fatalf("структурный план на SEN заблокирован: %+v", preview.Blocked)
	}
}

func TestRotationPauseResumeSkipAbort(t *testing.T) {
	s, _, sc := newRotationFixture(t)
	now := time.Date(2026, time.March, 2, 12, 0, 0, 0, time.UTC)
	sc.clock = func() time.Time { return now }

	p := serverRotationPolicy(1)
	saveRotationTestPolicy(t, s, p)

	_, run, err := sc.Start(now, rotationTestServer)
	if err != nil {
		t.Fatal(err)
	}
	if err := sc.Pause(run.ID); err != nil {
		t.Fatal(err)
	}
	if got := latestRun(t, s, p.ID); got.State != rotationRunPaused {
		t.Fatalf("pause: %s", got.State)
	}
	if err := sc.Resume(run.ID); err != nil {
		t.Fatal(err)
	}
	if got := latestRun(t, s, p.ID); got.State != rotationRunRunning {
		t.Fatalf("resume: %s", got.State)
	}
	if err := sc.Skip(run.ID); err != nil {
		t.Fatal(err)
	}
	if got := latestRun(t, s, p.ID); got.State != rotationRunSkipped {
		t.Fatalf("skip: %s", got.State)
	}
	if got := rotationPolicyByID(t, s, p.ID); got.Policy.NextAt.IsZero() {
		t.Fatal("skip не сдвинул next_at")
	}

	_, run2, err := sc.Start(now.Add(time.Minute), rotationTestServer)
	if err != nil {
		t.Fatal(err)
	}
	if err := sc.Abort(run2.ID); err != nil {
		t.Fatal(err)
	}
	if got := latestRun(t, s, p.ID); got.State != rotationRunAborted {
		t.Fatalf("abort: %s", got.State)
	}
	if err := sc.Finish(run2.ID, nil); err == nil {
		t.Fatal("завершённый abort принял finish")
	}
}

// Результат вычисляется по устройствам, а не приходит снаружи: ok/failed/partial.
func TestRotationRunResultIsComputed(t *testing.T) {
	s, _, sc := newRotationFixture(t)
	now := time.Date(2026, time.March, 2, 12, 0, 0, 0, time.UTC)
	sc.clock = func() time.Time { return now }

	p := serverRotationPolicy(1)
	saveRotationTestPolicy(t, s, p)

	start := func() *RotationRun {
		t.Helper()
		_, run, err := sc.Start(now, rotationTestServer)
		if err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Minute)
		return run
	}

	okRun := start()
	confirmRunDevices(t, s, okRun.ID)
	if err := sc.Finish(okRun.ID, nil); err != nil {
		t.Fatal(err)
	}

	failedRun := start()
	devices, err := s.runDevices(failedRun.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.setRunDeviceState(failedRun.ID, devices[0].DeviceID, runDeviceFailed, now, "psk: отказ"); err != nil {
		t.Fatal(err)
	}
	for _, d := range devices[1:] {
		if err := s.setRunDeviceState(failedRun.ID, d.DeviceID, runDeviceConfirmed, now, ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := sc.Finish(failedRun.ID, nil); err != nil {
		t.Fatal(err)
	}

	partialRun := start()
	devices, err = s.runDevices(partialRun.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.setRunDeviceState(partialRun.ID, devices[0].DeviceID, runDeviceTimeout, now, "нет handshake"); err != nil {
		t.Fatal(err)
	}
	for _, d := range devices[1:] {
		if err := s.setRunDeviceState(partialRun.ID, d.DeviceID, runDeviceConfirmed, now, ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := sc.Finish(partialRun.ID, nil); err != nil {
		t.Fatal(err)
	}

	runs, err := s.listRuns(p.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 3 {
		t.Fatalf("история: %d запусков", len(runs))
	}
	if runs[0].State != rotationRunDone || runs[0].Result != runPartial {
		t.Fatalf("последний запуск: %+v", runs[0])
	}
	if runs[1].State != rotationRunFailed || runs[1].Result != runFailed {
		t.Fatalf("средний запуск: %+v", runs[1])
	}
	if runs[2].State != rotationRunDone || runs[2].Result != runOK {
		t.Fatalf("первый запуск: %+v", runs[2])
	}
	for _, run := range runs {
		if run.FinishedAt.IsZero() {
			t.Fatalf("запуск #%d без finished_at: %+v", run.ID, run)
		}
	}
}

// Активный запуск сервера останавливает автоматический due по серверной политике.
// Канальная политика рядом сохранена, но в выборе не участвует.
func TestRotationDueSkipsServerWithActiveRun(t *testing.T) {
	s, _, sc := newRotationFixture(t)
	now := time.Date(2026, time.March, 2, 12, 0, 0, 0, time.UTC)

	server := serverRotationPolicy(1)
	server.Policy.NextAt = now.Add(-time.Hour)
	saveRotationTestPolicy(t, s, server)

	channel := &RotationPolicy{ScopeID: rotationTestServer, Channel: "sen1", Policy: rotation.Policy{
		Scope: rotation.ScopeChannel, Enabled: true, Preset: rotation.PresetCustom,
		Components: []rotation.Component{rotation.CompPSK}, CohortTotal: 1,
	}}
	saveRotationTestPolicy(t, s, channel)
	_, run, err := sc.Start(now, rotationTestServer)
	if err != nil || run == nil {
		t.Fatalf("старт по серверной политике: %v", err)
	}
	if run.PolicyID != server.ID {
		t.Fatalf("запуск не по серверной политике: %+v", run)
	}

	if due, err := sc.Due(now.Add(time.Minute)); err != nil || len(due) != 0 {
		t.Fatalf("due при активном запуске сервера: %+v (%v)", due, err)
	}
}
