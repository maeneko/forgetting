package ui

// P3b: хранение задания переноса SEN (device_moves + maintenance_jobs) и worker,
// который проходит его через состояния P3a. awg-ctrl и пиры подменены фейковым Rekeyer.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/maeneko/forgetting/internal/migration"
)

func newMigrationSub(t *testing.T) (*Sub, *sql.DB, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "ui.db")
	db, err := openUIDB(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	s := &Sub{a: &App{db: db, baseDir: dir}}
	if err := s.initSchema(); err != nil {
		t.Fatal(err)
	}
	return s, db, path
}

// seedMigrationDevices — три устройства (1, 2, 3) одного мастер-ключа.
func seedMigrationDevices(t *testing.T, db *sql.DB) {
	t.Helper()
	seedDevice(t, db)
	mustExec(t, db, "INSERT INTO devices (id, master_id, device_id, pub_key, auth_pub, created_at) VALUES (3, 1, 'tablet', 'PUB3', 'AUTH3', 1)")
}

// seedLegacyPeer — пир устройства на канале сервера 0.
func seedLegacyPeer(t *testing.T, db *sql.DB, deviceID int64, slot, state string) {
	t.Helper()
	mustExec(t, db, `INSERT INTO device_peers (device_id, server_id, slot, state, peer_pub, ip)
        VALUES (?, 0, ?, ?, ?, '10.8.0.1')`, deviceID, slot, state, fmt.Sprintf("PUB%d-%s", deviceID, slot))
}

func migrationDevices(ids ...string) []migration.Device {
	out := make([]migration.Device, 0, len(ids))
	for _, id := range ids {
		out = append(out, migration.Device{ID: id, SupportsRekey: true})
	}
	return out
}

func jobIDOf(t *testing.T, job *migration.Job) int64 {
	t.Helper()
	var id int64
	if _, err := fmt.Sscan(job.ID, &id); err != nil {
		t.Fatalf("id задания %q: %v", job.ID, err)
	}
	return id
}

func assertJobCounts(t *testing.T, s *Sub, jobID int64, total, done, failed int64) {
	t.Helper()
	row := s.maintenanceJob(jobID)
	if row == nil {
		t.Fatalf("задание #%d не найдено", jobID)
	}
	if row.Total != total || row.Done != done || row.Failed != failed {
		t.Fatalf("счётчики задания = total %d done %d failed %d, want %d/%d/%d",
			row.Total, row.Done, row.Failed, total, done, failed)
	}
}

func moveStates(t *testing.T, s *Sub, jobID int64) map[int64]string {
	t.Helper()
	out := map[int64]string{}
	for _, m := range s.listMoves(jobID) {
		out[m.DeviceID] = m.State
	}
	return out
}

// fakeRekeyer — внешний слой переноса для тестов: считает вызовы, умеет падать и удалять
// старый пир на cleanup (как настоящий после чтения счётчиков).
type fakeRekeyer struct {
	rekeys    []int64
	cleaned   []int64
	confirm   bool
	confirmFn func(migration.Move) bool
	failLeft  map[int64]int
	onRekey   func()
	onCleanup func(migration.Move)
}

func (f *fakeRekeyer) Rekey(ctx context.Context, deviceID, serverID int64, from, to string) error {
	f.rekeys = append(f.rekeys, deviceID)
	if f.onRekey != nil {
		f.onRekey()
	}
	if n := f.failLeft[deviceID]; n > 0 {
		f.failLeft[deviceID] = n - 1
		return fmt.Errorf("rekey устройства %d: fake", deviceID)
	}
	return nil
}

func (f *fakeRekeyer) Confirm(ctx context.Context, move migration.Move) (bool, error) {
	if f.confirmFn != nil {
		return f.confirmFn(move), nil
	}
	return f.confirm, nil
}

func (f *fakeRekeyer) Cleanup(ctx context.Context, move migration.Move) error {
	var id int64
	fmt.Sscan(move.DeviceID, &id)
	f.cleaned = append(f.cleaned, id)
	if f.onCleanup != nil {
		f.onCleanup(move)
	}
	return nil
}

func counted(values []int64, id int64) int {
	n := 0
	for _, v := range values {
		if v == id {
			n++
		}
	}
	return n
}

func TestCreateLegacySENJobDedup(t *testing.T) {
	s, db, _ := newMigrationSub(t)
	seedMigrationDevices(t, db)
	for i := int64(1); i <= 3; i++ {
		seedLegacyPeer(t, db, i, "awg1", peerActive)
	}

	job, err := s.createLegacySENJob(0, migrationDevices("1", "2", "3"), "sen0", false)
	if err != nil {
		t.Fatal(err)
	}
	jobID := jobIDOf(t, job)
	if job.Len() != 3 {
		t.Fatalf("в задании %d переносов, want 3", job.Len())
	}
	if job.Target.From != "awg1" || job.Target.To != "sen0" {
		t.Fatalf("цель задания %s → %s, want awg1 → sen0", job.Target.From, job.Target.To)
	}
	if n := countRows(t, db, "device_moves"); n != 3 {
		t.Fatalf("device_moves = %d, want 3", n)
	}
	if n := countRows(t, db, "maintenance_jobs"); n != 1 {
		t.Fatalf("maintenance_jobs = %d, want 1", n)
	}
	if got := moveStates(t, s, jobID); len(got) != 3 || got[1] != movePending || got[3] != movePending {
		t.Fatalf("состояния переносов: %v, want все pending", got)
	}
	assertJobCounts(t, s, jobID, 3, 0, 0)

	// Повторный вызов с тем же набором: то же задание, ни новых строк, ни новых заданий.
	again, err := s.createLegacySENJob(0, migrationDevices("1", "2", "3"), "sen0", false)
	if err != nil {
		t.Fatal(err)
	}
	if again.ID != job.ID {
		t.Fatalf("повтор создал задание %s вместо %s", again.ID, job.ID)
	}
	if n := countRows(t, db, "device_moves"); n != 3 {
		t.Fatalf("после повтора device_moves = %d, want 3", n)
	}
	if n := countRows(t, db, "maintenance_jobs"); n != 1 {
		t.Fatalf("после повтора maintenance_jobs = %d, want 1", n)
	}

	// Переход, который P3a не разрешает, не проходит и через хранилище.
	loaded, err := s.loadJob(jobID)
	if err != nil {
		t.Fatal(err)
	}
	m1, ok := loaded.Lookup("1")
	if !ok {
		t.Fatal("перенос устройства 1 не найден")
	}
	m1.State = migration.StateConfirmed
	if err := s.saveMove(m1); err == nil {
		t.Fatal("pending → confirmed сохранён без rekey")
	}

	// Устройство, которого нет в реестре, в задание не попадает: FK не даёт.
	if _, err := s.createLegacySENJob(0, migrationDevices("999"), "sen1", false); err == nil {
		t.Fatal("неизвестное устройство сохранилось")
	}
}

func TestCreateLegacySENJobSkipsWithoutRekey(t *testing.T) {
	s, db, _ := newMigrationSub(t)
	seedMigrationDevices(t, db)
	for i := int64(1); i <= 3; i++ {
		seedLegacyPeer(t, db, i, "awg1", peerActive)
	}

	devices := []migration.Device{
		{ID: "1", SupportsRekey: true},
		{ID: "2", SupportsRekey: false},
		{ID: "3", SupportsRekey: false},
	}
	job, err := s.createLegacySENJob(0, devices, "sen0", false)
	if err != nil {
		t.Fatal(err)
	}
	jobID := jobIDOf(t, job)
	if m, _ := job.Lookup("2"); m == nil || m.State != migration.StateSkipped {
		t.Fatalf("устройство без rekey: %+v, want skipped", m)
	}
	if got := moveStates(t, s, jobID); got[2] != moveCancelled || got[1] != movePending {
		t.Fatalf("состояния переносов: %v, want 1 pending, 2/3 cancelled", got)
	}
	// Пропущенные не ждут работы: задание считает их завершёнными.
	assertJobCounts(t, s, jobID, 3, 2, 0)
}

func TestMigrationRunnerRekeyFailRetryDone(t *testing.T) {
	s, db, _ := newMigrationSub(t)
	seedMigrationDevices(t, db)
	for i := int64(1); i <= 3; i++ {
		seedLegacyPeer(t, db, i, "awg1", peerDraining)
	}
	job, err := s.createLegacySENJob(0, migrationDevices("1", "2", "3"), "sen0", false)
	if err != nil {
		t.Fatal(err)
	}
	jobID := jobIDOf(t, job)

	f := &fakeRekeyer{
		confirm:  true,
		failLeft: map[int64]int{2: 1},
		onCleanup: func(m migration.Move) {
			var id int64
			fmt.Sscan(m.DeviceID, &id)
			if err := s.deleteDevicePeer(id, 0, "awg1"); err != nil {
				t.Errorf("cleanup устройства %d: %v", id, err)
			}
		},
	}
	runner := NewMigrationRunner(s, f)

	if err := runner.Run(context.Background(), jobID); err != nil {
		t.Fatalf("первый проход: %v", err)
	}
	states := moveStates(t, s, jobID)
	if states[1] != moveConfirmed || states[3] != moveConfirmed {
		t.Fatalf("перенесённые устройства: %v, want confirmed", states)
	}
	if states[2] != moveFailed {
		t.Fatalf("сломанное устройство: %v, want failed", states)
	}
	assertJobCounts(t, s, jobID, 3, 2, 1)
	if row := s.maintenanceJob(jobID); row.State != jobFailed || !row.FinishedAt.Valid {
		t.Fatalf("задание после отказа: state %s finished %v, want failed", row.State, row.FinishedAt)
	}
	if got := counted(f.rekeys, 2); got != 1 {
		t.Fatalf("rekey устройства 2 вызван %d раз, want 1", got)
	}

	// Retry — явное действие: failed не перезапускается сам.
	loaded, err := s.loadJob(jobID)
	if err != nil {
		t.Fatal(err)
	}
	m2, ok := loaded.Lookup("2")
	if !ok || m2.State != migration.StateFailed {
		t.Fatalf("загруженный перенос 2: %+v, want failed", m2)
	}
	if err := m2.Retry(); err != nil {
		t.Fatal(err)
	}
	if err := s.saveMove(m2); err != nil {
		t.Fatal(err)
	}
	if err := runner.Run(context.Background(), jobID); err != nil {
		t.Fatalf("повторный проход: %v", err)
	}

	states = moveStates(t, s, jobID)
	for id, st := range states {
		if st != moveConfirmed {
			t.Fatalf("устройство %d: %s, want confirmed", id, st)
		}
	}
	assertJobCounts(t, s, jobID, 3, 3, 0)
	if row := s.maintenanceJob(jobID); row.State != jobDone {
		t.Fatalf("задание после повтора: %s, want done", row.State)
	}
	if got := counted(f.rekeys, 2); got != 2 {
		t.Fatalf("rekey устройства 2 вызван %d раз, want 2", got)
	}
	// Уже перенесённые устройства не перековываются и не чистятся второй раз.
	if got := counted(f.rekeys, 1); got != 1 {
		t.Fatalf("rekey устройства 1 вызван %d раз, want 1", got)
	}
	if got := counted(f.cleaned, 1); got != 1 {
		t.Fatalf("cleanup устройства 1 вызван %d раз, want 1", got)
	}

	// Завершённые переносы не дублируются новым заданием.
	again, err := s.createLegacySENJob(0, migrationDevices("1", "2", "3"), "sen0", false)
	if err != nil {
		t.Fatal(err)
	}
	if again.Len() != 0 {
		t.Fatalf("в новом задании %d переносов, want 0", again.Len())
	}
	if n := countRows(t, db, "device_moves"); n != 3 {
		t.Fatalf("device_moves после повторного планирования = %d, want 3", n)
	}
}

func TestMigrationRunnerOfflineStaysRunning(t *testing.T) {
	s, db, _ := newMigrationSub(t)
	seedMigrationDevices(t, db)
	for i := int64(1); i <= 3; i++ {
		seedLegacyPeer(t, db, i, "awg1", peerActive)
	}
	job, err := s.createLegacySENJob(0, migrationDevices("1", "2", "3"), "sen0", false)
	if err != nil {
		t.Fatal(err)
	}
	jobID := jobIDOf(t, job)

	f := &fakeRekeyer{confirm: false}
	if err := NewMigrationRunner(s, f).Run(context.Background(), jobID); err != nil {
		t.Fatal(err)
	}
	if got := moveStates(t, s, jobID); got[1] != moveRunning || got[2] != moveRunning || got[3] != moveRunning {
		t.Fatalf("состояния офлайн-переносов: %v, want running", got)
	}
	assertJobCounts(t, s, jobID, 3, 0, 0)
	if row := s.maintenanceJob(jobID); row.State != jobRunning || row.FinishedAt.Valid {
		t.Fatalf("задание с офлайн-устройствами: state %s finished %v, want running", row.State, row.FinishedAt)
	}
	if len(f.cleaned) != 0 {
		t.Fatalf("cleanup до подтверждения: %v", f.cleaned)
	}

	// Устройство вернулось: тот же прогон продолжает с running, не начиная rekey заново.
	f.confirm = true
	if err := NewMigrationRunner(s, f).Run(context.Background(), jobID); err != nil {
		t.Fatal(err)
	}
	if row := s.maintenanceJob(jobID); row.State != jobDone {
		t.Fatalf("задание после подтверждения: %s, want done", row.State)
	}
	if got := counted(f.rekeys, 1); got != 1 {
		t.Fatalf("rekey устройства 1 вызван %d раз, want 1", got)
	}
}

func TestMigrationRunnerResumeAfterRestart(t *testing.T) {
	s, db, path := newMigrationSub(t)
	seedMigrationDevices(t, db)
	for i := int64(1); i <= 3; i++ {
		seedLegacyPeer(t, db, i, "awg1", peerActive)
	}
	job, err := s.createLegacySENJob(0, migrationDevices("1", "2", "3"), "sen0", false)
	if err != nil {
		t.Fatal(err)
	}
	jobID := jobIDOf(t, job)

	if err := NewMigrationRunner(s, &fakeRekeyer{confirm: false}).Run(context.Background(), jobID); err != nil {
		t.Fatal(err)
	}
	if row := s.maintenanceJob(jobID); row.State != jobRunning {
		t.Fatalf("до рестарта задание %s, want running", row.State)
	}

	// Рестарт панели: новое соединение и новый Sub поверх той же базы.
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db2, err := openUIDB(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db2.Close() })
	s2 := &Sub{a: &App{db: db2, baseDir: filepath.Dir(path)}}

	pending, err := s2.resumeJobs()
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].ID != jobID {
		t.Fatalf("resumeJobs: %+v, want задание #%d", pending, jobID)
	}
	loaded, err := s2.loadJob(jobID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Len() != 3 {
		t.Fatalf("после рестарта %d переносов, want 3", loaded.Len())
	}
	for _, m := range loaded.Moves() {
		if m.State != migration.StateRekeyed {
			t.Fatalf("перенос %s после рестарта: %s, want rekeyed", m.DeviceID, m.State)
		}
	}

	f := &fakeRekeyer{confirm: true, onCleanup: func(m migration.Move) {
		var id int64
		fmt.Sscan(m.DeviceID, &id)
		s2.deleteDevicePeer(id, 0, "awg1")
	}}
	if err := NewMigrationRunner(s2, f).Run(context.Background(), jobID); err != nil {
		t.Fatal(err)
	}
	if row := s2.maintenanceJob(jobID); row.State != jobDone {
		t.Fatalf("после рестарта задание %s, want done", row.State)
	}
	if got := moveStates(t, s2, jobID); got[1] != moveConfirmed || got[3] != moveConfirmed {
		t.Fatalf("переносы после рестарта: %v, want confirmed", got)
	}
}

func TestMigrationRunnerAbortKeepsMixedState(t *testing.T) {
	s, db, _ := newMigrationSub(t)
	seedMigrationDevices(t, db)
	for i := int64(1); i <= 3; i++ {
		seedLegacyPeer(t, db, i, "awg1", peerActive)
	}
	job, err := s.createLegacySENJob(0, migrationDevices("1", "2", "3"), "sen0", false)
	if err != nil {
		t.Fatal(err)
	}
	jobID := jobIDOf(t, job)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fired := false
	f := &fakeRekeyer{confirm: true, onRekey: func() {
		if !fired {
			fired = true
			cancel() // отмена сразу после первого успешного rekey
		}
	}}
	err = NewMigrationRunner(s, f).Run(ctx, jobID)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run после отмены: %v, want context.Canceled", err)
	}

	states := moveStates(t, s, jobID)
	if states[1] != moveRunning || states[2] != movePending || states[3] != movePending {
		t.Fatalf("после abort: %v, want 1 running, 2/3 pending", states)
	}
	if row := s.maintenanceJob(jobID); row.State != jobCancelled {
		t.Fatalf("задание после abort: %s, want cancelled", row.State)
	}
	// Сделанный rekey не откатывается: старый пир устройства 1 на месте.
	if s.devicePeer(1, 0, "awg1") == nil {
		t.Fatal("abort снял старый пир: rekey откатился")
	}
	if len(f.cleaned) != 0 {
		t.Fatalf("cleanup после abort: %v", f.cleaned)
	}

	// Смешанное состояние рабочее: следующий Run доводит задание до конца.
	f.onRekey = nil
	f.onCleanup = func(m migration.Move) {
		var id int64
		fmt.Sscan(m.DeviceID, &id)
		s.deleteDevicePeer(id, 0, "awg1")
	}
	if err := NewMigrationRunner(s, f).Run(context.Background(), jobID); err != nil {
		t.Fatal(err)
	}
	if row := s.maintenanceJob(jobID); row.State != jobDone {
		t.Fatalf("задание после продолжения: %s, want done", row.State)
	}
	if got := counted(f.rekeys, 1); got != 1 {
		t.Fatalf("rekey устройства 1 после abort вызван %d раз, want 1", got)
	}
}

func TestMigrationRunnerKeepsDrainingPeerUntilCleanup(t *testing.T) {
	s, db, _ := newMigrationSub(t)
	seedDevice(t, db)
	seedLegacyPeer(t, db, 1, "awg1", peerDraining)
	job, err := s.createLegacySENJob(0, migrationDevices("1"), "sen0", false)
	if err != nil {
		t.Fatal(err)
	}
	jobID := jobIDOf(t, job)

	f := &fakeRekeyer{confirm: false}
	runner := NewMigrationRunner(s, f)
	if err := runner.Run(context.Background(), jobID); err != nil {
		t.Fatal(err)
	}
	peer := s.devicePeer(1, 0, "awg1")
	if peer == nil {
		t.Fatal("старый пир удалён до cleanup")
	}
	if peer.State != peerDraining {
		t.Fatalf("состояние старого пира %s, want draining", peer.State)
	}
	if len(f.cleaned) != 0 {
		t.Fatalf("cleanup до подтверждения: %v", f.cleaned)
	}

	f.confirm = true
	f.onCleanup = func(m migration.Move) {
		if s.devicePeer(1, 0, "awg1") == nil {
			t.Error("cleanup вызван, когда старого пира уже нет")
		}
		s.deleteDevicePeer(1, 0, "awg1")
	}
	if err := runner.Run(context.Background(), jobID); err != nil {
		t.Fatal(err)
	}
	if s.devicePeer(1, 0, "awg1") != nil {
		t.Fatal("старый пир остался после cleanup")
	}
	if len(f.cleaned) != 1 {
		t.Fatalf("cleanup вызван %d раз, want 1", len(f.cleaned))
	}
}
