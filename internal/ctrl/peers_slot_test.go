package ctrl

import (
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/maeneko/forgetting/internal/jsjson"
)

// testPubKey — ключ, проходящий checkPubKey: base64 от 32 байт.
func testPubKey(t *testing.T) string {
	t.Helper()
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(b)
}

// pubPath — тот же ключ в форме пути /api/peers/:pub (base64url без паддинга).
func pubPath(key string) string {
	b, _ := base64.StdEncoding.DecodeString(key)
	return base64.RawURLEncoding.EncodeToString(b)
}

// fakeAwg — заглушки awg/awg-quick в PATH: тесты пиров не зависят от установленного
// AmneziaWG. Команды, меняющие ядро, «успешны», show отдаёт пустой вывод.
func fakeAwg(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	script := `#!/bin/sh
case "$1" in
  genpsk) echo 'ZmFrZXBzay0wMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDA=' ;;
  genkey) echo 'ZmFrZXByaXYtMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDA=' ;;
  pubkey) cat ;;
esac
exit 0
`
	for _, name := range []string{"awg", "awg-quick"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// Один и тот же pub_key — разные пиры на awg1 и sen0; повтор в одном канале — 409.
// users остаются пирами awg1 и SEN-пиру с тем же ключом не мешают.
func TestPeerPubKeyUniquePerSlot(t *testing.T) {
	fakeAwg(t)
	s, tok := slotsAuthServer(t)
	if _, err := s.upsertSlot("sen0", slotSEN, 51821, "10.10"); err != nil {
		t.Fatal(err)
	}
	pub := testPubKey(t)

	// Без slot — awg1 (старый контракт).
	code, resp := apiDo(t, s, tok, "POST", "/api/peers", `{"pub_key":"`+pub+`","owner":"panel001"}`)
	if code != 201 {
		t.Fatalf("POST /api/peers без slot: код %d, %s", code, string(jsjson.MustMarshal(resp)))
	}
	if p, err := s.peerGet(pub, slotAwg1); err != nil || p == nil {
		t.Fatalf("пир без slot не попал в awg1: %v", err)
	}

	// Тот же ключ на sen0 — отдельный пир канала, не 409.
	code, resp = apiDo(t, s, tok, "POST", "/api/peers", `{"pub_key":"`+pub+`","owner":"panel001","slot":"sen0"}`)
	if code != 201 {
		t.Fatalf("POST /api/peers slot=sen0: код %d, %s", code, string(jsjson.MustMarshal(resp)))
	}
	if p, err := s.peerGet(pub, "sen0"); err != nil || p == nil {
		t.Fatalf("пир sen0 не создан: %v", err)
	}

	// Повтор в том же канале — 409, и в SEN, и в awg1.
	if code, _ := apiDo(t, s, tok, "POST", "/api/peers",
		`{"pub_key":"`+pub+`","owner":"panel001","slot":"sen0"}`); code != 409 {
		t.Fatalf("повтор ключа в sen0: код %d, ждём 409", code)
	}
	if code, _ := apiDo(t, s, tok, "POST", "/api/peers",
		`{"pub_key":"`+pub+`","owner":"panel001"}`); code != 409 {
		t.Fatalf("повтор ключа в awg1: код %d, ждём 409", code)
	}

	// Список канала не смешивается: по одному пиру в каждом.
	code, resp = apiDo(t, s, tok, "GET", "/api/peers", "")
	if code != 200 {
		t.Fatalf("GET /api/peers: код %d", code)
	}
	if peers, _ := resp.Get2("peers").([]any); len(peers) != 1 || peers[0].(jsjson.Object).Get2("pub_key") != pub {
		t.Fatalf("awg1 вернул не только своего пира: %s", string(jsjson.MustMarshal(resp)))
	}
	code, resp = apiDo(t, s, tok, "GET", "/api/peers?slot=sen0", "")
	if code != 200 {
		t.Fatalf("GET /api/peers?slot=sen0: код %d", code)
	}
	if peers, _ := resp.Get2("peers").([]any); len(peers) != 1 || peers[0].(jsjson.Object).Get2("pub_key") != pub {
		t.Fatalf("sen0 вернул не только своего пира: %s", string(jsjson.MustMarshal(resp)))
	}

	// Ключ vpn-пользователя awg1: на sen0 он свободен, на awg1 — занят.
	userPub := testPubKey(t)
	addTestUser(t, s, "ivan", "10.9.0.9", userPub)
	if code, resp := apiDo(t, s, tok, "POST", "/api/peers",
		`{"pub_key":"`+userPub+`","owner":"panel001","slot":"sen0"}`); code != 201 {
		t.Fatalf("SEN-пир с ключом пользователя awg1: код %d, %s", code, string(jsjson.MustMarshal(resp)))
	}
	if code, _ := apiDo(t, s, tok, "POST", "/api/peers",
		`{"pub_key":"`+userPub+`","owner":"panel001"}`); code != 409 {
		t.Fatalf("пир awg1 с ключом пользователя: код %d, ждём 409", code)
	}
}

// PUT/DELETE/psk с ?slot=sen0 работают только со своим пиром: одноимённый пир awg1
// остаётся нетронутым.
func TestPeerOpsScopedToSlot(t *testing.T) {
	fakeAwg(t)
	s, tok := slotsAuthServer(t)
	if _, err := s.upsertSlot("sen0", slotSEN, 51821, "10.10"); err != nil {
		t.Fatal(err)
	}
	pub, newPub := testPubKey(t), testPubKey(t)
	addTestPeer(t, s, slotAwg1, pub, "10.9.0.5", "panel001/awg")
	addTestPeer(t, s, "sen0", pub, "10.10.0.5", "panel001/sen")

	// PSK: меняется только у sen0.
	code, resp := apiDo(t, s, tok, "POST", "/api/peers/"+pubPath(pub)+"/psk?slot=sen0", "")
	if code != 200 {
		t.Fatalf("POST psk slot=sen0: код %d, %s", code, string(jsjson.MustMarshal(resp)))
	}
	awgPeer, err := s.peerGet(pub, slotAwg1)
	if err != nil || awgPeer == nil || awgPeer.PskKey != "psk" {
		t.Fatalf("psk awg1 изменился: %+v, %v", awgPeer, err)
	}
	senPeer, err := s.peerGet(pub, "sen0")
	if err != nil || senPeer == nil || senPeer.PskKey == "" || senPeer.PskKey == "psk" {
		t.Fatalf("psk sen0 не сменился: %+v, %v", senPeer, err)
	}

	// PUT: ключ меняется только в sen0.
	code, resp = apiDo(t, s, tok, "PUT", "/api/peers/"+pubPath(pub)+"?slot=sen0",
		`{"pub_key":"`+newPub+`"}`)
	if code != 200 {
		t.Fatalf("PUT slot=sen0: код %d, %s", code, string(jsjson.MustMarshal(resp)))
	}
	if p, err := s.peerGet(pub, "sen0"); err != nil || p != nil {
		t.Fatalf("старый ключ остался в sen0: %+v, %v", p, err)
	}
	if p, err := s.peerGet(newPub, "sen0"); err != nil || p == nil {
		t.Fatalf("новый ключ не появился в sen0: %v", err)
	}
	if p, err := s.peerGet(pub, slotAwg1); err != nil || p == nil || p.IP != "10.9.0.5" {
		t.Fatalf("PUT sen0 тронул пира awg1: %+v, %v", p, err)
	}

	// DELETE: снимается только пир sen0.
	code, resp = apiDo(t, s, tok, "DELETE", "/api/peers/"+pubPath(newPub)+"?slot=sen0", "")
	if code != 200 {
		t.Fatalf("DELETE slot=sen0: код %d, %s", code, string(jsjson.MustMarshal(resp)))
	}
	if p, err := s.peerGet(newPub, "sen0"); err != nil || p != nil {
		t.Fatalf("пир sen0 не удалён: %+v, %v", p, err)
	}
	if p, err := s.peerGet(pub, slotAwg1); err != nil || p == nil {
		t.Fatalf("DELETE sen0 снял пира awg1: %+v, %v", p, err)
	}

	// DELETE без slot по-прежнему работает с awg1.
	code, resp = apiDo(t, s, tok, "DELETE", "/api/peers/"+pubPath(pub), "")
	if code != 200 {
		t.Fatalf("DELETE без slot: код %d, %s", code, string(jsjson.MustMarshal(resp)))
	}
	if p, err := s.peerGet(pub, slotAwg1); err != nil || p != nil {
		t.Fatalf("DELETE без slot не снял пира awg1: %+v, %v", p, err)
	}
}

// sync sen0 снимает только пиры sen0: одноимённый пир awg1 той же панели остаётся.
func TestPeerSyncScopedToSlot(t *testing.T) {
	fakeAwg(t)
	s, tok := slotsAuthServer(t)
	if _, err := s.upsertSlot("sen0", slotSEN, 51821, "10.10"); err != nil {
		t.Fatal(err)
	}
	pub := testPubKey(t)
	addTestPeer(t, s, slotAwg1, pub, "10.9.0.5", "panel001/awg")
	addTestPeer(t, s, "sen0", pub, "10.10.0.5", "panel001/sen")

	code, resp := apiDo(t, s, tok, "PUT", "/api/peers/sync",
		`{"slot":"sen0","owner":"panel001","keep":[]}`)
	if code != 200 {
		t.Fatalf("PUT /api/peers/sync sen0: код %d, %s", code, string(jsjson.MustMarshal(resp)))
	}
	if resp.Get2("removed") != float64(1) {
		t.Fatalf("sync sen0 removed = %v, ждём 1: %s", resp.Get2("removed"), string(jsjson.MustMarshal(resp)))
	}
	if p, err := s.peerGet(pub, slotAwg1); err != nil || p == nil {
		t.Fatalf("sync sen0 снял одноимённого пира awg1: %+v, %v", p, err)
	}
	if p, err := s.peerGet(pub, "sen0"); err != nil || p != nil {
		t.Fatalf("sync sen0 не снял своего пира: %+v, %v", p, err)
	}
}

// Старая БД с PRIMARY KEY (pub_key) открывается: строки, created_at и порядок на месте,
// после миграции тот же ключ вставляется в sen0, а повтор в том же канале — нет.
func TestPeersCompositePKMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "users.db")
	old, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`CREATE TABLE peers (pub_key TEXT PRIMARY KEY, ip TEXT NOT NULL UNIQUE, psk_key TEXT NOT NULL,
            owner TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL)`,
		`INSERT INTO peers (pub_key, ip, psk_key, owner, created_at) VALUES ('PK_A', '10.9.0.2', 'psk-a', 'm1/d1', 7)`,
		`INSERT INTO peers (pub_key, ip, psk_key, owner, created_at) VALUES ('PK_B', '10.9.0.3', 'psk-b', 'm1/d2', 7)`,
	} {
		if _, err := old.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	old.Close()

	db, err := openDB(path)
	if err != nil {
		t.Fatalf("старая БД не открылась: %v", err)
	}
	pk, err := tablePKColumns(db, "peers")
	if err != nil {
		t.Fatal(err)
	}
	if len(pk) != 2 || pk[0] != "slot" || pk[1] != "pub_key" {
		t.Fatalf("PK после миграции = %v, ждём [slot pub_key]", pk)
	}

	// Строки и порядок rowid сохранены, slot бэкфиллится в awg1, created_at не тронут.
	rows, err := db.Query("SELECT pub_key FROM peers ORDER BY rowid")
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		order = append(order, k)
	}
	rows.Close()
	if strings.Join(order, ",") != "PK_A,PK_B" {
		t.Fatalf("порядок после миграции: %v", order)
	}
	var slot string
	var created int64
	if err := db.QueryRow("SELECT slot, created_at FROM peers WHERE pub_key = 'PK_A'").Scan(&slot, &created); err != nil {
		t.Fatal(err)
	}
	if slot != slotAwg1 || created != 7 {
		t.Fatalf("PK_A после миграции: slot=%q created_at=%d", slot, created)
	}

	// В sen0 тот же pub_key вставляется; повтор в sen0 и в awg1 — нет.
	if _, err := db.Exec(`INSERT INTO peers (pub_key, ip, psk_key, owner, created_at, slot)
        VALUES ('PK_A', '10.10.0.2', 'psk-a2', 'panel001/sen', 8, 'sen0')`); err != nil {
		t.Fatalf("тот же ключ в sen0 не вставляется: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO peers (pub_key, ip, psk_key, owner, created_at, slot)
        VALUES ('PK_A', '10.10.0.3', 'psk-a3', 'panel001/sen', 9, 'sen0')`); err == nil {
		t.Fatal("повтор ключа в том же канале вставился — составной PK не работает")
	}
	if _, err := db.Exec(`INSERT INTO peers (pub_key, ip, psk_key, owner, created_at, slot)
        VALUES ('PK_A', '10.9.0.4', 'psk-a4', 'm1/d3', 9, 'awg1')`); err == nil {
		t.Fatal("повтор ключа в awg1 вставился — составной PK не работает")
	}
	db.Close()

	// Повторное открытие не пересобирает таблицу и не теряет строк.
	db2, err := openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	pk, err = tablePKColumns(db2, "peers")
	if err != nil {
		t.Fatal(err)
	}
	if len(pk) != 2 || pk[0] != "slot" || pk[1] != "pub_key" {
		t.Fatalf("повторное открытие сломало PK: %v", pk)
	}
	var n int
	if err := db2.QueryRow("SELECT COUNT(*) FROM peers").Scan(&n); err != nil || n != 3 {
		t.Fatalf("после повторного открытия пиров %d, ждём 3 (err=%v)", n, err)
	}
}

// Пустая БД сразу получает составной PK — миграции нечего пересобирать.
func TestPeersCompositePKFreshDB(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "users.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	pk, err := tablePKColumns(db, "peers")
	if err != nil {
		t.Fatal(err)
	}
	if len(pk) != 2 || pk[0] != "slot" || pk[1] != "pub_key" {
		t.Fatalf("PK новой БД = %v, ждём [slot pub_key]", pk)
	}
	// Индекс каналов переживает создание и миграцию.
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'idx_peers_slot_owner'").Scan(&n); err != nil || n != 1 {
		t.Fatalf("idx_peers_slot_owner: n=%d err=%v", n, err)
	}
}
