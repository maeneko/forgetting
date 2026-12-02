package ctrl

import (
	"database/sql"
	"fmt"
	"net/url"
	"strconv"
	"time"

	_ "modernc.org/sqlite"
)

// Схема users.db — та же, что у Node-версии: существующие базы открываются как есть.
// PRAGMA не задаём (журнал по умолчанию, без WAL); ждём блокировку 5 с, как better-sqlite3.

type userRow struct {
	Name       string `json:"name"`
	IP         string `json:"ip"`
	PubKey     string `json:"pub_key"`
	VpnKey     string `json:"vpn_key"`
	PskKey     string `json:"psk_key"`
	KeyGen     string `json:"key_gen"`
	VpnKeyPrev string `json:"vpn_key_prev"`

	// Лимиты обычных vpn://-пользователей (usage.go): NULL — без ограничения.
	ExpiresAt         *int64  `json:"expires_at"`
	TrafficLimitBytes *int64  `json:"traffic_limit_bytes"`
	UsedRx            int64   `json:"used_rx"`
	UsedTx            int64   `json:"used_tx"`
	UsedBytes         int64   `json:"used_bytes"`
	Blocked           bool    `json:"blocked"`
	BlockedAt         *int64  `json:"blocked_at"`
	BlockedReason     *string `json:"blocked_reason"`
}

type peerRow struct {
	PubKey    string
	IP        string
	PskKey    string
	Owner     string
	CreatedAt int64
	Slot      string
}

func openDB(path string) (*sql.DB, error) {
	dsn := "file:" + (&url.URL{Path: path}).EscapedPath() + "?_pragma=busy_timeout(5000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// Один соединение: SQLite всё равно пишет по одному, а так нет «database is locked» между
	// горутинами и Tx не конкурирует с запросами вне транзакции.
	db.SetMaxOpenConns(1)
	if err := initSchema(db); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func initSchema(db *sql.DB) error {
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS users (
            name    TEXT PRIMARY KEY,
            ip      TEXT NOT NULL UNIQUE,
            pub_key TEXT NOT NULL,
            vpn_key TEXT NOT NULL,
            psk_key TEXT NOT NULL DEFAULT ''
        )`,
		"CREATE UNIQUE INDEX IF NOT EXISTS idx_users_ip ON users (ip)",
	} {
		if _, err := db.Exec(q); err != nil {
			return err
		}
	}
	// ALTER TABLE идемпотентным не бывает — смотрим фактический список колонок.
	cols := map[string]bool{}
	rows, err := db.Query("PRAGMA table_info(users)")
	if err != nil {
		return err
	}
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		cols[name] = true
	}
	rows.Close()
	if !cols["key_gen"] {
		if _, err := db.Exec("ALTER TABLE users ADD COLUMN key_gen TEXT NOT NULL DEFAULT '2'"); err != nil {
			return err
		}
	}
	if !cols["vpn_key_prev"] {
		if _, err := db.Exec("ALTER TABLE users ADD COLUMN vpn_key_prev TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
	}
	// Лимиты и учёт трафика: существующие строки остаются «без ограничений» (NULL) с нулевым
	// расходом, поэтому старые базы открываются без миграции данных.
	for _, c := range []struct{ name, ddl string }{
		{"expires_at", "ALTER TABLE users ADD COLUMN expires_at INTEGER"},
		{"traffic_limit_bytes", "ALTER TABLE users ADD COLUMN traffic_limit_bytes INTEGER"},
		{"used_rx", "ALTER TABLE users ADD COLUMN used_rx INTEGER NOT NULL DEFAULT 0"},
		{"used_tx", "ALTER TABLE users ADD COLUMN used_tx INTEGER NOT NULL DEFAULT 0"},
		{"blocked_at", "ALTER TABLE users ADD COLUMN blocked_at INTEGER"},
		{"blocked_reason", "ALTER TABLE users ADD COLUMN blocked_reason TEXT"},
	} {
		if !cols[c.name] {
			if _, err := db.Exec(c.ddl); err != nil {
				return err
			}
		}
	}
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS config (
            key   TEXT PRIMARY KEY,
            value TEXT NOT NULL
        )`,
		// Каналы (слоты): awg1 — существующий vpn-канал, sen0/sen1 — дополнительные
		// sen-каналы со своими портами, подсетями и ключами. Идентичность канала — его имя
		// (= имя интерфейса), поэтому отдельного id нет.
		`CREATE TABLE IF NOT EXISTS slots (
            name          TEXT PRIMARY KEY,
            kind          TEXT NOT NULL,
            listen_port   INTEGER NOT NULL DEFAULT 0,
            subnet        TEXT NOT NULL,
            priv_key_file TEXT NOT NULL DEFAULT '',
            pub_key       TEXT NOT NULL DEFAULT '',
            state         TEXT NOT NULL DEFAULT 'down',
            created_at    INTEGER NOT NULL
        )`,
		// Пиры устройств sen://: приватного ключа здесь нет и быть не может.
		// slot — канал, на котором стоит пир; у старых баз колонка появляется ниже.
		// Ключ уникален в пределах канала: один и тот же pub_key может стоять на awg1
		// и на sen0 (это разные пиры разных интерфейсов).
		`CREATE TABLE IF NOT EXISTS peers (
            pub_key    TEXT NOT NULL,
            ip         TEXT NOT NULL UNIQUE,
            psk_key    TEXT NOT NULL,
            owner      TEXT NOT NULL DEFAULT '',
            created_at INTEGER NOT NULL,
            slot       TEXT NOT NULL DEFAULT 'awg1',
            PRIMARY KEY (slot, pub_key)
        )`,
		// Журнал VPN-подключений (connlog.go). name/owner/ip — на момент события: пользователя
		// могут удалить, а запись о нём остаётся. slot — канал события.
		`CREATE TABLE IF NOT EXISTS conn_log (
            id       INTEGER PRIMARY KEY AUTOINCREMENT,
            at       INTEGER NOT NULL,
            event    TEXT    NOT NULL,
            pub_key  TEXT    NOT NULL,
            name     TEXT    NOT NULL DEFAULT '',
            owner    TEXT    NOT NULL DEFAULT '',
            ip       TEXT    NOT NULL DEFAULT '',
            duration INTEGER,
            rx       INTEGER,
            tx       INTEGER,
            slot     TEXT    NOT NULL DEFAULT 'awg1'
        )`,
		"CREATE INDEX IF NOT EXISTS idx_conn_log_at ON conn_log (at)",
		"CREATE INDEX IF NOT EXISTS idx_conn_log_pub ON conn_log (pub_key, id)",
		`CREATE TABLE IF NOT EXISTS peer_seen (
            pub_key TEXT PRIMARY KEY,
            at      INTEGER NOT NULL
        )`,
	} {
		if _, err := db.Exec(q); err != nil {
			return err
		}
	}
	// Колонки, появившиеся в 0.6: peers.slot и conn_log.slot. ALTER идемпотентным не
	// бывает — смотрим фактический список колонок (тот же механизм, что у users выше).
	for _, c := range []struct{ table, name, ddl string }{
		{"peers", "slot", "ALTER TABLE peers ADD COLUMN slot TEXT NOT NULL DEFAULT 'awg1'"},
		{"conn_log", "slot", "ALTER TABLE conn_log ADD COLUMN slot TEXT NOT NULL DEFAULT 'awg1'"},
	} {
		has, err := tableHasColumn(db, c.table, c.name)
		if err != nil {
			return err
		}
		if !has {
			if _, err := db.Exec(c.ddl); err != nil {
				return err
			}
		}
	}
	// 0.6.x: pub_key стал уникальным в канале, а не глобально. Старую таблицу с
	// PRIMARY KEY (pub_key) пересобираем; на новой и пустой БД это no-op.
	if err := migratePeersCompositePK(db); err != nil {
		return err
	}
	for _, q := range []string{
		"CREATE INDEX IF NOT EXISTS idx_peers_slot_owner ON peers (slot, owner)",
		"CREATE INDEX IF NOT EXISTS idx_conn_log_slot ON conn_log (slot, id)",
		// Существующий awg1 бэкфиллится строкой: порт/подсеть/ключ уточнит New() из
		// awg1.conf и server_private.key. INSERT OR IGNORE — миграция идемпотентна.
		`INSERT OR IGNORE INTO slots (name, kind, listen_port, subnet, priv_key_file, pub_key, state, created_at)
         VALUES ('awg1', 'vpn', 0, '10.9', '', '', 'up', ` + strconv.FormatInt(time.Now().Unix(), 10) + `)`,
	} {
		if _, err := db.Exec(q); err != nil {
			return err
		}
	}
	return nil
}

// tablePKColumns — колонки первичного ключа в порядке PRAGMA table_info (pk > 0).
// Пустой срез — ключа нет (обычная строка таблицы или WITHOUT ROWID без PK).
func tablePKColumns(db *sql.DB, table string) ([]string, error) {
	rows, err := db.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	pk := map[int]string{}
	maxPk := 0
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull, pos int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pos); err != nil {
			return nil, err
		}
		if pos > 0 {
			pk[pos] = name
			if pos > maxPk {
				maxPk = pos
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]string, 0, maxPk)
	for i := 1; i <= maxPk; i++ {
		name, ok := pk[i]
		if !ok {
			return nil, fmt.Errorf("PRAGMA table_info(%s): дыра в первичном ключе на позиции %d", table, i)
		}
		out = append(out, name)
	}
	return out, nil
}

// migratePeersCompositePK переводит peers со старого PRIMARY KEY (pub_key) на
// PRIMARY KEY (slot, pub_key). SQLite не меняет первичный ключ через ALTER, поэтому
// таблица пересобирается: строки переносятся в исходном порядке rowid (порядок выдачи
// peersBySlot — ORDER BY created_at, rowid — сохраняется), ip остаётся UNIQUE.
// Функция идемпотентна: на уже новой таблице (PK из двух колонок) ничего не делает.
func migratePeersCompositePK(db *sql.DB) error {
	pk, err := tablePKColumns(db, "peers")
	if err != nil {
		return err
	}
	if len(pk) != 1 || pk[0] != "pub_key" {
		return nil
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		"DROP TABLE IF EXISTS peers_new",
		`CREATE TABLE peers_new (
            pub_key    TEXT NOT NULL,
            ip         TEXT NOT NULL UNIQUE,
            psk_key    TEXT NOT NULL,
            owner      TEXT NOT NULL DEFAULT '',
            created_at INTEGER NOT NULL,
            slot       TEXT NOT NULL DEFAULT 'awg1',
            PRIMARY KEY (slot, pub_key)
        )`,
		`INSERT INTO peers_new (pub_key, ip, psk_key, owner, created_at, slot)
            SELECT pub_key, ip, psk_key, owner, created_at, slot FROM peers ORDER BY rowid`,
		"DROP TABLE peers",
		"ALTER TABLE peers_new RENAME TO peers",
	} {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func tableHasColumn(db *sql.DB, table, column string) (bool, error) {
	rows, err := db.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			return false, err
		}
		if name == column {
			return true, nil
		}
	}
	return false, rows.Err()
}

type queryer interface {
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
	Exec(query string, args ...any) (sql.Result, error)
}

func (s *Server) getCfg(key, fallback string) string {
	var v string
	if err := s.db.QueryRow("SELECT value FROM config WHERE key = ?", key).Scan(&v); err != nil {
		return fallback
	}
	return v
}

func (s *Server) setCfg(key, value string) {
	if _, err := s.db.Exec("INSERT OR REPLACE INTO config (key, value) VALUES (?, ?)", key, value); err != nil {
		s.log.Error("setCfg failed", "key", key, "error", err)
	}
}

const userCols = "name, ip, pub_key, vpn_key, psk_key, key_gen, vpn_key_prev, " +
	"expires_at, traffic_limit_bytes, used_rx, used_tx, blocked_at, blocked_reason"

func scanUsers(rows *sql.Rows) ([]userRow, error) {
	defer rows.Close()
	out := []userRow{}
	for rows.Next() {
		var u userRow
		var expires, limit, blockedAt sql.NullInt64
		var blockedReason sql.NullString
		if err := rows.Scan(&u.Name, &u.IP, &u.PubKey, &u.VpnKey, &u.PskKey, &u.KeyGen, &u.VpnKeyPrev,
			&expires, &limit, &u.UsedRx, &u.UsedTx, &blockedAt, &blockedReason); err != nil {
			return nil, err
		}
		if expires.Valid {
			v := expires.Int64
			u.ExpiresAt = &v
		}
		if limit.Valid {
			v := limit.Int64
			u.TrafficLimitBytes = &v
		}
		if blockedAt.Valid {
			v := blockedAt.Int64
			u.BlockedAt = &v
		}
		if blockedReason.Valid {
			v := blockedReason.String
			u.BlockedReason = &v
		}
		u.Blocked = u.BlockedAt != nil
		u.UsedBytes = u.UsedRx + u.UsedTx
		out = append(out, u)
	}
	return out, rows.Err()
}

func (s *Server) usersAll() ([]userRow, error) {
	rows, err := s.db.Query("SELECT " + userCols + " FROM users")
	if err != nil {
		return nil, err
	}
	return scanUsers(rows)
}

func (s *Server) userGet(name string) (*userRow, error) {
	rows, err := s.db.Query("SELECT "+userCols+" FROM users WHERE name = ?", name)
	if err != nil {
		return nil, err
	}
	us, err := scanUsers(rows)
	if err != nil || len(us) == 0 {
		return nil, err
	}
	return &us[0], nil
}

func scanPeers(rows *sql.Rows) ([]peerRow, error) {
	defer rows.Close()
	out := []peerRow{}
	for rows.Next() {
		var p peerRow
		if err := rows.Scan(&p.PubKey, &p.IP, &p.PskKey, &p.Owner, &p.CreatedAt, &p.Slot); err != nil {
			return nil, err
		}
		if p.Slot == "" {
			p.Slot = slotAwg1
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

const peerCols = "pub_key, ip, psk_key, owner, created_at, slot"

// peersBySlot — пиры одного канала в порядке создания (как раньше peersAll).
func (s *Server) peersBySlot(slot string) ([]peerRow, error) {
	rows, err := s.db.Query("SELECT "+peerCols+" FROM peers WHERE slot = ? ORDER BY created_at, rowid", slot)
	if err != nil {
		return nil, err
	}
	return scanPeers(rows)
}

// peerGet — пир канала: pub_key уникален только внутри slot, поэтому ищем парой.
func (s *Server) peerGet(pub, slot string) (*peerRow, error) {
	rows, err := s.db.Query("SELECT "+peerCols+" FROM peers WHERE slot = ? AND pub_key = ?", s.ifaceFor(slot), pub)
	if err != nil {
		return nil, err
	}
	ps, err := scanPeers(rows)
	if err != nil || len(ps) == 0 {
		return nil, err
	}
	return &ps[0], nil
}

func (s *Server) userPubTaken(q queryer, pub string) (bool, error) {
	var n int
	if err := q.QueryRow("SELECT COUNT(*) AS n FROM users WHERE pub_key = ?", pub).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// nextIp: первый свободный адрес подсети канала. Для vpn-канала (awg1) занятые — users
// и пиры этого канала; для SEN — только пиры своего канала. Каналы не смешиваются, даже
// если их подсети разные: адрес одного канала не «резервирует» адрес в другом.
func (s *Server) nextIp(q queryer, slot, subnet string) (string, error) {
	var query string
	var args []any
	if slot == slotAwg1 {
		query = "SELECT ip FROM users UNION SELECT ip FROM peers WHERE slot = ?"
		args = []any{slot}
	} else {
		query = "SELECT ip FROM peers WHERE slot = ?"
		args = []any{slot}
	}
	rows, err := q.Query(query, args...)
	if err != nil {
		return "", err
	}
	used := map[string]bool{}
	for rows.Next() {
		var ip string
		if err := rows.Scan(&ip); err != nil {
			rows.Close()
			return "", err
		}
		used[ip] = true
	}
	rows.Close()
	for c := 0; c <= 255; c++ {
		for d := 2; d <= 254; d++ {
			ip := fmt.Sprintf("%s.%d.%d", subnet, c, d)
			if !used[ip] {
				return ip, nil
			}
		}
	}
	return "", fmt.Errorf("Подсеть заполнена")
}
