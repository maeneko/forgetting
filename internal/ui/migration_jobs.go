package ui

// P3b: хранение и worker переноса SEN (P3a) поверх схемы 0.6 (P2).
//
// P3a (internal/migration) знает только план и переходы состояний одного переноса. Здесь —
// привязка к БД панели: maintenance_jobs(kind='migrate-sen') как задание целиком и
// device_moves как переносы устройств. HTTP/UI-слоя тут нет: роуты появятся отдельно и будут
// звать createLegacySENJob / loadJob / listMoves / resumeJobs и MigrationRunner.Run.
//
// Схема P2 не меняется. Ни device_moves, ни maintenance_jobs не знают друг о друге, поэтому
// состав задания (id строк device_moves и признаки переноса, которых нет в колонках) лежит в
// maintenance_jobs.options JSON. Это внутренний формат этого файла:
//
//	{"from":"awg1","to":"sen0","reason":"legacy-sen","hard":false,
//	 "moves":[{"row_id":1,"device_id":1,"supports_rekey":true,...}],"error":""}
//
// Соответствие состояний — device_move_states.go. Состояния done в схеме P2 нет: завершённый
// перенос P3a хранится как confirmed, поэтому в счётчике maintenance_jobs.done учитываются
// confirmed и cancelled (перенесено и пропущено — задание их больше не ждёт).
//
// Rekey/Confirm/Cleanup — не заглушки: их передаёт вызывающий слой (Rekeyer). Runner ничего не
// знает про awg-ctrl, счётчики старого пира и удаление пира — это делает Cleanup. Порядок
// жёсткий: Rekey → rekeyed, Confirm → confirmed, Cleanup → done; старый пир до Cleanup не
// трогается, поэтому офлайн-устройство остаётся running и ждёт следующего запуска.
//
// Горутин внутри нет: Run — один проход по заданию, вызывающий сам решает, когда и в сколько
// потоков его звать. Потоки на одном задании не сериализуются здесь; это забота слоя выше.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/maeneko/forgetting/internal/migration"
)

const (
	// migrationJobKind — вид задания обслуживания для переноса SEN.
	migrationJobKind = "migrate-sen"
	// legacySENReason — причина переноса для ключа идемпотентности. Отдельная константа:
	// смена причины — это другой перенос, а не продолжение старого.
	legacySENReason = "legacy-sen"
)

var (
	// errJobNotFound — задания обслуживания нет.
	errJobNotFound = errors.New("migration: задание обслуживания не найдено")
	// errNotMigrationJob — задание есть, но это не перенос SEN.
	errNotMigrationJob = errors.New("migration: задание не является переносом SEN")
	// errJobOptions — options задания не разобрать или в них нет цели переноса.
	errJobOptions = errors.New("migration: параметры задания переноса испорчены")
)

// migrationJobMove — один перенос в options задания. RowID — строка device_moves; остальное
// P2-схема не хранит, а P3a-плану нужно для восстановления после рестарта.
type migrationJobMove struct {
	RowID         int64 `json:"row_id"`
	DeviceID      int64 `json:"device_id"`
	SupportsRekey bool  `json:"supports_rekey,omitempty"`
	Hard          bool  `json:"hard,omitempty"`
	NothingToMove bool  `json:"nothing_to_move,omitempty"`
}

// migrationJobOptions — цель задания и состав переносов. Error — последняя причина отказа
// задания, для диагностики; последняя причина конкретного переноса лежит в device_moves.
type migrationJobOptions struct {
	From   string             `json:"from"`
	To     string             `json:"to"`
	Reason string             `json:"reason"`
	Hard   bool               `json:"hard,omitempty"`
	Moves  []migrationJobMove `json:"moves"`
	Error  string             `json:"error,omitempty"`
}

func decodeMigrationJobOptions(raw string) (migrationJobOptions, error) {
	var o migrationJobOptions
	if strings.TrimSpace(raw) == "" {
		return o, nil
	}
	if err := json.Unmarshal([]byte(raw), &o); err != nil {
		return o, fmt.Errorf("%w: %v", errJobOptions, err)
	}
	return o, nil
}

func encodeMigrationJobOptions(o migrationJobOptions) (string, error) {
	if o.Moves == nil {
		o.Moves = []migrationJobMove{}
	}
	raw, err := json.Marshal(o)
	if err != nil {
		return "", fmt.Errorf("%w: %v", errJobOptions, err)
	}
	return string(raw), nil
}

// moveErrorText — причина отказа в last_error/options: одна строка, без хвоста в мегабайт.
func moveErrorText(s string) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > 400 {
		return string(r[:400])
	}
	return s
}

// migrationNothingToMove — у устройства нет пира на старом слоте, значит переносить нечего.
// Пир на целевом слоте при живом старом ничего не отменяет: старый ещё надо снять.
func (s *Sub) migrationNothingToMove(deviceID, serverID int64, from string) bool {
	return s.devicePeer(deviceID, serverID, from) == nil
}

// migrationOldPeerExists — держится ли ещё пир на исходном слоте.
func (s *Sub) migrationOldPeerExists(deviceID, serverID int64, from string) bool {
	return s.devicePeer(deviceID, serverID, from) != nil
}

// legacySENFrom — исходный слот задания. Устройства переносятся с одного старого канала
// (awg1) на новый (sen0), поэтому слот один на всё задание: активный канал сервера, если на нём
// есть пиры устройств, иначе самый частый из их пиров, иначе активный канал, иначе awg1.
func (s *Sub) legacySENFrom(serverID int64, devices []migration.Device, to string) string {
	counts := map[string]int{}
	for _, d := range devices {
		id, err := strconv.ParseInt(d.ID, 10, 64)
		if err != nil {
			continue
		}
		for _, p := range s.devicePeers(id, serverID) {
			if p.Slot != to {
				counts[p.Slot]++
			}
		}
	}
	active := s.activeSlot(serverID)
	if counts[active] > 0 {
		return active
	}
	best, bestN := "", 0
	for slot, n := range counts {
		if n > bestN || (n == bestN && slot < best) {
			best, bestN = slot, n
		}
	}
	if best != "" {
		return best
	}
	if active != to {
		return active
	}
	if slotDefault != to {
		return slotDefault
	}
	return ""
}

// findDeviceMoveQ — последняя строка device_moves с той же идентичностью переноса. Причина
// входит в ключ: перенос по другой причине — отдельная запись.
func findDeviceMoveQ(q queryer, deviceID, serverID int64, from, to, reason string) *deviceMoveRow {
	return scanDeviceMove(q.QueryRow("SELECT "+deviceMoveCols+` FROM device_moves
        WHERE device_id = ? AND server_id = ? AND COALESCE(from_slot, '') = ? AND to_slot = ? AND reason = ?
        ORDER BY id DESC LIMIT 1`, deviceID, serverID, from, to, reason))
}

// runningMigrationJob — незавершённое задание с той же целью: повторный create не должен
// плодить второе. Возвращает 0, если такого нет.
func (s *Sub) runningMigrationJob(serverID int64, target migration.Target) (int64, error) {
	rows, err := s.a.db.Query(`SELECT id, options FROM maintenance_jobs
        WHERE kind = ? AND scope = ? AND state IN (?, ?) ORDER BY id DESC`,
		migrationJobKind, strconv.FormatInt(serverID, 10), jobPending, jobRunning)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var raw string
		if rows.Scan(&id, &raw) != nil {
			continue
		}
		opts, err := decodeMigrationJobOptions(raw)
		if err != nil {
			continue
		}
		if opts.From == target.From && opts.To == target.To && opts.Reason == target.Reason && opts.Hard == target.Hard {
			return id, nil
		}
	}
	return 0, rows.Err()
}

// createLegacySENJob — задание переноса устройств со старого канала на toSlot.
//
// Дедуп: незавершённое задание с той же целью возвращается как есть; device_moves ищется по
// (device_id, server_id, from_slot, to_slot, reason) — уже завершённый (confirmed/cancelled)
// перенос в новое задание не попадает и второй строки не получает. Повторный вызов с тем же
// набором устройств не меняет ни числа заданий, ни числа переносов.
func (s *Sub) createLegacySENJob(serverID int64, devices []migration.Device, toSlot string, hard bool) (*migration.Job, error) {
	if strings.TrimSpace(toSlot) == "" {
		return nil, fmt.Errorf("%w: пустой целевой канал", migration.ErrInvalidTarget)
	}
	to, err := normSlot(toSlot)
	if err != nil {
		return nil, err
	}
	from := s.legacySENFrom(serverID, devices, to)
	if from == "" {
		return nil, fmt.Errorf("%w: не найден исходный канал", migration.ErrInvalidTarget)
	}
	target := migration.Target{
		ServerID: strconv.FormatInt(serverID, 10),
		From:     from,
		To:       to,
		Reason:   legacySENReason,
		Hard:     hard,
	}
	plan, err := migration.PlanMoves(devices, target)
	if err != nil {
		return nil, err
	}

	if id, err := s.runningMigrationJob(serverID, target); err != nil {
		return nil, err
	} else if id != 0 {
		return s.loadJob(id)
	}

	specs := make([]migrationJobMove, 0, len(plan.Moves))
	// Пиры читаются до транзакции: одно соединение SQLite, внутри tx() к s.a.db нельзя.
	nothing := make(map[int64]bool, len(plan.Moves))
	for _, m := range plan.Moves {
		devID, err := strconv.ParseInt(m.DeviceID, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%w: %q", migration.ErrInvalidDevice, m.DeviceID)
		}
		nothing[devID] = s.migrationNothingToMove(devID, serverID, from)
	}

	var jobID int64
	err = s.a.tx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`INSERT INTO maintenance_jobs (kind, scope, state, total, done, failed, created_at, finished_at, options)
            VALUES (?, ?, ?, ?, 0, 0, ?, NULL, '{}')`,
			migrationJobKind, target.ServerID, jobPending, len(plan.Moves), now())
		if err != nil {
			return err
		}
		jobID, err = res.LastInsertId()
		if err != nil {
			return err
		}

		for _, m := range plan.Moves {
			devID, err := strconv.ParseInt(m.DeviceID, 10, 64)
			if err != nil {
				return fmt.Errorf("%w: %q", migration.ErrInvalidDevice, m.DeviceID)
			}
			storeState, ok := moveStateFromMigration(m.State)
			if !ok {
				return fmt.Errorf("%w: %q", migration.ErrInvalidState, m.State)
			}
			spec := migrationJobMove{
				DeviceID:      devID,
				SupportsRekey: m.SupportsRekey,
				Hard:          m.Hard,
				NothingToMove: nothing[devID],
			}
			if row := findDeviceMoveQ(tx, devID, serverID, from, to, legacySENReason); row != nil {
				// Уже перенесён или пропущен — второй раз не планируем и не дублируем.
				if row.State == moveConfirmed || row.State == moveCancelled {
					continue
				}
				spec.RowID = row.ID
			} else {
				res, err := tx.Exec(`INSERT INTO device_moves (device_id, server_id, from_slot, to_slot, reason, state,
                    attempts, last_error, created_at, updated_at, started_at, confirmed_at)
                    VALUES (?, ?, ?, ?, ?, ?, 0, NULL, ?, ?, NULL, NULL)`,
					devID, serverID, from, to, legacySENReason, storeState, now(), now())
				if err != nil {
					return fmt.Errorf("перенос устройства %d: %w", devID, err)
				}
				spec.RowID, err = res.LastInsertId()
				if err != nil {
					return err
				}
			}
			specs = append(specs, spec)
		}

		opts := migrationJobOptions{From: from, To: to, Reason: legacySENReason, Hard: hard, Moves: specs}
		raw, err := encodeMigrationJobOptions(opts)
		if err != nil {
			return err
		}
		total, done, failed, err := migrationJobCountsTx(tx, opts)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE maintenance_jobs SET total = ?, done = ?, failed = ?, options = ? WHERE id = ?`,
			total, done, failed, raw, jobID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.loadJob(jobID)
}

// migrationJobCountsTx — счётчики по строкам задания. done включает confirmed и cancelled:
// завершённый перенос в схеме P2 хранится как confirmed, пропущенный — как cancelled.
func migrationJobCountsTx(tx *sql.Tx, opts migrationJobOptions) (total, done, failed int64, err error) {
	for _, m := range opts.Moves {
		var st string
		if tx.QueryRow("SELECT state FROM device_moves WHERE id = ?", m.RowID).Scan(&st) != nil {
			continue // устройство удалили — строка ушла каскадом
		}
		total++
		switch st {
		case moveConfirmed, moveCancelled:
			done++
		case moveFailed:
			failed++
		}
	}
	return total, done, failed, nil
}

// loadJob — восстановить задание P3a из maintenance_jobs и device_moves.
func (s *Sub) loadJob(jobID int64) (*migration.Job, error) {
	row := s.maintenanceJob(jobID)
	if row == nil {
		return nil, fmt.Errorf("%w: #%d", errJobNotFound, jobID)
	}
	if row.Kind != migrationJobKind {
		return nil, fmt.Errorf("%w: #%d (%s)", errNotMigrationJob, jobID, row.Kind)
	}
	opts, err := decodeMigrationJobOptions(row.Options)
	if err != nil {
		return nil, err
	}
	if opts.From == "" || opts.To == "" {
		return nil, fmt.Errorf("%w: у задания #%d нет исходного или целевого канала", errJobOptions, jobID)
	}

	moves := make([]migration.Move, 0, len(opts.Moves))
	for _, spec := range opts.Moves {
		dm := scanDeviceMove(s.a.db.QueryRow("SELECT "+deviceMoveCols+" FROM device_moves WHERE id = ?", spec.RowID))
		if dm == nil {
			continue
		}
		state, ok := migrationMoveState(dm.State)
		if !ok {
			return nil, fmt.Errorf("%w: device_moves #%d — %q", migration.ErrInvalidState, dm.ID, dm.State)
		}
		nothing := spec.NothingToMove
		// Завершённое задание хранит done как confirmed. Переносить нечего только тогда,
		// когда старого пира действительно уже нет.
		if row.State == jobDone && state == migration.StateConfirmed {
			nothing = !s.migrationOldPeerExists(dm.DeviceID, dm.ServerID, opts.From)
		}
		moves = append(moves, migration.Move{
			DeviceID:      strconv.FormatInt(dm.DeviceID, 10),
			ServerID:      strconv.FormatInt(dm.ServerID, 10),
			From:          opts.From,
			To:            opts.To,
			Reason:        opts.Reason,
			State:         state,
			SupportsRekey: spec.SupportsRekey,
			Hard:          spec.Hard,
			NothingToMove: nothing,
			Error:         dm.LastError.String,
		})
	}

	job, err := migration.NewJob(migration.Plan{
		Target: migration.Target{
			ServerID: row.Scope,
			From:     opts.From,
			To:       opts.To,
			Reason:   opts.Reason,
			Hard:     opts.Hard,
		},
		Moves: moves,
	})
	if err != nil {
		return nil, err
	}
	job.ID = strconv.FormatInt(jobID, 10)
	return job, nil
}

// migrationMoveTransition — допустим ли переход хранения fromStore в P3a-состояние to.
// Основное правило — migration.CanTransition; два исключения P2:
//   - повтор того же состояния — no-op;
//   - retry в схеме P2 идёт failed → running (rekeyed) одним шагом.
func migrationMoveTransition(cur migration.State, fromStore string, to migration.State) bool {
	if cur == to {
		return true
	}
	if fromStore == moveFailed && to == migration.StateRekeyed {
		return true
	}
	return migration.CanTransition(cur, to)
}

// saveMoveTx — записать состояние одного переноса и вернуть id его строки. Идентичность
// (устройство, сервер, каналы, причина) не меняется, поэтому строка ищется по ней.
func saveMoveTx(tx *sql.Tx, move *migration.Move) (int64, error) {
	if move == nil {
		return 0, migration.ErrNilMove
	}
	devID, err := strconv.ParseInt(move.DeviceID, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%w: %q", migration.ErrInvalidDevice, move.DeviceID)
	}
	srvID, err := strconv.ParseInt(move.ServerID, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%w: сервер %q", migration.ErrInvalidTarget, move.ServerID)
	}
	target, ok := moveStateFromMigration(move.State)
	if !ok {
		return 0, fmt.Errorf("%w: %q", migration.ErrInvalidState, move.State)
	}
	row := findDeviceMoveQ(tx, devID, srvID, move.From, move.To, move.Reason)
	if row == nil {
		return 0, fmt.Errorf("%w: устройство %s", migration.ErrMoveNotFound, move.DeviceID)
	}
	cur, ok := migrationMoveState(row.State)
	if !ok {
		return 0, fmt.Errorf("%w: device_moves #%d — %q", migration.ErrInvalidState, row.ID, row.State)
	}
	if !migrationMoveTransition(cur, row.State, move.State) {
		return 0, fmt.Errorf("%w: %s → %s (device_moves #%d)",
			migration.ErrInvalidTransition, row.State, target, row.ID)
	}

	attempts := row.Attempts
	if target == moveRunning && row.State != moveRunning {
		attempts++ // новая попытка rekey: первый заход или retry
	}
	var lastErr any
	if move.Error != "" {
		lastErr = moveErrorText(move.Error)
	}
	startedAt := row.StartedAt
	if !startedAt.Valid && (target == moveRunning || target == moveConfirmed) {
		startedAt = sql.NullInt64{Int64: now(), Valid: true}
	}
	confirmedAt := row.ConfirmedAt
	if !confirmedAt.Valid && target == moveConfirmed {
		confirmedAt = sql.NullInt64{Int64: now(), Valid: true}
	}
	_, err = tx.Exec(`UPDATE device_moves SET state = ?, attempts = ?, last_error = ?, updated_at = ?,
        started_at = ?, confirmed_at = ? WHERE id = ?`,
		target, attempts, lastErr, now(), startedAt, confirmedAt, row.ID)
	if err != nil {
		return 0, err
	}
	return row.ID, nil
}

// findJobForMoveTx — задание, в options которого есть эта строка device_moves.
func findJobForMoveTx(tx *sql.Tx, rowID int64) (int64, migrationJobOptions, error) {
	rows, err := tx.Query("SELECT id, options FROM maintenance_jobs WHERE kind = ? ORDER BY id DESC", migrationJobKind)
	if err != nil {
		return 0, migrationJobOptions{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var raw string
		if rows.Scan(&id, &raw) != nil {
			continue
		}
		opts, err := decodeMigrationJobOptions(raw)
		if err != nil {
			continue
		}
		for _, m := range opts.Moves {
			if m.RowID == rowID {
				return id, opts, nil
			}
		}
	}
	return 0, migrationJobOptions{}, rows.Err()
}

// saveMove — атомарно обновить device_moves и счётчики задания, которому принадлежит перенос.
// Переход проверяется по migration.CanTransition (см. migrationMoveTransition).
func (s *Sub) saveMove(move *migration.Move) error {
	return s.a.tx(func(tx *sql.Tx) error {
		rowID, err := saveMoveTx(tx, move)
		if err != nil {
			return err
		}
		jobID, opts, err := findJobForMoveTx(tx, rowID)
		if err != nil || jobID == 0 {
			return err // перенос вне задания — счётчиков нет
		}
		total, done, failed, err := migrationJobCountsTx(tx, opts)
		if err != nil {
			return err
		}
		_, err = tx.Exec("UPDATE maintenance_jobs SET total = ?, done = ?, failed = ? WHERE id = ?", total, done, failed, jobID)
		return err
	})
}

// saveJob — записать все переносы задания и его счётчики одной транзакцией. Признаки, которых
// нет в схеме P2 (NothingToMove, Hard, SupportsRekey), дописываются в options.
func (s *Sub) saveJob(job *migration.Job) error {
	if job == nil {
		return fmt.Errorf("%w: задание не задано", errJobNotFound)
	}
	jobID, err := strconv.ParseInt(job.ID, 10, 64)
	if err != nil {
		return fmt.Errorf("%w: id задания %q", errJobOptions, job.ID)
	}
	return s.a.tx(func(tx *sql.Tx) error {
		for _, move := range job.Moves() {
			if _, err := saveMoveTx(tx, move); err != nil {
				return err
			}
		}
		row := scanMaintenanceJob(tx.QueryRow("SELECT "+maintenanceJobCols+" FROM maintenance_jobs WHERE id = ?", jobID))
		if row == nil {
			return fmt.Errorf("%w: #%d", errJobNotFound, jobID)
		}
		opts, err := decodeMigrationJobOptions(row.Options)
		if err != nil {
			return err
		}
		opts.From, opts.To, opts.Reason, opts.Hard = job.Target.From, job.Target.To, job.Target.Reason, job.Target.Hard
		byDevice := make(map[int64]*migration.Move, job.Len())
		for _, move := range job.Moves() {
			if id, err := strconv.ParseInt(move.DeviceID, 10, 64); err == nil {
				byDevice[id] = move
			}
		}
		for i := range opts.Moves {
			if move, ok := byDevice[opts.Moves[i].DeviceID]; ok {
				opts.Moves[i].SupportsRekey = move.SupportsRekey
				opts.Moves[i].Hard = move.Hard
				opts.Moves[i].NothingToMove = move.NothingToMove
			}
		}
		raw, err := encodeMigrationJobOptions(opts)
		if err != nil {
			return err
		}
		total, done, failed, err := migrationJobCountsTx(tx, opts)
		if err != nil {
			return err
		}
		_, err = tx.Exec("UPDATE maintenance_jobs SET total = ?, done = ?, failed = ?, options = ? WHERE id = ?",
			total, done, failed, raw, jobID)
		return err
	})
}

// updateJobState — состояние задания и причина последнего отказа (в options.error).
// finished_at ставится только завершённым состояниям.
func (s *Sub) updateJobState(jobID int64, state, reason string) error {
	if !validJobState(state) {
		return fmt.Errorf("maintenance_jobs: состояние %q", state)
	}
	return s.a.tx(func(tx *sql.Tx) error {
		row := scanMaintenanceJob(tx.QueryRow("SELECT "+maintenanceJobCols+" FROM maintenance_jobs WHERE id = ?", jobID))
		if row == nil {
			return fmt.Errorf("%w: #%d", errJobNotFound, jobID)
		}
		opts, err := decodeMigrationJobOptions(row.Options)
		if err != nil {
			return err
		}
		opts.Error = moveErrorText(reason)
		raw, err := encodeMigrationJobOptions(opts)
		if err != nil {
			return err
		}
		var finished any
		switch state {
		case jobDone, jobFailed, jobCancelled:
			finished = now()
		}
		_, err = tx.Exec("UPDATE maintenance_jobs SET state = ?, finished_at = ?, options = ? WHERE id = ?",
			state, finished, raw, jobID)
		return err
	})
}

// listMoves — переносы задания по порядку строк device_moves, для UI/CLI.
func (s *Sub) listMoves(jobID int64) []*deviceMoveRow {
	row := s.maintenanceJob(jobID)
	if row == nil || row.Kind != migrationJobKind {
		return nil
	}
	opts, err := decodeMigrationJobOptions(row.Options)
	if err != nil {
		return nil
	}
	out := make([]*deviceMoveRow, 0, len(opts.Moves))
	for _, spec := range opts.Moves {
		if dm := scanDeviceMove(s.a.db.QueryRow("SELECT "+deviceMoveCols+" FROM device_moves WHERE id = ?", spec.RowID)); dm != nil {
			out = append(out, dm)
		}
	}
	return out
}

// resumeJobs — незавершённые задания переноса после рестарта. Сам ничего не запускает:
// вызывающий решает, когда и в каком порядке звать MigrationRunner.Run.
func (s *Sub) resumeJobs() ([]*maintenanceJobRow, error) {
	rows, err := s.a.db.Query("SELECT "+maintenanceJobCols+` FROM maintenance_jobs
        WHERE kind = ? AND state IN (?, ?) ORDER BY created_at, id`, migrationJobKind, jobPending, jobRunning)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*maintenanceJobRow
	for rows.Next() {
		if j := scanMaintenanceJob(rows); j != nil {
			out = append(out, j)
		}
	}
	return out, rows.Err()
}

// ── Worker ──────────────────────────────────────────────────────────────────

// Rekeyer — внешние действия переноса. Реализует слой выше: здесь нет ни awg-ctrl, ни знания
// о счётчиках старого пира.
//
//	Rekey   — поставить новый ключ устройства на целевой канал (жёсткий переезд тоже идёт
//	          сюда: Target.Hard разрешает его без клиентского /sub/v1/rekey);
//	Confirm — дал ли новый ключ handshake; false — устройство офлайн, перенос ждёт;
//	Cleanup — прочитать счётчики старого пира и только затем удалить его.
type Rekeyer interface {
	Rekey(ctx context.Context, deviceID, serverID int64, from, to string) error
	Confirm(ctx context.Context, move migration.Move) (bool, error)
	Cleanup(ctx context.Context, move migration.Move) error
}

// MigrationRunner — один проход по заданию без горутин.
type MigrationRunner struct {
	store   *Sub
	rekeyer Rekeyer
}

func NewMigrationRunner(store *Sub, rekeyer Rekeyer) *MigrationRunner {
	return &MigrationRunner{store: store, rekeyer: rekeyer}
}

// markRekeyed — P3a MarkRekeyed, но жёсткий переезд разрешён без клиентского rekey: проверка
// SupportsRekey в P3a относится к /sub/v1/rekey, а Move.Hard означает явное разрешение
// поставить ключ другим путём (его и делает Rekeyer.Rekey).
func markRekeyed(move *migration.Move) error {
	if move == nil {
		return migration.ErrNilMove
	}
	if !move.Hard || move.SupportsRekey {
		return move.MarkRekeyed()
	}
	if move.State == migration.StateRekeyed {
		return nil
	}
	if !migration.CanTransition(move.State, migration.StateRekeyed) {
		return fmt.Errorf("%w: %s → %s", migration.ErrInvalidTransition, move.State, migration.StateRekeyed)
	}
	move.State = migration.StateRekeyed
	return nil
}

// failMove — пометить перенос failed с причиной; ошибка перехода возвращается наверх.
func failMove(move *migration.Move, err error) error {
	return move.MarkFailed(moveErrorText(err.Error()))
}

// abortText — причина отмены прохода для options.error задания.
func abortText(err error) string {
	if err == nil {
		return "прервано"
	}
	return "прервано: " + err.Error()
}

// Run — один проход по заданию: queued → rekeyed, rekeyed → confirmed (когда handshake есть),
// confirmed → done после cleanup. failed-переносы требуют явного Retry и здесь не трогаются;
// done/skipped не трогаются тоже.
//
// Идемпотентность: повторный Run продолжает с сохранённых состояний и не дублирует rekey для
// уже сделанного. Ошибка одного устройства не прерывает остальные: перенос уходит в failed с
// причиной, задание в конце получает failed. Отмена контекста прекращает проход, не откатывая
// уже сделанный rekey: текущий перенос остаётся rekeyed, остальные — как были, задание —
// cancelled (failed, если уже были отказы). Run возвращает ошибку только хранилища и
// context.Canceled; причины отказов устройств лежат в device_moves.last_error.
func (r *MigrationRunner) Run(ctx context.Context, jobID int64) error {
	if r == nil || r.store == nil {
		return errors.New("migration: runner без хранилища")
	}
	if r.rekeyer == nil {
		return errors.New("migration: runner без Rekeyer")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	row := r.store.maintenanceJob(jobID)
	if row == nil {
		return fmt.Errorf("%w: #%d", errJobNotFound, jobID)
	}
	if row.Kind != migrationJobKind {
		return fmt.Errorf("%w: #%d (%s)", errNotMigrationJob, jobID, row.Kind)
	}
	if row.State == jobDone {
		return nil
	}
	job, err := r.store.loadJob(jobID)
	if err != nil {
		return err
	}
	// Сразу running: если процесс упадёт посреди прохода, resumeJobs найдёт задание.
	if err := r.store.updateJobState(jobID, jobRunning, ""); err != nil {
		return err
	}

	cancelled, cancelReason := false, ""
	failureReason := "" // первая причина отказа устройства — в options.error задания
	fail := func(err error) {
		if err != nil && failureReason == "" {
			failureReason = moveErrorText(err.Error())
		}
	}
	for _, move := range job.Moves() {
		if err := ctx.Err(); err != nil {
			cancelled, cancelReason = true, abortText(err)
			break
		}
		if move.State.Terminal() || move.State == migration.StateFailed {
			continue
		}
		devID, err := strconv.ParseInt(move.DeviceID, 10, 64)
		if err != nil {
			return fmt.Errorf("%w: %q", migration.ErrInvalidDevice, move.DeviceID)
		}
		srvID, err := strconv.ParseInt(move.ServerID, 10, 64)
		if err != nil {
			return fmt.Errorf("%w: сервер %q", migration.ErrInvalidTarget, move.ServerID)
		}

		if move.State == migration.StateQueued {
			// Переносить нечего: старый пир уже снят; закрываем без rekey.
			if move.NothingToMove || r.store.migrationNothingToMove(devID, srvID, move.From) {
				move.NothingToMove = true
				if err := move.MarkDone(); err != nil {
					return err
				}
				if err := r.store.saveMove(move); err != nil {
					return err
				}
				continue
			}
			if err := r.rekeyer.Rekey(ctx, devID, srvID, move.From, move.To); err != nil {
				if ctx.Err() != nil {
					// Прервали посреди rekey: не откатываем, помечаем failed с причиной.
					if e := move.Abort(moveErrorText(err.Error())); e != nil {
						return e
					}
					if e := r.store.saveMove(move); e != nil {
						return e
					}
					cancelled, cancelReason = true, abortText(err)
					break
				}
				if e := failMove(move, err); e != nil {
					return e
				}
				fail(err)
				if e := r.store.saveMove(move); e != nil {
					return e
				}
				continue
			}
			// Rekey мог успеть до отмены: фиксируем rekeyed, даже если контекст уже закрыт.
			if e := markRekeyed(move); e != nil {
				return e
			}
			if e := r.store.saveMove(move); e != nil {
				return e
			}
			if err := ctx.Err(); err != nil {
				cancelled, cancelReason = true, abortText(err)
				break
			}
		}

		if move.State == migration.StateRekeyed {
			ok, err := r.rekeyer.Confirm(ctx, *move)
			if err != nil {
				if ctx.Err() != nil {
					cancelled, cancelReason = true, abortText(err)
					break
				}
				if e := failMove(move, err); e != nil {
					return e
				}
				fail(err)
				if e := r.store.saveMove(move); e != nil {
					return e
				}
				continue
			}
			if !ok {
				continue // офлайн: перенос остаётся running, ждём следующего контакта
			}
			if err := move.MarkConfirmed(); err != nil {
				return err
			}
			if err := r.store.saveMove(move); err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				cancelled, cancelReason = true, abortText(err)
				break
			}
		}

		if move.State == migration.StateConfirmed {
			// Старого пира уже нет — прошлый cleanup успел (или его сняли снаружи).
			// Повторно счётчики не читаем: закрываем перенос как есть.
			if !r.store.migrationOldPeerExists(devID, srvID, move.From) {
				move.NothingToMove = true
				if err := move.MarkDone(); err != nil {
					return err
				}
				if err := r.store.saveMove(move); err != nil {
					return err
				}
				continue
			}
			if err := r.rekeyer.Cleanup(ctx, *move); err != nil {
				if ctx.Err() != nil {
					cancelled, cancelReason = true, abortText(err)
					break
				}
				if e := failMove(move, err); e != nil {
					return e
				}
				fail(err)
				if e := r.store.saveMove(move); e != nil {
					return e
				}
				continue
			}
			if err := move.MarkDone(); err != nil {
				return err
			}
			if err := r.store.saveMove(move); err != nil {
				return err
			}
		}
	}

	if err := r.store.saveJob(job); err != nil {
		return err
	}

	agg := job.State()
	state := jobRunning
	switch {
	case cancelled && agg.Queued == 0 && agg.Rekeyed == 0 && agg.Confirmed == 0 && agg.Failed == 0:
		state = jobDone
	case cancelled && agg.Failed > 0:
		state = jobFailed
	case cancelled:
		state = jobCancelled
	case agg.Queued == 0 && agg.Rekeyed == 0 && agg.Confirmed == 0 && agg.Failed == 0:
		state = jobDone
	case agg.Queued == 0 && agg.Rekeyed == 0 && agg.Confirmed == 0:
		state = jobFailed
	}
	reason := cancelReason
	if reason == "" {
		reason = failureReason
	}
	if err := r.store.updateJobState(jobID, state, reason); err != nil {
		return err
	}
	if cancelled {
		return ctx.Err()
	}
	return nil
}
