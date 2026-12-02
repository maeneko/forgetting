package ui

// P3c: HTTP-слой переноса SEN поверх migration_jobs.go (P3b) и migration_worker.go.
//
//	POST /ui/migrations/legacy-sen       — preflight и постановка задания (202);
//	GET  /ui/migrations?server=<id>      — задания сервера с переносами;
//	GET  /ui/migrations/:id              — одно задание;
//	POST /ui/migrations/:id/start        — запуск worker'а;
//	POST /ui/migrations/:id/retry        — failed → pending и запуск;
//	POST /ui/migrations/:id/abort        — отмена (cancel контекста, если worker идёт).
//
// Наружу не уходят ни публичные ключи устройств, ни PSK: перенос описывается только
// состояниями, счётчиками и id, как у вкладки «Сети». Preflight намеренно строгий:
// без живого ctrl и готового SEN-канала задание не создаётся, а повторный вызов с той же
// целью возвращает существующее задание, а не второе.

import (
	"errors"
	"fmt"
	"strconv"

	"github.com/maeneko/forgetting/internal/jsjson"
	"github.com/maeneko/forgetting/internal/migration"
)

// migrationJobs — задания переноса, новые сверху; serverID 0 — все серверы.
func (s *Sub) migrationJobs(serverID int64, limit int) []*maintenanceJobRow {
	if limit <= 0 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}
	q := "SELECT " + maintenanceJobCols + " FROM maintenance_jobs WHERE kind = ?"
	args := []any{migrationJobKind}
	if serverID != 0 {
		q += " AND scope = ?"
		args = append(args, strconv.FormatInt(serverID, 10))
	}
	q += " ORDER BY id DESC LIMIT ?"
	args = append(args, limit)
	rows, err := s.a.db.Query(q, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []*maintenanceJobRow
	for rows.Next() {
		if j := scanMaintenanceJob(rows); j != nil {
			out = append(out, j)
		}
	}
	return out
}

// activeMigrationJobs — незавершённые задания переноса сервера.
func (s *Sub) activeMigrationJobs(serverID int64) []*maintenanceJobRow {
	rows, err := s.a.db.Query("SELECT "+maintenanceJobCols+` FROM maintenance_jobs
        WHERE kind = ? AND scope = ? AND state IN (?, ?) ORDER BY id DESC`,
		migrationJobKind, strconv.FormatInt(serverID, 10), jobPending, jobRunning)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []*maintenanceJobRow
	for rows.Next() {
		if j := scanMaintenanceJob(rows); j != nil {
			out = append(out, j)
		}
	}
	return out
}

// migrationSourceDevices — устройства, у которых есть пир на исходном канале. Все текущие
// устройства поддерживают rekey (P3a: SupportsRekey=true), поэтому перенос идёт через
// /sub/v1/rekey, а не жёсткой заменой.
func (s *Sub) migrationSourceDevices(serverID int64, from string) []migration.Device {
	slot, err := normSlot(from)
	if err != nil {
		return nil
	}
	rows, err := s.a.db.Query(`SELECT DISTINCT d.id FROM device_peers l JOIN devices d ON d.id = l.device_id
        WHERE l.server_id = ? AND l.slot = ? ORDER BY d.id`, serverID, slot)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []migration.Device
	for rows.Next() {
		var id int64
		if rows.Scan(&id) != nil {
			continue
		}
		out = append(out, migration.Device{ID: strconv.FormatInt(id, 10), SupportsRekey: true})
	}
	return out
}

// migrationMoveJSON — перенос без ключей: только ход и причина отказа.
func migrationMoveJSON(m *deviceMoveRow) jsjson.Object {
	return jsjson.Object{
		{Key: "id", Val: m.ID}, {Key: "device_id", Val: m.DeviceID},
		{Key: "from_slot", Val: nullStr(m.FromSlot)}, {Key: "to_slot", Val: m.ToSlot},
		{Key: "state", Val: m.State}, {Key: "attempts", Val: m.Attempts},
		{Key: "last_error", Val: nullStr(m.LastError)},
		{Key: "created_at", Val: m.CreatedAt}, {Key: "updated_at", Val: m.UpdatedAt},
		{Key: "started_at", Val: nullInt(m.StartedAt)}, {Key: "confirmed_at", Val: nullInt(m.ConfirmedAt)},
	}
}

// migrationJobJSON — задание целиком: параметры из options и строки device_moves.
func (s *Sub) migrationJobJSON(row *maintenanceJobRow) jsjson.Object {
	opts, _ := decodeMigrationJobOptions(row.Options)
	moves := []any{}
	for _, m := range s.listMoves(row.ID) {
		moves = append(moves, migrationMoveJSON(m))
	}
	serverID, _ := strconv.ParseInt(row.Scope, 10, 64)
	return jsjson.Object{
		{Key: "id", Val: row.ID}, {Key: "server_id", Val: serverID},
		{Key: "state", Val: row.State}, {Key: "total", Val: row.Total},
		{Key: "done", Val: row.Done}, {Key: "failed", Val: row.Failed},
		{Key: "from", Val: opts.From}, {Key: "to", Val: opts.To},
		{Key: "reason", Val: opts.Reason}, {Key: "hard", Val: opts.Hard},
		{Key: "error", Val: opts.Error},
		{Key: "created_at", Val: row.CreatedAt}, {Key: "finished_at", Val: nullInt(row.FinishedAt)},
		{Key: "moves", Val: moves},
	}
}

// ── POST /ui/migrations/legacy-sen ─────────────────────────────────────────

// migrationLegacySEN — preflight и создание задания. 400 — тело/канал/вид; 404 — сервер
// или канал; 409 — сервер офлайн, тот же канал, идёт ротация или другой перенос.
func (a *App) migrationLegacySEN(c *Ctx) bool {
	if a.sub == nil || a.nodes == nil {
		return c.Error(500, "Internal server error")
	}
	b := c.Obj()
	serverRaw, given, err := rotationIntField(b, "server_id")
	if err != nil || !given || serverRaw < 0 {
		return c.Error(400, "server_id: нужен сервер")
	}
	serverID := int64(serverRaw)
	toRaw, _ := b.Get2("to_slot").(string)
	if toRaw == "" {
		return c.Error(400, "to_slot: нужен канал")
	}
	to, err := normSlot(toRaw)
	if err != nil {
		return c.Error(400, err.Error())
	}
	hard := false
	if v, ok := b.Get("hard"); ok && v != nil {
		flag, isBool := v.(bool)
		if !isBool {
			return c.Error(400, "hard: true или false")
		}
		hard = flag
	}

	if !a.nodes.Exists(int(serverID)) {
		return c.Error(404, "Сервер не найден")
	}
	if !a.nodes.IsOnline(int(serverID)) {
		return c.Error(409, "Сервер не в сети")
	}
	active := a.sub.activeSlot(serverID)
	if to == active {
		return c.Error(409, "Целевой канал уже активен")
	}

	// Канал должен существовать в ctrl и быть SEN: legacy-перенос — это переезд на sen.
	resp, err := a.sub.ctrl(int(serverID))("GET", "/api/slots", nil)
	if err != nil {
		return c.Error(502, "awg-ctrl недоступен")
	}
	if !ok2xx(resp.Status) {
		return c.Error(502, "awg-ctrl недоступен")
	}
	kind, found := "", false
	for _, item := range arr(field(resp.Data, "slots")) {
		o, ok := item.(jsjson.Object)
		if !ok {
			continue
		}
		if name, _ := o.Get2("name").(string); name == to {
			found = true
			kind, _ = o.Get2("kind").(string)
			break
		}
	}
	if !found {
		return c.Error(404, "Канал не найден")
	}
	if kind != "sen" {
		return c.Error(400, "Канал не SEN")
	}

	// Повтор с той же целью возвращает существующее задание; другой активный перенос — 409.
	for _, job := range a.sub.activeMigrationJobs(serverID) {
		opts, derr := decodeMigrationJobOptions(job.Options)
		if derr == nil && opts.To == to && opts.Hard == hard {
			return c.JSON(202, jsjson.Object{{Key: "job_id", Val: job.ID}, {Key: "total", Val: job.Total}})
		}
		return c.Error(409, "Уже идёт перенос SEN")
	}
	if a.sub.rotationCycleActive(serverID) {
		return c.Error(409, "Идёт ротация сервера")
	}

	devices := a.sub.migrationSourceDevices(serverID, active)
	if len(devices) == 0 {
		return c.Error(400, "На исходном канале нет устройств")
	}
	job, err := a.sub.createLegacySENJob(serverID, devices, to, hard)
	if err != nil {
		switch {
		case errors.Is(err, migration.ErrInvalidTarget), errors.Is(err, migration.ErrInvalidDevice),
			errors.Is(err, migration.ErrInvalidState):
			return c.Error(400, err.Error())
		default:
			return c.Error(500, "Internal server error")
		}
	}
	jobID, err := strconv.ParseInt(job.ID, 10, 64)
	if err != nil {
		return c.Error(500, "Internal server error")
	}
	return c.JSON(202, jsjson.Object{{Key: "job_id", Val: jobID}, {Key: "total", Val: job.Len()}})
}

// ── GET /ui/migrations[?server=] ───────────────────────────────────────────

func (a *App) migrationsList(c *Ctx) bool {
	if a.sub == nil {
		return c.Error(500, "Internal server error")
	}
	serverID := int64(0)
	if raw := c.R.URL.Query().Get("server"); raw != "" {
		id, ok := paramID(raw)
		if !ok || id < 0 {
			return c.Error(400, "Неверный id сервера")
		}
		if a.nodes == nil || !a.nodes.Exists(int(id)) {
			return c.Error(404, "Сервер не найден")
		}
		serverID = id
	}
	jobs := []any{}
	for _, row := range a.sub.migrationJobs(serverID, 100) {
		jobs = append(jobs, a.sub.migrationJobJSON(row))
	}
	return c.JSON(200, jsjson.Object{{Key: "jobs", Val: jobs}})
}

// ── GET /ui/migrations/:id ─────────────────────────────────────────────────

func (a *App) migrationDetail(c *Ctx) bool {
	if a.sub == nil {
		return c.Error(500, "Internal server error")
	}
	id, ok := paramID(c.Params["id"])
	if !ok || id <= 0 {
		return c.Error(400, "Неверный id задания")
	}
	row := a.sub.maintenanceJob(id)
	if row == nil || row.Kind != migrationJobKind {
		return c.Error(404, "Задание не найдено")
	}
	return c.JSON(200, a.sub.migrationJobJSON(row))
}

// ── POST /ui/migrations/:id/{start,retry,abort} ────────────────────────────

func (a *App) migrationAction(action string) handler {
	return func(c *Ctx) bool {
		if a.sub == nil {
			return c.Error(500, "Internal server error")
		}
		id, ok := paramID(c.Params["id"])
		if !ok || id <= 0 {
			return c.Error(400, "Неверный id задания")
		}
		row := a.sub.maintenanceJob(id)
		if row == nil || row.Kind != migrationJobKind {
			return c.Error(404, "Задание не найдено")
		}

		switch action {
		case "start":
			switch row.State {
			case jobPending, jobRunning:
			default:
				return c.Error(409, "Задание уже завершено")
			}
			if !a.launchMigrationWorker(id) {
				return c.Error(409, "Задание уже выполняется")
			}
			return c.JSON(202, jsjson.Object{{Key: "ok", Val: true}, {Key: "job_id", Val: id}})

		case "retry":
			if row.State != jobFailed {
				return c.Error(409, "Повторить можно только неудавшееся задание")
			}
			if err := a.retryMigrationJob(id); err != nil {
				return c.Error(409, err.Error())
			}
			if !a.launchMigrationWorker(id) {
				return c.Error(409, "Задание уже выполняется")
			}
			return c.JSON(202, jsjson.Object{{Key: "ok", Val: true}, {Key: "job_id", Val: id}})

		case "abort":
			switch row.State {
			case jobDone, jobCancelled, jobFailed:
				return c.Error(409, "Задание уже завершено")
			}
			if migrationRuns.cancel(a, id) {
				return c.JSON(202, jsjson.Object{{Key: "ok", Val: true}, {Key: "job_id", Val: id}})
			}
			// Worker'а нет (панель перезапускалась): закрываем сами. После switch
			// смешанное состояние рабочее, поэтому это failed, а не cancelled.
			state := jobCancelled
			opts, _ := decodeMigrationJobOptions(row.Options)
			serverID, _ := strconv.ParseInt(row.Scope, 10, 64)
			if opts.To != "" && a.sub.activeSlot(serverID) == opts.To {
				state = jobFailed
			}
			if err := a.sub.updateJobState(id, state, "прервано"); err != nil {
				return c.Error(500, "Internal server error")
			}
			return c.JSON(202, jsjson.Object{{Key: "ok", Val: true}, {Key: "job_id", Val: id}})

		default:
			return c.Error(500, "Internal server error")
		}
	}
}

// retryMigrationJob — failed → pending у задания и failed → queued у переносов. Уже
// завершённые переносы не трогаются: повторный проход начинает с них.
func (a *App) retryMigrationJob(jobID int64) error {
	job, err := a.sub.loadJob(jobID)
	if err != nil {
		return err
	}
	for _, move := range job.Moves() {
		if move.State != migration.StateFailed {
			continue
		}
		if err := move.Retry(); err != nil {
			return fmt.Errorf("перенос устройства %s: %w", move.DeviceID, err)
		}
	}
	if err := a.sub.saveJob(job); err != nil {
		return err
	}
	return a.sub.updateJobState(jobID, jobPending, "")
}
