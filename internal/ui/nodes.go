package ui

// Несколько серверов под одной панелью (порт awg-ui/nodes.ts): core (эта панель) и ноды —
// VPN-серверы, которые сами открывают к core исходящее WSS-соединение (awg-control agent).
// Реестр нод лежит в ui.db, RPC к ноде идёт по этому соединению, а нода исполняет запрос на
// своём 127.0.0.1-awg-ctrl. awg-ctrl про ноды ничего не знает.
//
// server_id 0 — локальный awg-ctrl этой же машины; при LOCAL_NODE=off его нет, core работает
// как чистая панель. Номер 0 тогда может занять нода — сервер, с которого панель переехала
// (`awg-control migrate`): так у его пиров, ключей API и устройств не меняется id сервера.
// Протокол и формат join-строки — docs/node-protocol.md.

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"database/sql"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/maeneko/forgetting/internal/envfile"
	"github.com/maeneko/forgetting/internal/jsjson"
)

const (
	joinTTL     = 3600 // секунд жизни одноразового секрета
	authTimeout = 10 * time.Second
	healthEvery = 15 * time.Second
	pingEvery   = 20 * time.Second
	rpcTimeout  = 6 * time.Second   // UI не должен ждать мёртвую ноду 15 секунд
	rpcSlow     = 120 * time.Second // /awg/*: рестарт и upgrade идут долго
	hubMaxFrame = 4 * 1024 * 1024
	// Метрики для Prometheus на ноде: каждый ответ опрашивает все серверы — не чаще этого.
	metricsEvery = 5 * time.Second
	failWindow   = 15 * time.Minute
	failMaxHits  = 20
)

var (
	reNodeName = regexp.MustCompile(`^[^\r\n<>]+$`) // длину — lenOK: в JS {1,40} считает UTF-16
	reHost     = regexp.MustCompile(`^[A-Za-z0-9.:_-]{1,253}$`)
	reVersion  = regexp.MustCompile(`^[\w.+-]{1,32}$`)
)

// authMsg — сообщение, которое нода подписывает своим ключом. Дублируется в internal/agent.
func authMsg(nonce string, nodeID int64) []byte {
	return []byte("awg-node-v1\n" + nonce + "\n" + strconv.FormatInt(nodeID, 10))
}

type nodeRow struct {
	ID           int64
	Name         string
	Pub          sql.NullString
	JoinHash     []byte
	JoinExpires  sql.NullInt64
	CreatedAt    int64
	LastSeen     sql.NullInt64
	Version      sql.NullString
	Role         sql.NullString
	PublicHost   sql.NullString // подтверждённый оператором публичный адрес (релея)
	ObservedHost sql.NullString // последний IP, с которого подключался агент
}

const nodeCols = "id, name, pub, join_hash, join_expires, created_at, last_seen, version, role, public_host, observed_host"

func scanNode(row interface{ Scan(...any) error }) (*nodeRow, error) {
	n := &nodeRow{}
	if err := row.Scan(&n.ID, &n.Name, &n.Pub, &n.JoinHash, &n.JoinExpires, &n.CreatedAt, &n.LastSeen, &n.Version, &n.Role, &n.PublicHost, &n.ObservedHost); err != nil {
		return nil, err
	}
	return n, nil
}

// isRelay — запись это релей (awgrelay://), а не VPN-сервер: его нет в списке серверов,
// у него нет awg-ctrl, и запросы RPC к нему панель не отправляет. nil-запись (id нет в
// реестре — например, локальный сервер #0, у которого строки в nodes нет по устройству
// реестра) — не релей: вызывать безопасно, вызывающие полагаются на это.
func (r *nodeRow) isRelay() bool { return r != nil && r.Role.Valid && r.Role.String == "relay" }

// health — сводка /health сервера; ip — как пришло (`d.ip ?? ""`), gen — как пришло (nil,
// если поля нет). GenKnown отличает «нет поля» от явного поколения: подставлять 2.0 нельзя.
type health struct {
	Server   string
	IP       any
	Gen      any
	GenKnown bool
	Peers    any
	AwgUp    bool
	Module   any
	Tools    any
}

// genOutdated — поколение известно и ниже минимального, которым управляет панель.
func (h *health) genOutdated() bool {
	if h == nil || !h.GenKnown {
		return false
	}
	g, _ := h.Gen.(string)
	return g != "" && !genAtLeast(g, MinAwgGen)
}

func (h *health) json() any {
	if h == nil {
		return nil
	}
	return jsjson.Object{{Key: "server", Val: h.Server}, {Key: "ip", Val: h.IP}, {Key: "gen", Val: h.Gen},
		{Key: "gen_known", Val: h.GenKnown}, {Key: "gen_outdated", Val: h.genOutdated()}, {Key: "peers", Val: h.Peers},
		{Key: "awg_up", Val: h.AwgUp}, {Key: "module", Val: h.Module}, {Key: "tools", Val: h.Tools}}
}

type pending struct {
	ch    chan *CtrlResp
	timer *time.Timer
}

// pendingBatch — ожидание ответа на req_batch. Ответ приходит одним кадром, поэтому
// таймер и канал общие на весь пакет, а не на каждый запрос.
type pendingBatch struct {
	ch    chan []*CtrlResp
	timer *time.Timer
	n     int
}

type nodeConn struct {
	ws      *websocket.Conn
	mu      sync.Mutex // seq, pending, alive, reason
	seq     int64
	alive   bool
	pending map[int64]*pending
	batch   map[int64]*pendingBatch
	closed  bool
	// reason — первая причина закрытия: её пишет тот, кто закрывает (пинг, замена, shutdown),
	// иначе цикл чтения ставит «read error». reported — строка о закрытии уже записана.
	reason   string
	reported bool

	name        string // имя ноды на момент подключения — для журнала и без запроса в БД
	connectedAt time.Time
	lastPong    time.Time

	// Запрос метрик от ноды (Prometheus на ней): идёт ли сейчас и когда начат последний.
	metricsBusy bool
	metricsAt   time.Time

	// Возможности агента из auth (например «update») и ожидающие ответа на команду обновления.
	caps []string
	upd  map[int64]chan error
}

func (c *nodeConn) hasCap(name string) bool {
	for _, x := range c.caps {
		if x == name {
			return true
		}
	}
	return false
}

// fail — запомнить причину закрытия (первая важнее: её ставит инициатор).
func (c *nodeConn) fail(reason string) {
	c.mu.Lock()
	if c.reason == "" {
		c.reason = reason
	}
	c.mu.Unlock()
}

func (c *nodeConn) failure() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reason
}

// takeClose — true ровно один раз: кто первый, тот и пишет строку о закрытии.
func (c *nodeConn) takeClose() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.reported {
		return false
	}
	c.reported = true
	return true
}

// nodeState — что помнит панель о ноде между соединениями: время текущего подключения,
// когда оно оборвалось и почему. Живёт в памяти, как и conns: после перезапуска хаба
// last_error пуст, а last_seen берётся из nodes.last_seen.
type nodeState struct {
	connectedAt time.Time
	lastSeen    time.Time
	lastError   string
	// gen — поколение AmneziaWG, которое нода прислала в auth. Переживает отказ 4027 и
	// потерю health-кэша: иначе отклонённая нода выглядела бы «поколение неизвестно» и
	// панель снова пропускала бы к ней мутации. "" — агент поколение не присылал.
	gen string
	// routeError — почему последний пуш маршрутов релея не прошёл проверку петель/целей.
	routeError string
}

type deleteVeto struct {
	Error    string
	Forcible bool
}

type Nodes struct {
	a *App
	// port/tls/pin — настройки хаба; меняются из панели (SetHubPort) под hubCfgMu,
	// читаются обработчиками через hubSnapshot() под hubMu.
	port  int
	local bool
	tls   *tls.Config
	pin   []byte
	// hubCfgMu сериализует смену настроек хаба; hubMu — короткий доступ к port/tls/pin/hubStop.
	hubCfgMu  sync.Mutex
	hubMu     sync.Mutex
	startOnce sync.Once
	hubStop   chan struct{}

	mu     sync.Mutex
	conns  map[int64]*nodeConn
	health map[int64]*health
	state  map[int64]*nodeState
	// relaySend — подмена отправки кадра релею в тестах (nil — запись в websocket).
	relaySend func(id int64, udp, tcp string) error
	failHits  map[string]*rateEntry
	// noBatch — нода со старым агентом не понимает req_batch; запоминаем, чтобы
	// не ждать таймаут на каждом запросе. Сбрасывается при новом подключении.
	noBatch map[int64]bool

	closed    chan struct{}
	closeOnce sync.Once
	hubSrv    *http.Server // текущий слушатель (под mu) — Stop/SetHubPort закрывают его

	hmu            sync.Mutex
	onlineHandler  []func(id int)
	offlineHandler []func(id int, reason string)
	beforeDelete   []func(id int, force bool) *deleteVeto
	afterDelete    []func(id int)
}

var offline = &CtrlResp{502, errObj("Сервер недоступен")}

func newNodes(a *App) (*Nodes, error) {
	n := &Nodes{
		a: a, port: envNum("NODE_PORT"),
		local: strings.ToLower(envOr("LOCAL_NODE", "on")) != "off",
		conns: map[int64]*nodeConn{}, health: map[int64]*health{}, state: map[int64]*nodeState{},
		failHits: map[string]*rateEntry{}, noBatch: map[int64]bool{}, closed: make(chan struct{}),
	}
	// TLS: самоподписанный сертификат, pin которого зашит в join-строки. Имя в нём случайное:
	// одинаковое у всех серверов было бы сигнатурой для сканера (pin — по ключу, не по имени). Живёт столько же,
	// сколько core: пересоздать = переподключить все ноды.
	//
	// Новая идентичность создаётся только когда нет ОБОИХ файлов, и об этом громко пишется в
	// журнал: молчаливая замена ломает pin у всех нод, и они навсегда остаются «нет связи»
	// (TLS-рукопожатие рвётся до первого кадра, хаб при этом не пишет ничего).
	if n.port != 0 {
		keyF, crtF := n.hubTLSFiles()
		if err := n.loadHubTLS(keyF, crtF); err != nil {
			hubWarnf("nodes: идентичность хаба не загружена: %v — приём нод отключён, ноды останутся offline", err)
			n.tls, n.pin = nil, nil
		}
	}

	if _, err := a.db.Exec(`
        CREATE TABLE IF NOT EXISTS nodes (
            id           INTEGER PRIMARY KEY AUTOINCREMENT,
            name         TEXT    NOT NULL,
            pub          TEXT,
            join_hash    BLOB,
            join_expires INTEGER,
            created_at   INTEGER NOT NULL,
            last_seen    INTEGER
        );
    `); err != nil {
		return nil, err
	}
	// Версия Forgetting на ноде — из кадра auth (агенты до 0.3.4 её не присылают).
	if !hasColumn(a.db, "nodes", "version") {
		if _, err := a.db.Exec("ALTER TABLE nodes ADD COLUMN version TEXT"); err != nil {
			return nil, err
		}
	}
	// core_ack — адрес панели, который агент записал к себе (кадр core_ok): нода переживёт
	// выключение сервера, через который подключена сейчас.
	if !hasColumn(a.db, "nodes", "core_ack") {
		if _, err := a.db.Exec("ALTER TABLE nodes ADD COLUMN core_ack TEXT"); err != nil {
			return nil, err
		}
	}
	// preauth — нода хоть раз подключилась с подписью в заголовках (hub_preauth.go): пока такие
	// есть не все, хаб пускает и старых агентов без подписи.
	if !hasColumn(a.db, "nodes", "preauth") {
		if _, err := a.db.Exec("ALTER TABLE nodes ADD COLUMN preauth INTEGER NOT NULL DEFAULT 0"); err != nil {
			return nil, err
		}
	}
	// role — «vpn» (обычный сервер) или «relay» (релей awgrelay://, awg-ctrl у него отсутствует).
	if !hasColumn(a.db, "nodes", "role") {
		if _, err := a.db.Exec("ALTER TABLE nodes ADD COLUMN role TEXT NOT NULL DEFAULT 'vpn'"); err != nil {
			return nil, err
		}
	}
	// v9: публичный адрес релея (подтверждён оператором) и наблюдаемый IP агента.
	for _, col := range []string{"public_host", "observed_host"} {
		if !hasColumn(a.db, "nodes", col) {
			if _, err := a.db.Exec("ALTER TABLE nodes ADD COLUMN " + col + " TEXT"); err != nil {
				return nil, err
			}
		}
	}
	// Нода №0 и локальный сервер — один и тот же id: вместе их не бывает.
	if n.local && n.row(0) != nil {
		return nil, fmt.Errorf("nodes: в ui.db есть нода #0 (сервер, с которого переехала панель), а LOCAL_NODE=on — " +
			"у этой панели свой VPN не включают")
	}
	return n, nil
}

func exists(f string) bool {
	_, err := os.Stat(f)
	return err == nil
}

// журнал хаба: переменные, а не logf напрямую, — тесты проверяют текст сообщений.
var (
	hubLogf  = logf
	hubWarnf = warnf
)

// hubTLSFiles — пути ключа и сертификата идентичности хаба (env или каталог панели).
func (n *Nodes) hubTLSFiles() (string, string) {
	file := func(env, name string) string {
		if v := os.Getenv(env); v != "" {
			return v
		}
		return filepath.Join(n.a.baseDir, name)
	}
	return file("NODE_TLS_KEY_FILE", "node_tls.key"), file("NODE_TLS_CERT_FILE", "node_tls.crt")
}

// readHubTLS — идентичность хаба из node_tls.*. Ничего не перезаписывает: новые файлы
// создаются, только когда нет обоих. Один файл без второго — ошибка: достроить пару нельзя,
// не сломав pin у уже подключённых нод.
func (n *Nodes) readHubTLS(keyF, crtF string) (*tls.Config, []byte, error) {
	keyOK, crtOK := exists(keyF), exists(crtF)
	switch {
	case !keyOK && !crtOK:
		hubWarnf("nodes: сертификат хаба отсутствует — создаётся новая идентичность, все ноды нужно переприсоединить")
		cmd := exec.Command("openssl", "req", "-x509", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:prime256v1", "-nodes",
			"-keyout", keyF, "-out", crtF, "-days", "3650", "-subj", "/CN="+randomCN())
		if err := cmd.Run(); err != nil {
			return nil, nil, fmt.Errorf("openssl не создал %s: %w", crtF, err)
		}
		os.Chmod(keyF, 0o600)
		os.Chmod(crtF, 0o600)
		hubLogf("nodes: создан самоподписанный сертификат %s", crtF)
	case !keyOK || !crtOK:
		missing := crtF
		if !keyOK {
			missing = keyF
		}
		return nil, nil, fmt.Errorf("есть только один файл идентичности, нет %s (второй не пересоздаю: pin у нод сломается)", missing)
	}
	crt, err := os.ReadFile(crtF)
	if err != nil {
		return nil, nil, err
	}
	cert, err := tls.LoadX509KeyPair(crtF, keyF)
	if err != nil {
		return nil, nil, fmt.Errorf("пара %s / %s не читается: %w", crtF, keyF, err)
	}
	pin, err := spkiPin(crt)
	if err != nil {
		return nil, nil, err
	}
	return &tls.Config{Certificates: []tls.Certificate{cert}}, pin, nil
}

// loadHubTLS загружает идентичность в поля узла (вызывается до старта горутин).
func (n *Nodes) loadHubTLS(keyF, crtF string) error {
	cfg, pin, err := n.readHubTLS(keyF, crtF)
	if err != nil {
		return err
	}
	n.hubMu.Lock()
	n.tls, n.pin = cfg, pin
	n.hubMu.Unlock()
	return nil
}

// hubSnapshot — согласованный снимок настроек хаба для join-строк и проверок готовности.
func (n *Nodes) hubSnapshot() (int, *tls.Config, []byte) {
	n.hubMu.Lock()
	defer n.hubMu.Unlock()
	return n.port, n.tls, n.pin
}

func (n *Nodes) hubPort() int {
	port, _, _ := n.hubSnapshot()
	return port
}

// SetHubPort включает/выключает приём нод и меняет порт хаба без перезапуска панели.
// Настройка сохраняется в cli.env (NODE_PORT), TLS-идентичность при необходимости создаётся
// заново. Старые соединения закрываются — агенты переподключатся на новый адрес.
func (n *Nodes) SetHubPort(port int) error {
	n.hubCfgMu.Lock()
	defer n.hubCfgMu.Unlock()
	if port < 0 || port > 65535 {
		return fmt.Errorf("%w: порт — целое число от 1 до 65535", errHubPort)
	}
	if port > 0 {
		if p := envNum("PORT"); p == port {
			return fmt.Errorf("%w: порт %d уже занят панелью", errHubPort, port)
		}
		if p := envNum("SUB_PORT"); p == port {
			return fmt.Errorf("%w: порт %d уже занят подпиской", errHubPort, port)
		}
	}
	curPort, curTLS, curPin := n.hubSnapshot()
	tlsCfg, pin := curTLS, curPin
	if port > 0 && (tlsCfg == nil || len(pin) == 0) {
		keyF, crtF := n.hubTLSFiles()
		cfg, p, err := n.readHubTLS(keyF, crtF)
		if err != nil {
			return fmt.Errorf("идентичность хаба: %w", err)
		}
		tlsCfg, pin = cfg, p
	}
	// Порт меняется — заранее убеждаемся, что его можно занять, не трогая работающий хаб.
	if port > 0 && port != curPort {
		ln, err := listen(port)
		if err != nil {
			return fmt.Errorf("%w: порт %d недоступен: %v", errHubPort, port, err)
		}
		ln.Close()
	}
	if file := os.Getenv("CLI_ENV_FILE"); file != "" {
		val := ""
		if port > 0 {
			val = strconv.Itoa(port)
		}
		if err := envfile.Set(file, [][2]string{{"NODE_PORT", val}}); err != nil {
			return fmt.Errorf("запись NODE_PORT в cli.env: %w", err)
		}
	}
	n.hubMu.Lock()
	running := n.hubStop != nil
	n.hubMu.Unlock()
	if port == curPort && tlsCfg == curTLS && (port == 0 || running) {
		return nil
	}
	n.stopHubLocked("hub reconfigured")
	n.hubMu.Lock()
	n.port, n.tls, n.pin = port, tlsCfg, pin
	if port == 0 {
		n.tls, n.pin = nil, nil
	}
	n.hubMu.Unlock()
	if port > 0 && tlsCfg != nil {
		n.startHubLocked(port, tlsCfg)
	} else if port == 0 {
		hubLogf("nodes: hub выключен из панели")
	}
	return nil
}

func hasColumn(db queryer, table, col string) bool {
	rows, err := db.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return false
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	vals := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	for rows.Next() {
		rows.Scan(ptrs...)
		for i, c := range cols {
			if c == "name" && fmt.Sprint(vals[i]) == col {
				return true
			}
		}
	}
	return false
}

func (n *Nodes) row(id int64) *nodeRow {
	r, _ := scanNode(n.a.db.QueryRow("SELECT "+nodeCols+" FROM nodes WHERE id = ?", id))
	return r
}

func (n *Nodes) all() []*nodeRow {
	rows, err := n.a.db.Query("SELECT " + nodeCols + " FROM nodes ORDER BY id")
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []*nodeRow
	for rows.Next() {
		if r, err := scanNode(rows); err == nil {
			out = append(out, r)
		}
	}
	return out
}

// ── RPC к нодам ─────────────────────────────────────────────────────────────

func (n *Nodes) rpc(id int64, method, path string, body any) *CtrlResp {
	n.mu.Lock()
	c := n.conns[id]
	n.mu.Unlock()
	if c == nil {
		return offline
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return offline
	}
	c.seq++
	rid := c.seq
	p := &pending{ch: make(chan *CtrlResp, 1)}
	timeout := rpcTimeout
	if strings.HasPrefix(path, "/awg/") || strings.HasPrefix(path, "/api/mtproto/mtg") {
		timeout = rpcSlow
	}
	p.timer = time.AfterFunc(timeout, func() {
		c.mu.Lock()
		delete(c.pending, rid)
		c.mu.Unlock()
		p.ch <- &CtrlResp{504, errObj("Сервер не ответил")}
	})
	c.pending[rid] = p
	c.mu.Unlock()

	msg := jsjson.Object{{Key: "t", Val: "req"}, {Key: "id", Val: rid}, {Key: "method", Val: method}, {Key: "path", Val: path}}
	if body != nil {
		msg = append(msg, jsjson.KV{Key: "body", Val: body})
	}
	if b, err := jsjson.Marshal(msg); err == nil {
		go c.ws.Write(context.Background(), websocket.MessageText, b)
	}
	return <-p.ch
}

// offlineBatch — столько же ответов «сервер недоступен», сколько было запросов.
func offlineBatch(n int) []*CtrlResp {
	out := make([]*CtrlResp, n)
	for i := range out {
		out[i] = offline
	}
	return out
}

func batchTimeout(n int) []*CtrlResp {
	out := make([]*CtrlResp, n)
	for i := range out {
		out[i] = &CtrlResp{504, errObj("Сервер не ответил на пакет")}
	}
	return out
}

func allBatchTimeout(out []*CtrlResp) bool {
	if len(out) == 0 {
		return false
	}
	for _, r := range out {
		if r == nil || r.Status != 504 {
			return false
		}
	}
	return true
}

// rpcBatch — один WSS-кадр req_batch вместо N последовательных req. Панель получает
// массив ответов в порядке запросов; ошибка соединения превращается в offline для всех.
func (n *Nodes) rpcBatch(id int64, reqs []RPCRequest) []*CtrlResp {
	if len(reqs) == 0 {
		return nil
	}
	n.mu.Lock()
	c := n.conns[id]
	n.mu.Unlock()
	if c == nil {
		return offlineBatch(len(reqs))
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return offlineBatch(len(reqs))
	}
	c.seq++
	rid := c.seq
	if c.batch == nil {
		c.batch = map[int64]*pendingBatch{}
	}
	p := &pendingBatch{ch: make(chan []*CtrlResp, 1), n: len(reqs)}
	p.timer = time.AfterFunc(rpcTimeout, func() {
		c.mu.Lock()
		delete(c.batch, rid)
		c.mu.Unlock()
		// 504, а не 502: по нему Batch отличает «нода старая и не знает req_batch»
		// от «нода недоступна» и повторяет запросы по одному.
		p.ch <- batchTimeout(len(reqs))
	})
	c.batch[rid] = p
	c.mu.Unlock()

	items := make([]any, 0, len(reqs))
	for _, req := range reqs {
		item := jsjson.Object{{Key: "method", Val: req.Method}, {Key: "path", Val: req.Path}}
		if req.Body != nil {
			item = append(item, jsjson.KV{Key: "body", Val: req.Body})
		}
		items = append(items, item)
	}
	msg := jsjson.Object{{Key: "t", Val: "req_batch"}, {Key: "id", Val: rid}, {Key: "items", Val: items}}
	if b, err := jsjson.Marshal(msg); err == nil {
		go c.ws.Write(context.Background(), websocket.MessageText, b)
	}
	return <-p.ch
}

// Batch — пакет запросов к серверу. Локальный awg-ctrl вызываем параллельно, ноду —
// одним req_batch по WSS. Возвращает ровно len(reqs) ответов. У сервера на старом
// AmneziaWG мутации получают 409, GET (и /awg/upgrade) проходят как обычно.
func (n *Nodes) Batch(id int, reqs []RPCRequest) []*CtrlResp {
	if len(reqs) == 0 {
		return nil
	}
	if !n.genOutdated(int64(id)) {
		return n.batch(id, reqs)
	}
	out := make([]*CtrlResp, len(reqs))
	allowed := make([]RPCRequest, 0, len(reqs))
	at := make([]int, 0, len(reqs))
	for i, req := range reqs {
		if ctrlAllowed(req.Method, req.Path) {
			allowed = append(allowed, req)
			at = append(at, i)
		} else {
			out[i] = genOutdatedResp()
		}
	}
	if len(allowed) == 0 {
		return out
	}
	for j, r := range n.batch(id, allowed) {
		out[at[j]] = r
	}
	return out
}

func (n *Nodes) batch(id int, reqs []RPCRequest) []*CtrlResp {
	if id == 0 && n.local {
		out := make([]*CtrlResp, len(reqs))
		var wg sync.WaitGroup
		for i, req := range reqs {
			wg.Add(1)
			go func(i int, req RPCRequest) {
				defer wg.Done()
				r, err := n.a.ctrlLocal(req.Method, req.Path, req.Body)
				if err != nil {
					out[i] = &CtrlResp{502, errObj("awg-ctrl недоступен")}
					return
				}
				out[i] = r
			}(i, req)
		}
		wg.Wait()
		return out
	}
	n.mu.Lock()
	if n.noBatch == nil {
		n.noBatch = map[int64]bool{}
	}
	oldAgent := n.noBatch[int64(id)]
	n.mu.Unlock()
	if oldAgent {
		return n.rpcEach(int64(id), reqs)
	}
	out := n.rpcBatch(int64(id), reqs)
	if allBatchTimeout(out) {
		// Нода со старым агентом: req_batch она не знает и молчит. Повторяем
		// обычными req — обновление панели не должно ломать ещё не обновлённые ноды.
		n.mu.Lock()
		n.noBatch[int64(id)] = true
		n.mu.Unlock()
		return n.rpcEach(int64(id), reqs)
	}
	return out
}

func (n *Nodes) rpcEach(id int64, reqs []RPCRequest) []*CtrlResp {
	out := make([]*CtrlResp, len(reqs))
	for i, req := range reqs {
		out[i] = n.rpc(id, req.Method, req.Path, req.Body)
	}
	return out
}

// ctrlAllowed — что можно серверу на старом AmneziaWG: только чтение и обновление до 3.1.
func ctrlAllowed(method, path string) bool {
	if method == "GET" {
		return true
	}
	if method != "POST" {
		return false
	}
	if i := strings.IndexAny(path, "?#"); i >= 0 {
		path = path[:i]
	}
	return path == "/awg/upgrade"
}

// genOutdatedResp — ответ гейта панели серверу на AmneziaWG ниже 3.1.
func genOutdatedResp() *CtrlResp { return &CtrlResp{409, errObj(genOutdatedMsg)} }

// genOutdatedOf — поколение известно (health важнее авторизации) и ниже MinAwgGen.
func genOutdatedOf(h *health, st *nodeState) bool {
	if h != nil && h.GenKnown {
		return h.genOutdated()
	}
	return st != nil && st.gen != "" && !genAtLeast(st.gen, MinAwgGen)
}

// noteGen — запомнить поколение из кадра auth: в том числе у ноды, которую сейчас
// отклонят с 4027. Нода без gen состояние не затирает — её несовместимость ловит health.
func (n *Nodes) noteGen(id int64, gen string) {
	if gen == "" {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.setGenLocked(id, gen)
}

// setGenLocked — запись поколения в состояние под уже взятым n.mu.
func (n *Nodes) setGenLocked(id int64, gen string) {
	st := n.state[id]
	if st == nil {
		st = &nodeState{}
		n.state[id] = st
	}
	st.gen = gen
}

// genOutdated — поколение сервера известно и ниже MinAwgGen. false, пока health и auth
// ничего не сказали: окно до первого health не блокирует управление.
func (n *Nodes) genOutdated(id int64) bool {
	n.mu.Lock()
	h := n.health[id]
	st := n.state[id]
	n.mu.Unlock()
	return genOutdatedOf(h, st)
}

// GenOf — известное поколение сервера: health, иначе auth (ok=false — ещё не знаем).
func (n *Nodes) GenOf(id int) (string, bool) {
	n.mu.Lock()
	h := n.health[int64(id)]
	st := n.state[int64(id)]
	n.mu.Unlock()
	if h != nil && h.GenKnown {
		if g, _ := h.Gen.(string); g != "" {
			return g, true
		}
	}
	if st != nil && st.gen != "" {
		return st.gen, true
	}
	return "", false
}

// CtrlFor — контроллер нужного сервера: 0 — локальный awg-ctrl, остальное — нода по WSS.
// Релей — не сервер: awg-ctrl у него нет, «сервер» с таким id не существует. Сервер на
// AmneziaWG ниже 3.1 пропускает только GET и POST /awg/upgrade — остальное 409.
func (n *Nodes) CtrlFor(id int) Ctrl {
	ctrl := n.ctrlForRaw(id)
	if !n.genOutdated(int64(id)) {
		return ctrl
	}
	return func(m, p string, b any) (*CtrlResp, error) {
		if !ctrlAllowed(m, p) {
			return genOutdatedResp(), nil
		}
		return ctrl(m, p, b)
	}
}

func (n *Nodes) ctrlForRaw(id int) Ctrl {
	if id == 0 && n.local {
		return n.a.ctrlLocal
	}
	if row := n.row(int64(id)); row == nil || row.isRelay() {
		if id == 0 {
			return func(string, string, any) (*CtrlResp, error) {
				return &CtrlResp{404, errObj("Локальный сервер не настроен")}, nil
			}
		}
		return func(string, string, any) (*CtrlResp, error) {
			return &CtrlResp{404, errObj("Сервер не найден")}, nil
		}
	}
	return func(m, p string, b any) (*CtrlResp, error) { return n.rpc(int64(id), m, p, b), nil }
}

func (n *Nodes) Exists(id int) bool {
	if id == 0 && n.local {
		return true
	}
	return n.row(int64(id)) != nil
}

// IsOnline — есть ли сейчас связь (локальный считаем доступным всегда).
func (n *Nodes) IsOnline(id int) bool {
	if id == 0 && n.local {
		return true
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.conns[int64(id)] != nil
}

// IDs — все серверы реестра: локальный (если есть) и ноды. Релеи — не серверы: метрики и
// «все серверы» к ним ходить не должны (awg-ctrl у релея нет, RPC вернул бы 502).
func (n *Nodes) IDs() []int {
	var ids []int
	if n.local {
		ids = append(ids, 0)
	}
	for _, r := range n.all() {
		if !r.isRelay() {
			ids = append(ids, int(r.ID))
		}
	}
	return ids
}

// OnOnline — подписчики на «сервер снова на связи» (подписка догоняет пропущенное).
func (n *Nodes) OnOnline(cb func(id int)) {
	n.hmu.Lock()
	n.onlineHandler = append(n.onlineHandler, cb)
	n.hmu.Unlock()
}

// OnOffline — подписчики на «связь с сервером потеряна»; reason — та же строка, что ушла в
// журнал и в last_error (read error, ping timeout, …). Заменённое соединение сюда не попадает.
func (n *Nodes) OnOffline(cb func(id int, reason string)) {
	n.hmu.Lock()
	n.offlineHandler = append(n.offlineHandler, cb)
	n.hmu.Unlock()
}

// BeforeDelete — проверка перед удалением сервера: может запретить (forcible — запрет
// снимается подтверждением оператора). AfterDelete — уборка ссылок на уже удалённый сервер.
func (n *Nodes) BeforeDelete(cb func(id int, force bool) *deleteVeto) {
	n.hmu.Lock()
	n.beforeDelete = append(n.beforeDelete, cb)
	n.hmu.Unlock()
}

func (n *Nodes) AfterDelete(cb func(id int)) {
	n.hmu.Lock()
	n.afterDelete = append(n.afterDelete, cb)
	n.hmu.Unlock()
}

func (n *Nodes) fireOnline(id int) {
	n.hmu.Lock()
	hs := append([]func(int){}, n.onlineHandler...)
	n.hmu.Unlock()
	for _, cb := range hs {
		func() {
			defer func() { recover() }() // подписчик сам разберётся
			cb(id)
		}()
	}
}

func (n *Nodes) fireOffline(id int, reason string) {
	n.hmu.Lock()
	hs := append([]func(int, string){}, n.offlineHandler...)
	n.hmu.Unlock()
	for _, cb := range hs {
		func() {
			defer func() { recover() }() // подписчик сам разберётся
			cb(id, reason)
		}()
	}
}

// DefaultID — сервер по умолчанию: первый совместимый (не на старом AmneziaWG), локальный
// впереди; если совместимых нет — прежний порядок (локальный, иначе первая нода-сервер).
func (n *Nodes) DefaultID() int {
	var ids []int
	if n.local {
		ids = append(ids, 0)
	}
	for _, r := range n.all() {
		if !r.isRelay() {
			ids = append(ids, int(r.ID))
		}
	}
	for _, id := range ids {
		if !n.genOutdated(int64(id)) {
			return id
		}
	}
	if len(ids) > 0 {
		return ids[0]
	}
	return 0
}

// refreshHealth — сводка /health сервера в кэш. Релей — не сервер: у него нет awg-ctrl,
// RPC к нему панель не шлёт (а пингование хабом отслеживает живость без него).
func (n *Nodes) refreshHealth(id int64) {
	if row := n.row(id); row.isRelay() {
		return
	}
	var r *CtrlResp
	if id == 0 && n.local {
		r, _ = n.a.ctrlLocal("GET", "/health", nil)
	} else {
		r = n.rpc(id, "GET", "/health", nil)
	}
	var d any
	if r != nil {
		d = r.Data
	}
	// Пиры считаем по всем каналам сервера (awg1 + sen0/sen1): /health без slot
	// отдаёт только awg1, а /api/slots — peers каждого канала. Старый awg-ctrl
	// без /api/slots (404) — остаётся число из /health.
	peers := field(d, "awg", "peers")
	if peers == nil {
		peers = 0.0
	}
	if r != nil && ok2xx(r.Status) {
		if _, ok := field(d, "server").(string); ok {
			var rs *CtrlResp
			if id == 0 && n.local {
				rs, _ = n.a.ctrlLocal("GET", "/api/slots", nil)
			} else {
				rs = n.rpc(id, "GET", "/api/slots", nil)
			}
			if rs != nil && ok2xx(rs.Status) {
				if slots := arr(field(rs.Data, "slots")); len(slots) > 0 {
					total := 0.0
					for _, x := range slots {
						if o, ok := x.(jsjson.Object); ok {
							if v, ok := field(o, "peers").(float64); ok {
								total += v
							}
						}
					}
					peers = total
				}
			}
		}
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if server, ok := field(d, "server").(string); ok {
		or := func(v any, def any) any {
			if v == nil {
				return def
			}
			return v
		}
		n.health[id] = &health{
			Server: server, IP: or(field(d, "ip"), ""), Gen: field(d, "gen"), GenKnown: genKnownField(field(d, "gen")),
			Peers: peers,
			AwgUp: field(d, "awg", "status") == "ok", Module: or(field(d, "awg", "module"), ""), Tools: or(field(d, "awg", "tools"), ""),
		}
		// Поколение из /health тоже переживает потерю кэша: гейт не должен открыться,
		// когда health пропал, а нода осталась на 2.0.
		if g, ok := field(d, "gen").(string); ok && g != "" {
			n.setGenLocked(id, g)
		}
		if st := n.state[id]; st != nil {
			st.lastError = ""
		}
	} else {
		delete(n.health, id)
		// У локального сервера нет соединения хаба: «нет связи» объясняется только здесь.
		if id == 0 && n.local {
			st := n.state[id]
			if st == nil {
				st = &nodeState{}
				n.state[id] = st
			}
			st.lastError = "локальный awg-ctrl не отвечает"
		}
	}
}

// ── Хаб: приём соединений от нод ────────────────────────────────────────────

func (n *Nodes) failed(ip string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	t := nowFn()
	e := n.failHits[ip]
	if e == nil || e.resetAt.Before(t) {
		n.failHits[ip] = &rateEntry{1, t.Add(failWindow)}
	} else {
		e.count++
	}
}

func (n *Nodes) blocked(ip string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	e := n.failHits[ip]
	return e != nil && e.resetAt.After(nowFn()) && e.count >= failMaxHits
}

// dropConn — все ждущие запросы получают «недоступен»; из реестра соединений — только если
// там всё ещё это соединение. true — это соединение было текущим (нода стала offline).
func (n *Nodes) dropConn(id int64, c *nodeConn) bool {
	c.mu.Lock()
	c.closed = true
	ps := c.pending
	c.pending = map[int64]*pending{}
	bs := c.batch
	c.batch = map[int64]*pendingBatch{}
	us := c.upd
	c.upd = map[int64]chan error{}
	c.mu.Unlock()
	for _, p := range ps {
		if p.timer.Stop() {
			p.ch <- offline
		}
	}
	for _, p := range bs {
		if p.timer.Stop() {
			p.ch <- offlineBatch(p.n)
		}
	}
	for _, ch := range us {
		select {
		case ch <- fmt.Errorf("Сервер не в сети"):
		default:
		}
	}
	n.mu.Lock()
	current := n.conns[id] == c
	if current {
		delete(n.conns, id)
		delete(n.health, id)
	}
	n.mu.Unlock()
	return current
}

// noteError — запомнить причину «нет связи» для ноды, которая сейчас не подключена
// (отказ до WebSocket, устаревшая версия). У подключённой ноды last_error всегда пуст.
func (n *Nodes) noteError(id int64, reason string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.conns[id] != nil {
		return
	}
	st := n.state[id]
	if st == nil {
		st = &nodeState{}
		n.state[id] = st
	}
	st.lastError = reason
}

// closeConn — единственная точка закрытия: снять соединение, один раз записать строку в
// журнал, сохранить причину для GET /ui/nodes и позвать OnOffline (только если нода правда
// осталась без связи: заменённое соединение offline не делает).
func (n *Nodes) closeConn(id int64, c *nodeConn, reason string) {
	c.fail(reason)
	current := n.dropConn(id, c)
	if !c.takeClose() {
		return
	}
	reason = c.failure()
	if reason == "" {
		reason = "read error"
	}
	on := time.Duration(0)
	if !c.connectedAt.IsZero() {
		on = time.Since(c.connectedAt).Round(time.Second)
	}
	name := c.name
	if name == "" {
		if row := n.row(id); row != nil {
			name = row.Name
		}
	}
	hubLogf("nodes: «%s» (#%d) отключена: %s (на связи %s)", name, id, reason, on)
	if !current {
		return
	}
	n.mu.Lock()
	st := n.state[id]
	if st == nil {
		st = &nodeState{}
		n.state[id] = st
	}
	st.lastError, st.lastSeen = reason, time.Now()
	n.mu.Unlock()
	go n.fireOffline(int(id), reason)
}

// MinNodeVersion — самая старая версия ноды, с которой работает панель (в UI — MIN_NODE_VERSION).
const MinNodeVersion = "0.5.0"

// MinAwgGen — минимальное поколение AmneziaWG, которым управляет панель. Сервер на 2.0
// продолжает обслуживать VPN, но панель им не управляет — как нода ниже MinNodeVersion.
const MinAwgGen = "3.1"

// closeOutdated — код закрытия для ноды старше MinNodeVersion.
const closeOutdated = 4026

// closeOutdatedGen — код закрытия для ноды на AmneziaWG ниже MinAwgGen.
const closeOutdatedGen = 4027

// genOutdatedMsg — один текст для гейта панели и для отказа добавить сервер в мастер-ключ.
const genOutdatedMsg = "Сервер на AmneziaWG 2.0: поддерживается только 3.1 — обновите сервер"

// genKnown — поколение похоже на номер (2, 2.0, 3.1). "" и посторонние строки — неизвестно.
func genKnown(gen string) bool {
	if gen == "" {
		return false
	}
	_, err := strconv.Atoi(strings.SplitN(gen, ".", 2)[0])
	return err == nil
}

// genKnownField — /health прислал непустое поколение (даже если это не номер).
func genKnownField(v any) bool {
	s, ok := v.(string)
	return ok && s != ""
}

// genAtLeast — поколение не ниже min. Неизвестное не блокируем: до первого health панель
// ещё не знает поколения, а запирать сервер по догадке нельзя.
func genAtLeast(gen, min string) bool {
	if !genKnown(gen) {
		return true
	}
	return cmpVersion(gen, min) >= 0
}

// cmpVersion сравнивает версии вида 0.5.0 (хвост после «-» не учитывается): <0 — a старше b.
func cmpVersion(a, b string) int {
	// «Beta 0.5.0» → «0.5.0»: канал перед номером не сравниваем.
	if f := strings.Fields(a); len(f) > 0 {
		a = f[len(f)-1]
	}
	if f := strings.Fields(b); len(f) > 0 {
		b = f[len(f)-1]
	}
	pa, pb := strings.Split(strings.SplitN(a, "-", 2)[0], "."), strings.Split(strings.SplitN(b, "-", 2)[0], ".")
	for i := 0; i < max(len(pa), len(pb)); i++ {
		var x, y int
		if i < len(pa) {
			x, _ = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			y, _ = strconv.Atoi(pb[i])
		}
		if x != y {
			return x - y
		}
	}
	return 0
}

func closeWS(ws *websocket.Conn, code int, reason string) {
	go ws.Close(websocket.StatusCode(code), reason)
}

func (n *Nodes) serveWS(w http.ResponseWriter, r *http.Request) {
	ip, _, _ := net.SplitHostPort(r.RemoteAddr)
	// До апгрейда: без верной подписи ноды (или старого агента в переходном режиме) — 404, как
	// у пустого сервера; WebSocket и hello видит только своя нода (hub_preauth.go).
	if n.blocked(ip) {
		http.NotFound(w, r)
		return
	}
	pre, present := n.preauth(r)
	if present && pre == nil {
		n.failed(ip)
		// Нода с заголовками, но без верной подписи: ключ не тот, часы разошлись больше чем
		// на сутки, ссылка просрочена. Раньше это был молчаливый 404 — и нода вечно «нет связи».
		if id, err := strconv.ParseInt(r.Header.Get("X-Node-Id"), 10, 64); err == nil && id >= 0 {
			hubWarnf("nodes: нода #%d не принята до WebSocket (ключ, подпись или часы) — 404", id)
			if n.row(id) != nil {
				n.noteError(id, "preauth 404")
			}
		} else {
			hubWarnf("nodes: подключение с %s не принято до WebSocket (подпись без номера ноды) — 404", ip)
		}
		http.NotFound(w, r)
		return
	}
	if !present && !n.legacyOpen() {
		http.NotFound(w, r)
		return
	}
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true, CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		return
	}
	ws.SetReadLimit(hubMaxFrame)
	nb := make([]byte, 16)
	rand.Read(nb)
	nonce := b64url.EncodeToString(nb)

	var conn *nodeConn
	var nodeID int64
	authTimer := time.AfterFunc(authTimeout, func() { closeWS(ws, 4001, "auth_timeout") })
	defer authTimer.Stop()
	// deny — отказ до ready: соединения в реестре ещё нет, поэтому причина только в журнале.
	deny := func(why string) {
		n.failed(ip)
		hubWarnf("nodes: %s — соединение отклонено", why)
		closeWS(ws, 4003, "unauthorized")
	}

	authenticate := func(m jsjson.Object) {
		sig, sigOK := m.Get2("sig").(string)
		if m.Get2("t") != "auth" || !isInt(m.Get2("node_id")) || !sigOK {
			deny("кадр auth не разобран")
			return
		}
		id := int64(m.Get2("node_id").(float64))
		row := n.row(id)
		if row == nil || pre != nil && pre.ID != row.ID {
			deny(fmt.Sprintf("нода #%d не найдена или подпись заголовка от другой ноды", id))
			return
		}
		pubB64 := row.Pub.String
		joining := !row.Pub.Valid
		if joining {
			secret, _ := field(m, "join", "secret").(string)
			pub, pOK := field(m, "join", "pub").(string)
			if !pOK || !joinOK(row, secret) {
				n.noteError(row.ID, "auth failed: секрет привязки неверен или просрочен")
				deny(fmt.Sprintf("нода «%s» (#%d): секрет привязки неверен или просрочен", row.Name, row.ID))
				return
			}
			pubB64 = pub
		}
		key := fromB64url(pubB64)
		if len(key) != ed25519.PublicKeySize || !ed25519.Verify(key, authMsg(nonce, row.ID), fromB64url(sig)) {
			n.noteError(row.ID, "bad signature")
			deny(fmt.Sprintf("нода «%s» (#%d): подпись неверна (ключ pub или часы)", row.Name, row.ID))
			return
		}
		authTimer.Stop()
		if joining {
			n.a.db.Exec("UPDATE nodes SET pub = ?, join_hash = NULL, join_expires = NULL WHERE id = ?", pubB64, row.ID)
		}
		// Версия — только для показа в панели: не подписана, но и доверия не даёт.
		var version any
		if v, ok := m.Get2("version").(string); ok && reVersion.MatchString(v) {
			version = v
		}
		n.a.db.Exec("UPDATE nodes SET last_seen = ?, version = ?, observed_host = COALESCE(NULLIF(?, ''), observed_host) WHERE id = ?", now(), version, ip, row.ID)
		// Нода старше MinNodeVersion (или без версии — агент старше 0.3.4) с этой панелью не работает:
		// соединение не принимаем, для панели она «нет связи», пока её не обновят (агент переподключится сам).
		if v, _ := version.(string); v == "" || cmpVersion(v, MinNodeVersion) < 0 {
			hubLogf("nodes: «%s» (#%d) — версия %q, нужна не ниже %s: соединение отклонено", row.Name, row.ID, v, MinNodeVersion)
			n.noteError(row.ID, "outdated 4026: нужна версия "+MinNodeVersion)
			closeWS(ws, closeOutdated, "outdated "+MinNodeVersion)
			return
		}
		// Поколение AmneziaWG: старый агент его не присылает — принимаем, его несовместимость
		// поймают health и гейт панели. Присланное и ниже 3.1 — сразу отказ: панель таким не
		// управляет, но поколение запоминаем, иначе отклонённая нода выглядела бы неизвестной.
		gen, _ := m.Get2("gen").(string)
		n.noteGen(row.ID, gen)
		if gen != "" && !genAtLeast(gen, MinAwgGen) {
			hubLogf("nodes: «%s» (#%d) — AmneziaWG %s, нужен %s: соединение отклонено", row.Name, row.ID, gen, MinAwgGen)
			n.noteError(row.ID, "нужен AmneziaWG "+MinAwgGen)
			closeWS(ws, closeOutdatedGen, "outdated gen "+MinAwgGen)
			return
		}
		if pre != nil {
			n.a.db.Exec("UPDATE nodes SET preauth = 1 WHERE id = ?", row.ID)
		}

		var caps []string
		if list, ok := m.Get2("capabilities").([]any); ok {
			for _, v := range list {
				if s, ok := v.(string); ok && s != "" {
					caps = append(caps, s)
				}
			}
		}
		conn = &nodeConn{ws: ws, alive: true, pending: map[int64]*pending{}, batch: map[int64]*pendingBatch{}, upd: map[int64]chan error{}, caps: caps, name: row.Name, connectedAt: time.Now(), lastPong: time.Now()}
		nodeID = row.ID
		n.mu.Lock()
		old := n.conns[row.ID]
		n.conns[row.ID] = conn
		delete(n.noBatch, row.ID) // новое подключение могло принести агент с req_batch
		if st := n.state[row.ID]; st != nil {
			st.connectedAt, st.lastError = conn.connectedAt, ""
		} else {
			n.state[row.ID] = &nodeState{connectedAt: conn.connectedAt}
		}
		n.mu.Unlock()
		if old != nil {
			old.fail("replaced by new connection")
			n.closeConn(row.ID, old, "replaced by new connection")
			closeWS(old.ws, 4000, "replaced")
		}
		ready := jsjson.Object{{Key: "t", Val: "ready"}}
		if home := n.home(); home != "" {
			ready = append(ready, jsjson.KV{Key: "core", Val: home})
		}
		ws.Write(context.Background(), websocket.MessageText, jsjson.MustMarshal(ready))
		first := ""
		if joining {
			first = " (первое подключение)"
		}
		if pre == nil {
			first += " — без подписи до апгрейда: старый агент, обновите ноду, чтобы хаб скрылся от сканеров"
		}
		logf("nodes: «%s» (#%d) подключена%s", row.Name, row.ID, first)
		// Релей: строка awgrelay:// выдаётся без маршрутов — привязки пушим сразу после
		// ready (порядок в сокете сохраняется: агент сперва увидит ready, потом relay).
		if row.isRelay() {
			n.pushRelay(row.ID)
		}
		go n.refreshHealth(row.ID)
		go n.fireOnline(int(row.ID))
	}

	hello, _ := jsjson.Marshal(jsjson.Object{{Key: "t", Val: "hello"}, {Key: "nonce", Val: nonce}})
	ws.Write(r.Context(), websocket.MessageText, hello)

	ctx := context.Background()
	for {
		_, raw, err := ws.Read(ctx)
		if err != nil {
			break
		}
		if conn != nil {
			// Любой кадр (в том числе keepalive агента) — доказательство, что сокет жив.
			conn.mu.Lock()
			conn.alive, conn.lastPong = true, time.Now()
			conn.mu.Unlock()
		}
		v, err := jsjson.Decode(raw)
		if err != nil {
			closeWS(ws, 4002, "bad_frame")
			continue
		}
		m, _ := v.(jsjson.Object)
		if conn == nil {
			authenticate(m)
			continue
		}
		if m.Get2("t") == "ping" {
			// Keepalive агента: ответ нужен, чтобы он тоже видел полуоткрытый сокет.
			go conn.ws.Write(context.Background(), websocket.MessageText, jsjson.MustMarshal(jsjson.Object{{Key: "t", Val: "pong"}}))
			continue
		}
		if m.Get2("t") == "core_ok" {
			if home, ok := m.Get2("core").(string); ok && home == n.home() {
				n.a.db.Exec("UPDATE nodes SET core_ack = ? WHERE id = ?", home, nodeID)
			}
			continue
		}
		if m.Get2("t") == "metrics" && isInt(m.Get2("id")) {
			go n.nodeMetrics(conn, m.Get2("id"))
			continue
		}
		if m.Get2("t") == "update_res" && isInt(m.Get2("id")) {
			rid := int64(m.Get2("id").(float64))
			conn.mu.Lock()
			ch := conn.upd[rid]
			delete(conn.upd, rid)
			conn.mu.Unlock()
			if ch == nil {
				continue
			}
			var uerr error
			if ok, _ := m.Get2("ok").(bool); !ok {
				msg, _ := m.Get2("error").(string)
				if msg == "" {
					msg = "не удалось запустить обновление"
				}
				uerr = fmt.Errorf("%s", msg)
			}
			select {
			case ch <- uerr:
			default:
			}
			continue
		}
		if m.Get2("t") == "res" && isInt(m.Get2("id")) {
			rid := int64(m.Get2("id").(float64))
			conn.mu.Lock()
			p := conn.pending[rid]
			delete(conn.pending, rid)
			conn.mu.Unlock()
			if p == nil || !p.timer.Stop() {
				continue
			}
			st := jsToNumberAny(m.Get2("status"))
			status := 502
			if st == st && st != 0 {
				status = int(st)
			}
			p.ch <- &CtrlResp{status, m.Get2("data")}
		}
		if m.Get2("t") == "res_batch" && isInt(m.Get2("id")) {
			rid := int64(m.Get2("id").(float64))
			conn.mu.Lock()
			p := conn.batch[rid]
			delete(conn.batch, rid)
			conn.mu.Unlock()
			if p == nil || !p.timer.Stop() {
				continue
			}
			items, _ := m.Get2("items").([]any)
			out := offlineBatch(p.n)
			for i := 0; i < len(items) && i < len(out); i++ {
				item, _ := items[i].(jsjson.Object)
				if item == nil {
					continue
				}
				st := jsToNumberAny(item.Get2("status"))
				status := 502
				if st == st && st != 0 {
					status = int(st)
				}
				out[i] = &CtrlResp{status, item.Get2("data")}
			}
			p.ch <- out
		}
	}
	if conn != nil {
		reason := conn.failure()
		if reason == "" {
			reason = "read error"
		}
		n.closeConn(nodeID, conn, reason)
	}
}

// nodeMetrics — Prometheus на ноде скрейпит метрики панели через её агента: та же экспозиция,
// что /metrics ядра, со всеми серверами (docs/node-protocol.md, «Мониторинг на ноде»).
func (n *Nodes) nodeMetrics(c *nodeConn, id any) {
	c.mu.Lock()
	t := time.Now()
	busy := c.metricsBusy || t.Sub(c.metricsAt) < metricsEvery
	if !busy {
		c.metricsBusy, c.metricsAt = true, t
	}
	c.mu.Unlock()
	res := jsjson.Object{{Key: "t", Val: "metrics_res"}, {Key: "id", Val: id}}
	if busy {
		res = append(res, jsjson.KV{Key: "status", Val: 429}, jsjson.KV{Key: "text", Val: "слишком часто\n"})
	} else {
		text := n.a.metrics.render()
		c.mu.Lock()
		c.metricsBusy = false
		c.mu.Unlock()
		res = append(res, jsjson.KV{Key: "status", Val: 200}, jsjson.KV{Key: "text", Val: text})
	}
	c.ws.Write(context.Background(), websocket.MessageText, jsjson.MustMarshal(res))
}

// Start поднимает хаб (если настроен) и периодические ping/health. Фоновые циклы
// запускаются всегда: хаб можно включить позже из панели (SetHubPort).
func (n *Nodes) Start() {
	n.startOnce.Do(func() {
		if n.local {
			go n.refreshHealth(0)
			go n.fireOnline(0)
		}
		go n.keepalive()
		go n.healthLoop()

		n.hubCfgMu.Lock()
		defer n.hubCfgMu.Unlock()
		port, tlsCfg, pin := n.hubSnapshot()
		if port == 0 {
			hubLogf("nodes: hub выключен: NODE_PORT не задан")
			return
		}
		if tlsCfg == nil || len(pin) == 0 {
			hubWarnf("nodes: hub выключен: нет идентичности хаба (node_tls.*) — ноды будут offline до её восстановления")
			return
		}
		n.startHubLocked(port, tlsCfg)
	})
}

// startHubLocked запускает горутину слушателя; вызывается под hubCfgMu.
func (n *Nodes) startHubLocked(port int, tlsCfg *tls.Config) {
	select {
	case <-n.closed:
		return
	default:
	}
	stop := make(chan struct{})
	n.hubMu.Lock()
	n.hubStop = stop
	n.hubMu.Unlock()
	mux := http.NewServeMux()
	mux.HandleFunc("/node/v1", n.serveWS)
	go n.serveHub(mux, port, tlsCfg, stop)
}

// stopHubLocked останавливает текущий слушатель и закрывает соединения нод; вызывается под hubCfgMu.
func (n *Nodes) stopHubLocked(reason string) {
	n.hubMu.Lock()
	stop := n.hubStop
	n.hubStop = nil
	n.hubMu.Unlock()
	if stop != nil {
		close(stop)
	}
	n.mu.Lock()
	srv := n.hubSrv
	n.hubSrv = nil
	conns := map[int64]*nodeConn{}
	for id, c := range n.conns {
		conns[id] = c
	}
	n.mu.Unlock()
	if srv != nil {
		srv.Close()
	}
	for id, c := range conns {
		c.fail(reason)
		c.ws.CloseNow()
		n.closeConn(id, c, reason)
	}
}

// Stop — остановка хаба: слушатель больше не поднимается, соединения нод закрываются с
// причиной «hub shutdown» (панель показывает их offline, OnOffline получает причину).
func (n *Nodes) Stop() {
	n.hubCfgMu.Lock()
	defer n.hubCfgMu.Unlock()
	n.closeOnce.Do(func() { close(n.closed) })
	n.stopHubLocked("hub shutdown")
}

// serveHub держит хаб поднятым: занятый порт или разовый сбой TLS не выключают приём нод до
// перезапуска панели — повтор с паузой 1 → 2 → … → 30 с. Ошибка ServeTLS больше не теряется.
// Плановый stop (Stop/SetHubPort) завершает слушатель без ложного предупреждения.
func (n *Nodes) serveHub(h http.Handler, port int, tlsCfg *tls.Config, stop <-chan struct{}) {
	wait := time.Second
	for {
		select {
		case <-n.closed:
			return
		case <-stop:
			return
		default:
		}
		started := time.Now()
		ln, err := listen(port)
		if err == nil {
			srv := &http.Server{Addr: fmt.Sprintf(":%d", port), Handler: h, TLSConfig: tlsCfg, ReadHeaderTimeout: 15 * time.Second,
				ErrorLog: quietLog()}
			n.mu.Lock()
			n.hubSrv = srv
			n.mu.Unlock()
			select {
			case <-n.closed:
				srv.Close()
				ln.Close()
				return
			case <-stop:
				srv.Close()
				ln.Close()
				return
			default:
			}
			hubLogf("nodes: hub on :%d (wss)", port)
			err = srv.ServeTLS(ln, "", "")
			ln.Close()
			n.mu.Lock()
			if n.hubSrv == srv {
				n.hubSrv = nil
			}
			n.mu.Unlock()
			if time.Since(started) > 30*time.Second {
				wait = time.Second // хаб поработал — следующая пауза снова короткая
			}
		}
		select {
		case <-n.closed:
			return
		case <-stop:
			return
		default:
		}
		hubWarnf("nodes: хаб не слушает :%d: %v — повтор через %s", port, err, wait)
		select {
		case <-n.closed:
			return
		case <-stop:
			return
		case <-time.After(wait):
		}
		wait = min(wait*2, 30*time.Second)
	}
}

// keepalive — пинг нодам: полная тишина сокета дольше двух периодов — «ping timeout», а не
// вечное «онлайн». Любой кадр от агента (у него свой keepalive) тоже считается ответом.
func (n *Nodes) keepalive() {
	t := time.NewTicker(pingEvery)
	defer t.Stop()
	for {
		select {
		case <-n.closed:
			return
		case <-t.C:
		}
		n.mu.Lock()
		conns := map[int64]*nodeConn{}
		for id, c := range n.conns {
			conns[id] = c
		}
		n.mu.Unlock()
		for id, c := range conns {
			c.mu.Lock()
			alive := c.alive
			c.alive = false
			c.mu.Unlock()
			if !alive {
				c.fail("ping timeout")
				c.ws.CloseNow()
				n.closeConn(id, c, "ping timeout")
				continue
			}
			go func(c *nodeConn) {
				ctx, cancel := context.WithTimeout(context.Background(), pingEvery)
				defer cancel()
				if c.ws.Ping(ctx) == nil {
					c.mu.Lock()
					c.alive, c.lastPong = true, time.Now()
					c.mu.Unlock()
				}
			}(c)
		}
	}
}

// healthLoop — сводка /health в кэш: подключённые ноды и локальный awg-ctrl (у него нет
// соединения хаба, но /ui/nodes показывает его online по этой сводке).
func (n *Nodes) healthLoop() {
	t := time.NewTicker(healthEvery)
	defer t.Stop()
	for {
		select {
		case <-n.closed:
			return
		case <-t.C:
		}
		n.mu.Lock()
		var ids []int64
		for id := range n.conns {
			ids = append(ids, id)
		}
		n.mu.Unlock()
		if n.local {
			ids = append(ids, 0)
		}
		for _, id := range ids {
			go n.refreshHealth(id)
		}
	}
}

// ── Роуты панели (/ui/nodes, за JWT) ────────────────────────────────────────

func (n *Nodes) hubReady() bool {
	port, tlsCfg, pin := n.hubSnapshot()
	return port > 0 && tlsCfg != nil && len(pin) > 0
}

// home — публичный адрес хаба, который он сообщает нодам в ready (агент звонит туда первым).
// Из SUB_HOST: у панели один публичный адрес; не задан — нодам хватает адреса из join.
func (n *Nodes) home() string {
	host := strings.TrimSpace(os.Getenv("SUB_HOST"))
	port, tlsCfg, pin := n.hubSnapshot()
	if host == "" || port == 0 || tlsCfg == nil || len(pin) == 0 {
		return ""
	}
	return net.JoinHostPort(host, strconv.Itoa(port))
}

func (n *Nodes) joinString(host string, id int64, secret []byte) string {
	port, _, pin := n.hubSnapshot()
	b := jsjson.MustMarshal(jsjson.Object{{Key: "v", Val: 1}, {Key: "h", Val: host}, {Key: "p", Val: port},
		{Key: "pin", Val: b64url.EncodeToString(pin)}, {Key: "n", Val: id}, {Key: "s", Val: b64url.EncodeToString(secret)}})
	return "awgjoin://" + b64url.EncodeToString(b)
}

var rePortSuffix = regexp.MustCompile(`:\d+$`)

func (n *Nodes) hostOf(c *Ctx) string {
	if given, ok := c.Obj().Get2("host").(string); ok && reHost.MatchString(given) {
		return given
	}
	h := rePortSuffix.ReplaceAllString(c.R.Host, "")
	return strings.TrimSuffix(strings.TrimPrefix(h, "["), "]")
}

func nullStr(s sql.NullString) any {
	if s.Valid {
		return s.String
	}
	return nil
}

func orNil(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// List — серверы со всем, что известно без запросов (health — из кэша). Общий вид для GET / и метрик.
func (n *Nodes) List() []serverInfo {
	var out []serverInfo
	n.mu.Lock()
	hs := map[int64]*health{}
	for k, v := range n.health {
		hs[k] = v
	}
	online := map[int64]*nodeConn{}
	for k, c := range n.conns {
		online[k] = c
	}
	st := map[int64]nodeState{}
	for k, v := range n.state {
		st[k] = *v
	}
	n.mu.Unlock()
	if n.local {
		h := hs[0]
		name := "VPN"
		if h != nil {
			name = h.Server
		}
		si := serverInfo{ID: 0, Name: name, Local: true, Online: h != nil, Version: orNil(n.a.version), Health: h,
			GenOutdated: n.genOutdated(0), CanUpdate: selfUpdateAvailable()}
		if s := st[0]; s.lastError != "" {
			si.LastError = s.lastError
		}
		out = append(out, si)
	}
	for _, r := range n.all() {
		if r.isRelay() {
			continue // релеи идут списком /ui/relays, серверами они не являются
		}
		si := serverInfo{ID: int(r.ID), Name: r.Name, Online: online[r.ID] != nil, Pending: !r.Pub.Valid,
			LastSeen: nullInt(r.LastSeen), Version: nullStr(r.Version), Health: hs[r.ID],
			Outdated:    r.Pub.Valid && (!r.Version.Valid || cmpVersion(r.Version.String, MinNodeVersion) < 0),
			GenOutdated: n.genOutdated(r.ID)}
		if c := online[r.ID]; c != nil {
			si.ConnectedAt = c.connectedAt.Unix()
			si.CanUpdate = c.hasCap("update")
		}
		if s := st[r.ID]; s.lastError != "" && online[r.ID] == nil {
			si.LastError = s.lastError
		}
		out = append(out, si)
	}
	return out
}

// relayRows — записи-релеи (они идут отдельным списком: в «серверах» их нет).
func (n *Nodes) relayRows() []*nodeRow {
	var out []*nodeRow
	for _, r := range n.all() {
		if r.isRelay() {
			out = append(out, r)
		}
	}
	return out
}

// relayRouteError — причина, по которой последний пуш маршрутов релея не прошёл проверку.
func (n *Nodes) relayRouteError(id int64) string {
	n.mu.Lock()
	defer n.mu.Unlock()
	if st := n.state[id]; st != nil {
		return st.routeError
	}
	return ""
}

// RelayList — список релеев для GET /ui/relays (статус соединения агента — как у серверов).
// can_update — онлайн-агент релея умеет обновлять себя по WSS (та же capability "update").
func (n *Nodes) RelayList() []jsjson.Object {
	n.mu.Lock()
	online := map[int64]bool{}
	canUpdate := map[int64]bool{}
	routeErrs := map[int64]string{}
	for id, c := range n.conns {
		online[id] = true
		canUpdate[id] = c.hasCap("update")
	}
	for id, st := range n.state {
		if st != nil && st.routeError != "" {
			routeErrs[id] = st.routeError
		}
	}
	n.mu.Unlock()
	var out []jsjson.Object
	for _, r := range n.relayRows() {
		var routeErr any
		if msg := routeErrs[r.ID]; msg != "" {
			routeErr = msg
		}
		out = append(out, jsjson.Object{
			{Key: "id", Val: r.ID}, {Key: "name", Val: r.Name}, {Key: "online", Val: online[r.ID]},
			{Key: "pending", Val: !r.Pub.Valid}, {Key: "last_seen", Val: nullInt(r.LastSeen)},
			{Key: "version", Val: nullStr(r.Version)},
			{Key: "public_host", Val: nullStr(r.PublicHost)}, {Key: "observed_host", Val: nullStr(r.ObservedHost)},
			{Key: "route_error", Val: routeErr}, {Key: "can_update", Val: canUpdate[r.ID]},
		})
	}
	return out
}

type serverInfo struct {
	ID          int
	Name        string
	Local       bool
	Online      bool
	Pending     bool
	LastSeen    any
	ConnectedAt any // unix-время текущего подключения ноды; null — не на связи
	LastError   any // почему «нет связи» (последняя причина закрытия); null — причина неизвестна
	Version     any
	Health      *health
	Outdated    bool // старше MinNodeVersion: хаб её не подключает, пока не обновят
	GenOutdated bool // AmneziaWG ниже MinAwgGen: панель управляет только чтением и /awg/upgrade
	CanUpdate   bool // агент онлайн и умеет обновлять версию по WSS; у локального #0 — доступно обновление панели
}

func (s serverInfo) json() jsjson.Object {
	return jsjson.Object{{Key: "id", Val: s.ID}, {Key: "name", Val: s.Name}, {Key: "local", Val: s.Local}, {Key: "online", Val: s.Online},
		{Key: "pending", Val: s.Pending}, {Key: "last_seen", Val: s.LastSeen}, {Key: "connected_at", Val: s.ConnectedAt},
		{Key: "last_error", Val: s.LastError}, {Key: "version", Val: s.Version}, {Key: "health", Val: s.Health.json()},
		{Key: "outdated", Val: s.Outdated}, {Key: "gen_outdated", Val: s.GenOutdated}, {Key: "can_update", Val: s.CanUpdate}}
}

func (n *Nodes) idOf(c *Ctx) (int64, bool) {
	f := jsToNumber(c.Params["id"])
	return int64(f), f == float64(int64(f)) && (f >= 1 || f == 0 && !n.local)
}

func (n *Nodes) router() *Router {
	rt := newRouter()
	rt.Get("/", func(c *Ctx) bool {
		// health — из кэша: мёртвый локальный awg-ctrl не должен держать список (и его таймаут).
		// Кэш локального сервера обновляет healthLoop в Start.
		list := []any{}
		for _, s := range n.List() {
			list = append(list, s.json())
		}
		return c.JSON(200, jsjson.Object{{Key: "hub", Val: n.hubReady()}, {Key: "local", Val: n.local},
			{Key: "version", Val: orNil(n.a.version)}, {Key: "nodes", Val: list}})
	})
	rt.Post("/", func(c *Ctx) bool {
		if !n.hubReady() {
			return c.Error(503, "Приём нод не настроен (NODE_PORT / сертификат)")
		}
		name, ok := c.Obj().Get2("name").(string)
		if !ok || !reNodeName.MatchString(name) || !lenOK(name, 1, 40) {
			return c.Error(400, "Имя: до 40 символов, без переводов строк и <>")
		}
		host := n.hostOf(c)
		if !reHost.MatchString(host) {
			return c.Error(400, "Не удалось определить адрес core")
		}
		secret := make([]byte, 16)
		rand.Read(secret)
		h := sha256.Sum256(secret)
		res, err := n.a.db.Exec("INSERT INTO nodes (name, join_hash, join_expires, created_at) VALUES (?, ?, ?, ?)", name, h[:], now()+joinTTL, now())
		if err != nil {
			return c.Error(500, "Internal server error")
		}
		id, _ := res.LastInsertId()
		return c.JSON(201, jsjson.Object{{Key: "id", Val: id}, {Key: "name", Val: name}, {Key: "join", Val: n.joinString(host, id, secret)}, {Key: "expires_in", Val: joinTTL}})
	})
	// Новая join-строка для ноды, которая ещё не подключалась (истёк срок / потеряли).
	rt.Post("/:id/join", func(c *Ctx) bool {
		if !n.hubReady() {
			return c.Error(503, "Приём нод не настроен (NODE_PORT / сертификат)")
		}
		id, ok := n.idOf(c)
		var row *nodeRow
		if ok {
			row = n.row(id)
		}
		if row == nil {
			return c.Error(404, "Не найден")
		}
		if row.Pub.Valid {
			return c.Error(409, "Нода уже подключена")
		}
		host := n.hostOf(c)
		if !reHost.MatchString(host) {
			return c.Error(400, "Не удалось определить адрес core")
		}
		secret := make([]byte, 16)
		rand.Read(secret)
		h := sha256.Sum256(secret)
		n.a.db.Exec("UPDATE nodes SET join_hash = ?, join_expires = ? WHERE id = ? AND pub IS NULL", h[:], now()+joinTTL, id)
		return c.JSON(200, jsjson.Object{{Key: "id", Val: id}, {Key: "name", Val: row.Name}, {Key: "join", Val: n.joinString(host, id, secret)}, {Key: "expires_in", Val: joinTTL}})
	})
	// Обновление версии Forgetting на ноде по WSS: агент запускает установщик в отдельном
	// процессе и сразу отвечает, а после перезапуска сервисов переподключается с новой версией.
	rt.Post("/:id/update", func(c *Ctx) bool {
		id, ok := n.idOf(c)
		var row *nodeRow
		if ok {
			row = n.row(id)
		}
		if row == nil {
			return c.Error(404, "Не найден")
		}
		n.mu.Lock()
		conn := n.conns[id]
		n.mu.Unlock()
		offlineMsg, unsupportedMsg := "Сервер не в сети", "Агент этой ноды не поддерживает обновление по сети — обновите ноду вручную (install.sh → «Обновить»)"
		if row.isRelay() {
			offlineMsg, unsupportedMsg = "Релей не в сети", "Агент этого релея не поддерживает обновление по сети — обновите релей вручную (install.sh → «Обновить»)"
		}
		if conn == nil {
			return c.Error(409, offlineMsg)
		}
		if !conn.hasCap("update") {
			return c.Error(409, unsupportedMsg)
		}
		conn.mu.Lock()
		if conn.closed {
			conn.mu.Unlock()
			return c.Error(409, offlineMsg)
		}
		conn.seq++
		rid := conn.seq
		ch := make(chan error, 1)
		conn.upd[rid] = ch
		conn.mu.Unlock()
		msg := jsjson.MustMarshal(jsjson.Object{{Key: "t", Val: "update"}, {Key: "id", Val: rid}})
		if err := conn.ws.Write(context.Background(), websocket.MessageText, msg); err != nil {
			conn.mu.Lock()
			delete(conn.upd, rid)
			conn.mu.Unlock()
			return c.Error(502, "Не удалось отправить команду обновления")
		}
		select {
		case err := <-ch:
			if err != nil {
				return c.Error(409, err.Error())
			}
			return c.JSON(202, jsjson.Object{{Key: "ok", Val: true}, {Key: "updating", Val: true}})
		case <-time.After(5 * time.Second):
			conn.mu.Lock()
			delete(conn.upd, rid)
			conn.mu.Unlock()
			return c.Error(504, "Агент не ответил на команду обновления")
		}
	})
	rt.Patch("/:id", func(c *Ctx) bool {
		id, ok := n.idOf(c)
		if !ok || n.row(id) == nil {
			return c.Error(404, "Не найден")
		}
		name, ok := c.Obj().Get2("name").(string)
		if !ok || !reNodeName.MatchString(name) || !lenOK(name, 1, 40) {
			return c.Error(400, "Неверное имя")
		}
		n.a.db.Exec("UPDATE nodes SET name = ? WHERE id = ?", name, id)
		return c.JSON(200, jsjson.Object{{Key: "id", Val: id}, {Key: "name", Val: name}})
	})
	rt.Delete("/:id", func(c *Ctx) bool {
		id, ok := n.idOf(c)
		if !ok || n.row(id) == nil {
			return c.Error(404, "Не найден")
		}
		// Ключи API и мастер-ключи проверяют их владельцы (BeforeDelete).
		force := c.R.URL.Query().Get("force") == "1"
		n.hmu.Lock()
		before := append([]func(int, bool) *deleteVeto{}, n.beforeDelete...)
		after := append([]func(int){}, n.afterDelete...)
		n.hmu.Unlock()
		for _, cb := range before {
			veto := func() (v *deleteVeto) {
				defer func() {
					if recover() != nil {
						v = &deleteVeto{"Не удалось подготовить сервер к удалению", true}
					}
				}()
				return cb(int(id), force)
			}()
			if veto != nil {
				return c.JSON(409, jsjson.Object{{Key: "error", Val: veto.Error}, {Key: "can_force", Val: veto.Forcible && !force}})
			}
		}
		if n.row(id) == nil {
			return c.Error(404, "Не найден")
		}
		// Удаление — не потеря связи: снимаем соединение с реестра до закрытия, чтобы
		// OnOffline не сработал для сервера, которого больше нет.
		n.mu.Lock()
		conn := n.conns[id]
		delete(n.conns, id)
		n.mu.Unlock()
		if conn != nil {
			conn.fail("removed")
			n.closeConn(id, conn, "removed")
			closeWS(conn.ws, 4004, "removed")
		}
		n.a.db.Exec("DELETE FROM nodes WHERE id = ?", id)
		n.mu.Lock()
		delete(n.health, id)
		delete(n.state, id)
		n.mu.Unlock()
		// Хвосты подписки для этого сервера больше некому доделать.
		for _, t := range []string{"peer_tombstones", "server_profiles"} {
			n.a.db.Exec("DELETE FROM "+t+" WHERE server_id = ?", id)
		}
		for _, cb := range after {
			func() {
				defer func() {
					if p := recover(); p != nil {
						warnf("nodes: уборка после удаления #%d: %v", id, p)
					}
				}()
				cb(int(id))
			}()
		}
		return c.JSON(200, jsjson.Object{{Key: "success", Val: true}, {Key: "id", Val: id}})
	})
	return rt
}

// randomCN — имя для самоподписанного сертификата: похожее на обычный хост и своё у каждого
// сервера.
func randomCN() string {
	const abc = "abcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, 10)
	rand.Read(b)
	for i := range b {
		b[i] = abc[int(b[i])%len(abc)]
	}
	return string(b) + ".net"
}
