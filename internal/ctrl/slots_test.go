package ctrl

import (
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/maeneko/forgetting/internal/iauth"
	"github.com/maeneko/forgetting/internal/jsjson"
	"github.com/maeneko/forgetting/internal/logx"
)

// slotsTestServer — живая БД с миграцией 0.6, awg1.conf/server_private.key во временном
// каталоге и ключи SEN через keyGenFn (на машине без awg тесты иначе не пройдут).
func slotsTestServer(t *testing.T) *Server {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "users.db")
	db, err := openDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	dir := t.TempDir()
	privFile := filepath.Join(dir, "server_private.key")
	if err := os.WriteFile(privFile, []byte("AWG1PRIV"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "server_public.key"), []byte("AWG1PUB"), 0o600); err != nil {
		t.Fatal(err)
	}
	conf := "[Interface]\nPrivateKey = AWG1PRIV\nAddress = 10.9.0.1/16\nListenPort = 51820\nMTU = 1376\n" +
		"Jc = 6\nJmin = 10\nJmax = 50\nS1 = 90\nS2 = 45\nS3 = 37\nS4 = 14\n" +
		"H1 = 1224800044-2116730834\nH2 = 2122053282-2133204808\nH3 = 2133604274-2140756116\nH4 = 2143656228-2147444225\n"
	if err := os.WriteFile(filepath.Join(dir, "awg1.conf"), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &Server{db: db, dbPath: dbPath, iface: "awg1", confDir: dir, serverPrivKeyFile: privFile, log: logx.New(os.Stderr, t.TempDir())}
	s.keyGenFn = func() (string, string, error) { return "SENPRIV", "SENPUB", nil }
	if err := s.loadSlots(); err != nil {
		t.Fatal(err)
	}
	if err := s.ensureSlotDefaults(); err != nil {
		t.Fatal(err)
	}
	s.shaping = newShaping(s)
	s.torrent = newTorrent(s)
	s.usage = newUsage(s)
	s.connlog = newConnLog(s)
	return s
}

func slotsAuthServer(t *testing.T) (*Server, string) {
	t.Helper()
	s := slotsTestServer(t)
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s.pub = pub
	return s, iauth.Mint(priv, "test", time.Now())
}

func addTestPeer(t *testing.T, s *Server, slot, pub, ip, owner string) {
	t.Helper()
	if _, err := s.db.Exec("INSERT INTO peers (pub_key, ip, psk_key, owner, created_at, slot) VALUES (?, ?, 'psk', ?, 1, ?)",
		pub, ip, owner, slot); err != nil {
		t.Fatal(err)
	}
}

func findSlot(t *testing.T, obj jsjson.Object, name string) jsjson.Object {
	t.Helper()
	arr, _ := obj.Get2("slots").([]any)
	for _, it := range arr {
		o, _ := it.(jsjson.Object)
		if o.Get2("name") == name {
			return o
		}
	}
	t.Fatalf("канала %q нет в ответе: %s", name, string(jsjson.MustMarshal(obj)))
	return nil
}

// Старая база без slots/peers.slot/conn_log.slot должна открыться без потери данных:
// awg1 появляется в slots, все старые пиры и события остаются за awg1.
func TestSlotsMigrationOldDB(t *testing.T) {
	path := filepath.Join(t.TempDir(), "users.db")
	old, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`CREATE TABLE users (name TEXT PRIMARY KEY, ip TEXT NOT NULL UNIQUE, pub_key TEXT NOT NULL,
            vpn_key TEXT NOT NULL, psk_key TEXT NOT NULL DEFAULT '')`,
		`INSERT INTO users (name, ip, pub_key, vpn_key, psk_key) VALUES ('old', '10.9.0.2', 'PK_OLD', 'vpn://x', 'psk')`,
		`CREATE TABLE peers (pub_key TEXT PRIMARY KEY, ip TEXT NOT NULL UNIQUE, psk_key TEXT NOT NULL,
            owner TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL)`,
		`INSERT INTO peers (pub_key, ip, psk_key, owner, created_at) VALUES ('PK_PEER', '10.9.0.3', 'psk', 'm1/d2', 1)`,
		`CREATE TABLE conn_log (id INTEGER PRIMARY KEY AUTOINCREMENT, at INTEGER NOT NULL, event TEXT NOT NULL,
            pub_key TEXT NOT NULL, name TEXT NOT NULL DEFAULT '', owner TEXT NOT NULL DEFAULT '',
            ip TEXT NOT NULL DEFAULT '', duration INTEGER, rx INTEGER, tx INTEGER)`,
		`INSERT INTO conn_log (at, event, pub_key, name, ip) VALUES (10, 'connect', 'PK_OLD', 'old', '10.9.0.2')`,
		`CREATE TABLE config (key TEXT PRIMARY KEY, value TEXT NOT NULL)`,
	} {
		if _, err := old.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	old.Close()

	db, err := openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := &Server{db: db, iface: "awg1", confDir: t.TempDir(), log: logx.New(os.Stderr, t.TempDir())}
	if err := s.loadSlots(); err != nil {
		t.Fatal(err)
	}

	sl, ok := s.slotByName(slotAwg1)
	if !ok || sl.Kind != slotVPN {
		t.Fatalf("awg1 не бэкфиллился: %+v (ok=%v)", sl, ok)
	}
	peers, err := s.peersBySlot(slotAwg1)
	if err != nil {
		t.Fatal(err)
	}
	if len(peers) != 1 || peers[0].PubKey != "PK_PEER" || peers[0].Slot != slotAwg1 {
		t.Fatalf("пиры потерялись/не привязались к awg1: %+v", peers)
	}
	var slotInLog string
	if err := db.QueryRow("SELECT slot FROM conn_log WHERE pub_key = 'PK_OLD'").Scan(&slotInLog); err != nil {
		t.Fatal(err)
	}
	if slotInLog != slotAwg1 {
		t.Fatalf("старое событие conn_log получило slot %q", slotInLog)
	}
	if u, err := s.userGet("old"); err != nil || u == nil {
		t.Fatalf("пользователь потерялся: %v", err)
	}

	// Повторное открытие не должно ничего продублировать.
	db.Close()
	db2, err := openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	var slotsN, peersN int
	if err := db2.QueryRow("SELECT COUNT(*) FROM slots").Scan(&slotsN); err != nil {
		t.Fatal(err)
	}
	if err := db2.QueryRow("SELECT COUNT(*) FROM peers").Scan(&peersN); err != nil {
		t.Fatal(err)
	}
	if slotsN != 1 || peersN != 1 {
		t.Fatalf("повторная миграция: slots=%d peers=%d, ждём 1/1", slotsN, peersN)
	}
}

// Подсеть awg1 берётся из Address в awg1.conf, а не из первого попавшегося IP:
// SEN-пир 10.10.x не должен превратить awg1 в 10.10.
func TestEnsureSlotDefaultsSubnetFromConf(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "users.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	dir := t.TempDir()
	privFile := filepath.Join(dir, "server_private.key")
	if err := os.WriteFile(privFile, []byte("AWG1PRIV"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "server_public.key"), []byte("AWG1PUB"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "awg1.conf"),
		[]byte("[Interface]\nPrivateKey = AWG1PRIV\nAddress = 10.9.0.1/16\nListenPort = 51820\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &Server{db: db, iface: "awg1", confDir: dir, serverPrivKeyFile: privFile, log: logx.New(os.Stderr, t.TempDir())}
	if err := s.loadSlots(); err != nil {
		t.Fatal(err)
	}
	addTestPeer(t, s, "sen0", "PK_SEN", "10.10.0.2", "m1/d1")

	if err := s.ensureSlotDefaults(); err != nil {
		t.Fatal(err)
	}
	sl, ok := s.slotByName(slotAwg1)
	if !ok || sl.Subnet != "10.9" {
		t.Fatalf("awg1.Subnet = %+v, ждём 10.9 (из Address, SEN-пир не в счёт)", sl)
	}
}

// Два канала: nextIp не смешивает users и пиры, conf каждого канала содержит только
// своих пиров, sync одного не переписывает conf другого.
func TestSlotsPeersIsolation(t *testing.T) {
	s := slotsTestServer(t)
	if sl, ok := s.slotByName(slotAwg1); !ok || sl.ListenPort != 51820 || sl.Subnet != "10.9" || sl.Kind != slotVPN {
		t.Fatalf("awg1 не уточнён из awg1.conf: %+v (ok=%v)", sl, ok)
	}
	if _, err := s.upsertSlot("sen0", slotSEN, 51821, "10.10"); err != nil {
		t.Fatal(err)
	}
	addTestUser(t, s, "user", "10.9.0.2", "PK_USER")
	addTestPeer(t, s, slotAwg1, "PK_AWG1", "10.9.0.5", "m1/d1")
	addTestPeer(t, s, "sen0", "PK_SEN0", "10.10.0.5", "m1/d2")
	addTestPeer(t, s, "sen0", "PK_SEN0B", "10.10.0.2", "m1/d3")

	// awg1: users + свои пиры.
	if ip, err := s.nextIp(s.db, slotAwg1, "10.9"); err != nil || ip != "10.9.0.3" {
		t.Fatalf("nextIp awg1 = %q, %v; ждём 10.9.0.3", ip, err)
	}
	// SEN раздаёт адреса по всей /16: занят .2 — следующий .3.
	if ip, err := s.nextIp(s.db, "sen0", "10.10"); err != nil || ip != "10.10.0.3" {
		t.Fatalf("nextIp sen0 = %q, %v; ждём 10.10.0.3", ip, err)
	}
	// SEN видит только пиры своего канала — даже пользователь с адресом в его подсети
	// не занимает адрес.
	if _, err := s.db.Exec("INSERT INTO users (name, ip, pub_key, vpn_key) VALUES ('weird', '10.10.0.4', 'PK_W', 'vpn://x')"); err != nil {
		t.Fatal(err)
	}
	addTestPeer(t, s, "sen0", "PK_SEN0C", "10.10.0.3", "m1/d4")
	if ip, err := s.nextIp(s.db, "sen0", "10.10"); err != nil || ip != "10.10.0.4" {
		t.Fatalf("nextIp sen0 = %q, %v; ждём 10.10.0.4 (users не в счёт)", ip, err)
	}

	if err := s.rebuildConfFor(slotAwg1); err != nil {
		t.Fatal(err)
	}
	awg1Conf, _ := os.ReadFile(s.confPathFor(slotAwg1))
	if !strings.Contains(string(awg1Conf), "PK_AWG1") || !strings.Contains(string(awg1Conf), "PK_USER") {
		t.Fatalf("awg1.conf без своих пиров: %s", awg1Conf)
	}
	if strings.Contains(string(awg1Conf), "PK_SEN0") {
		t.Fatalf("пир SEN попал в awg1.conf: %s", awg1Conf)
	}

	if err := s.rebuildConfFor("sen0"); err != nil {
		t.Fatal(err)
	}
	senConf, _ := os.ReadFile(s.confPathFor("sen0"))
	if !strings.Contains(string(senConf), "PK_SEN0") || strings.Contains(string(senConf), "PK_USER") {
		t.Fatalf("sen0.conf смешал каналы: %s", senConf)
	}
	if !strings.Contains(string(senConf), "Address = 10.10.0.1/16") {
		t.Fatalf("sen0.conf: адрес не /16 (nextIp раздаёт всю /16): %s", senConf)
	}

	// Синхронизация awg1 (пусть и без живого awg) не должна переписать conf sen0.
	before := string(senConf)
	if err := s.syncPeersFor(slotAwg1); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(s.confPathFor("sen0"))
	if string(after) != before {
		t.Fatalf("sync awg1 изменил conf sen0:\nбыло %s\nстало %s", before, after)
	}
}

// profile.slots[] отдаёт настройки каждого канала, I1 хранится под i1:<slot>, смена
// маскировки SEN не трогает awg1.
func TestProfileSlotsAndI1(t *testing.T) {
	s, tok := slotsAuthServer(t)
	if _, err := s.upsertSlot("sen0", slotSEN, 51821, "10.10"); err != nil {
		t.Fatal(err)
	}
	base := DefaultParams()
	base.I1 = "I1-AWG1"
	s.c = Config{ServerIP: "1.2.3.4", ClientIP: "1.2.3.4", ClientPort: 51820, ServerName: "VPN",
		DNS1: "1.1.1.1", DNS2: "1.0.0.1", MTU: 1376, Keepalive: keepaliveByGen["2"], Subnet: "10.9", Gen: "2", Params: base}
	s.setCfg("i1", "I1-AWG1")
	s.setCfg("i1:sen0", "I1-SEN0")

	code, resp := apiDo(t, s, tok, "GET", "/api/profile", "")
	if code != 200 {
		t.Fatalf("GET /api/profile: код %d", code)
	}
	if got, _ := resp.Get2("awg").(jsjson.Object); got.Get2("I1") != "I1-AWG1" {
		t.Fatalf("верхний I1 не скопирован с awg1: %s", string(jsjson.MustMarshal(resp)))
	}
	sen := findSlot(t, resp, "sen0")
	awg := findSlot(t, resp, "awg1")
	if sen.Get2("kind") != "sen" || awg.Get2("kind") != "vpn" {
		t.Fatalf("kind каналов: sen=%v awg1=%v", sen.Get2("kind"), awg.Get2("kind"))
	}
	if got, _ := sen.Get2("awg").(jsjson.Object); got.Get2("I1") != "I1-SEN0" {
		t.Fatalf("I1 sen0 = %v, ждём I1-SEN0", got.Get2("I1"))
	}
	if sen.Get2("endpoint") != "1.2.3.4:51821" {
		t.Fatalf("endpoint sen0 = %v", sen.Get2("endpoint"))
	}

	code, resp = apiDo(t, s, tok, "POST", "/api/masking?slot=sen0", "")
	if code != 200 {
		t.Fatalf("POST /api/masking?slot=sen0: код %d, %s", code, string(jsjson.MustMarshal(resp)))
	}
	if newI1 := resp.Get2("i1"); newI1 == "I1-SEN0" || newI1 == "" {
		t.Fatalf("I1 sen0 не сменился: %v", newI1)
	}
	if got := s.getCfg("i1", ""); got != "I1-AWG1" {
		t.Fatalf("смена I1 sen0 тронула awg1: %q", got)
	}
	if got := s.getCfg("i1:sen0", ""); got == "I1-SEN0" || got == "" {
		t.Fatalf("i1:sen0 не сохранён: %q", got)
	}
}

// usage и connlog ведут каналы раздельно: трафик SEN не прибавляется пользователю awg1,
// события фильтруются по slot.
func TestUsageConnLogPerSlot(t *testing.T) {
	s, tok := slotsAuthServer(t)
	if _, err := s.upsertSlot("sen0", slotSEN, 51821, "10.10"); err != nil {
		t.Fatal(err)
	}
	addTestUser(t, s, "ivan", "10.9.0.2", "PK_IVAN")
	addTestPeer(t, s, "sen0", "PK_PHONE", "10.10.0.2", "m1/d1")

	// Один и тот же pub_key в показаниях SEN не должен расходоваться как пользователь.
	stats := map[string]map[string]peerStat{
		slotAwg1: {"PK_IVAN": {Rx: 100, Tx: 50}},
		"sen0":   {"PK_IVAN": {Rx: 1000, Tx: 1000}, "PK_PHONE": {Online: true, LastHandshake: 1000, Rx: 10, Tx: 20}},
	}
	s.usage.peersFn = func(slot string) (map[string]peerStat, bool) {
		cp := map[string]peerStat{}
		for k, v := range stats[slot] {
			cp[k] = v
		}
		return cp, true
	}
	s.connlog.peersFn = func(slot string) (map[string]peerStat, bool) {
		cp := map[string]peerStat{}
		for k, v := range stats[slot] {
			cp[k] = v
		}
		return cp, true
	}

	s.usage.tick(1000) // только запоминаем
	stats[slotAwg1]["PK_IVAN"] = peerStat{Rx: 200, Tx: 80}
	stats["sen0"]["PK_IVAN"] = peerStat{Rx: 9999, Tx: 9999}
	s.usage.tick(1030)
	if rx, tx := usedBytes(t, s, "ivan"); rx != 100 || tx != 30 {
		t.Fatalf("расход пользователя = %d/%d, ждём 100/30 (SEN не в счёт)", rx, tx)
	}

	s.connlog.tick(1000) // connect PK_PHONE на sen0
	code, resp := apiDo(t, s, tok, "GET", "/api/connlog?slot=awg1", "")
	if code != 200 {
		t.Fatalf("GET /api/connlog?slot=awg1: код %d", code)
	}
	if ev, _ := resp.Get2("events").([]any); len(ev) != 0 {
		t.Fatalf("события SEN попали в awg1: %s", string(jsjson.MustMarshal(ev)))
	}
	code, resp = apiDo(t, s, tok, "GET", "/api/connlog?slot=sen0", "")
	if code != 200 {
		t.Fatalf("GET /api/connlog?slot=sen0: код %d", code)
	}
	ev, _ := resp.Get2("events").([]any)
	if len(ev) != 1 {
		t.Fatalf("событий sen0 %d, ждём 1: %s", len(ev), string(jsjson.MustMarshal(resp)))
	}
	e, _ := ev[0].(jsjson.Object)
	if e.Get2("slot") != "sen0" || e.Get2("owner") != "m1/d1" {
		t.Fatalf("событие sen0: %s", string(jsjson.MustMarshal(e)))
	}
	var n int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM conn_log WHERE slot = 'sen0'").Scan(&n); err != nil || n != 1 {
		t.Fatalf("conn_log sen0: n=%d err=%v", n, err)
	}
}

// API каналов и slot в /api/peers: старый вызов без slot работает с awg1, чужой канал
// не виден и sync одного канала не трогает пиры другого.
func TestSlotsAPIAndPeerSlot(t *testing.T) {
	s, tok := slotsAuthServer(t)
	if _, err := s.upsertSlot("sen0", slotSEN, 51821, "10.10"); err != nil {
		t.Fatal(err)
	}
	addTestPeer(t, s, slotAwg1, "PK_AWG1", "10.9.0.5", "m1/d1")
	addTestPeer(t, s, "sen0", "PK_SEN0", "10.10.0.5", "m1/d2")

	code, resp := apiDo(t, s, tok, "GET", "/api/slots", "")
	if code != 200 {
		t.Fatalf("GET /api/slots: код %d", code)
	}
	findSlot(t, resp, slotAwg1)

	code, resp = apiDo(t, s, tok, "PUT", "/api/slots/sen1", `{"listen_port":51999,"subnet":"10.11"}`)
	if code != 201 {
		t.Fatalf("PUT /api/slots/sen1: код %d, %s", code, string(jsjson.MustMarshal(resp)))
	}
	if resp.Get2("name") != "sen1" || resp.Get2("kind") != "sen" || resp.Get2("listen_port") != float64(51999) {
		t.Fatalf("sen1 создан неверно: %s", string(jsjson.MustMarshal(resp)))
	}

	// Старый вызов без slot — только awg1.
	code, resp = apiDo(t, s, tok, "GET", "/api/peers", "")
	if code != 200 {
		t.Fatalf("GET /api/peers: код %d", code)
	}
	if peers, _ := resp.Get2("peers").([]any); len(peers) != 1 || peers[0].(jsjson.Object).Get2("pub_key") != "PK_AWG1" {
		t.Fatalf("без slot вернулись чужие пиры: %s", string(jsjson.MustMarshal(resp)))
	}
	code, resp = apiDo(t, s, tok, "GET", "/api/peers?slot=sen0", "")
	if code != 200 {
		t.Fatalf("GET /api/peers?slot=sen0: код %d", code)
	}
	if peers, _ := resp.Get2("peers").([]any); len(peers) != 1 || peers[0].(jsjson.Object).Get2("pub_key") != "PK_SEN0" {
		t.Fatalf("slot=sen0 вернул не тех: %s", string(jsjson.MustMarshal(resp)))
	}
	if code, _ := apiDo(t, s, tok, "GET", "/api/peers?slot=bogus", ""); code != 404 {
		t.Fatalf("неизвестный канал: код %d, ждём 404", code)
	}

	// sync sen1 не трогает awg1-пира, принадлежащего той же панели.
	code, resp = apiDo(t, s, tok, "PUT", "/api/peers/sync", `{"slot":"sen1","owner":"panel001","keep":[]}`)
	if code != 200 {
		t.Fatalf("PUT /api/peers/sync sen1: код %d, %s", code, string(jsjson.MustMarshal(resp)))
	}
	if p, err := s.peerGet("PK_AWG1", slotAwg1); err != nil || p == nil {
		t.Fatalf("sync sen1 снял пира awg1: %v", err)
	}
}

// metrics сохраняет имена верхних серий awg1 и добавляет метку slot каждому пиру.
func TestMetricsPerSlot(t *testing.T) {
	s := slotsTestServer(t)
	if _, err := s.upsertSlot("sen0", slotSEN, 51821, "10.10"); err != nil {
		t.Fatal(err)
	}
	addTestUser(t, s, "ivan", "10.9.0.2", "PK_IVAN")
	addTestPeer(t, s, "sen0", "PK_PHONE", "10.10.0.2", "m1/d1")

	b, err := s.collectMetrics()
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Slots) != 2 {
		t.Fatalf("metrics slots: %d, ждём 2", len(b.Slots))
	}
	seen := map[string]string{}
	for _, p := range b.List {
		seen[p.Name+"|"+p.IP] = p.Slot
	}
	for key, want := range map[string]string{"ivan|10.9.0.2": "awg1", "|10.10.0.2": "sen0"} {
		if got := seen[key]; got != want {
			t.Errorf("метка slot для %s = %q, ждём %q (list: %+v)", key, got, want, b.List)
		}
	}

	// Верхние поля — сумма по каналам: иначе после переезда мастер-ключей на sen0
	// монитор и /api/v1/health показывают только awg1 и «онлайн» падает.
	var total, online int
	var rx, tx float64
	var link linkStats
	var up bool
	for _, ms := range b.Slots {
		total += ms.Peers.Total
		online += ms.Peers.Online
		rx += ms.RxBytes
		tx += ms.TxBytes
		up = up || ms.Up
		link.add(ms.Link)
	}
	if b.Peers.Total != total || b.Peers.Online != online {
		t.Errorf("верхние peers = %d/%d, ждём сумму каналов %d/%d", b.Peers.Total, b.Peers.Online, total, online)
	}
	if b.RxBytes != rx || b.TxBytes != tx || b.Link != link || b.Up != up {
		t.Errorf("верхние трафик/link/up не равны сумме каналов: %+v vs rx=%v tx=%v link=%+v up=%v", b, rx, tx, link, up)
	}
}

// diag отдаёт каналы без приватных ключей.
func TestDiagNoSecrets(t *testing.T) {
	s, tok := slotsAuthServer(t)
	if _, err := s.upsertSlot("sen0", slotSEN, 51821, "10.10"); err != nil {
		t.Fatal(err)
	}
	s.c = Config{ServerIP: "1.2.3.4", ClientIP: "1.2.3.4", ClientPort: 51820, ServerName: "VPN",
		DNS1: "1.1.1.1", DNS2: "1.0.0.1", MTU: 1376, Keepalive: "25", Subnet: "10.9", Gen: "2", Params: DefaultParams()}
	code, resp := apiDo(t, s, tok, "GET", "/api/diag", "")
	if code != 200 {
		t.Fatalf("GET /api/diag: код %d", code)
	}
	if resp.Get2("public_ip") != "1.2.3.4" || resp.Get2("kernel") == nil {
		t.Fatalf("diag без базовых полей: %s", string(jsjson.MustMarshal(resp)))
	}
	if slots, _ := resp.Get2("slots").([]any); len(slots) != 2 {
		t.Fatalf("diag slots: %d, ждём 2", len(slots))
	}
	raw := string(jsjson.MustMarshal(resp))
	for _, secret := range []string{"AWG1PRIV", "SENPRIV"} {
		if strings.Contains(raw, secret) {
			t.Fatalf("diag выдал приватный ключ %q: %s", secret, raw)
		}
	}
}
