package ctrl

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/maeneko/forgetting/internal/jsjson"
)

// keySeq — предсказуемая пара ключей для тестов: каждый вызов даёт новую, чтобы ротация
// была видна и не зависела от awg в окружении.
func keySeq(s *Server) {
	n := 0
	s.keyGenFn = func() (string, string, error) {
		n++
		return fmt.Sprintf("PRIV%d", n), fmt.Sprintf("PUB%d", n), nil
	}
}

func slotPort(t *testing.T, s *Server, name string) int {
	t.Helper()
	sl, err := s.slotFromDB(name)
	if err != nil {
		t.Fatal(err)
	}
	return sl.ListenPort
}

// Ротация меняет ключ, но сохраняет порт, подсеть, MTU, обфускацию и I1 (conf и БД).
// Ответ не должен содержать приватный ключ.
func TestRotateSlotKey(t *testing.T) {
	s, tok := slotsAuthServer(t)
	keySeq(s)
	if _, err := s.upsertSlot("sen0", slotSEN, 51821, "10.10"); err != nil {
		t.Fatal(err)
	}
	// Текущий conf с «нестандартными» параметрами: их ротация не должна переписать на
	// значения awg1 (buildSlotConf для этого не годится — он берёт их из awg1.conf).
	conf := "[Interface]\nPrivateKey = PRIV1\nAddress = 10.10.0.1/16\nListenPort = 51821\n" +
		"MTU = 1376\nJc = 7\nJmin = 10\nJmax = 50\nS1 = 12\nI1 = <b 0xc0ffee>\n"
	if err := os.WriteFile(s.confPathFor("sen0"), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	s.setCfg("i1:sen0", "DB-I1")
	before, _ := s.slotByName("sen0")

	code, resp := apiDo(t, s, tok, "POST", "/api/slots/sen0/rotate-key", "")
	if code != 200 {
		t.Fatalf("rotate-key: код %d, %s", code, string(jsjson.MustMarshal(resp)))
	}
	if resp.Get2("ok") != true || resp.Get2("slot") != "sen0" || resp.Get2("pub_key") != "PUB2" {
		t.Fatalf("rotate-key ответ: %s", string(jsjson.MustMarshal(resp)))
	}
	if strings.Contains(string(jsjson.MustMarshal(resp)), "PRIV2") {
		t.Fatalf("ответ выдал приватный ключ: %s", string(jsjson.MustMarshal(resp)))
	}

	after, err := s.slotFromDB("sen0")
	if err != nil {
		t.Fatal(err)
	}
	if after.PubKey != "PUB2" || after.ListenPort != 51821 || after.Subnet != "10.10" {
		t.Fatalf("slot после ротации: %+v", after)
	}
	if after.PrivKeyFile != before.PrivKeyFile {
		t.Fatalf("priv_key_file сменился: %q → %q", before.PrivKeyFile, after.PrivKeyFile)
	}
	if pub, err := s.serverPublicKeyFor("sen0"); err != nil || pub != "PUB2" {
		t.Fatalf("serverPublicKeyFor = %q, %v; ждём PUB2", pub, err)
	}
	if got := s.getCfg("i1:sen0", ""); got != "DB-I1" {
		t.Fatalf("I1 в БД после ротации: %q, ждём DB-I1", got)
	}

	raw, err := os.ReadFile(s.confPathFor("sen0"))
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	for _, want := range []string{
		"PrivateKey = PRIV2", "Address = 10.10.0.1/16", "ListenPort = 51821",
		"MTU = 1376", "Jc = 7", "I1 = <b 0xc0ffee>",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("conf после ротации без %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "PRIV1") || strings.Count(got, "PrivateKey") != 1 {
		t.Fatalf("conf после ротации: %s", got)
	}
	key, err := os.ReadFile(after.PrivKeyFile)
	if err != nil || strings.TrimSpace(string(key)) != "PRIV2" {
		t.Fatalf("файл ключа = %q, %v; ждём PRIV2", key, err)
	}

	// Повторная ротация — снова новый ключ, conf остаётся целым (ровно один PrivateKey).
	code, resp = apiDo(t, s, tok, "POST", "/api/slots/sen0/rotate-key", "")
	if code != 200 || resp.Get2("pub_key") != "PUB3" {
		t.Fatalf("повторный rotate-key: код %d, %s", code, string(jsjson.MustMarshal(resp)))
	}
	raw, _ = os.ReadFile(s.confPathFor("sen0"))
	got = string(raw)
	if !strings.Contains(got, "PrivateKey = PRIV3") || strings.Count(got, "PrivateKey") != 1 ||
		!strings.Contains(got, "Address = 10.10.0.1/16") {
		t.Fatalf("conf после повторной ротации:\n%s", got)
	}
}

// Ротация запрещена для awg1, поднятого канала и канала с пирами; неизвестный канал — 404.
func TestRotateSlotKeyRejects(t *testing.T) {
	s, tok := slotsAuthServer(t)
	keySeq(s)
	if _, err := s.upsertSlot("sen0", slotSEN, 51821, "10.10"); err != nil {
		t.Fatal(err)
	}

	if code, _ := apiDo(t, s, tok, "POST", "/api/slots/awg1/rotate-key", ""); code != 409 {
		t.Fatalf("rotate awg1: код %d, ждём 409", code)
	}
	if code, _ := apiDo(t, s, tok, "POST", "/api/slots/nope/rotate-key", ""); code != 404 {
		t.Fatalf("rotate неизвестного канала: код %d, ждём 404", code)
	}

	if _, err := s.db.Exec("UPDATE slots SET state = 'up' WHERE name = 'sen0'"); err != nil {
		t.Fatal(err)
	}
	if code, _ := apiDo(t, s, tok, "POST", "/api/slots/sen0/rotate-key", ""); code != 409 {
		t.Fatalf("rotate up-канала: код %d, ждём 409", code)
	}
	if _, err := s.db.Exec("UPDATE slots SET state = 'down' WHERE name = 'sen0'"); err != nil {
		t.Fatal(err)
	}

	addTestPeer(t, s, "sen0", "PK_SEN", "10.10.0.2", "m1/d1")
	if code, _ := apiDo(t, s, tok, "POST", "/api/slots/sen0/rotate-key", ""); code != 409 {
		t.Fatalf("rotate канала с пиром: код %d, ждём 409", code)
	}
}

// Сбой генерации не должен трогать conf: старый файл остаётся байт-в-байт.
func TestRotateSlotKeyGenerationFailureKeepsConf(t *testing.T) {
	s, tok := slotsAuthServer(t)
	keySeq(s)
	if _, err := s.upsertSlot("sen0", slotSEN, 51821, "10.10"); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(s.confPathFor("sen0"))
	if err != nil {
		t.Fatal(err)
	}
	s.keyGenFn = func() (string, string, error) { return "", "", fmt.Errorf("нет awg") }

	code, _ := apiDo(t, s, tok, "POST", "/api/slots/sen0/rotate-key", "")
	if code != 500 {
		t.Fatalf("сбой генерации: код %d, ждём 500", code)
	}
	after, err := os.ReadFile(s.confPathFor("sen0"))
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("conf изменился при сбое генерации:\nбыло %s\nстало %s", before, after)
	}
	if sl, _ := s.slotFromDB("sen0"); sl.PubKey != "PUB1" {
		t.Fatalf("pub после сбоя: %q, ждём PUB1", sl.PubKey)
	}
}

// PUT listen_port:0 для SEN выделяет следующий свободный порт; отсутствие поля порт не
// меняет, awg1 по-прежнему 409.
func TestSlotPortZeroAllocatesFree(t *testing.T) {
	s, tok := slotsAuthServer(t)
	if _, err := s.upsertSlot("sen0", slotSEN, 51821, "10.10"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.upsertSlot("sen1", slotSEN, 51999, "10.11"); err != nil {
		t.Fatal(err)
	}

	code, resp := apiDo(t, s, tok, "PUT", "/api/slots/sen0", `{"listen_port":0,"subnet":""}`)
	if code != 200 {
		t.Fatalf("PUT listen_port:0: код %d, %s", code, string(jsjson.MustMarshal(resp)))
	}
	port := int(resp.Get2("listen_port").(float64))
	if port != 51822 {
		t.Fatalf("listen_port после 0 = %d, ждём следующий свободный 51822", port)
	}
	for _, used := range []int{51820, 51821, 51999} {
		if port == used {
			t.Fatalf("выдан занятый порт %d", port)
		}
	}
	if resp.Get2("subnet") != "10.10" {
		t.Fatalf("пустой subnet переписал подсеть: %v", resp.Get2("subnet"))
	}
	conf, _ := os.ReadFile(s.confPathFor("sen0"))
	if !strings.Contains(string(conf), "ListenPort = 51822") {
		t.Fatalf("conf sen0 не переписал порт:\n%s", conf)
	}

	// Без поля listen_port порт не трогаем.
	if code, resp = apiDo(t, s, tok, "PUT", "/api/slots/sen1", `{}`); code != 200 {
		t.Fatalf("PUT без listen_port: код %d, %s", code, string(jsjson.MustMarshal(resp)))
	}
	if got := slotPort(t, s, "sen1"); got != 51999 {
		t.Fatalf("PUT {} сменил порт sen1 на %d", got)
	}

	if code, _ = apiDo(t, s, tok, "PUT", "/api/slots/awg1", `{"listen_port":0}`); code != 409 {
		t.Fatalf("PUT awg1 listen_port:0: код %d, ждём 409", code)
	}
}
