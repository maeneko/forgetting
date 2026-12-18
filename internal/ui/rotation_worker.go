package ui

// P4d: настоящий проход ротации поверх rotation_jobs.go и rotation_apply.go.
//
// Один запуск — одна когорта. Проход идемпотентен и продолжается с состояний
// rotation_run_devices: pending → applied (применение), applied → confirmed
// (handshake после applied_at), applied дольше 24 ч → timeout. Когда активных
// состояний не осталось, runner сам вычисляет результат и завершает запуск:
// ok только без pending/applied, partial при timeout, failed при ошибке применения.
//
// Структурный запуск (server_key/listen_port/subnet/identity) сначала идемпотентно
// готовит резервный канал (PrepareReserve) и один раз переключает на него active_slot
// (SwitchActive); компоненты и подтверждение идут уже на целевом канале. После
// рестарта панели активный канал уже target, поэтому switch пропускается.
//
// Горутин внутри прохода нет: Run — один обход устройств, как MigrationRunner.Run.
// Фоновую часть держит реестр по (App, run): тикер раз в 15 секунд продолжает
// незавершённые запуски и запускает те, у которых наступил next_at. Sweep при старте
// панели продолжает running после перезапуска, поэтому запуск не зависает навсегда.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/maeneko/forgetting/internal/rotation"
)

// rotationTick — период фонового прохода: догоняющий запуск и подтверждения.
const rotationTick = 15 * time.Second

// ── Реестр проходов ─────────────────────────────────────────────────────────

type rotationRunWorker struct {
	cancel context.CancelFunc
	done   chan struct{}
}

type rotationWorkerSet struct {
	mu    sync.Mutex
	byApp map[*App]map[int64]*rotationRunWorker
}

var rotationWorkers = rotationWorkerSet{byApp: map[*App]map[int64]*rotationRunWorker{}}

// rotationSweepMu сериализует тики: два sweep'а не должны одновременно звать Start
// по одной политике (уникальный индекс всё равно отклонит второй, но лог будет чище).
var rotationSweepMu sync.Mutex

func (m *rotationWorkerSet) add(a *App, runID int64, w *rotationRunWorker) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.byApp[a] == nil {
		m.byApp[a] = map[int64]*rotationRunWorker{}
	}
	if _, ok := m.byApp[a][runID]; ok {
		return false
	}
	m.byApp[a][runID] = w
	return true
}

func (m *rotationWorkerSet) remove(a *App, runID int64, w *rotationRunWorker) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if runs := m.byApp[a]; runs != nil && runs[runID] == w {
		delete(runs, runID)
		if len(runs) == 0 {
			delete(m.byApp, a)
		}
	}
}

// cancel — прервать проход; false — он уже не идёт.
func (m *rotationWorkerSet) cancel(a *App, runID int64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	w := m.byApp[a][runID]
	if w == nil {
		return false
	}
	w.cancel()
	return true
}

func (m *rotationWorkerSet) running(a *App, runID int64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.byApp[a][runID] != nil
}

// launchRotationWorker запускает один проход запуска в фоне. false — проход по этому
// запуску уже идёт.
func (a *App) launchRotationWorker(runID int64) bool {
	if a == nil || a.sub == nil {
		return false
	}
	ctx, cancel := context.WithCancel(context.Background())
	w := &rotationRunWorker{cancel: cancel, done: make(chan struct{})}
	if !rotationWorkers.add(a, runID, w) {
		cancel()
		return false
	}
	go func() {
		defer close(w.done)
		defer rotationWorkers.remove(a, runID, w)
		defer cancel()
		runner := NewRotationRunner(a.sub, NewRotationApplier(a.sub))
		_ = runner.Run(ctx, runID)
	}()
	return true
}

// cancelRotationWorker останавливает текущий проход: abort/pause не должны ждать
// следующего устройства, но и откатывать уже применённое нельзя.
func (a *App) cancelRotationWorker(runID int64) bool {
	return rotationWorkers.cancel(a, runID)
}

// ── Фон: одобренный запуск и продолжение ─────────────────────────────────────

// rotationAutoStartEnabled — разрешён ли автозапуск ротации по расписанию.
// По умолчанию выключен (ROTATION_SCHEDULER=off): политика не должна сама менять
// каналы и ключи. Ручные запуски и их подтверждения работают и без него.
func rotationAutoStartEnabled() bool {
	return strings.ToLower(strings.TrimSpace(envOr("ROTATION_SCHEDULER", "off"))) == "on"
}

// startRotationScheduler запускает фоновую часть панели: sweep сразу и раз в 15 секунд.
// Зовётся из App.Run вместе с остальными фоновыми циклами.
//
// Тикер работает всегда (если ротация включена): незавершённые ручные запуски должны
// доходить до подтверждения handshake и дедлайна 24 ч даже при выключенном
// ROTATION_SCHEDULER. Автозапуск новых запусков по next_at — только при нём.
func (a *App) startRotationScheduler() {
	if a == nil || a.sub == nil {
		return
	}
	go func() {
		a.sweepRotation()
		t := time.NewTicker(rotationTick)
		defer t.Stop()
		for range t.C {
			a.sweepRotation()
		}
	}()
}

// sweepRotation — один фон-проход: продолжить незавершённые запуски, затем запустить
// те, у которых наступил next_at. Ошибки отдельных серверов не останавливают остальные.
func (a *App) sweepRotation() {
	if a == nil || a.sub == nil {
		return
	}
	// Фича выключена целиком: не продолжаем незавершённые запуски и не запускаем
	// новые. Уже идущие worker'ы не отменяем — применение на полпути рвать нельзя;
	// после включения следующий тик подхватит их сам.
	if !a.rotationEnabled() {
		return
	}
	rotationSweepMu.Lock()
	defer rotationSweepMu.Unlock()

	runs, err := a.sub.unfinishedRuns()
	if err != nil {
		warnf("rotation: незавершённые запуски: %v", err)
	} else {
		for _, run := range runs {
			a.launchRotationWorker(run.ID)
		}
	}

	// Автозапуск по расписанию — только при явно включённом планировщике.
	if !rotationAutoStartEnabled() {
		return
	}
	sc := NewRotationScheduler(a.sub)
	due, err := sc.Due(nowFn())
	if err != nil {
		warnf("rotation: расписание: %v", err)
		return
	}
	for _, d := range due {
		_, run, err := sc.Start(nowFn(), d.ServerID)
		if err != nil {
			warnf("rotation: сервер %d: %v", d.ServerID, err)
			continue
		}
		if run != nil {
			a.launchRotationWorker(run.ID)
		}
	}
}

// ── Runner ──────────────────────────────────────────────────────────────────

// RotationRunner — один проход по запуску без горутин.
type RotationRunner struct {
	store   *Sub
	applier Applier
	clock   func() time.Time
}

func NewRotationRunner(store *Sub, applier Applier) *RotationRunner {
	return &RotationRunner{store: store, applier: applier, clock: nowFn}
}

func (r *RotationRunner) now() time.Time {
	if r.clock != nil {
		return r.clock()
	}
	return nowFn()
}

// Run — один проход: применить pending, подтвердить applied, просрочить по дедлайну и,
// если активных состояний не осталось, завершить запуск. Повторный вызов продолжает с
// сохранённых состояний. Отмена контекста не откатывает применённое и не даёт ok:
// незавершённые устройства остаются как были.
func (r *RotationRunner) Run(ctx context.Context, runID int64) error {
	if r == nil || r.store == nil {
		return errors.New("rotation: runner без хранилища")
	}
	if r.applier == nil {
		return errors.New("rotation: runner без Applier")
	}
	run, err := r.store.runByID(runID)
	if err != nil {
		return err
	}
	switch run.State {
	case rotationRunDone, rotationRunFailed, rotationRunSkipped, rotationRunAborted, rotationRunPaused:
		return nil
	}
	if run.ServerID == nil {
		return fmt.Errorf("rotation_runs #%d: нет сервера — применять некуда", runID)
	}
	serverID := *run.ServerID
	if run.State == rotationRunQueued {
		if err := r.store.setRunState(runID, rotation.RunRunning); err != nil {
			return err
		}
	}

	at := r.now()
	devices, err := r.store.runDevices(runID)
	if err != nil {
		return err
	}
	if len(devices) == 0 {
		return r.finish(runID, nil)
	}

	comps := run.Components
	hasPSK := slices.Contains(comps, rotation.CompPSK)
	hasDeviceKey := slices.Contains(comps, rotation.CompDeviceKey)
	hasI1 := slices.Contains(comps, rotation.CompI1)
	hasEndpoint := slices.Contains(comps, rotation.CompEndpoint)
	hasRelay := slices.Contains(comps, rotation.CompRelay)
	structural := false
	for _, c := range comps {
		if rotation.IsStructural(c) {
			structural = true
			break
		}
	}

	// stopped — проход остановлен паузой/прерыванием/отменой контекста: применять
	// следующие компоненты нельзя, даже если отмена пришла между шагами.
	stopped := func() bool {
		if ctx.Err() != nil {
			return true
		}
		cur, err := r.store.runByID(runID)
		if err != nil {
			return true
		}
		switch cur.State {
		case rotationRunPaused, rotationRunAborted, rotationRunSkipped, rotationRunDone, rotationRunFailed:
			return true
		}
		return false
	}

	// ── Резервный канал ────────────────────────────────────────────────────
	// Структурный запуск применяется уже на целевом канале: сначала (идемпотентно)
	// готовим резерв, затем один раз переключаемся. После рестарта панели активный
	// канал уже target — switch пропускаем, applySlot тоже target.
	applySlot := run.Slot
	if structural {
		target := run.TargetSlot
		if target == "" {
			cause := permanent("структурный запуск #%d без целевого канала", runID)
			return r.failApply(runID, pendingDeviceIDs(devices), cause, at)
		}
		if stopped() {
			return nil
		}
		if err := r.applier.PrepareReserve(ctx, serverID, target, comps); err != nil {
			return r.failApply(runID, pendingDeviceIDs(devices), err, at)
		}
		if r.store.activeSlot(serverID) != target {
			if stopped() {
				return nil
			}
			if err := r.applier.SwitchActive(ctx, serverID, run.Slot, target); err != nil {
				return r.failApply(runID, pendingDeviceIDs(devices), err, at)
			}
		}
		applySlot = target
	}

	// ── Применение ─────────────────────────────────────────────────────────
	ids := pendingDeviceIDs(devices)
	var applyErr error
	if len(ids) > 0 && hasI1 {
		if stopped() {
			return nil
		}
		if err := r.applier.ApplyI1(ctx, serverID, applySlot); err != nil {
			applyErr = err
		}
	}
	if len(ids) > 0 && applyErr == nil && hasRelay {
		if stopped() {
			return nil
		}
		if err := r.applier.ApplyRelay(ctx, serverID, applySlot, ids, r.store.policyRelayIDs(run.PolicyID)); err != nil {
			applyErr = err
		}
	}
	if len(ids) > 0 && applyErr == nil && hasEndpoint {
		if stopped() {
			return nil
		}
		if err := r.applier.ApplyEndpoint(ctx, serverID, applySlot, ids); err != nil {
			applyErr = err
		}
	}
	if len(ids) > 0 && applyErr == nil && hasPSK {
		if stopped() {
			return nil
		}
		// Батч: один UPDATE и один reconcile на когорту.
		if err := r.applier.ApplyPSK(ctx, serverID, applySlot, ids); err != nil {
			applyErr = err
		}
	}
	if len(ids) > 0 && applyErr == nil && hasDeviceKey {
		if stopped() {
			return nil
		}
		if err := r.applier.ApplyDeviceKey(ctx, serverID, applySlot, ids); err != nil {
			applyErr = err
		}
	}
	if len(ids) > 0 {
		if applyErr != nil {
			if ctx.Err() != nil || stopped() {
				return nil // пауза/отмена: не помечаем устройства ошибкой
			}
			if err := r.applyFailure(runID, ids, applyErr, at); err != nil {
				return err
			}
		} else {
			for _, id := range ids {
				if err := r.store.setRunDeviceState(runID, id, runDeviceApplied, at, ""); err != nil {
					return err
				}
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	// ── Подтверждение ──────────────────────────────────────────────────────
	devices, err = r.store.runDevices(runID)
	if err != nil {
		return err
	}
	for _, d := range devices {
		if err := ctx.Err(); err != nil {
			return err
		}
		// Пауза/прерывание пользователем посреди прохода: ничего не откатываем.
		if cur, err := r.store.runByID(runID); err != nil {
			return err
		} else if cur.State == rotationRunPaused || cur.State == rotationRunAborted ||
			cur.State == rotationRunSkipped || rotation.RunState(cur.State).Terminal() {
			return nil
		}
		if d.State != runDeviceApplied {
			continue
		}
		if !hasPSK && !hasDeviceKey && !hasEndpoint && !hasRelay {
			// i1 и структурные подтверждаются не по устройству: операция канальная.
			if err := r.store.setRunDeviceState(runID, d.DeviceID, runDeviceConfirmed, at, ""); err != nil {
				return err
			}
			continue
		}
		okAll, lastErr := true, ""
		if hasPSK {
			ok, err := r.applier.ConfirmPSK(ctx, serverID, applySlot, RotationDevice{ID: d.DeviceID, AppliedAt: d.AppliedAt})
			if err != nil {
				if errors.Is(err, errRotationPermanent) {
					if e := r.store.setRunDeviceState(runID, d.DeviceID, runDeviceFailed, at, err.Error()); e != nil {
						return e
					}
					continue
				}
				okAll, lastErr = false, err.Error()
			} else if !ok {
				okAll = false
			}
		}
		if okAll && hasDeviceKey {
			ok, err := r.applier.ConfirmDeviceKey(ctx, serverID, applySlot, RotationDevice{ID: d.DeviceID, AppliedAt: d.AppliedAt})
			if err != nil {
				if errors.Is(err, errRotationPermanent) {
					if e := r.store.setRunDeviceState(runID, d.DeviceID, runDeviceFailed, at, err.Error()); e != nil {
						return e
					}
					continue
				}
				okAll, lastErr = false, err.Error()
			} else if !ok {
				okAll = false
			}
		}
		if okAll && (hasEndpoint || hasRelay) {
			ok, err := r.applier.ConfirmEndpoint(ctx, serverID, applySlot, RotationDevice{ID: d.DeviceID, AppliedAt: d.AppliedAt})
			if err != nil {
				if errors.Is(err, errRotationPermanent) {
					if e := r.store.setRunDeviceState(runID, d.DeviceID, runDeviceFailed, at, err.Error()); e != nil {
						return e
					}
					continue
				}
				okAll, lastErr = false, err.Error()
			} else if !ok {
				okAll = false
			}
		}
		if okAll {
			if err := r.store.setRunDeviceState(runID, d.DeviceID, runDeviceConfirmed, at, ""); err != nil {
				return err
			}
			continue
		}
		if !d.AppliedAt.IsZero() && at.Sub(d.AppliedAt) >= rotationConfirmDeadline {
			if err := r.store.setRunDeviceState(runID, d.DeviceID, runDeviceTimeout, at, "handshake не появился за 24 ч"); err != nil {
				return err
			}
			continue
		}
		// Ещё ждём: сохраняем причину последней неудачи, состояние не меняем.
		// Успешный опрос без ошибки убирает устаревшую причину (например, временный 502).
		if lastErr != "" {
			if err := r.store.setRunDeviceState(runID, d.DeviceID, runDeviceApplied, at, lastErr); err != nil {
				return err
			}
		} else if d.LastError != "" {
			if err := r.store.setRunDeviceState(runID, d.DeviceID, runDeviceApplied, at, ""); err != nil {
				return err
			}
		}
	}

	result, err := r.store.rotationRunResult(runID)
	if err != nil {
		return err
	}
	if result == "" {
		return nil // остались pending/applied — следующий проход
	}
	return r.finish(runID, nil)
}

// failApply — ошибка подготовки резерва/переключения до применения компонентов: та же
// семантика, что у applyFailure, но если терминальных состояний уже достаточно, запуск
// завершается сразу, а не ждёт следующего тика. Временная ошибка оставляет pending.
func (r *RotationRunner) failApply(runID int64, ids []int64, cause error, at time.Time) error {
	if err := r.applyFailure(runID, ids, cause, at); err != nil {
		return err
	}
	result, err := r.store.rotationRunResult(runID)
	if err != nil {
		return err
	}
	if result == "" {
		return nil
	}
	return r.finish(runID, nil)
}

// applyFailure — временная ошибка оставляет устройства pending (повтор), окончательная
// переводит в failed с причиной.
func (r *RotationRunner) applyFailure(runID int64, ids []int64, cause error, at time.Time) error {
	state := runDevicePending
	if errors.Is(cause, errRotationPermanent) {
		state = runDeviceFailed
	}
	for _, id := range ids {
		if err := r.store.setRunDeviceState(runID, id, state, at, cause.Error()); err != nil {
			return err
		}
	}
	return nil
}

// finish завершает запуск через планировщик: результат вычисляется по устройствам,
// маркер структурного цикла снимается, next_at сдвигается.
func (r *RotationRunner) finish(runID int64, runErr error) error {
	sc := NewRotationScheduler(r.store)
	sc.clock = r.clock
	return sc.Finish(runID, runErr)
}

// pendingDeviceIDs — устройства в состоянии pending.
func pendingDeviceIDs(devices []*RotationRunDevice) []int64 {
	var out []int64
	for _, d := range devices {
		if d.State == runDevicePending {
			out = append(out, d.DeviceID)
		}
	}
	return out
}
