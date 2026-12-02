package ctrl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"math"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Честное деление канала между устройствами (CAKE) + автоподстройка по RFC 6057.
//
// Схема на каждый канал (awg1, sen0, …):
//   загрузка (к клиенту)   — CAKE root на интерфейсе канала, dual-dsthost, diffserv3
//   отдача (от клиента)    — ingress интерфейса → свой ifb, CAKE dual-srchost, besteffort
//   тяжёлые при перегрузке — DSCP CS1 (bulk-tin CAKE) через nft-таблицу канала
//   с меткой «торренты»   — туда же, пока метка висит (см. torrent.go), независимо от перегрузки
//
// Имена у awg1 прежние: ifb-awg и nft-таблица awg_shape. Для SEN — свои ifb-sen0 и
// awg_shape_sen0: каналы не делят ни qdisc, ни набор «тяжёлых», ни таблицу nft, поэтому
// применение/очистка одного не трогает правила другого.
//
// Ничего не пишет в conf (PostUp не трогаем): всё применяется из процесса и
// идемпотентно. Правила tc пропадают вместе с интерфейсом, поэтому Apply зовётся на
// старте, после restartAwg()/startInterface() и из страховочной проверки в цикле.
//
// Сэмплер только КЛАССИФИЦИРУЕТ. Он никого не удаляет и не отключает — ни по времени,
// ни по неактивности (правило проекта: удаление только по явному списку от панели).

type ShapingSettings struct {
	Enabled  bool `json:"enabled"`
	DownMbit int  `json:"downMbit"`
	UpMbit   int  `json:"upMbit"`
	Auto     bool `json:"auto"`
}

type QdiscStats struct {
	Packets float64 `json:"packets"`
	Bytes   float64 `json:"bytes"`
	Drops   float64 `json:"drops"`
	Backlog float64 `json:"backlog"`
}

type ShapingStatus struct {
	Slot      string          `json:"slot"`
	Settings  ShapingSettings `json:"settings"`
	Active    bool            `json:"active"`
	Congested bool            `json:"congested"`
	Heavy     []string        `json:"heavy"`
	Devices   int             `json:"devices"`
	RateDown  float64         `json:"rateDown"`
	RateUp    float64         `json:"rateUp"`
	Down      *QdiscStats     `json:"down,omitempty"`
	Up        *QdiscStats     `json:"up,omitempty"`
}

const (
	congestOn      = 0.85 // доля ширины, выше которой канал считается перегруженным
	congestOff     = 0.70 // и ниже которой перегрузка снимается (гистерезис)
	activeMbit     = 0.1  // меньше — устройство не считается активным
	heavyMult      = 1.5  // тяжёлое: ≥ 1.5 честных долей…
	heavyMinFrac   = 0.05 // …и не меньше 5% ширины канала
	checkEvery     = 3    // страховочная проверка qdisc — раз в N тиков
	ifbAwg1Name    = "ifb-awg"
	shapeTableAwg1 = "awg_shape"
	maxIfaceLen    = 15 // ограничение имени интерфейса Linux
)

// Окна и пороги; переопределение через env — только для тестов на стенде.
func envNum(key string, def float64) float64 {
	if v := os.Getenv(key); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil && f > 0 {
			return f
		}
	}
	return def
}

// identSuffix — имя канала в виде, допустимом без кавычек в nft-идентификаторе и в имени
// интерфейса. Дефис приходится заменять, поэтому при изменении добавляем короткий хеш:
// «a-b» и «a_b» не должны делить одну nft-таблицу (иначе очистка одного снесла бы правила
// другого).
func identSuffix(slot string) string {
	clean := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_':
			return r
		}
		return '_'
	}, slot)
	if clean != slot {
		clean += "_" + shortHash(slot)
	}
	return clean
}

func shortHash(s string) string {
	h := fnv.New32a()
	h.Write([]byte(s))
	return fmt.Sprintf("%04x", h.Sum32()&0xffff)
}

// ifbNameFor: awg1 сохраняет прежнее имя ifb-awg; остальные каналы получают ifb-<slot>.
// Длина ограничена 15 символами — это имя интерфейса Linux.
func ifbNameFor(slot string) string {
	if slot == slotAwg1 {
		return ifbAwg1Name
	}
	name := "ifb-" + identSuffix(slot)
	if len(name) <= maxIfaceLen {
		return name
	}
	h := shortHash(slot)
	keep := maxIfaceLen - len("ifb-") - len(h) - 1
	if keep < 1 {
		keep = 1
	}
	return "ifb-" + name[len("ifb-"):len("ifb-")+keep] + "_" + h
}

func shapeTableFor(slot string) string {
	if slot == slotAwg1 {
		return shapeTableAwg1
	}
	return shapeTableAwg1 + "_" + identSuffix(slot)
}

type tick struct{ dt, bytes float64 }

type peerCounters struct {
	IP     string
	Rx, Tx float64
}

// orderedSet — множество с порядком вставки (JS Set): порядок попадает в nft-скрипт.
type orderedSet struct {
	keys []string
	m    map[string]bool
}

func newOrderedSet() *orderedSet        { return &orderedSet{m: map[string]bool{}} }
func (o *orderedSet) has(k string) bool { return o.m[k] }
func (o *orderedSet) add(k string) {
	if !o.m[k] {
		o.m[k] = true
		o.keys = append(o.keys, k)
	}
}
func (o *orderedSet) del(k string) {
	if !o.m[k] {
		return
	}
	delete(o.m, k)
	for i, x := range o.keys {
		if x == k {
			o.keys = append(o.keys[:i], o.keys[i+1:]...)
			break
		}
	}
}
func (o *orderedSet) clear()         { o.keys, o.m = nil, map[string]bool{} }
func (o *orderedSet) list() []string { return append([]string(nil), o.keys...) }
func (o *orderedSet) size() int      { return len(o.keys) }

// shapingState — состояние сэмплера одного канала: счётчики, окно, «тяжёлые».
type shapingState struct {
	prev       map[string][2]float64
	history    map[string][]tick
	histOrder  []string
	totals     []tick
	heavy      *orderedSet
	applied    *orderedSet // что сейчас стоит в nft-наборе канала: тяжёлые ∪ с меткой торрента
	congested  bool
	lastRateDn float64
	lastRateUp float64
	lastTickAt time.Time
	tickNo     int
	lastError  string
}

func newShapingState() *shapingState {
	return &shapingState{
		prev: map[string][2]float64{}, history: map[string][]tick{},
		heavy: newOrderedSet(), applied: newOrderedSet(),
	}
}

type Shaping struct {
	s *Server

	opMu sync.Mutex // сериализует tc/nft: два параллельных Apply дали бы полусобранные qdisc

	mu     sync.Mutex // состояние сэмплеров по каналам
	states map[string]*shapingState

	windowTicks int
	sampleS     float64
	started     bool
}

func newShaping(s *Server) *Shaping {
	sampleS := envNum("SHAPE_SAMPLE_S", 10)
	windowS := envNum("SHAPE_WINDOW_S", 600)
	return &Shaping{
		s: s, states: map[string]*shapingState{},
		sampleS: sampleS, windowTicks: int(math.Max(3, math.Round(windowS/sampleS))),
	}
}

// stateLocked — состояние канала; вызывать под h.mu.
func (h *Shaping) stateLocked(slot string) *shapingState {
	if h.states == nil {
		h.states = map[string]*shapingState{}
	}
	st, ok := h.states[slot]
	if !ok {
		st = newShapingState()
		h.states[slot] = st
	}
	return st
}

func (h *Shaping) Settings() ShapingSettings {
	s := h.s
	down, _ := strconv.Atoi(s.getCfg("shapeDownMbit", "0"))
	up, _ := strconv.Atoi(s.getCfg("shapeUpMbit", "0"))
	return ShapingSettings{
		Enabled:  s.getCfg("shapeEnabled", "0") == "1",
		DownMbit: down, UpMbit: up,
		Auto: s.getCfg("shapeAuto", "1") == "1",
	}
}

func (h *Shaping) save(st ShapingSettings) {
	b := func(v bool) string {
		if v {
			return "1"
		}
		return "0"
	}
	h.s.setCfg("shapeEnabled", b(st.Enabled))
	h.s.setCfg("shapeDownMbit", strconv.Itoa(st.DownMbit))
	h.s.setCfg("shapeUpMbit", strconv.Itoa(st.UpMbit))
	h.s.setCfg("shapeAuto", b(st.Auto))
}

func (h *Shaping) noteError(slot string, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	st := h.stateLocked(slot)
	if m := err.Error(); m != st.lastError { // одинаковую ошибку в лог не спамим
		h.s.log.Warn("shaping[" + slot + "]: " + m)
		st.lastError = m
	}
}

func (h *Shaping) overhead() int {
	if v := os.Getenv("SHAPE_OVERHEAD"); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil && f >= 0 {
			return int(f)
		}
	}
	return 60 + h.s.cfg().Params.S4
}

func shExec(name string, args ...string) (string, error) {
	return runCtx(15*time.Second, name, args...)
}

// toolErr — понятная причина вместо «exec: …: executable file not found», когда на
// сервере нет tc/nft/ip. Паники здесь быть не должно: шейпинг/торрент не критичны для VPN.
func toolErr(tool string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, exec.ErrNotFound) || strings.Contains(err.Error(), "executable file not found") {
		return fmt.Errorf("%s не найден в PATH (проверьте пакет iproute2/nftables)", tool)
	}
	return err
}

func shExecStdin(name string, args []string, input string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	var se bytes.Buffer
	cmd.Stderr = &se
	cmd.Stdin = strings.NewReader(input)
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(se.String())
		if msg == "" {
			return fmt.Errorf("%s: %w", name, err)
		}
		return fmt.Errorf("%s: %s", name, msg)
	}
	return nil
}

// nftScript — таблица канала. add+delete в одной транзакции: таблица пересоздаётся
// атомарно, без окна без правил, и трогает только свой канал.
func (h *Shaping) nftScript(slot string, heavy []string) string {
	elements := ""
	if len(heavy) > 0 {
		elements = "\n        elements = { " + strings.Join(heavy, ", ") + " }"
	}
	table := shapeTableFor(slot)
	return "\nadd table inet " + table + "\ndelete table inet " + table + "\ntable inet " + table + " {\n" +
		"    set heavy {\n        type ipv4_addr" + elements + "\n    }\n" +
		"    chain postrouting {\n        type filter hook postrouting priority -150; policy accept;\n" +
		"        oifname \"" + h.s.ifaceFor(slot) + "\" ip daddr @heavy ip dscp set cs1\n    }\n}\n"
}

func (h *Shaping) nftApply(slot string, heavy []string) error {
	return toolErr("nft", shExecStdin("nft", []string{"-f", "-"}, h.nftScript(slot, heavy)))
}

func (h *Shaping) hasCake(dev string) bool {
	out, err := shExec("tc", "qdisc", "show", "dev", dev, "root")
	return err == nil && strings.Contains(out, "cake")
}

func (h *Shaping) hasIngressRedirect(slot string) bool {
	out, err := shExec("tc", "filter", "show", "dev", h.s.ifaceFor(slot), "parent", "ffff:")
	return err == nil && strings.Contains(out, "mirred")
}

func (h *Shaping) applyNow(slot string) error {
	st := h.Settings()
	if !st.Enabled || st.DownMbit <= 0 || st.UpMbit <= 0 {
		h.removeNow(slot)
		return nil
	}
	iface := h.s.ifaceFor(slot)
	ifb := ifbNameFor(slot)
	oh := strconv.Itoa(h.overhead())

	// Загрузка (к клиенту). replace = change, если qdisc уже стоит: скорость меняется на лету.
	if _, err := shExec("tc", "qdisc", "replace", "dev", iface, "root", "cake",
		"bandwidth", fmt.Sprintf("%dmbit", st.DownMbit), "diffserv3", "dual-dsthost", "overhead", oh); err != nil {
		return toolErr("tc", err)
	}
	// Отдача (от клиента): зеркалим входящий трафик канала на его собственный ifb и делим там.
	if _, err := shExec("ip", "link", "show", ifb); err != nil {
		if _, err := shExec("ip", "link", "add", ifb, "type", "ifb"); err != nil {
			return toolErr("ip", err)
		}
	}
	if _, err := shExec("ip", "link", "set", ifb, "up"); err != nil {
		return toolErr("ip", err)
	}
	if _, err := shExec("tc", "qdisc", "replace", "dev", ifb, "root", "cake",
		"bandwidth", fmt.Sprintf("%dmbit", st.UpMbit), "besteffort", "dual-srchost", "overhead", oh); err != nil {
		return toolErr("tc", err)
	}
	if !h.hasIngressRedirect(slot) {
		shExec("tc", "qdisc", "del", "dev", iface, "ingress") // ошибки игнорируем
		if _, err := shExec("tc", "qdisc", "add", "dev", iface, "handle", "ffff:", "ingress"); err != nil {
			return toolErr("tc", err)
		}
		if _, err := shExec("tc", "filter", "add", "dev", iface, "parent", "ffff:", "protocol", "all", "prio", "1",
			"matchall", "action", "mirred", "egress", "redirect", "dev", ifb); err != nil {
			return toolErr("tc", err)
		}
	}
	heavy := h.desired(slot)
	if err := h.nftApply(slot, heavy); err != nil {
		return err
	}
	h.mu.Lock()
	state := h.stateLocked(slot)
	state.applied = setOf(heavy)
	state.lastError = ""
	h.mu.Unlock()
	h.s.log.Info("shaping applied", "slot", slot, "down", st.DownMbit, "up", st.UpMbit, "overhead", oh, "heavy", len(heavy))
	return nil
}

// removeNow снимает только правила своего канала: qdisc/ingress на его интерфейсе, его
// ifb и его nft-таблицу. Чужие каналы не трогаются.
func (h *Shaping) removeNow(slot string) {
	iface := h.s.ifaceFor(slot)
	shExec("tc", "qdisc", "del", "dev", iface, "root")
	shExec("tc", "qdisc", "del", "dev", iface, "ingress")
	shExec("ip", "link", "del", ifbNameFor(slot))
	shExec("nft", "delete", "table", "inet", shapeTableFor(slot))
	h.mu.Lock()
	state := h.stateLocked(slot)
	state.heavy.clear()
	state.applied.clear()
	state.history, state.histOrder, state.prev = map[string][]tick{}, nil, map[string][2]float64{}
	state.totals = nil
	state.congested = false
	h.mu.Unlock()
}

// ApplyFor не бросает: отсутствие tc/nft/модуля не должно валить awg-ctrl (в отличие от
// ensureInterfaceUp). Канал, которого ещё нет в ядре, пропускаем: tc-команды всё равно
// некуда применить, а при подъёме интерфейса ApplyFor позовут снова.
func (h *Shaping) ApplyFor(slot string) {
	// Погашенный SEN не трогаем, только пока шейпинг включён: при выключении removeNow
	// полезен и для него (уберёт залипшие ifb/nft, если канал успел погаснуть).
	if h.Settings().Enabled && slot != h.s.defaultSlotName() && !h.s.interfaceStatusFor(slot).Up {
		return
	}
	h.opMu.Lock()
	err := h.applyNow(slot)
	h.opMu.Unlock()
	if err != nil {
		h.noteError(slot, err)
	}
}

// Apply — все каналы. Так старт и рестарт не оставляют SEN без шейпинга.
func (h *Shaping) Apply() {
	for _, slot := range h.s.slotNames() {
		h.ApplyFor(slot)
	}
}

// RemoveFor — явная очистка одного канала (например, канал погасили).
func (h *Shaping) RemoveFor(slot string) {
	h.opMu.Lock()
	h.removeNow(slot)
	h.opMu.Unlock()
}

// Update сохраняет настройки и применяет их ко всем каналам; ошибку применения отдаёт
// вызывающему — пользователю нужна честная причина, а не молчаливый warn. Ширина канала
// общая для сервера, но правила у каждого канала свои.
func (h *Shaping) Update(st ShapingSettings) error {
	h.save(st)
	var firstErr error
	for _, slot := range h.s.slotNames() {
		// Включённый шейпинг на погашенный SEN-интерфейс не поставить — применим при
		// подъёме. Выключение (removeNow) от интерфейса не зависит, его делаем всегда.
		if st.Enabled && slot != h.s.defaultSlotName() && !h.s.interfaceStatusFor(slot).Up {
			continue
		}
		h.opMu.Lock()
		err := h.applyNow(slot)
		h.opMu.Unlock()
		if err != nil {
			h.noteError(slot, err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		h.mu.Lock()
		h.stateLocked(slot).lastError = ""
		h.mu.Unlock()
	}
	return firstErr
}

// desired — кого держать в фоновом классе: тяжёлые (порядок сэмплера) и, следом, устройства
// с меткой «торренты» своего канала. Метку ставит и снимает nft (таймаут), поэтому
// сверяемся каждый тик.
func (h *Shaping) desired(slot string) []string {
	h.mu.Lock()
	out := setOf(h.stateLocked(slot).heavy.list())
	h.mu.Unlock()
	for _, ip := range h.s.torrent.SeenListFor(slot) {
		out.add(ip)
	}
	return out.list()
}

func setOf(list []string) *orderedSet {
	o := newOrderedSet()
	for _, k := range list {
		o.add(k)
	}
	return o
}

// syncNft — привести nft-набор канала к desired(); без изменений nft не трогаем.
func (h *Shaping) syncNft(slot string) {
	want := h.desired(slot)
	h.mu.Lock()
	state := h.stateLocked(slot)
	same := len(want) == state.applied.size()
	for _, ip := range want {
		same = same && state.applied.has(ip)
	}
	h.mu.Unlock()
	if same {
		return
	}
	h.opMu.Lock()
	err := h.nftApply(slot, want)
	h.opMu.Unlock()
	if err != nil {
		h.noteError(slot, err)
		return
	}
	h.mu.Lock()
	h.stateLocked(slot).applied = setOf(want)
	h.mu.Unlock()
}

// ───────── сэмплер (RFC 6057) ─────────

func (h *Shaping) pushTick(arr []tick, t tick) []tick {
	arr = append(arr, t)
	for len(arr) > h.windowTicks {
		arr = arr[1:]
	}
	return arr
}

func mbit(arr []tick) float64 {
	var dt, by float64
	for _, t := range arr {
		dt += t.dt
		by += t.bytes
	}
	if dt <= 0 {
		return 0
	}
	return by * 8 / dt / 1e6
}

func (h *Shaping) readPeers(slot string) ([]peerCounters, error) {
	out, err := runCtx(10*time.Second, "awg", "show", h.s.ifaceFor(slot), "dump")
	if err != nil {
		return nil, err
	}
	var rows []peerCounters
	lines := strings.Split(out, "\n")
	if len(lines) > 0 {
		lines = lines[1:]
	}
	for _, l := range lines {
		f := strings.Split(l, "\t")
		if len(f) < 4 || f[0] == "" || f[3] == "" {
			continue
		}
		ip := strings.SplitN(strings.SplitN(f[3], ",", 2)[0], "/", 2)[0]
		rx, tx := 0.0, 0.0
		if len(f) > 5 {
			rx = orZero(jsNumber(f[5]))
		}
		if len(f) > 6 {
			tx = orZero(jsNumber(f[6]))
		}
		rows = append(rows, peerCounters{ip, rx, tx})
	}
	return rows, nil
}

func orZero(f float64) float64 {
	if math.IsNaN(f) {
		return 0
	}
	return f
}

func (h *Shaping) tickFor(slot string) {
	st := h.Settings()
	if !st.Enabled {
		return
	}
	// Погашенный SEN не опрашиваем: awg show на отсутствующем интерфейсе — это ошибка
	// каждые 10 секунд в никуда. Для awg1 поведение прежнее (его отсутствие — авария).
	if slot != h.s.defaultSlotName() && !h.s.interfaceStatusFor(slot).Up {
		return
	}
	now := time.Now()
	h.mu.Lock()
	state := h.stateLocked(slot)
	dt := h.sampleS
	if !state.lastTickAt.IsZero() {
		dt = now.Sub(state.lastTickAt).Seconds()
	}
	state.lastTickAt = now
	state.tickNo++
	tickNo := state.tickNo
	h.mu.Unlock()
	// В конце любого тика, в том числе пока окно не набралось: метка торрента не ждёт 10 минут.
	defer h.syncNft(slot)

	// Страховка: интерфейс могли поднять руками (awg-quick down/up) — qdisc тогда исчез.
	if tickNo%checkEvery == 0 && !h.hasCake(h.s.ifaceFor(slot)) {
		h.s.log.Warn("shaping: qdisc на интерфейсе пропал, применяю заново", "slot", slot)
		h.ApplyFor(slot)
	}

	peers, err := h.readPeers(slot)
	if err != nil {
		h.noteError(slot, err)
		return
	}

	h.mu.Lock()
	state = h.stateLocked(slot)
	var totalDown, totalUp float64
	seen := map[string]bool{}
	for _, p := range peers {
		seen[p.IP] = true
		before, had := state.prev[p.IP]
		// Счётчики ядра сбрасываются при down/up интерфейса и замене ключа пира →
		// отрицательная дельта = 0.
		dTx, dRx := 0.0, 0.0
		if had && p.Tx >= before[1] {
			dTx = p.Tx - before[1]
		}
		if had && p.Rx >= before[0] {
			dRx = p.Rx - before[0]
		}
		state.prev[p.IP] = [2]float64{p.Rx, p.Tx}
		totalDown += dTx
		totalUp += dRx
		if _, ok := state.history[p.IP]; !ok {
			state.histOrder = append(state.histOrder, p.IP)
		}
		state.history[p.IP] = h.pushTick(state.history[p.IP], tick{dt, dTx})
	}
	var kept []string
	for _, ip := range state.histOrder {
		if seen[ip] {
			kept = append(kept, ip)
			continue
		}
		delete(state.prev, ip)
		delete(state.history, ip)
		state.heavy.del(ip)
	}
	state.histOrder = kept
	state.totals = h.pushTick(state.totals, tick{dt, totalDown})
	state.lastRateDn = totalDown * 8 / dt / 1e6
	state.lastRateUp = totalUp * 8 / dt / 1e6

	if !st.Auto {
		state.heavy.clear()
		state.congested = false
		h.mu.Unlock()
		return
	}
	if len(state.totals) < h.windowTicks { // пока окно не набралось, решений не принимаем
		h.mu.Unlock()
		return
	}

	avg := mbit(state.totals)
	wasCongested := state.congested
	if !state.congested && avg >= congestOn*float64(st.DownMbit) {
		state.congested = true
	}
	if state.congested && avg < congestOff*float64(st.DownMbit) {
		state.congested = false
	}

	next := newOrderedSet()
	if state.congested {
		type rate struct {
			ip string
			r  float64
		}
		var rates []rate
		for _, ip := range state.histOrder {
			if hh := state.history[ip]; len(hh) >= h.windowTicks {
				rates = append(rates, rate{ip, mbit(hh)})
			}
		}
		active := 0
		for _, r := range rates {
			if r.r >= activeMbit {
				active++
			}
		}
		share := float64(st.DownMbit) / math.Max(1, float64(active))
		for _, r := range rates {
			wasHeavy := state.heavy.has(r.ip)
			// Входим на 1.5 доли, выходим ниже 1.0 доли — без дребезга на границе.
			if r.r >= math.Max(heavyMult*share, heavyMinFrac*float64(st.DownMbit)) || (wasHeavy && r.r >= share) {
				next.add(r.ip)
			}
		}
	}
	changed := next.size() != state.heavy.size()
	if !changed {
		for _, ip := range next.keys {
			if !state.heavy.has(ip) {
				changed = true
				break
			}
		}
	}
	if changed || wasCongested != state.congested {
		state.heavy = next
		h.s.log.Info("shaping: класс тяжёлых обновлён", "slot", slot, "congested", state.congested,
			"avgMbit", math.Round(avg), "heavy", next.list())
	}
	h.mu.Unlock()
}

// tick — тик awg1; сохранён для прежних вызовов и тестов.
func (h *Shaping) tick() { h.tickFor(h.s.defaultSlotName()) }

func (h *Shaping) Start() {
	h.mu.Lock()
	if h.started {
		h.mu.Unlock()
		return
	}
	h.started = true
	h.mu.Unlock()
	go func() {
		t := time.NewTicker(time.Duration(h.sampleS * float64(time.Second)))
		defer t.Stop()
		var busy sync.Mutex
		for range t.C {
			if !busy.TryLock() { // предыдущий тик ещё идёт — пропускаем, а не копим очередь
				continue
			}
			go func() {
				defer busy.Unlock()
				for _, slot := range h.s.slotNames() {
					h.tickFor(slot)
				}
			}()
		}
	}()
}

// ───────── состояние ─────────

func (h *Shaping) qdiscStats(dev string) *QdiscStats {
	out, err := shExec("tc", "-s", "-j", "qdisc", "show", "dev", dev, "root")
	if err != nil {
		return nil
	}
	var arr []map[string]any
	if json.Unmarshal([]byte(out), &arr) != nil {
		return nil
	}
	for _, q := range arr {
		if q["kind"] == "cake" {
			n := func(k string) float64 { f, _ := q[k].(float64); return f }
			return &QdiscStats{n("packets"), n("bytes"), n("drops"), n("backlog")}
		}
	}
	return nil
}

// PriorityOf — «background», если адрес стоит в наборе любого канала: подписи в панели
// не привязаны к каналу, а подсети каналов не пересекаются.
func (h *Shaping) PriorityOf(ip string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, st := range h.states {
		if st.applied.has(ip) {
			return "background"
		}
	}
	return "normal"
}

// PriorityOfSlot — приоритет строго в своём канале: SEN-пир не должен получить метку
// awg1 и наоборот.
func (h *Shaping) PriorityOfSlot(slot, ip string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if st, ok := h.states[slot]; ok && st.applied.has(ip) {
		return "background"
	}
	return "normal"
}

func (h *Shaping) Status() ShapingStatus { return h.StatusFor(h.s.defaultSlotName()) }

func (h *Shaping) StatusFor(slot string) ShapingStatus {
	st := h.Settings()
	var active bool
	var down, up *QdiscStats
	if st.Enabled {
		active = h.hasCake(h.s.ifaceFor(slot))
		down, up = h.qdiscStats(h.s.ifaceFor(slot)), h.qdiscStats(ifbNameFor(slot))
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	state := h.stateLocked(slot)
	devices := 0
	for _, hh := range state.history {
		if mbit(hh) >= activeMbit {
			devices++
		}
	}
	heavy := state.applied.list()
	if heavy == nil {
		heavy = []string{}
	}
	round1 := func(f float64) float64 { return math.Round(f*10) / 10 }
	return ShapingStatus{
		Slot: slot, Settings: st, Active: active, Congested: state.congested, Heavy: heavy, Devices: devices,
		RateDown: round1(state.lastRateDn), RateUp: round1(state.lastRateUp), Down: down, Up: up,
	}
}
