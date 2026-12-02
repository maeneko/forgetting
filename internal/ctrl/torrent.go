package ctrl

import (
	"encoding/json"
	"sort"
	"strings"
	"sync"
	"time"
)

// Блокировка BitTorrent — то же, что sniffing + blackhole в Xray (3x-ui), только в ядре.
//
// Решение принимается по первым байтам и один раз на соединение: совпала сигнатура — соединение
// получает бит в ct mark и дальше режется целиком, в обе стороны. Смотрим только то, что
// клиенты шлют в интернет (iifname своего канала), до NAT, поэтому источник — IP клиента в туннеле.
//
// Ловится: DHT (запросы и ответы), UDP-трекеры, начало uTP-соединения, а при поддержке @ih в
// nft/ядре — ещё открытое TCP-рукопожатие и HTTP-анонс. Не ловится шифрованное рукопожатие
// (MSE/PE) и HTTPS-трекеры — так же, как у Xray. Но без DHT и трекеров клиенту негде брать пиров.
//
// У каждого канала своя таблица (awg1 — прежняя awg_torrent, sen0 — awg_torrent_sen0) и
// свой iifname: применение/удаление одного канала не снимает блокировку другого. Настройка
// (включено/выключено) общая для сервера.
//
// Как и шейпинг, ничего не пишет в conf: таблица ставится из процесса и идемпотентно.
// nft-таблица не привязана к интерфейсу (iifname — по имени), поэтому переживает его рестарт;
// после перезагрузки сервера её возвращает Apply на старте.

type TorrentSettings struct {
	Enabled bool `json:"enabled"`
}

type TorrentPeer struct {
	IP   string `json:"ip"`
	Name string `json:"name"` // имя пользователя; у sen://-устройства — пусто
}

type TorrentStatus struct {
	Slot     string          `json:"slot"`
	Settings TorrentSettings `json:"settings"`
	Active   bool            `json:"active"` // таблица реально стоит
	TCP      bool            `json:"tcp"`    // проверяется и TCP (нужен @ih: nftables ≥ 1.0, свежее ядро)
	Hits     float64         `json:"hits"`   // заблокированных попыток с последнего применения
	Seen     []TorrentPeer   `json:"seen"`   // кто пытался за последние torrentSeenTTL
	Error    string          `json:"error,omitempty"`
}

const (
	torrentTableAwg1 = "awg_torrent"
	torrentMark      = "0x00100000" // свой бит ct mark: чужие биты не трогаем
	torrentSeenTTL   = "10m"
	torrentCacheS    = 5 * time.Second // /api/users/stats опрашивается часто — nft не дёргаем на каждый
)

// Сигнатуры. @th,64 — начало данных UDP (заголовок 8 байт); @ih,0 — начало данных TCP с учётом опций.
const torrentUDPRules = `
        udp dport 53 return
        @th,64,96 0x64313a6164323a696432303a jump block
        @th,64,96 0x64313a7264323a696432303a jump block
        @th,64,96 0x000004172710198000000000 jump block
        ct state new udp length >= 28 @th,64,8 0x41 @th,72,8 < 3 @th,128,32 0 jump block`

// DHT-запрос «d1:ad2:id20:» и ответ «d1:rd2:id20:» (bencode, ключи отсортированы — «a»/«r» первые);
// UDP-трекер: protocol_id 0x41727101980 + action connect (0); uTP SYN: тип 4, версия 1 (0x41),
// расширение 0–2, timestamp_difference 0 — только в новом потоке, где QUIC начинается с длинного
// заголовка (0xC0+), и не на 53-м порту, чтобы случайный ID DNS-запроса не сошёлся.

const torrentTCPRules = `
        @ih,0,128 0x13426974546f7272656e742070726f74 jump block
        @ih,0,112 0x474554202f616e6e6f756e63653f jump block`

// «\x13BitTorrent prot» — открытое рукопожатие пиров; «GET /announce?» — HTTP-трекер.

// torrentTableFor: awg1 сохраняет прежнее имя; SEN получает своё, чтобы удаление таблицы
// одного канала не снимало блокировку другого.
func torrentTableFor(slot string) string {
	if slot == slotAwg1 {
		return torrentTableAwg1
	}
	return torrentTableAwg1 + "_" + identSuffix(slot)
}

// torrentState — кэш чтения nft одного канала.
type torrentState struct {
	tcp       bool
	lastError string
	cacheAt   time.Time
	cache     map[string]bool
	cacheHits float64
}

type Torrent struct {
	s *Server

	opMu sync.Mutex // сериализует nft

	mu      sync.Mutex
	enabled bool // копия настройки в памяти: cached() зовут внутри циклов по строкам users, а
	//                   соединение с SQLite одно — запрос в базу оттуда ждал бы его вечно
	states map[string]*torrentState
}

func newTorrent(s *Server) *Torrent {
	t := &Torrent{s: s, states: map[string]*torrentState{}}
	t.enabled = t.Settings().Enabled
	return t
}

// stateLocked — состояние канала; вызывать под t.mu.
func (t *Torrent) stateLocked(slot string) *torrentState {
	if t.states == nil {
		t.states = map[string]*torrentState{}
	}
	st, ok := t.states[slot]
	if !ok {
		st = &torrentState{}
		t.states[slot] = st
	}
	return st
}

func (t *Torrent) Settings() TorrentSettings {
	return TorrentSettings{Enabled: t.s.getCfg("torrentBlock", "0") == "1"}
}

func (t *Torrent) script(slot string, tcp bool) string {
	iface := t.s.ifaceFor(slot)
	table := torrentTableFor(slot)
	var b strings.Builder
	// add+delete в одной транзакции: таблица пересоздаётся атомарно, без окна без правил.
	b.WriteString("\nadd table inet " + table + "\ndelete table inet " + table + "\ntable inet " + table + " {\n")
	b.WriteString("    counter hits {\n    }\n")
	b.WriteString("    set seen {\n        type ipv4_addr\n        flags dynamic, timeout\n        timeout " + torrentSeenTTL + "\n    }\n")
	b.WriteString("    chain block {\n        ct mark set ct mark or " + torrentMark + "\n        update @seen { ip saddr }\n        counter name \"hits\"\n        drop\n    }\n")
	b.WriteString("    chain udp_sig {" + torrentUDPRules + "\n    }\n")
	if tcp {
		b.WriteString("    chain tcp_sig {" + torrentTCPRules + "\n    }\n")
	}
	b.WriteString("    chain forward {\n        type filter hook forward priority -10; policy accept;\n")
	b.WriteString("        ct mark and " + torrentMark + " == " + torrentMark + " drop\n")
	b.WriteString("        iifname \"" + iface + "\" meta nfproto ipv4 meta l4proto udp jump udp_sig\n")
	if tcp {
		b.WriteString("        iifname \"" + iface + "\" meta nfproto ipv4 meta l4proto tcp jump tcp_sig\n")
	}
	b.WriteString("    }\n}\n")
	return b.String()
}

func (t *Torrent) applyNow(slot string) error {
	if !t.Settings().Enabled {
		t.removeNow(slot)
		return nil
	}
	// Сначала полный набор; старый nft/ядро не знают @ih — тогда без TCP, но UDP (DHT, трекеры,
	// uTP) всё равно режем: это и есть основная часть.
	tcp := true
	err := shExecStdin("nft", []string{"-f", "-"}, t.script(slot, true))
	if err != nil {
		tcp = false
		if err2 := shExecStdin("nft", []string{"-f", "-"}, t.script(slot, false)); err2 != nil {
			return toolErr("nft", err2)
		}
		t.s.log.Warn("torrent: TCP-сигнатуры не поддерживаются, блокируем только UDP", "slot", slot, "nft", err.Error())
	}
	t.mu.Lock()
	st := t.stateLocked(slot)
	st.tcp, st.lastError, st.cache = tcp, "", nil
	t.mu.Unlock()
	t.s.log.Info("torrent block applied", "slot", slot, "tcp", tcp)
	return nil
}

// removeNow удаляет таблицу только своего канала.
func (t *Torrent) removeNow(slot string) {
	shExec("nft", "delete", "table", "inet", torrentTableFor(slot))
	t.mu.Lock()
	st := t.stateLocked(slot)
	st.tcp, st.cache, st.cacheAt = false, nil, time.Time{}
	t.mu.Unlock()
}

func (t *Torrent) noteError(slot string, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	st := t.stateLocked(slot)
	if m := err.Error(); m != st.lastError {
		t.s.log.Warn("torrent[" + slot + "]: " + m)
		st.lastError = m
	}
}

// ApplyFor не бросает: без nft awg-ctrl должен работать дальше (как шейпинг).
func (t *Torrent) ApplyFor(slot string) {
	t.opMu.Lock()
	err := t.applyNow(slot)
	t.opMu.Unlock()
	if err != nil {
		t.noteError(slot, err)
	}
}

// Apply — все каналы: после перезагрузки сервера таблиц нет ни у одного.
func (t *Torrent) Apply() {
	for _, slot := range t.s.slotNames() {
		t.ApplyFor(slot)
	}
}

// Update сохраняет и применяет настройку ко всем каналам; ошибку отдаёт вызывающему —
// оператору нужна причина. Выключение снимает таблицы всех каналов: это общий тумблер.
func (t *Torrent) Update(st TorrentSettings) error {
	v := "0"
	if st.Enabled {
		v = "1"
	}
	t.s.setCfg("torrentBlock", v)
	t.mu.Lock()
	t.enabled = st.Enabled
	for _, ts := range t.states {
		ts.cache, ts.cacheAt = nil, time.Time{}
	}
	t.mu.Unlock()
	var firstErr error
	for _, slot := range t.s.slotNames() {
		t.opMu.Lock()
		err := t.applyNow(slot)
		t.opMu.Unlock()
		if err != nil {
			t.noteError(slot, err)
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

// read — набор seen и счётчик канала из ядра. ok=false — таблицы нет.
func (t *Torrent) read(slot string) (seen map[string]bool, hits float64, ok bool) {
	table := torrentTableFor(slot)
	out, err := shExec("nft", "-j", "list", "set", "inet", table, "seen")
	if err != nil {
		return nil, 0, false
	}
	seen = map[string]bool{}
	var doc struct {
		Nftables []struct {
			Set *struct {
				Elem []json.RawMessage `json:"elem"`
			} `json:"set"`
			Counter *struct {
				Packets float64 `json:"packets"`
			} `json:"counter"`
		} `json:"nftables"`
	}
	if json.Unmarshal([]byte(out), &doc) == nil {
		for _, it := range doc.Nftables {
			if it.Set == nil {
				continue
			}
			// Элемент с таймаутом — {"elem": {"val": "10.9.0.2", ...}}, без него — просто строка.
			for _, raw := range it.Set.Elem {
				var ip string
				if json.Unmarshal(raw, &ip) != nil {
					var e struct {
						Elem struct {
							Val string `json:"val"`
						} `json:"elem"`
					}
					if json.Unmarshal(raw, &e) == nil {
						ip = e.Elem.Val
					}
				}
				if ip != "" {
					seen[ip] = true
				}
			}
		}
	}
	if out, err := shExec("nft", "-j", "list", "counter", "inet", table, "hits"); err == nil {
		doc.Nftables = nil
		if json.Unmarshal([]byte(out), &doc) == nil {
			for _, it := range doc.Nftables {
				if it.Counter != nil {
					hits = it.Counter.Packets
				}
			}
		}
	}
	return seen, hits, true
}

// cached не трогает базу (только память и nft) — его можно звать где угодно.
func (t *Torrent) cached(slot string) (map[string]bool, float64, bool) {
	t.mu.Lock()
	if !t.enabled {
		t.mu.Unlock()
		return nil, 0, false
	}
	st := t.stateLocked(slot)
	if st.cache != nil && time.Since(st.cacheAt) < torrentCacheS {
		c, h := st.cache, st.cacheHits
		t.mu.Unlock()
		return c, h, true
	}
	t.mu.Unlock()
	seen, hits, ok := t.read(slot)
	if !ok {
		return nil, 0, false
	}
	t.mu.Lock()
	st = t.stateLocked(slot)
	st.cache, st.cacheHits, st.cacheAt = seen, hits, time.Now()
	t.mu.Unlock()
	return seen, hits, true
}

// SeenSetFor — кто пытался открыть торрент-соединение за последние torrentSeenTTL в канале.
// Берите его до запроса к базе, а не внутри цикла по строкам: так на открытом курсоре не
// висит вызов nft.
func (t *Torrent) SeenSetFor(slot string) map[string]bool {
	seen, _, _ := t.cached(slot)
	out := make(map[string]bool, len(seen))
	for ip := range seen {
		out[ip] = true
	}
	return out
}

// SeenSet — прежнее поведение для awg1: пользователи и квоты живут только там.
func (t *Torrent) SeenSet() map[string]bool { return t.SeenSetFor(t.s.defaultSlotName()) }

// SeenListFor — IP канала с меткой «торренты», по порядку; его шейпинг держит в фоне.
func (t *Torrent) SeenListFor(slot string) []string {
	seen, _, _ := t.cached(slot)
	out := make([]string, 0, len(seen))
	for ip := range seen {
		out = append(out, ip)
	}
	sort.Strings(out)
	return out
}

// SeenList — список awg1 (обратная совместимость).
func (t *Torrent) SeenList() []string { return t.SeenListFor(t.s.defaultSlotName()) }

func (t *Torrent) Status() TorrentStatus { return t.StatusFor(t.s.defaultSlotName()) }

func (t *Torrent) StatusFor(slot string) TorrentStatus {
	st := TorrentStatus{Slot: slot, Settings: t.Settings(), Seen: []TorrentPeer{}}
	seen, hits, active := t.cached(slot)
	t.mu.Lock()
	ts := t.stateLocked(slot)
	st.TCP, st.Error = ts.tcp && active, ts.lastError
	t.mu.Unlock()
	st.Active, st.Hits = active, hits
	if len(seen) == 0 {
		return st
	}
	names := map[string]string{}
	if rows, err := t.s.db.Query("SELECT name, ip FROM users"); err == nil {
		for rows.Next() {
			var n, ip string
			if rows.Scan(&n, &ip) == nil {
				names[ip] = n
			}
		}
		rows.Close()
	}
	for ip := range seen {
		st.Seen = append(st.Seen, TorrentPeer{IP: ip, Name: names[ip]})
	}
	sort.Slice(st.Seen, func(i, j int) bool { return st.Seen[i].IP < st.Seen[j].IP })
	return st
}
