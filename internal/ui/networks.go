package ui

// Схема панели 0.6 (P2): каналы сервера (slot), точки входа, переносы устройств, задания
// обслуживания и политики ротации. Здесь только слой хранения и миграция схемы — HTTP-роуты
// и UI появятся отдельно и будут звать эти функции.
//
// Канал (slot) — независимый WireGuard-интерфейс сервера: awg1, awg2, ... На каждом канале у
// устройства свой пир (device_peers), поэтому ключ там (device_id, server_id, slot), а не пара.
// Активный канал сервера — server_state.active_slot: его пиров берут прежние «одноканальные»
// запросы (reconcile, подписка). Служебные поля active_slot/slots[] в server_profiles лежат
// рядом с профилем: верхние поля профиля остаются копией активного канала.

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/maeneko/forgetting/internal/jsjson"
)

// schemaCurrent — версия схемы ui.db, которую понимает этот бинарник. Пишется в
// sub_meta.schema_version; база новее — явная ошибка, а не тихая порча данных.
//
// v7: запуск ротации привязан к серверу и каналу (rotation_runs.server_id/slot), а
// состояние каждого устройства когорты лежит в rotation_run_devices. server_id NULL —
// запуск старого образца или глобальная политика-шаблон. Незавершённый запуск на сервер
// может быть только один, по любой политике: это держит rotation_runs_active_server.
//
// v8: пир канала помнит привязанную точку входа (device_peers.entrypoint_id; NULL — адрес
// берётся из профиля), а запуск ротации — канал, на который он рассчитан
// (rotation_runs.target_slot, пусто — прежнее поведение). Обе колонки добавляются
// ADD COLUMN: перестройки таблиц нет, старые строки получают NULL и ”.
//
// v9: у привязки релея может быть явная внешняя цель (relay_binds.target_host/target_port,
// NULL — прежнее вычисление из профиля/SUB_HOST), а нода помнит подтверждённый публичный
// адрес (nodes.public_host) и последний IP подключения агента (nodes.observed_host).
// Колонки nullable, добавляются ADD COLUMN.
const schemaCurrent = 10

const schemaVersionKey = "schema_version"

// Каналы и состояния пира.
const (
	slotDefault  = "awg1"
	peerActive   = "active"
	peerDraining = "draining"
)

// Состояния точки входа, переноса, задания обслуживания и результата ротации. Наборы
// намеренно маленькие: новые значения добавляются здесь и в валидации ниже.
const (
	entrypointPublished = "published"
	entrypointDraining  = "draining"
	entrypointRetired   = "retired"

	movePending   = "pending"
	moveRunning   = "running"
	moveConfirmed = "confirmed"
	moveFailed    = "failed"
	moveCancelled = "cancelled"

	jobPending   = "pending"
	jobRunning   = "running"
	jobDone      = "done"
	jobFailed    = "failed"
	jobCancelled = "cancelled"

	runOK      = "ok"
	runPartial = "partial"
	runFailed  = "failed"
)

var reSlot = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,15}$`)

// normSlot — имя канала; пустое значит «канал по умолчанию» (старые записи).
func normSlot(slot string) (string, error) {
	if slot == "" {
		return slotDefault, nil
	}
	if !reSlot.MatchString(slot) {
		return "", fmt.Errorf("канал %q: допустимо 1–16 символов [a-z0-9_-], начиная с буквы", slot)
	}
	return slot, nil
}

// ── Схема новых таблиц ──────────────────────────────────────────────────────

// networksSchema — таблицы 0.6, которых раньше не было. Существующие таблицы (device_peers,
// relay_binds) перестраиваются миграцией migrateSchema.
const networksSchema = `
CREATE TABLE IF NOT EXISTS server_state (
    server_id   INTEGER PRIMARY KEY,
    active_slot TEXT    NOT NULL DEFAULT 'awg1',
    cycle_id    TEXT,
    updated_at  INTEGER NOT NULL
);
-- Точка входа канала: адрес, по которому клиенты/релеи ходят на сервер. state:
-- published | draining | retired; drain_until — до какого времени точка ещё принимает.
CREATE TABLE IF NOT EXISTS entrypoints (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    server_id         INTEGER NOT NULL,
    slot              TEXT    NOT NULL DEFAULT 'awg1',
    kind              TEXT    NOT NULL,
    host              TEXT    NOT NULL,
    port              INTEGER NOT NULL,
    relay_id          INTEGER,
    label             TEXT    NOT NULL DEFAULT '',
    provider          TEXT    NOT NULL DEFAULT '',
    state             TEXT    NOT NULL DEFAULT 'published',
    published_at      INTEGER,
    drain_until       INTEGER,
    last_ok_at        INTEGER,
    last_handshake_at INTEGER,
    note              TEXT
);
CREATE INDEX IF NOT EXISTS entrypoints_server_slot ON entrypoints (server_id, slot);
CREATE INDEX IF NOT EXISTS entrypoints_state ON entrypoints (server_id, state);
-- Перенос устройства между каналами сервера. attempts — сколько раз пробовали; last_error —
-- последняя понятная причина отказа; state: pending | running | confirmed | failed | cancelled.
CREATE TABLE IF NOT EXISTS device_moves (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    device_id    INTEGER NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
    server_id    INTEGER NOT NULL,
    from_slot    TEXT,
    to_slot      TEXT    NOT NULL,
    reason       TEXT    NOT NULL DEFAULT '',
    state        TEXT    NOT NULL DEFAULT 'pending',
    attempts     INTEGER NOT NULL DEFAULT 0,
    last_error   TEXT,
    created_at   INTEGER NOT NULL,
    updated_at   INTEGER NOT NULL,
    started_at   INTEGER,
    confirmed_at INTEGER
);
CREATE INDEX IF NOT EXISTS device_moves_device ON device_moves (device_id, server_id);
CREATE INDEX IF NOT EXISTS device_moves_state ON device_moves (state, created_at);
-- Долгое задание панели (обслуживание, ротация): прогресс и параметры (JSON).
CREATE TABLE IF NOT EXISTS maintenance_jobs (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    kind        TEXT    NOT NULL,
    scope       TEXT    NOT NULL DEFAULT '',
    state       TEXT    NOT NULL DEFAULT 'pending',
    total       INTEGER NOT NULL DEFAULT 0,
    done        INTEGER NOT NULL DEFAULT 0,
    failed      INTEGER NOT NULL DEFAULT 0,
    created_at  INTEGER NOT NULL,
    finished_at INTEGER,
    options     TEXT    NOT NULL DEFAULT '{}'
);
CREATE INDEX IF NOT EXISTS maintenance_jobs_state ON maintenance_jobs (state, created_at);
-- Политика ротации для области (scope_kind/scope_id): components — JSON-массив
-- переворачиваемых компонентов, окно — строка расписания, когорта делит парк на cohort_total.
CREATE TABLE IF NOT EXISTS rotation_policy (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    scope_kind   TEXT    NOT NULL,
    scope_id     INTEGER NOT NULL DEFAULT 0,
    components   TEXT    NOT NULL DEFAULT '[]',
    relay_ids    TEXT    NOT NULL DEFAULT '[]',
    interval_min INTEGER NOT NULL DEFAULT 0,
    interval_max INTEGER NOT NULL DEFAULT 0,
    window       TEXT    NOT NULL DEFAULT '',
    cohort_total INTEGER NOT NULL DEFAULT 1,
    cohort_index INTEGER NOT NULL DEFAULT 0,
    enabled      INTEGER NOT NULL DEFAULT 1,
    next_at      INTEGER,
    UNIQUE (scope_kind, scope_id)
);
CREATE TABLE IF NOT EXISTS rotation_runs (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    policy_id    INTEGER NOT NULL REFERENCES rotation_policy(id) ON DELETE CASCADE,
    server_id    INTEGER,
    slot         TEXT,
    target_slot  TEXT    NOT NULL DEFAULT '',
    started_at   INTEGER NOT NULL,
    finished_at  INTEGER,
    components   TEXT    NOT NULL DEFAULT '[]',
    cohort_index INTEGER NOT NULL DEFAULT 0,
    result       TEXT    NOT NULL DEFAULT '',
    error        TEXT
);
CREATE INDEX IF NOT EXISTS rotation_runs_policy ON rotation_runs (policy_id, started_at);
-- Состояние устройства в запуске: pending → applied → confirmed; timeout — применено, но
-- handshake не появился к дедлайну 24 ч; failed — ошибка применения. Прогресс переживает
-- перезапуск панели, поэтому проход продолжается с этих строк, а не с нуля.
CREATE TABLE IF NOT EXISTS rotation_run_devices (
    run_id       INTEGER NOT NULL REFERENCES rotation_runs(id) ON DELETE CASCADE,
    device_id    INTEGER NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
    state        TEXT    NOT NULL DEFAULT 'pending',
    applied_at   INTEGER,
    confirmed_at INTEGER,
    last_error   TEXT,
    PRIMARY KEY (run_id, device_id)
);
CREATE INDEX IF NOT EXISTS rotation_run_devices_device ON rotation_run_devices (device_id);
`

// devicePeersIndexes — индексы запросов слоя хранения: пиры устройства на сервере, все пиры
// канала сервера, поиск по публичному ключу (надгробия/самолечение).
const devicePeersIndexes = `
CREATE INDEX IF NOT EXISTS device_peers_device_server ON device_peers (device_id, server_id);
CREATE INDEX IF NOT EXISTS device_peers_server_slot ON device_peers (server_id, slot);
CREATE INDEX IF NOT EXISTS device_peers_pub ON device_peers (peer_pub);
`

// activeSlotCond — условие для алиаса device_peers: пир относится к активному каналу своего
// сервера. Нет строки в server_state (старая база, свежий сервер) — канал awg1.
func activeSlotCond(alias string) string {
	return alias + `.slot = COALESCE((SELECT ss.active_slot FROM server_state ss WHERE ss.server_id = ` + alias + `.server_id), 'awg1')`
}

// ── Версия схемы и миграция ─────────────────────────────────────────────────

// schemaVersion — версия из sub_meta; 0 — база до 0.6 (таблицы sub_meta ещё нет).
func (s *Sub) schemaVersion() (int, error) {
	var v string
	err := s.a.db.QueryRow("SELECT value FROM sub_meta WHERE key = ?", schemaVersionKey).Scan(&v)
	if err == sql.ErrNoRows || (err != nil && isNoTable(err)) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("sub_meta.schema_version = %q: не число", v)
	}
	return n, nil
}

func isNoTable(err error) bool {
	return err != nil && strings.Contains(err.Error(), "no such table")
}

// setSchemaVersion — записать версию схемы (идемпотентно).
func (s *Sub) setSchemaVersion(v int) error {
	_, err := s.a.db.Exec(`INSERT INTO sub_meta (key, value) VALUES (?, ?)
        ON CONFLICT(key) DO UPDATE SET value = excluded.value`, schemaVersionKey, strconv.Itoa(v))
	return err
}

// dbFile — путь ui.db, если он известен: UI_DB_FILE или <baseDir>/ui.db.
func (s *Sub) dbFile() string {
	if p := os.Getenv("UI_DB_FILE"); p != "" {
		return p
	}
	if s.a.baseDir != "" {
		return filepath.Join(s.a.baseDir, "ui.db")
	}
	return ""
}

// backupDB — целостная копия ui.db перед миграцией до ver (VACUUM INTO, вместе с WAL).
// Копия не обязательна для корректности — миграция транзакционная, — но без неё откат
// стоит ручного восстановления, поэтому неудача только громко логируется.
func (s *Sub) backupDB(ver int) {
	p := s.dbFile()
	if p == "" {
		warnf("networks: путь ui.db неизвестен — резервная копия перед миграцией не сделана (перестройка идёт в транзакции)")
		return
	}
	if _, err := os.Stat(p); err != nil {
		warnf("networks: ui.db не найден по %s — резервная копия перед миграцией не сделана: %v", p, err)
		return
	}
	dst := fmt.Sprintf("%s.bak-v%d-%d", p, ver, time.Now().UnixNano())
	if _, err := s.a.db.Exec("VACUUM INTO ?", dst); err != nil {
		warnf("networks: резервная копия %s не сделана: %v (миграция продолжится в транзакции)", dst, err)
		return
	}
	logf("networks: резервная копия ui.db перед миграцией v%d: %s", ver, dst)
}

// devicePeersNeedsRebuild — таблица ещё старого образца: нет slot или ключ не по каналу.
func devicePeersNeedsRebuild(q queryer) bool {
	if !hasColumn(q, "device_peers", "slot") {
		return true
	}
	var ddl string
	if q.QueryRow("SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'device_peers'").Scan(&ddl) != nil {
		return true
	}
	return !strings.Contains(ddl, "PRIMARY KEY (device_id, server_id, slot)")
}

// migrateSchema — миграция до schemaCurrent. Одна транзакция: перестройка device_peers,
// slot у relay_binds, начальное server_state из профилей, колонки v8 и запись версии.
// Повторный запуск безопасен: каждая часть проверяет, сделана ли она уже.
func (s *Sub) migrateSchema() error {
	ver, err := s.schemaVersion()
	if err != nil {
		return fmt.Errorf("версия схемы ui.db: %w", err)
	}
	// Копия — до первой записи: перестройка device_peers и колонки v8 меняют файл, а откат
	// без неё стоил бы ручного восстановления.
	if ver < schemaCurrent || devicePeersNeedsRebuild(s.a.db) {
		s.backupDB(schemaCurrent)
	}
	err = s.a.tx(func(tx *sql.Tx) error {
		if err := rebuildDevicePeers(tx); err != nil {
			return err
		}
		if _, err := tx.Exec(devicePeersIndexes); err != nil {
			return err
		}
		if err := addRelayBindSlot(tx); err != nil {
			return err
		}
		if err := seedServerState(tx); err != nil {
			return err
		}
		if err := migrateRotationV7(tx); err != nil {
			return err
		}
		if err := migrateV8(tx); err != nil {
			return err
		}
		if err := migrateV9(tx); err != nil {
			return err
		}
		if err := migrateV10(tx); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO sub_meta (key, value) VALUES (?, ?)
            ON CONFLICT(key) DO UPDATE SET value = excluded.value`, schemaVersionKey, strconv.Itoa(schemaCurrent)); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("миграция схемы ui.db до v%d: %w", schemaCurrent, err)
	}
	return nil
}

// rebuildDevicePeers — device_peers с ключом (device_id, server_id, slot). SQLite не меняет
// PRIMARY KEY через ALTER, поэтому таблица пересоздаётся: новая → копирование (старые строки
// получают slot='awg1', state='active', drain_until=NULL) → индексы → drop/rename.
func rebuildDevicePeers(tx *sql.Tx) error {
	if !devicePeersNeedsRebuild(tx) {
		return nil
	}
	if _, err := tx.Exec(`
        DROP TABLE IF EXISTS device_peers_v6;
        CREATE TABLE device_peers_v6 (
            device_id   INTEGER NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
            server_id   INTEGER NOT NULL,
            slot        TEXT    NOT NULL DEFAULT 'awg1',
            state       TEXT    NOT NULL DEFAULT 'active',
            drain_until INTEGER,
            peer_pub    TEXT,
            ip          TEXT,
            psk         TEXT,
            psk_pending INTEGER NOT NULL DEFAULT 0,
            PRIMARY KEY (device_id, server_id, slot)
        );
        INSERT INTO device_peers_v6 (device_id, server_id, slot, state, drain_until, peer_pub, ip, psk, psk_pending)
            SELECT device_id, server_id, 'awg1', 'active', NULL, peer_pub, ip, psk, psk_pending
            FROM device_peers;
        DROP TABLE device_peers;
        ALTER TABLE device_peers_v6 RENAME TO device_peers;
    `); err != nil {
		return err
	}
	return nil
}

// addRelayBindSlot — slot у привязок релея: старые строки получают awg1.
func addRelayBindSlot(tx *sql.Tx) error {
	if _, err := tx.Exec(relayBindsSchema); err != nil {
		return err
	}
	if !hasColumn(tx, "relay_binds", "slot") {
		if _, err := tx.Exec("ALTER TABLE relay_binds ADD COLUMN slot TEXT NOT NULL DEFAULT 'awg1'"); err != nil {
			return err
		}
	}
	return nil
}

// migrateRotationV7 — привязка запусков ротации к серверу и каналу и таблица состояний
// устройств. Повторный запуск безопасен: колонки добавляются только если их нет, таблица и
// индексы создаются IF NOT EXISTS, backfill трогает только строки с server_id IS NULL.
//
// Частичные уникальные индексы держат идемпотентность POST /ui/rotation/start:
// rotation_runs_active — одна политика на сервере, rotation_runs_active_server — один
// активный запуск сервера вообще (политику могли сменить между запусками). Дубли
// активных запусков, накопленные до появления второго индекса, закрываются в
// rotationActiveServerIndex. У глобальной политики server_id остаётся NULL (шаблон,
// запусков не бывает), а SQLite считает NULL-ы различными, поэтому старые глобальные
// запуски индексы не ломают.
func migrateRotationV7(tx *sql.Tx) error {
	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS rotation_run_devices (
        run_id       INTEGER NOT NULL REFERENCES rotation_runs(id) ON DELETE CASCADE,
        device_id    INTEGER NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
        state        TEXT    NOT NULL DEFAULT 'pending',
        applied_at   INTEGER,
        confirmed_at INTEGER,
        last_error   TEXT,
        PRIMARY KEY (run_id, device_id)
    )`); err != nil {
		return err
	}
	if _, err := tx.Exec("CREATE INDEX IF NOT EXISTS rotation_run_devices_device ON rotation_run_devices (device_id)"); err != nil {
		return err
	}
	if !hasColumn(tx, "rotation_runs", "server_id") {
		if _, err := tx.Exec("ALTER TABLE rotation_runs ADD COLUMN server_id INTEGER"); err != nil {
			return err
		}
	}
	if !hasColumn(tx, "rotation_runs", "slot") {
		if _, err := tx.Exec("ALTER TABLE rotation_runs ADD COLUMN slot TEXT"); err != nil {
			return err
		}
	}
	// Серверные и канальные политики знают свой сервер: старые запуски получают его, чтобы
	// попасть под уникальный индекс и в список запусков сервера. Канал берётся из
	// scope_kind='channel:<slot>'.
	if _, err := tx.Exec(`UPDATE rotation_runs
        SET server_id = (SELECT p.scope_id FROM rotation_policy p WHERE p.id = rotation_runs.policy_id),
            slot = CASE
                WHEN (SELECT p.scope_kind FROM rotation_policy p WHERE p.id = rotation_runs.policy_id) LIKE 'channel:%'
                THEN substr((SELECT p.scope_kind FROM rotation_policy p WHERE p.id = rotation_runs.policy_id), 9)
                ELSE slot
            END
        WHERE server_id IS NULL
          AND EXISTS (SELECT 1 FROM rotation_policy p WHERE p.id = rotation_runs.policy_id
                      AND (p.scope_kind = 'server' OR p.scope_kind LIKE 'channel:%'))`); err != nil {
		return err
	}
	// Сначала закрываются дубли активных запусков: индекс пары (policy_id, server_id)
	// не создался бы, если до v7 у одной политики на сервере их накопилось несколько.
	if err := rotationActiveServerIndex(tx); err != nil {
		return err
	}
	_, err := tx.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS rotation_runs_active
        ON rotation_runs (policy_id, server_id)
        WHERE result IN ('queued', 'running', 'paused')`)
	return err
}

// rotationActiveServerIndex — один незавершённый запуск на сервер независимо от
// политики. Индекс rotation_runs_active знает только пару (policy_id, server_id),
// поэтому смена политики (канал → сервер) позволяла ужиться двум активным запускам и
// два одновременных Start проходили оба. Дубли, накопленные до этой гарантии,
// закрываются: остаётся самый ранний запуск (started_at, затем id), остальные
// становятся failed с причиной. Повторный запуск безопасен.
func rotationActiveServerIndex(q queryer) error {
	rows, err := q.Query(`SELECT id, server_id FROM rotation_runs
        WHERE result IN ('queued', 'running', 'paused') AND server_id IS NOT NULL
        ORDER BY server_id, started_at, id`)
	if err != nil {
		return err
	}
	kept := map[int64]bool{}
	var duplicates []int64
	for rows.Next() {
		var id, server int64
		if err := rows.Scan(&id, &server); err != nil {
			rows.Close()
			return err
		}
		if kept[server] {
			duplicates = append(duplicates, id)
			continue
		}
		kept[server] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range duplicates {
		if _, err := q.Exec(`UPDATE rotation_runs
            SET result = 'failed',
                finished_at = COALESCE(finished_at, started_at),
                error = COALESCE(NULLIF(error, ''), 'duplicate active run')
            WHERE id = ?`, id); err != nil {
			return err
		}
		// Структурный дубль мог оставить маркер цикла: без снятия сервер считался бы
		// занятым до ручного сброса.
		if _, err := q.Exec("UPDATE server_state SET cycle_id = NULL WHERE cycle_id = ?", cycleID(id)); err != nil {
			return err
		}
	}
	if len(duplicates) > 0 {
		logf("networks: закрыто дублей активных запусков ротации: %d", len(duplicates))
	}
	_, err = q.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS rotation_runs_active_server
        ON rotation_runs (server_id)
        WHERE server_id IS NOT NULL AND result IN ('queued', 'running', 'paused')`)
	return err
}

// migrateV8 — колонки v8: привязанная точка входа пира и целевой канал запуска ротации.
// Обе добавляются ADD COLUMN с умолчаниями, данные не переписываются; повторный запуск
// безопасен (колонка добавляется только если её нет).
func migrateV8(tx *sql.Tx) error {
	if !hasColumn(tx, "device_peers", "entrypoint_id") {
		if _, err := tx.Exec("ALTER TABLE device_peers ADD COLUMN entrypoint_id INTEGER"); err != nil {
			return err
		}
	}
	if !hasColumn(tx, "rotation_runs", "target_slot") {
		if _, err := tx.Exec("ALTER TABLE rotation_runs ADD COLUMN target_slot TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
	}
	return nil
}

// migrateV9 — колонки v9: внешняя цель у привязки релея и публичный/наблюдаемый адрес
// ноды. Старые строки получают NULL; повторный запуск безопасен. Таблицы nodes может ещё
// не быть (Sub в тестах/до newNodes) — тогда её колонки добавит newNodes при создании.
func migrateV10(tx *sql.Tx) error {
	if !hasColumn(tx, "rotation_policy", "relay_ids") {
		if _, err := tx.Exec("ALTER TABLE rotation_policy ADD COLUMN relay_ids TEXT NOT NULL DEFAULT '[]'"); err != nil {
			return err
		}
	}
	return nil
}

func migrateV9(tx *sql.Tx) error {
	if !hasColumn(tx, "relay_binds", "target_host") {
		if _, err := tx.Exec("ALTER TABLE relay_binds ADD COLUMN target_host TEXT"); err != nil {
			return err
		}
	}
	if !hasColumn(tx, "relay_binds", "target_port") {
		if _, err := tx.Exec("ALTER TABLE relay_binds ADD COLUMN target_port INTEGER"); err != nil {
			return err
		}
	}
	var n int
	if tx.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'nodes'").Scan(&n) == nil && n > 0 {
		if !hasColumn(tx, "nodes", "public_host") {
			if _, err := tx.Exec("ALTER TABLE nodes ADD COLUMN public_host TEXT"); err != nil {
				return err
			}
		}
		if !hasColumn(tx, "nodes", "observed_host") {
			if _, err := tx.Exec("ALTER TABLE nodes ADD COLUMN observed_host TEXT"); err != nil {
				return err
			}
		}
	}
	return nil
}

// seedServerState — активный канал серверов, у которых уже есть профиль: из profile.active_slot
// (если панель его писала) или awg1. Существующие строки не трогаем.
func seedServerState(q queryer) error {
	rows, err := q.Query("SELECT server_id, profile, updated_at FROM server_profiles")
	if err != nil {
		return err
	}
	type prof struct {
		id  int64
		raw string
		up  int64
	}
	var all []prof
	for rows.Next() {
		var p prof
		if rows.Scan(&p.id, &p.raw, &p.up) == nil {
			all = append(all, p)
		}
	}
	rows.Close()
	for _, p := range all {
		slot := slotDefault
		if v, err := jsjson.Decode([]byte(p.raw)); err == nil {
			if o, ok := v.(jsjson.Object); ok {
				if a, ok := o.Get2("active_slot").(string); ok && reSlot.MatchString(a) {
					slot = a
				}
			}
		}
		if _, err := q.Exec(`INSERT OR IGNORE INTO server_state (server_id, active_slot, cycle_id, updated_at)
            VALUES (?, ?, NULL, ?)`, p.id, slot, p.up); err != nil {
			return err
		}
	}
	return nil
}

// ── server_profiles: active_slot/slots[] ────────────────────────────────────

// storedProfileRaw — сохранённый профиль сервера как есть и время записи.
func (s *Sub) storedProfileRaw(q queryer, serverID int64) (string, int64, bool) {
	var raw string
	var up int64
	if q.QueryRow("SELECT profile, updated_at FROM server_profiles WHERE server_id = ?", serverID).Scan(&raw, &up) != nil {
		return "", 0, false
	}
	return raw, up, true
}

// profileSlotsQ — служебные поля профиля: активный канал и список каналов сервера.
func (s *Sub) profileSlotsQ(q queryer, serverID int64) (string, []string, bool) {
	raw, _, ok := s.storedProfileRaw(q, serverID)
	if !ok {
		return "", nil, false
	}
	v, err := jsjson.Decode([]byte(raw))
	if err != nil {
		return "", nil, true
	}
	o, ok := v.(jsjson.Object)
	if !ok {
		return "", nil, true
	}
	active, _ := o.Get2("active_slot").(string)
	var slots []string
	if list, ok := o.Get2("slots").([]any); ok {
		for _, x := range list {
			if s := slotNameOf(x); s != "" && !slices.Contains(slots, s) {
				slots = append(slots, s)
			}
		}
	}
	return active, slots, true
}

// slotNameOf — имя канала из элемента slots[]: строка или объект {name, kind, ...}.
// Профиль от ctrl хранит объекты, старые записи — строки; понимать нужно обе формы.
func slotNameOf(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case jsjson.Object:
		name, _ := x.Get2("name").(string)
		return name
	case map[string]any:
		name, _ := x["name"].(string)
		return name
	}
	return ""
}

// profileSlots — то же для чтения снаружи (без признака «профиль есть»).
func (s *Sub) profileSlots(serverID int64) (string, []string) {
	active, slots, _ := s.profileSlotsQ(s.a.db, serverID)
	return active, slots
}

// withSlots — профиль с обновлёнными active_slot/slots[]; остальные поля и их порядок целы.
func withSlots(o jsjson.Object, active string, slots []string) jsjson.Object {
	if active == "" {
		active = slotDefault
	}
	seen := []string{}
	add := func(v string) {
		if v != "" && !slices.Contains(seen, v) {
			seen = append(seen, v)
		}
	}
	add(active)
	for _, s := range slots {
		add(s)
	}
	// Объекты slots[] от ctrl несут kind/listen_port/subnet — сохраняем их, а не
	// заменяем именами: иначе после смены активного канала настройки теряются.
	existing := map[string]any{}
	if list, ok := o.Get2("slots").([]any); ok {
		for _, x := range list {
			name := slotNameOf(x)
			if name == "" {
				continue
			}
			if _, ok := existing[name]; !ok {
				existing[name] = x
			}
		}
	}
	vals := make([]any, len(seen))
	for i, s := range seen {
		if obj, ok := existing[s]; ok {
			vals[i] = obj
		} else {
			vals[i] = s
		}
	}
	out := jsjson.Object{}
	for _, kv := range o {
		if kv.Key == "active_slot" || kv.Key == "slots" {
			continue
		}
		out = append(out, kv)
	}
	return append(out, jsjson.KV{Key: "active_slot", Val: active}, jsjson.KV{Key: "slots", Val: vals})
}

// saveProfileSlotsQ — записать служебные поля в существующий профиль; профиля нет — нечего
// дополнять (когда awg-ctrl ответит, refreshProfile добавит поля сам).
func (s *Sub) saveProfileSlotsQ(q queryer, serverID int64, active string, slots []string) error {
	raw, _, ok := s.storedProfileRaw(q, serverID)
	if !ok {
		return nil
	}
	v, err := jsjson.Decode([]byte(raw))
	if err != nil {
		return nil // чужой/битый профиль не переписываем
	}
	o, ok := v.(jsjson.Object)
	if !ok {
		return nil
	}
	js := string(jsjson.MustMarshal(withSlots(o, active, slots)))
	_, err = q.Exec("UPDATE server_profiles SET profile = ?, updated_at = ? WHERE server_id = ?", js, now(), serverID)
	return err
}

// saveProfileSlots — то же вне транзакции.
func (s *Sub) saveProfileSlots(serverID int64, active string, slots []string) error {
	return s.saveProfileSlotsQ(s.a.db, serverID, active, slots)
}

// addProfileSlot — добавить имя канала в profile.slots[], сохранив объекты и порядок
// остальных элементов и active_slot. Нужен ротации: новый канал появляется в профиле,
// когда его ещё не видел awg-ctrl. Профиля нет — дополнять нечего; повторный вызов
// идемпотентен.
func (s *Sub) addProfileSlot(serverID int64, slot string) error {
	slot, err := normSlot(slot)
	if err != nil {
		return err
	}
	return s.a.tx(func(tx *sql.Tx) error {
		raw, _, ok := s.storedProfileRaw(tx, serverID)
		if !ok {
			return nil
		}
		v, err := jsjson.Decode([]byte(raw))
		if err != nil {
			return fmt.Errorf("профиль сервера #%d: %w", serverID, err)
		}
		o, ok := v.(jsjson.Object)
		if !ok {
			return fmt.Errorf("профиль сервера #%d: не объект", serverID)
		}
		active, _ := o.Get2("active_slot").(string)
		if active == "" {
			active = slotDefault
		}
		list := arr(o.Get2("slots"))
		found := false
		for _, x := range list {
			if slotNameOf(x) == slot {
				found = true
				break
			}
		}
		if !found {
			list = append(list, slot)
		}
		out := jsjson.Object{}
		seenSlots, seenActive := false, false
		for _, kv := range o {
			switch kv.Key {
			case "slots":
				out = append(out, jsjson.KV{Key: "slots", Val: list})
				seenSlots = true
			case "active_slot":
				out = append(out, jsjson.KV{Key: "active_slot", Val: active})
				seenActive = true
			default:
				out = append(out, kv)
			}
		}
		if !seenSlots {
			out = append(out, jsjson.KV{Key: "slots", Val: list})
		}
		if !seenActive {
			out = append(out, jsjson.KV{Key: "active_slot", Val: active})
		}
		_, err = tx.Exec("UPDATE server_profiles SET profile = ?, updated_at = ? WHERE server_id = ?",
			string(jsjson.MustMarshal(out)), now(), serverID)
		return err
	})
}

// ── server_state ────────────────────────────────────────────────────────────

type serverStateRow struct {
	ServerID   int64
	ActiveSlot string
	CycleID    sql.NullString
	UpdatedAt  int64
}

// serverState — состояние сервера; если строки ещё нет, активный канал берётся из профиля
// (awg1, когда и его нет). nil — сервер панели неизвестен вовсе.
func (s *Sub) serverState(serverID int64) *serverStateRow {
	st := &serverStateRow{}
	err := s.a.db.QueryRow("SELECT server_id, active_slot, cycle_id, updated_at FROM server_state WHERE server_id = ?", serverID).
		Scan(&st.ServerID, &st.ActiveSlot, &st.CycleID, &st.UpdatedAt)
	if err == nil {
		return st
	}
	active, _, found := s.profileSlotsQ(s.a.db, serverID)
	if !found {
		return nil
	}
	if active == "" {
		active = slotDefault
	}
	st.ActiveSlot = active
	return st
}

// activeSlotQ — активный канал сервера в той же транзакции/соединении: server_state, затем
// active_slot профиля, затем awg1. Нужен операциям, которые не адресуют конкретный канал.
func (s *Sub) activeSlotQ(q queryer, serverID int64) string {
	var slot string
	if err := q.QueryRow("SELECT active_slot FROM server_state WHERE server_id = ?", serverID).Scan(&slot); err == nil && slot != "" {
		return slot
	}
	if active, _, found := s.profileSlotsQ(q, serverID); found && active != "" {
		return active
	}
	return slotDefault
}

// activeSlot — activeSlotQ на основном соединении.
func (s *Sub) activeSlot(serverID int64) string { return s.activeSlotQ(s.a.db, serverID) }

// setActiveSlot — переключить активный канал сервера: server_state и (если профиль уже есть)
// его служебные поля. Прежний активный канал остаётся в slots[].
func (s *Sub) setActiveSlot(serverID int64, slot string) error {
	slot, err := normSlot(slot)
	if err != nil {
		return err
	}
	return s.a.tx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO server_state (server_id, active_slot, updated_at) VALUES (?, ?, ?)
            ON CONFLICT(server_id) DO UPDATE SET active_slot = excluded.active_slot, updated_at = excluded.updated_at`,
			serverID, slot, now()); err != nil {
			return err
		}
		active, slots, found := s.profileSlotsQ(tx, serverID)
		if !found {
			return nil
		}
		if active == "" {
			active = slotDefault
		}
		if !slices.Contains(slots, active) {
			slots = append(slots, active)
		}
		if !slices.Contains(slots, slot) {
			slots = append(slots, slot)
		}
		return s.saveProfileSlotsQ(tx, serverID, slot, slots)
	})
}

// ── device_peers ────────────────────────────────────────────────────────────

type devicePeerRow struct {
	DeviceID   int64
	ServerID   int64
	Slot       string
	State      string
	DrainUntil sql.NullInt64
	PeerPub    sql.NullString
	IP         sql.NullString
	PSK        sql.NullString
	PSKPending int64
}

const devicePeerCols = "device_id, server_id, slot, state, drain_until, peer_pub, ip, psk, psk_pending"

func scanDevicePeer(row interface{ Scan(...any) error }) *devicePeerRow {
	p := &devicePeerRow{}
	if row.Scan(&p.DeviceID, &p.ServerID, &p.Slot, &p.State, &p.DrainUntil, &p.PeerPub, &p.IP, &p.PSK, &p.PSKPending) != nil {
		return nil
	}
	return p
}

func validPeerState(state string) bool {
	return state == peerActive || state == peerDraining
}

// devicePeer — пир устройства на канале сервера.
func (s *Sub) devicePeer(deviceID, serverID int64, slot string) *devicePeerRow {
	slot, err := normSlot(slot)
	if err != nil {
		return nil
	}
	return scanDevicePeer(s.a.db.QueryRow("SELECT "+devicePeerCols+" FROM device_peers WHERE device_id = ? AND server_id = ? AND slot = ?",
		deviceID, serverID, slot))
}

// devicePeers — все каналы пары устройство/сервер, по имени канала.
func (s *Sub) devicePeers(deviceID, serverID int64) []*devicePeerRow {
	rows, err := s.a.db.Query("SELECT "+devicePeerCols+" FROM device_peers WHERE device_id = ? AND server_id = ? ORDER BY slot",
		deviceID, serverID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []*devicePeerRow
	for rows.Next() {
		if p := scanDevicePeer(rows); p != nil {
			out = append(out, p)
		}
	}
	return out
}

// upsertDevicePeer — записать пир канала целиком (идемпотентно). Пустые slot/state получают
// awg1/active; у активного пира drain_until всегда NULL.
func (s *Sub) upsertDevicePeer(p *devicePeerRow) error {
	slot, err := normSlot(p.Slot)
	if err != nil {
		return err
	}
	if p.State == "" {
		p.State = peerActive
	}
	if !validPeerState(p.State) {
		return fmt.Errorf("device_peers: состояние %q (нужно active|draining)", p.State)
	}
	if p.State == peerActive {
		p.DrainUntil = sql.NullInt64{}
	}
	p.Slot = slot
	// Новый пир наследует единственную published-точку входа канала; существующую строку
	// upsert не трогает (entrypoint_id меняет только setPeerEntrypoint).
	var ep sql.NullInt64
	var exists int
	if s.a.db.QueryRow("SELECT 1 FROM device_peers WHERE device_id = ? AND server_id = ? AND slot = ?",
		p.DeviceID, p.ServerID, p.Slot).Scan(&exists) != nil {
		ep = s.defaultEntrypointID(s.a.db, p.ServerID, p.Slot)
	}
	_, err = s.a.db.Exec(`INSERT INTO device_peers (device_id, server_id, slot, state, drain_until, peer_pub, ip, psk, psk_pending, entrypoint_id)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
        ON CONFLICT(device_id, server_id, slot) DO UPDATE SET
            state = excluded.state, drain_until = excluded.drain_until, peer_pub = excluded.peer_pub,
            ip = excluded.ip, psk = excluded.psk, psk_pending = excluded.psk_pending`,
		p.DeviceID, p.ServerID, p.Slot, p.State, p.DrainUntil, p.PeerPub, p.IP, p.PSK, p.PSKPending, ep)
	return err
}

// setPeerEntrypoint — привязать пир канала к точке входа (NULL — снять привязку). Точка
// должна существовать и относиться к тому же серверу и каналу; пир — уже быть. Обычный
// upsertDevicePeer привязку не трогает: смена PSK/пира её не сбрасывает.
func (s *Sub) setPeerEntrypoint(deviceID, serverID int64, slot string, entrypointID sql.NullInt64) error {
	slot, err := normSlot(slot)
	if err != nil {
		return err
	}
	if entrypointID.Valid {
		e := s.entrypoint(entrypointID.Int64)
		if e == nil {
			return fmt.Errorf("device_peers: нет точки входа #%d", entrypointID.Int64)
		}
		if e.ServerID != serverID || e.Slot != slot {
			return fmt.Errorf("device_peers: точка входа #%d относится к s%d/%s, а не s%d/%s",
				e.ID, e.ServerID, e.Slot, serverID, slot)
		}
	}
	res, err := s.a.db.Exec("UPDATE device_peers SET entrypoint_id = ? WHERE device_id = ? AND server_id = ? AND slot = ?",
		entrypointID, deviceID, serverID, slot)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("device_peers: нет пира d%d/s%d/%s", deviceID, serverID, slot)
	}
	return nil
}

// setDevicePeerState — состояние канала (active|draining) и срок дренажа; drainUntil = nil
// очищает срок. Пир должен существовать: молча создавать строку нельзя.
func (s *Sub) setDevicePeerState(deviceID, serverID int64, slot, state string, drainUntil *int64) error {
	slot, err := normSlot(slot)
	if err != nil {
		return err
	}
	if !validPeerState(state) {
		return fmt.Errorf("device_peers: состояние %q (нужно active|draining)", state)
	}
	var drain any
	if state == peerDraining && drainUntil != nil {
		drain = *drainUntil
	}
	res, err := s.a.db.Exec("UPDATE device_peers SET state = ?, drain_until = ? WHERE device_id = ? AND server_id = ? AND slot = ?",
		state, drain, deviceID, serverID, slot)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("device_peers: нет пира d%d/s%d/%s", deviceID, serverID, slot)
	}
	return nil
}

// deleteDevicePeer — убрать пир канала (идемпотентно: отсутствие не ошибка).
func (s *Sub) deleteDevicePeer(deviceID, serverID int64, slot string) error {
	slot, err := normSlot(slot)
	if err != nil {
		return err
	}
	_, err = s.a.db.Exec("DELETE FROM device_peers WHERE device_id = ? AND server_id = ? AND slot = ?", deviceID, serverID, slot)
	return err
}

// ── entrypoints ─────────────────────────────────────────────────────────────

type entrypointRow struct {
	ID              int64
	ServerID        int64
	Slot            string
	Kind            string
	Host            string
	Port            int64
	RelayID         sql.NullInt64
	Label           string
	Provider        string
	State           string
	PublishedAt     sql.NullInt64
	DrainUntil      sql.NullInt64
	LastOKAt        sql.NullInt64
	LastHandshakeAt sql.NullInt64
	Note            sql.NullString
}

const entrypointCols = "id, server_id, slot, kind, host, port, relay_id, label, provider, state, " +
	"published_at, drain_until, last_ok_at, last_handshake_at, note"

func scanEntrypoint(row interface{ Scan(...any) error }) *entrypointRow {
	e := &entrypointRow{}
	if row.Scan(&e.ID, &e.ServerID, &e.Slot, &e.Kind, &e.Host, &e.Port, &e.RelayID, &e.Label, &e.Provider, &e.State,
		&e.PublishedAt, &e.DrainUntil, &e.LastOKAt, &e.LastHandshakeAt, &e.Note) != nil {
		return nil
	}
	return e
}

func validEntrypointState(state string) bool {
	return state == entrypointPublished || state == entrypointDraining || state == entrypointRetired
}

// entrypoints — точки входа сервера (все каналы), в порядке добавления.
func (s *Sub) entrypoints(serverID int64) []*entrypointRow {
	rows, err := s.a.db.Query("SELECT "+entrypointCols+" FROM entrypoints WHERE server_id = ? ORDER BY id", serverID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []*entrypointRow
	for rows.Next() {
		if e := scanEntrypoint(rows); e != nil {
			out = append(out, e)
		}
	}
	return out
}

// entrypoint — точка входа по id.
func (s *Sub) entrypoint(id int64) *entrypointRow {
	return scanEntrypoint(s.a.db.QueryRow("SELECT "+entrypointCols+" FROM entrypoints WHERE id = ?", id))
}

// saveEntrypoint — создать (ID == 0) или обновить точку входа. Возвращает id в e.ID.
func (s *Sub) saveEntrypoint(e *entrypointRow) error {
	return s.saveEntrypointQ(s.a.db, e)
}

// saveEntrypointQ — то же на заданном соединении/транзакции.
func (s *Sub) saveEntrypointQ(q queryer, e *entrypointRow) error {
	slot, err := normSlot(e.Slot)
	if err != nil {
		return err
	}
	e.Slot = slot
	if e.Kind == "" || !lenOK(e.Kind, 1, 32) {
		return fmt.Errorf("entrypoints: вид точки входа не задан")
	}
	e.Host = strings.TrimSpace(e.Host)
	if e.Host == "" {
		return fmt.Errorf("entrypoints: адрес точки входа не задан")
	}
	if e.Port <= 0 || e.Port > 65535 {
		return fmt.Errorf("entrypoints: порт %d вне 1–65535", e.Port)
	}
	if e.State == "" {
		e.State = entrypointPublished
	}
	if !validEntrypointState(e.State) {
		return fmt.Errorf("entrypoints: состояние %q (нужно published|draining|retired)", e.State)
	}
	if e.State == entrypointPublished && !e.PublishedAt.Valid {
		e.PublishedAt = sql.NullInt64{Int64: now(), Valid: true}
	}
	if e.ID == 0 {
		res, err := q.Exec(`INSERT INTO entrypoints (server_id, slot, kind, host, port, relay_id, label, provider, state,
            published_at, drain_until, last_ok_at, last_handshake_at, note)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			e.ServerID, e.Slot, e.Kind, e.Host, e.Port, e.RelayID, e.Label, e.Provider, e.State,
			e.PublishedAt, e.DrainUntil, e.LastOKAt, e.LastHandshakeAt, e.Note)
		if err != nil {
			return err
		}
		e.ID, _ = res.LastInsertId()
		return nil
	}
	res, err := q.Exec(`UPDATE entrypoints SET server_id = ?, slot = ?, kind = ?, host = ?, port = ?, relay_id = ?,
        label = ?, provider = ?, state = ?, published_at = ?, drain_until = ?, last_ok_at = ?, last_handshake_at = ?, note = ?
        WHERE id = ?`,
		e.ServerID, e.Slot, e.Kind, e.Host, e.Port, e.RelayID, e.Label, e.Provider, e.State,
		e.PublishedAt, e.DrainUntil, e.LastOKAt, e.LastHandshakeAt, e.Note, e.ID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("entrypoints: нет точки входа #%d", e.ID)
	}
	return nil
}

// deleteEntrypoint — убрать точку входа (идемпотентно).
func (s *Sub) deleteEntrypoint(id int64) error {
	_, err := s.a.db.Exec("DELETE FROM entrypoints WHERE id = ?", id)
	return err
}

// setEntrypointState — сменить состояние; published у ранее не опубликованной ставит время.
func (s *Sub) setEntrypointState(id int64, state string) error {
	return s.setEntrypointStateQ(s.a.db, id, state)
}

func (s *Sub) setEntrypointStateQ(q queryer, id int64, state string) error {
	if !validEntrypointState(state) {
		return fmt.Errorf("entrypoints: состояние %q (нужно published|draining|retired)", state)
	}
	res, err := q.Exec(`UPDATE entrypoints SET state = ?,
        published_at = CASE WHEN ? = 'published' THEN COALESCE(published_at, ?) ELSE published_at END
        WHERE id = ?`, state, state, now(), id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("entrypoints: нет точки входа #%d", id)
	}
	return nil
}

// publishedEntrypointsQ — опубликованные точки входа сервера и канала (кроме excludeID).
func (s *Sub) publishedEntrypointsQ(q queryer, serverID int64, slot string, excludeID int64) []*entrypointRow {
	slot, err := normSlot(slot)
	if err != nil {
		return nil
	}
	rows, err := q.Query("SELECT "+entrypointCols+` FROM entrypoints
        WHERE server_id = ? AND slot = ? AND state = ? AND id <> ? ORDER BY id`,
		serverID, slot, entrypointPublished, excludeID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []*entrypointRow
	for rows.Next() {
		if e := scanEntrypoint(rows); e != nil {
			out = append(out, e)
		}
	}
	return out
}

// defaultEntrypointID — точка входа, которую наследует новый пир канала: published ровно
// одна. При нескольких legacy-строках привязку не ставим и предупреждаем в журнал.
func (s *Sub) defaultEntrypointID(q queryer, serverID int64, slot string) sql.NullInt64 {
	slot, err := normSlot(slot)
	if err != nil {
		return sql.NullInt64{}
	}
	rows, err := q.Query("SELECT id FROM entrypoints WHERE server_id = ? AND slot = ? AND state = ? ORDER BY id",
		serverID, slot, entrypointPublished)
	if err != nil {
		return sql.NullInt64{}
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	switch len(ids) {
	case 0:
		return sql.NullInt64{}
	case 1:
		return sql.NullInt64{Int64: ids[0], Valid: true}
	default:
		warnf("networks: у s%d/%s несколько published точек входа %v — новый пир остаётся без привязки", serverID, slot, ids)
		return sql.NullInt64{}
	}
}

// ── device_moves ────────────────────────────────────────────────────────────

type deviceMoveRow struct {
	ID          int64
	DeviceID    int64
	ServerID    int64
	FromSlot    sql.NullString
	ToSlot      string
	Reason      string
	State       string
	Attempts    int64
	LastError   sql.NullString
	CreatedAt   int64
	UpdatedAt   int64
	StartedAt   sql.NullInt64
	ConfirmedAt sql.NullInt64
}

// deviceMoveFilter — отбор переносов; нулевые поля не ограничивают.
type deviceMoveFilter struct {
	DeviceID int64
	ServerID int64
	State    string
	Limit    int
}

const deviceMoveCols = "id, device_id, server_id, from_slot, to_slot, reason, state, attempts, last_error, " +
	"created_at, updated_at, started_at, confirmed_at"

func scanDeviceMove(row interface{ Scan(...any) error }) *deviceMoveRow {
	m := &deviceMoveRow{}
	if row.Scan(&m.ID, &m.DeviceID, &m.ServerID, &m.FromSlot, &m.ToSlot, &m.Reason, &m.State, &m.Attempts,
		&m.LastError, &m.CreatedAt, &m.UpdatedAt, &m.StartedAt, &m.ConfirmedAt) != nil {
		return nil
	}
	return m
}

func validMoveState(state string) bool {
	switch state {
	case movePending, moveRunning, moveConfirmed, moveFailed, moveCancelled:
		return true
	}
	return false
}

// deviceMoves — переносы по фильтру, новые сверху.
func (s *Sub) deviceMoves(f deviceMoveFilter) []*deviceMoveRow {
	where := []string{"1 = 1"}
	args := []any{}
	if f.DeviceID != 0 {
		where = append(where, "device_id = ?")
		args = append(args, f.DeviceID)
	}
	if f.ServerID != 0 {
		where = append(where, "server_id = ?")
		args = append(args, f.ServerID)
	}
	if f.State != "" {
		where = append(where, "state = ?")
		args = append(args, f.State)
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}
	args = append(args, limit)
	rows, err := s.a.db.Query("SELECT "+deviceMoveCols+" FROM device_moves WHERE "+strings.Join(where, " AND ")+
		" ORDER BY created_at DESC, id DESC LIMIT ?", args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []*deviceMoveRow
	for rows.Next() {
		if m := scanDeviceMove(rows); m != nil {
			out = append(out, m)
		}
	}
	return out
}

// createDeviceMove — запланировать перенос. Пустой to_slot и состояние по умолчанию получают
// pending/…; время создания/обновления ставится здесь.
func (s *Sub) createDeviceMove(m *deviceMoveRow) error {
	if m.DeviceID == 0 {
		return fmt.Errorf("device_moves: не задано устройство")
	}
	to, err := normSlot(m.ToSlot)
	if err != nil || m.ToSlot == "" {
		return fmt.Errorf("device_moves: не задан целевой канал")
	}
	m.ToSlot = to
	if m.FromSlot.Valid {
		from, err := normSlot(m.FromSlot.String)
		if err != nil {
			return err
		}
		m.FromSlot = sql.NullString{String: from, Valid: true}
	}
	if m.State == "" {
		m.State = movePending
	}
	if !validMoveState(m.State) {
		return fmt.Errorf("device_moves: состояние %q", m.State)
	}
	if m.CreatedAt == 0 {
		m.CreatedAt = now()
	}
	m.UpdatedAt = m.CreatedAt
	res, err := s.a.db.Exec(`INSERT INTO device_moves (device_id, server_id, from_slot, to_slot, reason, state, attempts,
        last_error, created_at, updated_at, started_at, confirmed_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		m.DeviceID, m.ServerID, m.FromSlot, m.ToSlot, m.Reason, m.State, m.Attempts,
		m.LastError, m.CreatedAt, m.UpdatedAt, m.StartedAt, m.ConfirmedAt)
	if err != nil {
		return err
	}
	m.ID, _ = res.LastInsertId()
	return nil
}

// updateDeviceMove — сохранить ход переноса (state, attempts, ошибка, времена). Каналы и
// устройство не меняются: это идентичность записи. Переход состояния проверяет P3a state
// machine (см. moveTransitionAllowed).
func (s *Sub) updateDeviceMove(m *deviceMoveRow) error {
	if m.ID == 0 {
		return fmt.Errorf("device_moves: не задан id")
	}
	if !validMoveState(m.State) {
		return fmt.Errorf("device_moves: состояние %q", m.State)
	}
	var cur string
	if err := s.a.db.QueryRow("SELECT state FROM device_moves WHERE id = ?", m.ID).Scan(&cur); err != nil {
		return fmt.Errorf("device_moves: нет переноса #%d", m.ID)
	}
	if !moveTransitionAllowed(cur, m.State) {
		return fmt.Errorf("device_moves: переход %s → %s недопустим", cur, m.State)
	}
	m.UpdatedAt = now()
	res, err := s.a.db.Exec(`UPDATE device_moves SET state = ?, attempts = ?, last_error = ?, updated_at = ?,
        started_at = ?, confirmed_at = ? WHERE id = ?`,
		m.State, m.Attempts, m.LastError, m.UpdatedAt, m.StartedAt, m.ConfirmedAt, m.ID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("device_moves: нет переноса #%d", m.ID)
	}
	return nil
}

// ── maintenance_jobs ────────────────────────────────────────────────────────

type maintenanceJobRow struct {
	ID         int64
	Kind       string
	Scope      string
	State      string
	Total      int64
	Done       int64
	Failed     int64
	CreatedAt  int64
	FinishedAt sql.NullInt64
	Options    string
}

const maintenanceJobCols = "id, kind, scope, state, total, done, failed, created_at, finished_at, options"

func scanMaintenanceJob(row interface{ Scan(...any) error }) *maintenanceJobRow {
	j := &maintenanceJobRow{}
	if row.Scan(&j.ID, &j.Kind, &j.Scope, &j.State, &j.Total, &j.Done, &j.Failed, &j.CreatedAt, &j.FinishedAt, &j.Options) != nil {
		return nil
	}
	return j
}

func validJobState(state string) bool {
	switch state {
	case jobPending, jobRunning, jobDone, jobFailed, jobCancelled:
		return true
	}
	return false
}

func validJSONText(raw string) bool { return raw != "" && json.Valid([]byte(raw)) }

// maintenanceJob — задание по id.
func (s *Sub) maintenanceJob(id int64) *maintenanceJobRow {
	return scanMaintenanceJob(s.a.db.QueryRow("SELECT "+maintenanceJobCols+" FROM maintenance_jobs WHERE id = ?", id))
}

// createMaintenanceJob — новое задание; options — JSON (по умолчанию {}).
func (s *Sub) createMaintenanceJob(j *maintenanceJobRow) error {
	if j.Kind == "" || !lenOK(j.Kind, 1, 32) {
		return fmt.Errorf("maintenance_jobs: вид задания не задан")
	}
	if j.State == "" {
		j.State = jobPending
	}
	if !validJobState(j.State) {
		return fmt.Errorf("maintenance_jobs: состояние %q", j.State)
	}
	if j.Options == "" {
		j.Options = "{}"
	}
	if !validJSONText(j.Options) {
		return fmt.Errorf("maintenance_jobs: options не JSON")
	}
	if j.CreatedAt == 0 {
		j.CreatedAt = now()
	}
	res, err := s.a.db.Exec(`INSERT INTO maintenance_jobs (kind, scope, state, total, done, failed, created_at, finished_at, options)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		j.Kind, j.Scope, j.State, j.Total, j.Done, j.Failed, j.CreatedAt, j.FinishedAt, j.Options)
	if err != nil {
		return err
	}
	j.ID, _ = res.LastInsertId()
	return nil
}

// updateMaintenanceJob — прогресс и завершение задания.
func (s *Sub) updateMaintenanceJob(j *maintenanceJobRow) error {
	if j.ID == 0 {
		return fmt.Errorf("maintenance_jobs: не задан id")
	}
	if !validJobState(j.State) {
		return fmt.Errorf("maintenance_jobs: состояние %q", j.State)
	}
	if j.Options == "" {
		j.Options = "{}"
	}
	if !validJSONText(j.Options) {
		return fmt.Errorf("maintenance_jobs: options не JSON")
	}
	res, err := s.a.db.Exec(`UPDATE maintenance_jobs SET kind = ?, scope = ?, state = ?, total = ?, done = ?, failed = ?,
        finished_at = ?, options = ? WHERE id = ?`,
		j.Kind, j.Scope, j.State, j.Total, j.Done, j.Failed, j.FinishedAt, j.Options, j.ID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("maintenance_jobs: нет задания #%d", j.ID)
	}
	return nil
}

// ── rotation_policy / rotation_runs ─────────────────────────────────────────

type rotationPolicyRow struct {
	ID          int64
	ScopeKind   string
	ScopeID     int64
	Components  string
	RelayIDs    string
	IntervalMin int64
	IntervalMax int64
	Window      string
	CohortTotal int64
	CohortIndex int64
	Enabled     bool
	NextAt      sql.NullInt64
}

const rotationPolicyCols = "id, scope_kind, scope_id, components, relay_ids, interval_min, interval_max, window, " +
	"cohort_total, cohort_index, enabled, next_at"

func scanRotationPolicy(row interface{ Scan(...any) error }) *rotationPolicyRow {
	p := &rotationPolicyRow{}
	var enabled int64
	if row.Scan(&p.ID, &p.ScopeKind, &p.ScopeID, &p.Components, &p.RelayIDs, &p.IntervalMin, &p.IntervalMax, &p.Window,
		&p.CohortTotal, &p.CohortIndex, &enabled, &p.NextAt) != nil {
		return nil
	}
	p.Enabled = enabled != 0
	return p
}

// rotationPolicy — политика области (scope_kind + scope_id).
func (s *Sub) rotationPolicy(scopeKind string, scopeID int64) *rotationPolicyRow {
	return scanRotationPolicy(s.a.db.QueryRow("SELECT "+rotationPolicyCols+
		" FROM rotation_policy WHERE scope_kind = ? AND scope_id = ?", scopeKind, scopeID))
}

// saveRotationPolicy — создать или обновить политику области (уникальна пара scope).
func (s *Sub) saveRotationPolicy(p *rotationPolicyRow) error {
	if p.ScopeKind == "" || !lenOK(p.ScopeKind, 1, 32) {
		return fmt.Errorf("rotation_policy: область не задана")
	}
	if p.Components == "" {
		p.Components = "[]"
	}
	if !validJSONText(p.Components) {
		return fmt.Errorf("rotation_policy: components не JSON")
	}
	if p.RelayIDs == "" {
		p.RelayIDs = "[]"
	}
	if !validJSONText(p.RelayIDs) {
		return fmt.Errorf("rotation_policy: relay_ids не JSON")
	}
	if p.IntervalMin < 0 || p.IntervalMax < 0 || (p.IntervalMax > 0 && p.IntervalMin > p.IntervalMax) {
		return fmt.Errorf("rotation_policy: интервал %d–%d", p.IntervalMin, p.IntervalMax)
	}
	if p.CohortTotal == 0 {
		p.CohortTotal = 1
	}
	if p.CohortTotal < 0 || p.CohortIndex < 0 || p.CohortIndex >= p.CohortTotal {
		return fmt.Errorf("rotation_policy: когорта %d из %d", p.CohortIndex, p.CohortTotal)
	}
	enabled := int64(0)
	if p.Enabled {
		enabled = 1
	}
	if _, err := s.a.db.Exec(`INSERT INTO rotation_policy (scope_kind, scope_id, components, relay_ids, interval_min, interval_max,
        window, cohort_total, cohort_index, enabled, next_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
        ON CONFLICT(scope_kind, scope_id) DO UPDATE SET components = excluded.components, relay_ids = excluded.relay_ids,
            interval_min = excluded.interval_min, interval_max = excluded.interval_max, window = excluded.window,
            cohort_total = excluded.cohort_total, cohort_index = excluded.cohort_index,
            enabled = excluded.enabled, next_at = excluded.next_at`,
		p.ScopeKind, p.ScopeID, p.Components, p.RelayIDs, p.IntervalMin, p.IntervalMax, p.Window,
		p.CohortTotal, p.CohortIndex, enabled, p.NextAt); err != nil {
		return err
	}
	got := s.rotationPolicy(p.ScopeKind, p.ScopeID)
	if got == nil {
		return fmt.Errorf("rotation_policy: политика не сохранилась")
	}
	*p = *got
	return nil
}

type rotationRunRow struct {
	ID          int64
	PolicyID    int64
	ServerID    sql.NullInt64
	Slot        sql.NullString
	StartedAt   int64
	FinishedAt  sql.NullInt64
	Components  string
	CohortIndex int64
	Result      string
	Error       sql.NullString
}

const rotationRunCols = "id, policy_id, server_id, slot, started_at, finished_at, components, cohort_index, result, error"

func scanRotationRun(row interface{ Scan(...any) error }) *rotationRunRow {
	r := &rotationRunRow{}
	if row.Scan(&r.ID, &r.PolicyID, &r.ServerID, &r.Slot, &r.StartedAt, &r.FinishedAt, &r.Components,
		&r.CohortIndex, &r.Result, &r.Error) != nil {
		return nil
	}
	return r
}

// rotationRuns — проходы ротации политики, новые сверху; limit <= 0 — последние 50.
func (s *Sub) rotationRuns(policyID int64, limit int) []*rotationRunRow {
	if limit <= 0 {
		limit = 50
	}
	if limit > 1000 {
		limit = 1000
	}
	rows, err := s.a.db.Query("SELECT "+rotationRunCols+" FROM rotation_runs WHERE policy_id = ? ORDER BY started_at DESC, id DESC LIMIT ?",
		policyID, limit)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []*rotationRunRow
	for rows.Next() {
		if r := scanRotationRun(rows); r != nil {
			out = append(out, r)
		}
	}
	return out
}
