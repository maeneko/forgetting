package ctrl

// Каналы (slots) 0.6: awg1 — существующий vpn-канал, sen0/sen1 — дополнительные
// sen-каналы. Свой интерфейс, порт, подсеть, приватный ключ и conf у каждого; пиры
// привязаны к каналу колонкой peers.slot. Всё, что не задаёт канал явно, работает с
// awg1 — обратная совместимость со старыми вызовами и клиентами.

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	slotAwg1 = "awg1"
	slotVPN  = "vpn"
	slotSEN  = "sen"
)

// Slot — строка таблицы slots. PrivKeyFile в API не отдаётся: путь на диске знать
// клиенту незачем, а приватный ключ — тем более.
type Slot struct {
	Name        string
	Kind        string
	ListenPort  int
	Subnet      string
	PrivKeyFile string
	PubKey      string
	State       string
	CreatedAt   int64
}

func (s *Server) defaultSlotName() string {
	if s.iface != "" {
		return s.iface
	}
	return slotAwg1
}

// ifaceFor: имя канала и есть имя интерфейса (awg1, sen0, …).
func (s *Server) ifaceFor(slot string) string {
	if slot == "" {
		return s.defaultSlotName()
	}
	return slot
}

func (s *Server) confPathFor(slot string) string {
	return filepath.Join(s.confDir, s.ifaceFor(slot)+".conf")
}

func (s *Server) privKeyFileFor(slot string) string {
	if s.ifaceFor(slot) == s.defaultSlotName() {
		return s.serverPrivKeyFile
	}
	if sl, ok := s.slotByName(slot); ok && sl.PrivKeyFile != "" {
		return sl.PrivKeyFile
	}
	return filepath.Join(s.confDir, s.ifaceFor(slot)+"_private.key")
}

func (s *Server) subnetFor(slot string) string {
	if sl, ok := s.slotByName(slot); ok && sl.Subnet != "" {
		return sl.Subnet
	}
	if sub := s.cfg().Subnet; sub != "" {
		return sub
	}
	return "10.9"
}

func (s *Server) listenPortFor(slot string) int {
	if sl, ok := s.slotByName(slot); ok && sl.ListenPort > 0 {
		return sl.ListenPort
	}
	if s.ifaceFor(slot) == s.defaultSlotName() {
		return s.cfg().ServerPort
	}
	return 0
}

// paramsFor: параметры обфускации канала. Для awg1 — уже загруженные в Config (их
// перечитывает reloadAwgParams), для остальных — из их conf, I1 — из config.
func (s *Server) paramsFor(slot string) Params {
	if s.ifaceFor(slot) == s.defaultSlotName() {
		return s.cfg().Params
	}
	p := ReadParams(s.confPathFor(slot), func(m string) { s.log.Warn(m) })
	p.I1 = s.getCfg(cfgI1Key(slot), p.I1)
	return p
}

func (s *Server) mtuFor(slot string) int {
	if s.ifaceFor(slot) == s.defaultSlotName() {
		return s.cfg().MTU
	}
	return ReadMTU(s.confPathFor(slot))
}

func (s *Server) keepaliveFor(slot string) string {
	if s.ifaceFor(slot) == s.defaultSlotName() {
		if ka := s.cfg().Keepalive; ka != "" {
			return ka
		}
	}
	return keepaliveByGen[s.paramsFor(slot).Gen()]
}

func (s *Server) slotFromDB(name string) (*Slot, error) {
	var sl Slot
	err := s.db.QueryRow("SELECT name, kind, listen_port, subnet, priv_key_file, pub_key, state, created_at FROM slots WHERE name = ?", name).
		Scan(&sl.Name, &sl.Kind, &sl.ListenPort, &sl.Subnet, &sl.PrivKeyFile, &sl.PubKey, &sl.State, &sl.CreatedAt)
	if err != nil {
		return nil, err
	}
	return &sl, nil
}

func (s *Server) cacheSlot(sl *Slot) {
	s.slotsMu.Lock()
	if s.slots == nil {
		s.slots = map[string]*Slot{}
	}
	if _, ok := s.slots[sl.Name]; !ok {
		s.slotOrder = append(s.slotOrder, sl.Name)
	}
	s.slots[sl.Name] = sl
	s.slotsMu.Unlock()
}

func (s *Server) loadSlots() error {
	rows, err := s.db.Query("SELECT name, kind, listen_port, subnet, priv_key_file, pub_key, state, created_at FROM slots ORDER BY created_at, rowid")
	if err != nil {
		return err
	}
	defer rows.Close()
	m, order := map[string]*Slot{}, []string{}
	for rows.Next() {
		var sl Slot
		if err := rows.Scan(&sl.Name, &sl.Kind, &sl.ListenPort, &sl.Subnet, &sl.PrivKeyFile, &sl.PubKey, &sl.State, &sl.CreatedAt); err != nil {
			return err
		}
		m[sl.Name] = &sl
		order = append(order, sl.Name)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	s.slotsMu.Lock()
	s.slots, s.slotOrder = m, order
	s.slotsMu.Unlock()
	return nil
}

// slotByName: пустое имя — канал по умолчанию (awg1). Для неизвестного канала — false.
func (s *Server) slotByName(name string) (*Slot, bool) {
	if name == "" {
		name = s.defaultSlotName()
	}
	s.slotsMu.RLock()
	if sl, ok := s.slots[name]; ok {
		cp := *sl
		s.slotsMu.RUnlock()
		return &cp, true
	}
	s.slotsMu.RUnlock()
	if sl, err := s.slotFromDB(name); err == nil {
		s.cacheSlot(sl)
		return sl, true
	}
	if name == s.defaultSlotName() {
		// Тестовый Server без slots в базе: ведём себя как единственный awg1.
		return &Slot{Name: name, Kind: slotVPN, Subnet: s.subnetFor(slotAwg1), State: "up"}, true
	}
	return nil, false
}

func (s *Server) slotNames() []string {
	s.slotsMu.RLock()
	if len(s.slots) > 0 {
		out := append([]string(nil), s.slotOrder...)
		s.slotsMu.RUnlock()
		return out
	}
	s.slotsMu.RUnlock()
	return []string{s.defaultSlotName()}
}

// ensureSlotDefaults уточняет бэкфилл awg1 из текущего конфига: порт, подсеть, ключи.
// Вызывается из New после openDB (строка awg1 уже вставлена миграцией).
func (s *Server) ensureSlotDefaults() error {
	name := s.defaultSlotName()
	sl, err := s.slotFromDB(name)
	if err != nil || sl == nil {
		port := 0
		if v, e := strconv.Atoi(envOr("SERVER_PORT", "51820")); e == nil {
			port = v
		}
		sl = &Slot{Name: name, Kind: slotVPN, ListenPort: port, Subnet: "10.9",
			PrivKeyFile: s.serverPrivKeyFile, State: "up", CreatedAt: time.Now().Unix()}
		if _, err := s.db.Exec(`INSERT OR IGNORE INTO slots (name, kind, listen_port, subnet, priv_key_file, pub_key, state, created_at)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			sl.Name, sl.Kind, sl.ListenPort, sl.Subnet, sl.PrivKeyFile, sl.PubKey, sl.State, sl.CreatedAt); err != nil {
			return err
		}
	}
	// Подсеть awg1 — из его же conf: Address = 10.9.0.1/16. users/peers — запасной
	// источник, и только по своему каналу: SEN-пир 10.10.x не должен сделать awg1 10.10.
	subnet := subnetFromAddress(readIfaceAddress(s.confPathFor(name)))
	if subnet == "" {
		subnet = deriveSubnet(s.db, name)
	}
	if subnet == "" {
		subnet = "10.9"
	}
	sl.Subnet = subnet
	if p := readListenPort(s.confPathFor(name)); p > 0 {
		sl.ListenPort = p
	}
	if sl.ListenPort == 0 {
		if v, e := strconv.Atoi(envOr("SERVER_PORT", "51820")); e == nil {
			sl.ListenPort = v
		}
	}
	if sl.PrivKeyFile == "" {
		sl.PrivKeyFile = s.serverPrivKeyFile
	}
	if sl.PubKey == "" {
		if b, err := os.ReadFile(filepath.Join(s.confDir, "server_public.key")); err == nil {
			sl.PubKey = strings.TrimSpace(string(b))
		}
	}
	if sl.State == "" {
		sl.State = "up"
	}
	if _, err := s.db.Exec("UPDATE slots SET listen_port = ?, subnet = ?, priv_key_file = ?, pub_key = ?, state = ? WHERE name = ?",
		sl.ListenPort, sl.Subnet, sl.PrivKeyFile, sl.PubKey, sl.State, sl.Name); err != nil {
		return err
	}
	s.cacheSlot(sl)
	return nil
}

// subnetFromAddress — первые два октета IPv4 из «10.9.0.1/16» → «10.9».
func subnetFromAddress(addr string) string {
	host := addr
	if i := strings.IndexByte(host, '/'); i >= 0 {
		host = host[:i]
	}
	parts := strings.Split(host, ".")
	if len(parts) != 4 {
		return ""
	}
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || n > 255 {
			return ""
		}
	}
	return parts[0] + "." + parts[1]
}

func deriveSubnet(db queryer, slot string) string {
	var query string
	var args []any
	if slot == slotAwg1 {
		query = "SELECT ip FROM users UNION SELECT ip FROM peers WHERE slot = ?"
		args = []any{slot}
	} else {
		query = "SELECT ip FROM peers WHERE slot = ?"
		args = []any{slot}
	}
	rows, err := db.Query(query, args...)
	if err != nil {
		return ""
	}
	defer rows.Close()
	for rows.Next() {
		var ip string
		if rows.Scan(&ip) != nil {
			continue
		}
		if sub := subnetFromAddress(ip); sub != "" {
			return sub
		}
	}
	return ""
}

func readListenPort(confFile string) int {
	raw, err := os.ReadFile(confFile)
	if err != nil {
		return 0
	}
	iface := pPeerSplit.Split(string(raw), 2)[0]
	m := regexp.MustCompile(`(?m)^\s*ListenPort\s*=\s*(\d+)`).FindStringSubmatch(iface)
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	if n < 1 || n > 65535 {
		return 0
	}
	return n
}

func readIfaceAddress(confFile string) string {
	raw, err := os.ReadFile(confFile)
	if err != nil {
		return ""
	}
	iface := pPeerSplit.Split(string(raw), 2)[0]
	m := regexp.MustCompile(`(?m)^\s*Address\s*=\s*([^\s]+)`).FindStringSubmatch(iface)
	if m == nil {
		return ""
	}
	return m[1]
}

// serverPublicKeyFor отдаёт публичный ключ канала. Для awg1 — как раньше, из
// server_public.key; у SEN он сохранён в slots при создании.
func (s *Server) serverPublicKeyFor(slot string) (string, error) {
	if s.ifaceFor(slot) == s.defaultSlotName() {
		return s.getServerPublicKey()
	}
	sl, ok := s.slotByName(slot)
	if !ok {
		return "", fmt.Errorf("канал %s не найден", s.ifaceFor(slot))
	}
	if sl.PubKey != "" {
		return sl.PubKey, nil
	}
	priv, err := os.ReadFile(s.privKeyFileFor(slot))
	if err != nil {
		return "", fmt.Errorf("ключ канала %s не найден", sl.Name)
	}
	r := runCmdIn(strings.TrimSpace(string(priv)), "awg", "pubkey")
	if !r.ok() {
		return "", fmt.Errorf("awg pubkey для канала %s завершился с ошибкой", sl.Name)
	}
	return strings.TrimSpace(r.Stdout), nil
}

// ───────── API-представление ─────────

// slotView — представление канала для API. endpoint — реальный адрес сервера
// (ServerIP + listen_port), не CLIENT_ENDPOINT: адрес релея нужен только ключам vpn://.
func (s *Server) slotView(name string) (ob, error) {
	sl, ok := s.slotByName(name)
	if !ok {
		return nil, httpErr(404, "Канал не найден")
	}
	st := s.interfaceStatusFor(sl.Name)
	pub, _ := s.serverPublicKeyFor(sl.Name)
	cfg := s.cfg()
	port := sl.ListenPort
	if port == 0 {
		port = s.listenPortFor(sl.Name)
	}
	return ob{
		{"name", sl.Name}, {"kind", sl.Kind}, {"listen_port", port}, {"subnet", sl.Subnet},
		{"public_key", pub}, {"state", sl.State}, {"created_at", sl.CreatedAt},
		{"up", st.Up}, {"peers", st.Peers},
		{"endpoint", endpointHP(cfg.ServerIP, port)},
	}, nil
}

func (s *Server) slotsView() []any {
	out := []any{}
	for _, name := range s.slotNames() {
		if v, err := s.slotView(name); err == nil {
			out = append(out, v)
		}
	}
	return out
}

// ───────── создание и правка ─────────

var reSubnet = regexp.MustCompile(`^\d{1,3}\.\d{1,3}$`)

// Ротация ключа SEN меняет только PrivateKey в [Interface]: остальные строки (Address,
// ListenPort, MTU, obfuscation, I1) остаются как были. [Peer]-блоки не трогаем.
var (
	reSlotPrivateKey = regexp.MustCompile(`(?m)^[ \t]*PrivateKey[ \t]*=[^\n]*`)
	reSlotInterface  = regexp.MustCompile(`(?m)^\[Interface\][ \t]*$`)
)

// writeFileAtomic — временный файл рядом с целевым и rename: при сбое записи старый файл
// остаётся целым. Права 0600 — conf и приватные ключи каналов.
func writeFileAtomic(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// replaceSlotPrivateKey — заменить только PrivateKey в [Interface], сохранив всё
// остальное байт-в-байт (включая [Peer]-блоки, если они есть).
func replaceSlotPrivateKey(conf, priv string) string {
	line := "PrivateKey = " + priv
	if loc := pPeerSplit.FindStringIndex(conf); loc != nil {
		return replacePrivateKeyInIface(conf[:loc[0]], line) + conf[loc[0]:]
	}
	return replacePrivateKeyInIface(conf, line)
}

func replacePrivateKeyInIface(iface, line string) string {
	if reSlotPrivateKey.MatchString(iface) {
		return reSlotPrivateKey.ReplaceAllLiteralString(iface, line)
	}
	if reSlotInterface.MatchString(iface) {
		return reSlotInterface.ReplaceAllLiteralString(iface, "[Interface]\n"+line)
	}
	if iface == "" {
		return "[Interface]\n" + line + "\n"
	}
	return "[Interface]\n" + line + "\n" + iface
}

func validSubnet(v string) bool {
	if !reSubnet.MatchString(v) {
		return false
	}
	parts := strings.Split(v, ".")
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 254 || strconv.Itoa(n) != p {
			return false
		}
	}
	return true
}

func (s *Server) subnetUsed(except, subnet string) bool {
	for _, name := range s.slotNames() {
		if name == except {
			continue
		}
		if sl, ok := s.slotByName(name); ok && sl.Subnet == subnet {
			return true
		}
	}
	return false
}

func (s *Server) portUsed(except string, port int) bool {
	for _, name := range s.slotNames() {
		if name == except {
			continue
		}
		if sl, ok := s.slotByName(name); ok && sl.ListenPort == port {
			return true
		}
	}
	return false
}

func (s *Server) nextFreePort() int {
	for p := 51821; p <= 65535; p++ {
		if !s.portUsed("", p) {
			return p
		}
	}
	return 0
}

// senEnvPort — SEN_PORT из окружения (его пишет install.sh в cli.env). 0 — значение
// не задано или испорчено: тогда работает обычный перебор nextFreePort.
func senEnvPort() int {
	v := strings.TrimSpace(envOr("SEN_PORT", ""))
	if v == "" {
		return 0
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || n > 65535 {
		return 0
	}
	return n
}

// senEnvSubnet — SEN_SUBNET из окружения: октет («10» → «10.10») или готовая
// подсеть («10.10»). Пусто — значения нет или оно невалидно.
func senEnvSubnet() string {
	v := strings.TrimSpace(envOr("SEN_SUBNET", ""))
	if v == "" {
		return ""
	}
	if n, err := strconv.Atoi(v); err == nil {
		if n < 1 || n > 254 {
			return ""
		}
		return "10." + strconv.Itoa(n)
	}
	if validSubnet(v) {
		return v
	}
	return ""
}

// hasSenSlot — в базе уже есть хотя бы один SEN-канал. SEN_PORT/SEN_SUBNET из
// cli.env относятся только к первому: у следующих каналов свои порт и подсеть.
func (s *Server) hasSenSlot() bool {
	var n int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM slots WHERE kind = ?", slotSEN).Scan(&n); err != nil {
		return false
	}
	return n > 0
}

func (s *Server) nextFreeSubnet() string {
	for c := 10; c <= 254; c++ {
		sub := "10." + strconv.Itoa(c)
		if !s.subnetUsed("", sub) {
			return sub
		}
	}
	return ""
}

func (s *Server) defaultKeyPair() (string, string, error) {
	priv, err := runShell("umask 077 && awg genkey")
	if err != nil {
		return "", "", err
	}
	r := runCmdIn(priv, "awg", "pubkey")
	if !r.ok() {
		return "", "", fmt.Errorf("awg pubkey завершился с ошибкой")
	}
	return priv, strings.TrimSpace(r.Stdout), nil
}

func (s *Server) newKeyPair() (string, string, error) {
	if s.keyGenFn != nil {
		return s.keyGenFn()
	}
	return s.defaultKeyPair()
}

// paramLines — строки обфускации из [Interface] awg1.conf: новый канал получает те же
// значения, что уже приняло ядро. ListenPort/Address/PrivateKey и awg-quick-ключи не
// копируются.
func (s *Server) paramLines() []string {
	raw, err := os.ReadFile(s.confPathFor(s.defaultSlotName()))
	if err != nil {
		return nil
	}
	iface := pPeerSplit.Split(string(raw), 2)[0]
	keep := map[string]bool{}
	for _, k := range append([]string{"Jc", "Jmin", "Jmax", "S1", "S2", "S3", "S4", "H1", "H2", "H3", "H4", "I1", "I2", "I3", "I4", "I5"}, AWG3Keys...) {
		keep[k] = true
	}
	var out []string
	for _, line := range strings.Split(iface, "\n") {
		key := strings.TrimSpace(strings.SplitN(line, "=", 2)[0])
		if keep[key] {
			out = append(out, strings.TrimRight(line, " \t\r"))
		}
	}
	return out
}

// buildSlotConf — [Interface] нового SEN-канала. Пиры допишет rebuildConfFor.
func (s *Server) buildSlotConf(priv, subnet string, port int) string {
	var b strings.Builder
	b.WriteString("[Interface]\n")
	b.WriteString("PrivateKey = " + priv + "\n")
	b.WriteString("Address = " + subnet + ".0.1/16\n")
	b.WriteString("ListenPort = " + strconv.Itoa(port) + "\n")
	mtu := s.cfg().MTU
	if mtu <= 0 {
		mtu = DefaultMTU
	}
	b.WriteString("MTU = " + strconv.Itoa(mtu) + "\n")
	for _, line := range s.paramLines() {
		b.WriteString(line + "\n")
	}
	return b.String()
}

// upsertSlot создаёт канал (kind=sen) или меняет порт/подсеть существующего.
func (s *Server) upsertSlot(name, kind string, port int, subnet string) (*Slot, error) {
	if !reName.MatchString(name) {
		return nil, httpErr(400, "Имя: буквы, цифры, _ и -, до 32 символов")
	}
	if len(name) > 15 {
		return nil, httpErr(400, "Имя канала: до 15 символов — это имя интерфейса Linux")
	}
	if sl, err := s.slotFromDB(name); err == nil && sl != nil {
		return s.updateSlot(sl, port, subnet)
	}
	if name == s.defaultSlotName() {
		return nil, httpErr(409, "Канал awg1 создаётся установщиком")
	}
	if kind == "" {
		kind = slotSEN
	}
	if kind != slotSEN {
		return nil, httpErr(400, "kind: sen")
	}
	// Первому SEN-каналу установщик готовит порт/подсеть в cli.env: предпочитаем их,
	// но только свободные. Дальше — обычный перебор; явные port/subnet важнее env.
	firstSen := !s.hasSenSlot()
	if subnet == "" {
		if firstSen {
			if sub := senEnvSubnet(); sub != "" && !s.subnetUsed(name, sub) {
				subnet = sub
			}
		}
		if subnet == "" {
			subnet = s.nextFreeSubnet()
			if subnet == "" {
				return nil, httpErr(409, "Свободных подсетей не осталось")
			}
		}
	}
	if !validSubnet(subnet) {
		return nil, httpErr(400, "subnet: два октета IPv4, например 10.10")
	}
	if s.subnetUsed(name, subnet) {
		return nil, httpErr(409, "Подсеть уже занята другим каналом")
	}
	if port == 0 {
		if firstSen {
			if p := senEnvPort(); p != 0 && !s.portUsed(name, p) {
				port = p
			}
		}
		if port == 0 {
			port = s.nextFreePort()
			if port == 0 {
				return nil, httpErr(409, "Свободных портов не осталось")
			}
		}
	}
	if port < 1 || port > 65535 {
		return nil, httpErr(400, "listen_port: целое число от 1 до 65535")
	}
	if s.portUsed(name, port) {
		return nil, httpErr(409, "Порт уже занят другим каналом")
	}

	priv, pub, err := s.newKeyPair()
	if err != nil {
		return nil, httpErr(500, "не удалось сгенерировать ключи канала: "+err.Error())
	}
	privFile := filepath.Join(s.confDir, name+"_private.key")
	if err := os.WriteFile(privFile, []byte(priv+"\n"), 0o600); err != nil {
		return nil, err
	}
	conf := s.buildSlotConf(priv, subnet, port)
	if err := os.WriteFile(s.confPathFor(name), []byte(conf), 0o600); err != nil {
		return nil, err
	}
	sl := &Slot{Name: name, Kind: kind, ListenPort: port, Subnet: subnet,
		PrivKeyFile: privFile, PubKey: pub, State: "down", CreatedAt: time.Now().Unix()}
	if _, err := s.db.Exec(`INSERT INTO slots (name, kind, listen_port, subnet, priv_key_file, pub_key, state, created_at)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		sl.Name, sl.Kind, sl.ListenPort, sl.Subnet, sl.PrivKeyFile, sl.PubKey, sl.State, sl.CreatedAt); err != nil {
		return nil, err
	}
	s.cacheSlot(sl)
	s.ensureI1For(name)
	s.log.Info("slot created", "slot", name, "port", port, "subnet", subnet)
	return sl, nil
}

func (s *Server) updateSlot(sl *Slot, port int, subnet string) (*Slot, error) {
	if sl.Kind == slotVPN && sl.Name == s.defaultSlotName() {
		// Порт/подсеть awg1 задаёт установщик; менять их через API — отдельная задача.
		return nil, httpErr(409, "Канал awg1 правится установщиком")
	}
	if subnet != "" && subnet != sl.Subnet {
		if !validSubnet(subnet) {
			return nil, httpErr(400, "subnet: два октета IPv4, например 10.10")
		}
		if s.subnetUsed(sl.Name, subnet) {
			return nil, httpErr(409, "Подсеть уже занята другим каналом")
		}
		var n int
		if err := s.db.QueryRow("SELECT COUNT(*) FROM peers WHERE slot = ?", sl.Name).Scan(&n); err != nil {
			return nil, err
		}
		if n > 0 {
			return nil, httpErr(409, "В канале есть пиры — подсеть не сменить")
		}
		if err := rewriteConfLine(s.confPathFor(sl.Name), "Address", subnet+".0.1/16"); err != nil {
			return nil, err
		}
		sl.Subnet = subnet
	}
	if port > 0 && port != sl.ListenPort {
		if port < 1 || port > 65535 {
			return nil, httpErr(400, "listen_port: целое число от 1 до 65535")
		}
		if s.portUsed(sl.Name, port) {
			return nil, httpErr(409, "Порт уже занят другим каналом")
		}
		if err := rewriteConfLine(s.confPathFor(sl.Name), "ListenPort", strconv.Itoa(port)); err != nil {
			return nil, err
		}
		sl.ListenPort = port
	}
	if _, err := s.db.Exec("UPDATE slots SET listen_port = ?, subnet = ? WHERE name = ?",
		sl.ListenPort, sl.Subnet, sl.Name); err != nil {
		return nil, err
	}
	s.cacheSlot(sl)
	if sl.State == "up" {
		if err := s.restartAwgFor(sl.Name); err != nil {
			return nil, httpErr(500, err.Error())
		}
	}
	return sl, nil
}

// rotateSlotKey — структурная ротация SEN: новый приватный ключ при том же порту,
// подсети, obfuscation и I1. Канал только down и без пиров; awg1 не поддерживается.
func (s *Server) rotateSlotKey(name string) (*Slot, error) {
	if name == s.defaultSlotName() {
		return nil, httpErr(409, "Канал awg1 правится установщиком — его ключ не меняется")
	}
	sl, err := s.slotFromDB(name)
	if err != nil || sl == nil {
		return nil, httpErr(404, "Канал не найден")
	}
	if sl.Kind != slotSEN {
		return nil, httpErr(409, "Ключ меняется только у SEN-канала")
	}
	if sl.State != "down" {
		return nil, httpErr(409, "Канал поднят — останови его перед сменой ключа")
	}
	var peers int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM peers WHERE slot = ?", sl.Name).Scan(&peers); err != nil {
		return nil, httpErr(500, "не удалось проверить пиры канала: "+err.Error())
	}
	if peers > 0 {
		return nil, httpErr(409, "В канале есть пиры — сначала удали их, потом меняй ключ")
	}

	// Сначала ключи и чтение старого состояния: до успешной генерации файлы не трогаем.
	priv, pub, err := s.newKeyPair()
	if err != nil {
		return nil, httpErr(500, "не удалось сгенерировать ключи канала: "+err.Error())
	}
	confFile := s.confPathFor(sl.Name)
	keyFile := sl.PrivKeyFile
	if keyFile == "" {
		keyFile = s.privKeyFileFor(sl.Name)
	}
	oldConf, err := os.ReadFile(confFile)
	if err != nil {
		return nil, httpErr(500, "не удалось прочитать conf канала: "+err.Error())
	}
	oldKey, err := os.ReadFile(keyFile)
	if err != nil {
		return nil, httpErr(500, "не удалось прочитать ключ канала: "+err.Error())
	}
	newConf := []byte(replaceSlotPrivateKey(string(oldConf), priv))

	// Атомарно меняем ключ, затем conf; при сбое второго/БД возвращаем оба старых файла,
	// чтобы не оставить канал с новым ключом и старым pub в slots.
	if err := writeFileAtomic(keyFile, []byte(priv+"\n")); err != nil {
		return nil, httpErr(500, "не удалось записать ключ канала: "+err.Error())
	}
	if err := writeFileAtomic(confFile, newConf); err != nil {
		if rerr := writeFileAtomic(keyFile, oldKey); rerr != nil {
			s.log.Error("rotate key rollback failed", "slot", sl.Name, "error", rerr)
		}
		return nil, httpErr(500, "не удалось записать conf канала: "+err.Error())
	}
	if _, err := s.db.Exec("UPDATE slots SET priv_key_file = ?, pub_key = ? WHERE name = ?",
		keyFile, pub, sl.Name); err != nil {
		if rerr := writeFileAtomic(keyFile, oldKey); rerr != nil {
			s.log.Error("rotate key rollback failed", "slot", sl.Name, "error", rerr)
		}
		if rerr := writeFileAtomic(confFile, oldConf); rerr != nil {
			s.log.Error("rotate conf rollback failed", "slot", sl.Name, "error", rerr)
		}
		return nil, httpErr(500, "не удалось сохранить ключ канала: "+err.Error())
	}
	sl.PrivKeyFile = keyFile
	sl.PubKey = pub
	s.cacheSlot(sl)
	s.log.Info("slot key rotated", "slot", sl.Name)
	return sl, nil
}

func rewriteConfLine(confFile, key, value string) error {
	raw, err := os.ReadFile(confFile)
	if err != nil {
		return err
	}
	re := regexp.MustCompile(`(?m)^\s*` + key + `\s*=.*$`)
	if re.Match(raw) {
		raw = re.ReplaceAll(raw, []byte(key+" = "+value))
	} else {
		raw = regexp.MustCompile(`(?m)^\[Interface\]\s*$`).ReplaceAll(raw, []byte("[Interface]\n"+key+" = "+value))
	}
	return os.WriteFile(confFile, raw, 0o600)
}

func (s *Server) setSlotState(name, state string) {
	if _, err := s.db.Exec("UPDATE slots SET state = ? WHERE name = ?", state, name); err != nil {
		s.log.Error("slot state update failed", "slot", name, "error", err)
	}
	s.slotsMu.Lock()
	if sl, ok := s.slots[name]; ok {
		sl.State = state
	}
	s.slotsMu.Unlock()
}

func (s *Server) startSlot(name string) (ob, error) {
	sl, ok := s.slotByName(name)
	if !ok {
		return nil, httpErr(404, "Канал не найден")
	}
	if _, err := s.startInterfaceFor(sl.Name); err != nil {
		return nil, httpErr(500, err.Error())
	}
	s.setSlotState(sl.Name, "up")
	return s.slotView(sl.Name)
}

func (s *Server) stopSlot(name string) (ob, error) {
	sl, ok := s.slotByName(name)
	if !ok {
		return nil, httpErr(404, "Канал не найден")
	}
	if s.interfaceStatusFor(sl.Name).Up {
		if r := runCmd("awg-quick", "down", s.ifaceFor(sl.Name)); !r.ok() {
			return nil, httpErr(500, "awg-quick down failed: "+r.Stderr)
		}
	}
	s.setSlotState(sl.Name, "down")
	// tc исчезает вместе с интерфейсом, но ifb и nft-таблица канала остаются — убираем
	// только своё, правила других каналов не трогаем.
	s.shaping.RemoveFor(sl.Name)
	s.log.Info("slot down", "slot", sl.Name)
	return s.slotView(sl.Name)
}
