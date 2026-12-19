// Релей (роль «релей», схема awgrelay://): записи в реестре nodes с ролью relay; сама
// пересылка стоит на отдельной машине (awg-control relay, cli.env: RELAY_UDP/RELAY_TCP).
// Панель собирает маршруты из «привязок» релея к серверам — UDP на VPN-порт ноды и TCP на
// хаб нод/подписку/панель — и выдаёт их в awgrelay://-строке для install.sh/`awg-ctrl join`.
// Формат строки — docs/node-protocol.md, «Релей».
package ui

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"

	"github.com/coder/websocket"
	"github.com/maeneko/forgetting/internal/jsjson"
)

// errEntrypointConflict — published-точка входа уже есть, нужно confirm_replace/retire.
var errEntrypointConflict = errors.New("entrypoint conflict")

// relayBind — одна пересылка релея: вид (vpn/hub/sub/ui), порт слушателя и цель.
// Для vpn цель может быть явной (TargetHost/TargetPort) — внешний UDP-форвардер
// (например Amnezia Cascade); без неё цель берётся из профиля сервера.
type relayBind struct {
	Kind       string
	ServerID   sql.NullInt64 // для vpn — сервер, чей VPN-порт; может быть NULL у внешней цели
	Listen     int
	Slot       string // канал сервера (vpn); пусто — awg1
	TargetHost sql.NullString
	TargetPort sql.NullInt64
}

// Таблица привязок: маршруты релея отдельно от rows — их много меняют каскадом,
// а порядок важен (он же порядок в awgrelay://). slot — канал сервера: у сервера с 0.6 их
// несколько, старые строки живут на awg1.
const relayBindsSchema = `
CREATE TABLE IF NOT EXISTS relay_binds (
    relay_id    INTEGER NOT NULL,
    idx         INTEGER NOT NULL,
    kind        TEXT    NOT NULL,
    server_id   INTEGER,
    listen      INTEGER NOT NULL,
    slot        TEXT    NOT NULL DEFAULT 'awg1',
    target_host TEXT,
    target_port INTEGER,
    PRIMARY KEY (relay_id, idx)
);
`

// normHost — хост без квадратных скобок IPv6; IP приводится к канонической записи.
func normHost(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '[' && s[len(s)-1] == ']' {
		s = s[1 : len(s)-1]
	}
	if ip := net.ParseIP(s); ip != nil {
		return ip.String()
	}
	return s
}

// sameHost — сравнение хостов после нормализации, без учёта регистра.
func sameHost(a, b string) bool {
	a, b = normHost(a), normHost(b)
	return a != "" && b != "" && strings.EqualFold(a, b)
}

// bindsOf — сохранённые пересылки релея, в порядке добавления.
func (n *Nodes) bindsOf(relayID int64) []relayBind {
	return n.bindsOfQ(n.a.db, relayID)
}

// bindsOfQ — то же на заданном соединении/транзакции.
func (n *Nodes) bindsOfQ(q queryer, relayID int64) []relayBind {
	rows, err := q.Query(`SELECT kind, server_id, listen, slot, target_host, target_port FROM relay_binds WHERE relay_id = ? ORDER BY idx`, relayID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []relayBind
	for rows.Next() {
		b := relayBind{}
		if err := rows.Scan(&b.Kind, &b.ServerID, &b.Listen, &b.Slot, &b.TargetHost, &b.TargetPort); err == nil {
			out = append(out, b)
		}
	}
	return out
}

// setBinds — заменить все пересылки релея одним списком.
func (n *Nodes) setBinds(relayID int64, binds []relayBind) error {
	return n.setBindsQ(n.a.db, relayID, binds)
}

func (n *Nodes) setBindsQ(q queryer, relayID int64, binds []relayBind) error {
	if _, err := q.Exec("DELETE FROM relay_binds WHERE relay_id = ?", relayID); err != nil {
		return err
	}
	for i, b := range binds {
		slot := b.Slot
		if slot == "" {
			slot = slotDefault
		}
		if _, err := q.Exec(`INSERT INTO relay_binds (relay_id, idx, kind, server_id, listen, slot, target_host, target_port) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			relayID, i, b.Kind, b.ServerID, b.Listen, slot, b.TargetHost, b.TargetPort); err != nil {
			return err
		}
	}
	return nil
}

// targetOf — цель пересылки: для vpn с явной целью — target_host/target_port; иначе для
// vpn — endpoint сервера из профиля подписки (ui.db); для kind самой панели — SUB_HOST и
// соответствующий порт ядра. Возвращает хост и порт.
func (n *Nodes) targetOf(b relayBind) (string, int, error) {
	if b.TargetHost.Valid || b.TargetPort.Valid {
		if b.Kind != "vpn" {
			return "", 0, fmt.Errorf("внешняя цель допустима только для привязки vpn")
		}
		if !b.TargetHost.Valid || !b.TargetPort.Valid {
			return "", 0, fmt.Errorf("target_host и target_port задаются парой")
		}
		host := normHost(b.TargetHost.String)
		port := int(b.TargetPort.Int64)
		if host == "" || port < 1 || port > 65535 {
			return "", 0, fmt.Errorf("неверная внешняя цель привязки")
		}
		return host, port, nil
	}
	if b.Kind != "vpn" {
		host := strings.TrimSpace(os.Getenv("SUB_HOST"))
		if host == "" {
			return "", 0, fmt.Errorf("SUB_HOST не задан — наружный адрес ядра неизвестен")
		}
		port := 0
		switch b.Kind {
		case "hub":
			if !n.hubReady() {
				return "", 0, fmt.Errorf("приём нод не настроен (NODE_PORT / сертификат)")
			}
			port = n.hubPort()
		case "sub":
			if port = envNum("SUB_PORT"); port == 0 {
				return "", 0, fmt.Errorf("подписка sen:// не настроена (SUB_PORT)")
			}
		case "ui":
			if port = n.a.port; port == 0 {
				return "", 0, fmt.Errorf("порт панели неизвестен")
			}
		default:
			return "", 0, fmt.Errorf("неизвестный вид привязки")
		}
		return host, port, nil
	}
	if !b.ServerID.Valid {
		return "", 0, fmt.Errorf("у привязки vpn не заданы ни сервер, ни внешняя цель")
	}
	prof := n.a.sub.storedProfile(int(b.ServerID.Int64))
	if prof == nil {
		return "", 0, fmt.Errorf("у сервера #%d нет профиля (endpoint) — его awg-ctrl ещё ни разу не отвечал", b.ServerID.Int64)
	}
	slot := b.Slot
	if slot == "" {
		slot = slotDefault
	}
	// Несколько сетей: у не-awg1 цель — endpoint канала из slots[] (или host:listen_port),
	// верхний endpoint профиля остаётся копией активного канала и годится только для awg1.
	ep := ""
	if slot != slotDefault {
		if sp := slotProfile(prof, slot); sp != nil {
			ep, _ = sp.Get2("endpoint").(string)
			if ep == "" {
				host, _ := sp.Get2("host").(string)
				if lp, ok := sp.Get2("listen_port").(float64); ok && host != "" && lp > 0 {
					ep = net.JoinHostPort(host, strconv.Itoa(int(lp)))
				}
			}
		}
	}
	if ep == "" {
		epv, _ := prof.Get("endpoint")
		ep, _ = epv.(string)
	}
	if ep == "" {
		return "", 0, fmt.Errorf("у сервера #%d в профиле нет endpoint", b.ServerID.Int64)
	}
	host, port, err := net.SplitHostPort(ep)
	if err != nil {
		return "", 0, fmt.Errorf("endpoint сервера не разобран: %q", ep)
	}
	pn, _ := strconv.Atoi(port)
	return host, pn, nil
}

// routeListen — порт слушателя: явный из запроса, по умолчанию — порт цели; если он занят
// другой привязкой, берётся следующий свободный (детерминированно, без рандома).
func (n *Nodes) routeListen(binds []relayBind, want, def int) (int, error) {
	used := func(p int) bool {
		for _, b := range binds {
			if b.Listen == p {
				return true
			}
		}
		return false
	}
	if want > 0 && want <= 65535 && !used(want) {
		return want, nil
	}
	for p := def; p <= 65535; p++ {
		if !used(p) {
			return p, nil
		}
	}
	return 0, fmt.Errorf("нет свободных портов свыше %d", def)
}

// relayRoutes — маршруты релея: строки RELAY_UDP/RELAY_TCP и JSON-массив для awgrelay://.
func (n *Nodes) relayRoutes(relayID int64) (udp, tcp string, list []any, err error) {
	return n.relayRoutesForBinds(n.bindsOf(relayID))
}

// relayRoutesForBinds — маршруты по заданному списку привязок (например, пробному
// до сохранения в БД).
func (n *Nodes) relayRoutesForBinds(binds []relayBind) (udp, tcp string, list []any, err error) {
	list = []any{}
	for _, b := range binds {
		host, port, terr := n.targetOf(b)
		if terr != nil {
			return "", "", nil, terr
		}
		target := net.JoinHostPort(host, strconv.Itoa(port))
		list = append(list, jsjson.Object{{Key: "net", Val: b.Kind}, {Key: "listen", Val: b.Listen}, {Key: "target", Val: target}})
		if b.Kind == "vpn" {
			udp = appendRoute(udp, b.Listen, target)
		} else {
			tcp = appendRoute(tcp, b.Listen, target)
		}
	}
	return udp, tcp, list, nil
}

func appendRoute(list string, port int, target string) string {
	part := strconv.Itoa(port) + "=" + target
	if list == "" {
		return part
	}
	return list + "," + part
}

// relayJoinString — awgrelay://: те же поля, что у awgjoin://, без маршрутов. Привязки
// релей получает по пушу от панели через агента после подключения (автозагрузка — v1,
// строка выписывается на машине один раз).
func (n *Nodes) relayJoinString(host string, id int64, secret []byte) string {
	port, _, pin := n.hubSnapshot()
	b := jsjson.MustMarshal(jsjson.Object{{Key: "v", Val: 1}, {Key: "h", Val: host}, {Key: "p", Val: port},
		{Key: "pin", Val: b64url.EncodeToString(pin)}, {Key: "n", Val: id}, {Key: "s", Val: b64url.EncodeToString(secret)}})
	return "awgrelay://" + b64url.EncodeToString(b)
}

// bindsView — привязки релея для UI-редактора: {kind, server_id?, listen, slot?,
// target_host, target_port}. listen — фактический порт слушателя.
func (n *Nodes) bindsView(relayID int64) []any {
	return bindsViewOf(n.bindsOf(relayID))
}

func bindsViewOf(binds []relayBind) []any {
	out := make([]any, 0, len(binds))
	for _, b := range binds {
		o := jsjson.Object{{Key: "kind", Val: b.Kind}, {Key: "listen", Val: b.Listen}}
		if b.ServerID.Valid {
			o = append(o, jsjson.KV{Key: "server_id", Val: b.ServerID.Int64})
		}
		if b.Kind == "vpn" {
			o = append(o, jsjson.KV{Key: "slot", Val: b.Slot},
				jsjson.KV{Key: "target_host", Val: nullStr(b.TargetHost)},
				jsjson.KV{Key: "target_port", Val: nullInt(b.TargetPort)})
		}
		out = append(out, o)
	}
	return out
}

// ── Проверки петель релеев ──────────────────────────────────────────────────

func (n *Nodes) setRelayRouteError(id int64, msg string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if msg == "" {
		if st := n.state[id]; st != nil {
			st.routeError = ""
		}
		return
	}
	st := n.state[id]
	if st == nil {
		st = &nodeState{}
		n.state[id] = st
	}
	st.routeError = msg
}

// relayNodeInfo — релей в графе проверки петель.
type relayNodeInfo struct {
	id           int64
	name         string
	publicHost   string
	observedHost string
	listens      map[int]bool
	binds        []relayBind
}

func (r *relayNodeInfo) owns(host string, port int) bool {
	if !r.listens[port] {
		return false
	}
	return sameHost(host, r.publicHost) || sameHost(host, r.observedHost)
}

// checkRelayRoutes — проверка петель для релея relayID с предлагаемыми binds и (необязательно)
// публичным адресом publicHost. Цель не должна указывать на собственный порт релея, а граф
// переходов между релеями не должен содержать цикл, проходящий через relayID.
func (n *Nodes) checkRelayRoutes(relayID int64, binds []relayBind, publicHost *string) error {
	infos := map[int64]*relayNodeInfo{}
	var order []int64
	for _, r := range n.relayRows() {
		rb := n.bindsOf(r.ID)
		ph := r.PublicHost.String
		if r.ID == relayID {
			rb = binds
			if publicHost != nil {
				ph = *publicHost
			}
		}
		info := &relayNodeInfo{id: r.ID, name: r.Name, publicHost: normHost(ph),
			observedHost: normHost(r.ObservedHost.String), listens: map[int]bool{}, binds: rb}
		for _, b := range rb {
			info.listens[b.Listen] = true
		}
		infos[r.ID] = info
		order = append(order, r.ID)
	}
	self := infos[relayID]
	if self == nil {
		return nil
	}
	type target struct {
		host string
		port int
	}
	targets := map[int64][]target{}
	for _, id := range order {
		info := infos[id]
		for _, b := range info.binds {
			host, port, err := n.targetOf(b)
			if err != nil {
				if id == relayID {
					return err
				}
				continue
			}
			targets[id] = append(targets[id], target{normHost(host), port})
		}
	}
	// Петля на себя: цель совпадает с публичным/наблюдаемым адресом релея и его listen-портом.
	for _, t := range targets[relayID] {
		if self.owns(t.host, t.port) {
			return fmt.Errorf("петля: цель %s:%d релея «%s» (#%d) указывает на его собственный порт",
				t.host, t.port, self.name, self.id)
		}
	}
	// Рёбра A → B: цель A совпадает с адресом и listen-портом B.
	adj := map[int64][]int64{}
	for _, a := range order {
		for _, t := range targets[a] {
			for _, b := range order {
				if a == b {
					continue
				}
				ib := infos[b]
				if !ib.owns(t.host, t.port) {
					continue
				}
				dup := false
				for _, x := range adj[a] {
					if x == b {
						dup = true
						break
					}
				}
				if !dup {
					adj[a] = append(adj[a], b)
				}
			}
		}
	}
	// Поиск цикла, достижимого из relayID.
	var path []int64
	onPath := map[int64]int{}
	done := map[int64]bool{}
	var findCycle func(int64) []int64
	findCycle = func(id int64) []int64 {
		if done[id] {
			return nil
		}
		onPath[id] = len(path)
		path = append(path, id)
		for _, nb := range adj[id] {
			if idx, ok := onPath[nb]; ok {
				cyc := append(append([]int64{}, path[idx:]...), nb)
				return cyc
			}
			if cyc := findCycle(nb); cyc != nil {
				return cyc
			}
		}
		path = path[:len(path)-1]
		delete(onPath, id)
		done[id] = true
		return nil
	}
	if cyc := findCycle(relayID); cyc != nil {
		parts := make([]string, 0, len(cyc))
		for _, id := range cyc {
			if info := infos[id]; info != nil {
				parts = append(parts, fmt.Sprintf("«%s» (#%d)", info.name, id))
			} else {
				parts = append(parts, fmt.Sprintf("#%d", id))
			}
		}
		return fmt.Errorf("петля релеев: %s", strings.Join(parts, " → "))
	}
	return nil
}

// relayEntrypoints — активные (published|draining) точки входа, ссылающиеся на релей.
func (n *Nodes) relayEntrypoints(relayID int64) []*entrypointRow {
	rows, err := n.a.db.Query("SELECT "+entrypointCols+` FROM entrypoints
        WHERE kind = 'relay' AND relay_id = ? AND state IN (?, ?) ORDER BY id`,
		relayID, entrypointPublished, entrypointDraining)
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

func bindMatchesEntrypoint(b relayBind, e *entrypointRow) bool {
	if b.Kind != "vpn" || !b.ServerID.Valid || b.ServerID.Int64 != e.ServerID {
		return false
	}
	slot := b.Slot
	if slot == "" {
		slot = slotDefault
	}
	return slot == e.Slot && b.Listen == int(e.Port)
}

func sameBind(a, b relayBind) bool {
	sa, sb := a.Slot, b.Slot
	if sa == "" {
		sa = slotDefault
	}
	if sb == "" {
		sb = slotDefault
	}
	if a.Kind != b.Kind || a.Listen != b.Listen || sa != sb {
		return false
	}
	if a.ServerID.Valid != b.ServerID.Valid || a.ServerID.Valid && a.ServerID.Int64 != b.ServerID.Int64 {
		return false
	}
	if a.TargetHost.Valid != b.TargetHost.Valid || a.TargetPort.Valid != b.TargetPort.Valid {
		return false
	}
	if a.TargetHost.Valid && !sameHost(a.TargetHost.String, b.TargetHost.String) {
		return false
	}
	return !a.TargetPort.Valid || a.TargetPort.Int64 == b.TargetPort.Int64
}

// affectedByBindChange — активные точки входа релея, привязанные к удалённой/изменённой
// vpn-привязке и более не имеющие эквивалентной привязки.
func (n *Nodes) affectedByBindChange(relayID int64, oldBinds, newBinds []relayBind) []*entrypointRow {
	var out []*entrypointRow
	for _, e := range n.relayEntrypoints(relayID) {
		var old *relayBind
		for i := range oldBinds {
			if bindMatchesEntrypoint(oldBinds[i], e) {
				old = &oldBinds[i]
				break
			}
		}
		if old == nil {
			continue
		}
		kept := false
		for _, nb := range newBinds {
			if sameBind(*old, nb) {
				kept = true
				break
			}
		}
		if !kept {
			out = append(out, e)
		}
	}
	return out
}

func relayEntrypointDetail(e *entrypointRow) jsjson.Object {
	o := netEntrypointJSON(e)
	return append(o, jsjson.KV{Key: "server_id", Val: e.ServerID})
}

// relayRetireConflict — 409 с деталями активных точек входа, требующих подтверждения.
func relayRetireConflict(c *Ctx, msg string, eps []*entrypointRow) bool {
	list := make([]any, 0, len(eps))
	for _, e := range eps {
		list = append(list, relayEntrypointDetail(e))
	}
	return c.JSON(409, jsjson.Object{
		{Key: "error", Val: msg}, {Key: "confirm_required", Val: true}, {Key: "entrypoints", Val: list},
	})
}

func retireEntrypointsQ(q queryer, eps []*entrypointRow) error {
	for _, e := range eps {
		if _, err := q.Exec("UPDATE entrypoints SET state = ? WHERE id = ?", entrypointRetired, e.ID); err != nil {
			return err
		}
	}
	return nil
}

// sendRelay — сырой пуш маршрутов живому релею: {t:"relay", udp, tcp}. Без проверок
// маршрутов и без записи route_error (это делает pushRelay); ошибка — релей не на
// связи или запись не удалась. relaySend подменяет отправку в тестах.
func (n *Nodes) sendRelay(id int64, udp, tcp string) error {
	n.mu.Lock()
	c := n.conns[id]
	send := n.relaySend
	n.mu.Unlock()
	if c == nil {
		return fmt.Errorf("релей #%d не на связи", id)
	}
	if send != nil {
		return send(id, udp, tcp)
	}
	if c.ws == nil {
		return fmt.Errorf("релей #%d не на связи", id)
	}
	msg := jsjson.Object{{Key: "t", Val: "relay"}, {Key: "udp", Val: udp}, {Key: "tcp", Val: tcp}}
	return c.ws.Write(context.Background(), websocket.MessageText, jsjson.MustMarshal(msg))
}

// pushRelay — пуш маршрутов живому релею: {t:"relay", udp, tcp} (fire-and-forget, как
// metrics_res у ноды). Перед пушем проверяются цели и петли (включая legacy-цели из профиля):
// при ошибке маршруты не отправляются, ошибка пишется в журнал и в route_error релея.
// false — релей не подключён или маршруты не прошли проверку.
func (n *Nodes) pushRelay(id int64) bool {
	binds := n.bindsOf(id)
	if err := n.checkRelayRoutes(id, binds, nil); err != nil {
		n.setRelayRouteError(id, err.Error())
		warnf("relays: маршруты релея #%d не собраны: %v", id, err)
		return false
	}
	n.setRelayRouteError(id, "")
	udp, tcp, _, err := n.relayRoutesForBinds(binds)
	if err != nil {
		n.setRelayRouteError(id, err.Error())
		warnf("relays: маршруты релея #%d не собраны: %v", id, err)
		return false
	}
	return n.sendRelay(id, udp, tcp) == nil
}

// parsePublicHost — необязательный public_host из тела запроса; пустая строка — сбросить.
func parsePublicHost(v any) (sql.NullString, error) {
	if v == nil {
		return sql.NullString{}, nil
	}
	s, ok := v.(string)
	if !ok {
		return sql.NullString{}, fmt.Errorf("публичный адрес: строка")
	}
	h := normHost(s)
	if h == "" {
		return sql.NullString{}, nil
	}
	if !reHost.MatchString(h) {
		return sql.NullString{}, fmt.Errorf("публичный адрес: недопустимый хост")
	}
	return sql.NullString{String: h, Valid: true}, nil
}

// relayRouter — роуты /ui/relays (за JWT): список, создание, смена привязок, изменение
// публичного адреса/имени, клиентский адрес и удаление.
func (n *Nodes) relayRouter() *Router {
	if _, err := n.a.db.Exec(relayBindsSchema); err != nil {
		warnf("relays: таблица привязок не открыта: %v", err)
	}
	rt := newRouter()
	rt.Get("/", func(c *Ctx) bool {
		relays := n.RelayList()
		out := make([]any, 0, len(relays))
		for _, o := range relays {
			o = append(o, jsjson.KV{Key: "binds", Val: n.bindsView(o.Get2("id").(int64))})
			out = append(out, o)
		}
		return c.JSON(200, jsjson.Object{{Key: "hub", Val: n.hubReady()}, {Key: "relays", Val: out}})
	})
	rt.Post("/", func(c *Ctx) bool {
		if !n.hubReady() {
			return c.Error(503, "Приём нод не настроен (NODE_PORT / сертификат) — релею нужен агент со связью с панелью")
		}
		name, ok := c.Obj().Get2("name").(string)
		if !ok || !reNodeName.MatchString(name) || !lenOK(name, 1, 40) {
			return c.Error(400, "Имя: до 40 символов, без переводов строк и <>")
		}
		ph := sql.NullString{}
		if raw, exists := c.Obj().Get("public_host"); exists {
			v, err := parsePublicHost(raw)
			if err != nil {
				return c.Error(400, err.Error())
			}
			ph = v
		}
		binds, err := n.parseBinds(c.Obj().Get2("binds"))
		if err != nil {
			return c.Error(400, err.Error())
		}
		host := n.hostOf(c)
		if !reHost.MatchString(host) {
			return c.Error(400, "Не удалось определить адрес core")
		}
		secret := make([]byte, 16)
		rand.Read(secret)
		h := sha256.Sum256(secret)
		res, err := n.a.db.Exec("INSERT INTO nodes (name, join_hash, join_expires, created_at, role, public_host) VALUES (?, ?, ?, ?, 'relay', ?)",
			name, h[:], now()+joinTTL, now(), ph)
		if err != nil {
			return c.Error(500, "Internal server error")
		}
		id, _ := res.LastInsertId()
		cleanup := func() {
			n.a.db.Exec("DELETE FROM relay_binds WHERE relay_id = ?", id)
			n.a.db.Exec("DELETE FROM nodes WHERE id = ?", id)
		}
		if err := n.setBinds(id, binds); err != nil {
			cleanup()
			return c.Error(500, "Не удалось сохранить привязки")
		}
		phStr := ph.String
		if err := n.checkRelayRoutes(id, binds, &phStr); err != nil {
			cleanup()
			return c.Error(400, err.Error())
		}
		n.setRelayRouteError(id, "")
		return c.JSON(201, jsjson.Object{{Key: "id", Val: id}, {Key: "name", Val: name},
			{Key: "public_host", Val: nullStr(ph)},
			{Key: "join", Val: n.relayJoinString(host, id, secret)}, {Key: "expires_in", Val: joinTTL}})
	})
	// Смена привязок: у ещё не подключившегося релея — вместе с переписью join-строки
	// (секрет одноразовый), у подключённого — пуш свежих маршрутов агенту. Пуш может не
	// пройти (релей offline): привязки сохранены, применятся при его подключении.
	rt.Post("/:id/bind", func(c *Ctx) bool {
		id, ok := n.idOf(c)
		var row *nodeRow
		if ok {
			row = n.row(id)
		}
		if row == nil || !row.isRelay() {
			return c.Error(404, "Не найден")
		}
		binds, err := n.parseBinds(c.Obj().Get2("binds"))
		if err != nil {
			return c.Error(400, err.Error())
		}
		ph := row.PublicHost.String
		if err := n.checkRelayRoutes(id, binds, &ph); err != nil {
			return c.Error(400, err.Error())
		}
		oldBinds := n.bindsOf(id)
		affected := n.affectedByBindChange(id, oldBinds, binds)
		confirm := c.Obj().Get2("confirm_retire") == true
		if len(affected) > 0 && !confirm {
			return relayRetireConflict(c, "на изменяемую/удаляемую привязку ссылаются активные точки входа — подтвердите перевод их в retired", affected)
		}
		if err := n.a.tx(func(tx *sql.Tx) error {
			if err := retireEntrypointsQ(tx, affected); err != nil {
				return err
			}
			return n.setBindsQ(tx, id, binds)
		}); err != nil {
			return c.Error(500, "Не удалось сохранить привязки")
		}
		n.setRelayRouteError(id, "")
		if row.Pub.Valid {
			pushed := n.pushRelay(id)
			note := ""
			if !pushed {
				note = "Релей не на связи — привязки сохранены и применятся, когда он подключится"
			}
			return c.JSON(200, jsjson.Object{{Key: "id", Val: id}, {Key: "name", Val: row.Name},
				{Key: "binds", Val: bindsViewOf(binds)}, {Key: "pushed", Val: pushed}, {Key: "note", Val: note}})
		}
		host := n.hostOf(c)
		if !reHost.MatchString(host) {
			return c.Error(400, "Не удалось определить адрес core")
		}
		secret := make([]byte, 16)
		rand.Read(secret)
		h := sha256.Sum256(secret)
		n.a.db.Exec("UPDATE nodes SET join_hash = ?, join_expires = ? WHERE id = ? AND pub IS NULL", h[:], now()+joinTTL, id)
		return c.JSON(200, jsjson.Object{{Key: "id", Val: id}, {Key: "name", Val: row.Name},
			{Key: "binds", Val: bindsViewOf(binds)},
			{Key: "join", Val: n.relayJoinString(host, id, secret)}, {Key: "expires_in", Val: joinTTL}})
	})
	// Перевыписать строку подключения: релей ещё не привязал ключ (секрет одноразовый).
	rt.Post("/:id/join", func(c *Ctx) bool {
		id, ok := n.idOf(c)
		var row *nodeRow
		if ok {
			row = n.row(id)
		}
		if row == nil || !row.isRelay() {
			return c.Error(404, "Не найден")
		}
		if row.Pub.Valid {
			return c.Error(409, "Релей уже подключён — строка не нужна")
		}
		if !n.hubReady() {
			return c.Error(503, "Приём нод не настроен (NODE_PORT / сертификат)")
		}
		host := n.hostOf(c)
		if !reHost.MatchString(host) {
			return c.Error(400, "Не удалось определить адрес core")
		}
		secret := make([]byte, 16)
		rand.Read(secret)
		h := sha256.Sum256(secret)
		n.a.db.Exec("UPDATE nodes SET join_hash = ?, join_expires = ? WHERE id = ? AND pub IS NULL", h[:], now()+joinTTL, id)
		return c.JSON(200, jsjson.Object{{Key: "id", Val: id}, {Key: "name", Val: row.Name},
			{Key: "join", Val: n.relayJoinString(host, id, secret)}, {Key: "expires_in", Val: joinTTL}})
	})
	// PUT /:id — смена имени и/или публичного адреса релея.
	rt.Put("/:id", func(c *Ctx) bool {
		id, ok := n.idOf(c)
		var row *nodeRow
		if ok {
			row = n.row(id)
		}
		if row == nil || !row.isRelay() {
			return c.Error(404, "Не найден")
		}
		o := c.Obj()
		name := row.Name
		if v, exists := o.Get("name"); exists {
			s, ok := v.(string)
			if !ok || !reNodeName.MatchString(s) || !lenOK(s, 1, 40) {
				return c.Error(400, "Имя: до 40 символов, без переводов строк и <>")
			}
			name = s
		}
		ph := row.PublicHost
		phChanged := false
		if v, exists := o.Get("public_host"); exists {
			np, err := parsePublicHost(v)
			if err != nil {
				return c.Error(400, err.Error())
			}
			phChanged = !strings.EqualFold(normHost(ph.String), normHost(np.String))
			ph = np
		}
		var affected []*entrypointRow
		if phChanged {
			phs := ph.String
			if err := n.checkRelayRoutes(id, n.bindsOf(id), &phs); err != nil {
				return c.Error(400, err.Error())
			}
			affected = n.relayEntrypoints(id)
			if len(affected) > 0 && o.Get2("confirm_retire") != true {
				return relayRetireConflict(c, "на публичный адрес релея ссылаются активные точки входа — подтвердите перевод их в retired", affected)
			}
		}
		if err := n.a.tx(func(tx *sql.Tx) error {
			if err := retireEntrypointsQ(tx, affected); err != nil {
				return err
			}
			_, err := tx.Exec("UPDATE nodes SET name = ?, public_host = ? WHERE id = ?", name, ph, id)
			return err
		}); err != nil {
			return c.Error(500, "Не удалось сохранить релей")
		}
		if phChanged {
			n.setRelayRouteError(id, "")
		}
		return c.JSON(200, jsjson.Object{{Key: "id", Val: id}, {Key: "name", Val: name},
			{Key: "public_host", Val: nullStr(ph)}, {Key: "observed_host", Val: nullStr(row.ObservedHost)}})
	})
	// POST /:id/client-address — сделать адрес привязки клиентским (published entrypoint).
	rt.Post("/:id/client-address", func(c *Ctx) bool {
		id, ok := n.idOf(c)
		var row *nodeRow
		if ok {
			row = n.row(id)
		}
		if row == nil || !row.isRelay() {
			return c.Error(404, "Не найден")
		}
		if n.a.sub == nil {
			return c.Error(503, "Подписка не настроена")
		}
		o := c.Obj()
		sv, hasSrv := o.Get("server_id")
		if !hasSrv || !isInt(sv) || int64(sv.(float64)) < 0 {
			return c.Error(400, "server_id: целое число сервера")
		}
		serverID := int64(sv.(float64))
		if !n.Exists(int(serverID)) {
			return c.Error(400, fmt.Sprintf("сервер #%d не найден", serverID))
		}
		if sr := n.row(serverID); sr != nil && sr.isRelay() {
			return c.Error(400, fmt.Sprintf("сервер #%d не найден", serverID))
		}
		bindIndex := -1
		hasBI := false
		if v, exists := o.Get("bind_index"); exists && v != nil {
			if !isInt(v) || v.(float64) < 0 {
				return c.Error(400, "bind_index: целое число привязки")
			}
			bindIndex = int(v.(float64))
			hasBI = true
		}
		assignDevices := o.Get2("assign_devices") == true
		confirmReplace := o.Get2("confirm_replace") == true
		updateVpn := o.Get2("update_vpn") == true
		label, labelSet := "", false
		if v, exists := o.Get("label"); exists && v != nil {
			s, ok := v.(string)
			if !ok {
				return c.Error(400, "label: строка")
			}
			if !lenOK(s, 0, 80) {
				return c.Error(400, "подпись: до 80 символов")
			}
			label, labelSet = s, true
		}
		provider, provSet := "", false
		if v, exists := o.Get("provider"); exists && v != nil {
			s, ok := v.(string)
			if !ok {
				return c.Error(400, "provider: строка")
			}
			if !lenOK(s, 0, 64) {
				return c.Error(400, "провайдер: до 64 символов")
			}
			provider, provSet = s, true
		}
		slotRaw, _ := o.Get2("slot").(string)
		slot := ""
		if slotRaw != "" {
			s, err := normSlot(slotRaw)
			if err != nil {
				return c.Error(400, err.Error())
			}
			slot = s
		}
		binds := n.bindsOf(id)
		var bind relayBind
		if hasBI {
			if bindIndex >= len(binds) {
				return c.Error(400, fmt.Sprintf("привязка #%d не найдена", bindIndex))
			}
			bind = binds[bindIndex]
			if slot == "" {
				slot = bind.Slot
				if slot == "" {
					slot = slotDefault
				}
			}
		} else {
			if slot == "" {
				slot = slotDefault
			}
			matches := []int{}
			for i, b := range binds {
				if b.Kind != "vpn" || !b.ServerID.Valid || b.ServerID.Int64 != serverID {
					continue
				}
				bs := b.Slot
				if bs == "" {
					bs = slotDefault
				}
				if bs == slot {
					matches = append(matches, i)
				}
			}
			if len(matches) == 0 {
				return c.Error(400, fmt.Sprintf("у релея нет vpn-привязки к серверу #%d (канал %s) — укажите bind_index", serverID, slot))
			}
			if len(matches) > 1 {
				return c.Error(400, fmt.Sprintf("у релея несколько vpn-привязок к серверу #%d (канал %s) — укажите bind_index", serverID, slot))
			}
			bind = binds[matches[0]]
		}
		if bind.Kind != "vpn" {
			return c.Error(400, "привязка должна быть kind=vpn")
		}
		if !bind.ServerID.Valid || bind.ServerID.Int64 != serverID {
			return c.Error(400, fmt.Sprintf("привязка не относится к серверу #%d", serverID))
		}
		bs := bind.Slot
		if bs == "" {
			bs = slotDefault
		}
		if bs != slot {
			return c.Error(400, fmt.Sprintf("привязка относится к каналу %s, а не %s", bs, slot))
		}
		if bind.Listen < 1 || bind.Listen > 65535 {
			return c.Error(400, fmt.Sprintf("у привязки нет корректного порта прослушивания: %d", bind.Listen))
		}
		// Ключи vpn:// (CLIENT_ENDPOINT) работают только с vpn-каналом awg1 — до транзакции,
		// чтобы не публиковать entrypoint, который не сможет обновить ключи.
		if updateVpn && slot != slotDefault {
			return c.Error(400, "VPN-ключи (vpn://) работают только на канале awg1")
		}
		publicHost := normHost(row.PublicHost.String)
		if publicHost == "" {
			return c.Error(400, "у релея не задан публичный адрес (public_host) — сначала укажите его в настройках релея")
		}
		var ep *entrypointRow
		var conflict *entrypointRow
		assigned := 0
		var oldID sql.NullInt64
		oldState := ""
		err := n.a.tx(func(tx *sql.Tx) error {
			cur := scanEntrypoint(tx.QueryRow("SELECT "+entrypointCols+` FROM entrypoints
                WHERE server_id = ? AND slot = ? AND kind = 'relay' AND relay_id = ? ORDER BY id LIMIT 1`,
				serverID, slot, id))
			rows, err := tx.Query("SELECT "+entrypointCols+` FROM entrypoints
                WHERE server_id = ? AND slot = ? AND state = ? ORDER BY id`, serverID, slot, entrypointPublished)
			if err != nil {
				return err
			}
			var others []*entrypointRow
			for rows.Next() {
				if e := scanEntrypoint(rows); e != nil && (cur == nil || e.ID != cur.ID) {
					others = append(others, e)
				}
			}
			rows.Close()
			if len(others) > 0 {
				if !confirmReplace {
					conflict = others[0]
					return errEntrypointConflict
				}
				oldID = sql.NullInt64{Int64: others[0].ID, Valid: true}
				oldState = others[0].State
				for _, e := range others {
					if _, err := tx.Exec("UPDATE entrypoints SET state = ? WHERE id = ?", entrypointDraining, e.ID); err != nil {
						return err
					}
				}
			}
			wasPublished := cur != nil && cur.State == entrypointPublished
			if cur != nil {
				ep = cur
			} else {
				ep = &entrypointRow{ServerID: serverID, Slot: slot, Kind: "relay",
					RelayID: sql.NullInt64{Int64: id, Valid: true}}
			}
			ep.ServerID = serverID
			ep.Slot = slot
			ep.Kind = "relay"
			ep.RelayID = sql.NullInt64{Int64: id, Valid: true}
			ep.Host = publicHost
			ep.Port = int64(bind.Listen)
			ep.State = entrypointPublished
			if !wasPublished || !ep.PublishedAt.Valid {
				ep.PublishedAt = sql.NullInt64{Int64: now(), Valid: true}
			}
			ep.DrainUntil = sql.NullInt64{}
			if labelSet {
				ep.Label = label
			} else if cur == nil {
				ep.Label = ""
			}
			if provSet {
				ep.Provider = provider
			} else if cur == nil {
				ep.Provider = ""
			}
			if err := n.a.sub.saveEntrypointQ(tx, ep); err != nil {
				return err
			}
			if assignDevices {
				res, err := tx.Exec("UPDATE device_peers SET entrypoint_id = ? WHERE server_id = ? AND slot = ? AND state = ?",
					ep.ID, serverID, slot, peerActive)
				if err != nil {
					return err
				}
				cnt, _ := res.RowsAffected()
				assigned = int(cnt)
			}
			return nil
		})
		if err == errEntrypointConflict {
			return c.JSON(409, jsjson.Object{
				{Key: "error", Val: "на канале уже есть опубликованная точка входа — подтвердите замену"},
				{Key: "old_entrypoint", Val: netEntrypointJSON(conflict)},
				{Key: "confirm_required", Val: true},
			})
		}
		if err != nil {
			return c.Error(500, "Не удалось сохранить клиентский адрес")
		}
		var oldStateVal any
		if oldState != "" {
			oldStateVal = oldState
		}
		out := jsjson.Object{
			{Key: "entrypoint", Val: netEntrypointJSON(ep)},
			{Key: "assigned", Val: assigned},
			{Key: "old_entrypoint_id", Val: nullInt(oldID)},
			{Key: "old_state", Val: oldStateVal},
			{Key: "bind_listen", Val: bind.Listen},
			{Key: "relay_public_host", Val: publicHost},
		}
		if updateVpn {
			if !n.IsOnline(int(serverID)) {
				out = append(out, jsjson.KV{Key: "vpn_endpoint_error",
					Val: "сервер не на связи — адрес vpn:// не обновлён"})
			} else {
				ctrl := n.CtrlFor(int(serverID))
				resp, err := ctrl("PUT", "/api/client-endpoint", jsjson.Object{
					{Key: "endpoint", Val: net.JoinHostPort(publicHost, strconv.Itoa(bind.Listen))},
					{Key: "reissue", Val: true},
				})
				vpnErr := ""
				switch {
				case err != nil:
					vpnErr = err.Error()
				case resp == nil:
					vpnErr = "пустой ответ сервера"
				case resp.Status < 200 || resp.Status >= 300:
					if obj, ok := resp.Data.(jsjson.Object); ok {
						vpnErr, _ = obj.Get2("error").(string)
					}
					if vpnErr == "" {
						vpnErr = fmt.Sprintf("код %d", resp.Status)
					}
				}
				if vpnErr != "" {
					out = append(out, jsjson.KV{Key: "vpn_endpoint_error", Val: vpnErr})
				} else {
					out = append(out, jsjson.KV{Key: "vpn_endpoint", Val: resp.Data})
				}
			}
		}
		return c.JSON(200, out)
	})
	rt.Delete("/:id", func(c *Ctx) bool {
		id, ok := n.idOf(c)
		var row *nodeRow
		if ok {
			row = n.row(id)
		}
		if row == nil || !row.isRelay() {
			return c.Error(404, "Не найден")
		}
		q := c.R.URL.Query()
		confirm := q.Get("confirm") == "1" || q.Get("confirm_retire") == "1" || c.Obj().Get2("confirm_retire") == true
		affected := n.relayEntrypoints(id)
		if len(affected) > 0 && !confirm {
			return relayRetireConflict(c, "на релей ссылаются активные точки входа — подтвердите перевод их в retired и удаление", affected)
		}
		if err := n.a.tx(func(tx *sql.Tx) error {
			if err := retireEntrypointsQ(tx, affected); err != nil {
				return err
			}
			if _, err := tx.Exec("DELETE FROM relay_binds WHERE relay_id = ?", id); err != nil {
				return err
			}
			_, err := tx.Exec("DELETE FROM nodes WHERE id = ?", id)
			return err
		}); err != nil {
			return c.Error(500, "Не удалось удалить релей")
		}
		n.mu.Lock()
		conn := n.conns[id]
		n.mu.Unlock()
		if conn != nil {
			n.dropConn(id, conn)
			closeWS(conn.ws, 4004, "removed")
		}
		return c.JSON(200, jsjson.Object{{Key: "success", Val: true}, {Key: "id", Val: id}})
	})
	return rt
}

// parseBinds — binds из запроса: [{kind, server_id?, listen?, slot?, target_host?, target_port?}].
// Порт слушателя берётся из запроса, по умолчанию — порт цели; занятая другим bind'ом —
// следующий свободный. Внешняя цель (target_host/target_port) допустима только для vpn и
// задаётся парой; vpn может быть чистым форвардом без server_id, но тогда цель обязательна.
// Все цели проверяются сразу: профиль сервера, внешняя цель или наружный адрес ядра (SUB_HOST).
// Пустой список легален — релей подключается без маршрутов, привязываются серверы после.
func (n *Nodes) parseBinds(v any) ([]relayBind, error) {
	in, _ := v.([]any)
	if len(in) > 8 {
		return nil, fmt.Errorf("binds: до 8 пересылок")
	}
	var binds []relayBind
	for _, raw := range in {
		m, ok := raw.(jsjson.Object)
		if !ok {
			return nil, fmt.Errorf("binds: неверный элемент")
		}
		kind, _ := m.Get2("kind").(string)
		switch kind {
		case "vpn", "hub", "sub", "ui":
		default:
			return nil, fmt.Errorf("binds: kind должен быть vpn, hub, sub или ui")
		}
		b := relayBind{Kind: kind, Slot: slotDefault}
		var want int
		if isInt(m.Get2("listen")) {
			want = int(m.Get2("listen").(float64))
		}
		slotGiven := false
		if raw, ok := m.Get2("slot").(string); ok && raw != "" {
			slot, err := normSlot(raw)
			if err != nil {
				return nil, fmt.Errorf("binds: %v", err)
			}
			b.Slot = slot
			slotGiven = true
		}
		if isInt(m.Get2("server_id")) {
			b.ServerID = sql.NullInt64{Int64: int64(m.Get2("server_id").(float64)), Valid: true}
		}
		// Внешняя цель: непустой target_host и target_port — только парой и только для vpn.
		th := ""
		if tv, exists := m.Get("target_host"); exists && tv != nil {
			s, ok := tv.(string)
			if !ok {
				return nil, fmt.Errorf("binds: target_host должен быть строкой")
			}
			th = normHost(s)
		}
		hasTP := false
		tp := 0
		if tv, exists := m.Get("target_port"); exists && tv != nil {
			if !isInt(tv) {
				return nil, fmt.Errorf("binds: target_port: целое число 1–65535")
			}
			tp = int(tv.(float64))
			if tp < 1 || tp > 65535 {
				return nil, fmt.Errorf("binds: target_port: 1–65535")
			}
			hasTP = true
		}
		if th != "" || hasTP {
			if kind != "vpn" {
				return nil, fmt.Errorf("binds: внешняя цель (target_host/target_port) допустима только для kind vpn")
			}
			if th == "" || !hasTP {
				return nil, fmt.Errorf("binds: target_host и target_port задаются парой")
			}
			if !reHost.MatchString(th) {
				return nil, fmt.Errorf("binds: недопустимый target_host")
			}
			b.TargetHost = sql.NullString{String: th, Valid: true}
			b.TargetPort = sql.NullInt64{Int64: int64(tp), Valid: true}
		}
		if kind == "vpn" {
			hasTarget := b.TargetHost.Valid && b.TargetPort.Valid
			if !b.ServerID.Valid && !hasTarget {
				return nil, fmt.Errorf("binds: для vpn нужен server_id или внешняя цель target_host/target_port")
			}
			if b.ServerID.Valid {
				// 0 — свой сервер панели: строки в nodes он не имеет (id 0 синтезируется в UI-списке),
				// его endpoint проверит targetOf через server_profiles.
				if b.ServerID.Int64 != 0 {
					row := n.row(b.ServerID.Int64)
					if row == nil || row.isRelay() {
						return nil, fmt.Errorf("binds: сервер #%d не найден", b.ServerID.Int64)
					}
				} else if !n.local {
					return nil, fmt.Errorf("binds: сервер #0 не найден")
				}
			} else if slotGiven && b.Slot != slotDefault {
				return nil, fmt.Errorf("binds: slot задаётся только вместе с server_id")
			}
		} else if b.ServerID.Valid {
			return nil, fmt.Errorf("binds: server_id задаётся только для kind vpn")
		}
		_, port, terr := n.targetOf(b)
		if terr != nil {
			return nil, terr
		}
		listen, lerr := n.routeListen(binds, want, port)
		if lerr != nil {
			return nil, lerr
		}
		b.Listen = listen
		binds = append(binds, b)
	}
	return binds, nil
}
