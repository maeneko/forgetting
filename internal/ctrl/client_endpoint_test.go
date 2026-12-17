package ctrl

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/maeneko/forgetting/internal/jsjson"
)

// vpnKeyFields достаёт адрес клиента из vpn://-ключа: верхний hostName, hostName в
// last_config и строку Endpoint из вложенного .conf.
func vpnKeyFields(t *testing.T, key string) (outerHost, innerHost, confEndpoint string) {
	t.Helper()
	o := DecodeVpnKey(key)
	if o == nil {
		t.Fatalf("vpn_key не декодируется: %.40q…", key)
	}
	outerHost, _ = o.Get2("hostName").(string)
	containers, _ := o.Get2("containers").([]any)
	if len(containers) == 0 {
		t.Fatalf("в vpn_key нет containers")
	}
	c, _ := containers[0].(jsjson.Object)
	awg, _ := c.Get2("awg").(jsjson.Object)
	lc, _ := awg.Get2("last_config").(string)
	v, err := jsjson.Decode([]byte(lc))
	if err != nil {
		t.Fatalf("last_config не JSON: %v", err)
	}
	lcObj, _ := v.(jsjson.Object)
	innerHost, _ = lcObj.Get2("hostName").(string)
	conf, _ := lcObj.Get2("config").(string)
	const p = "Endpoint = "
	if i := strings.Index(conf, p); i >= 0 {
		line := conf[i+len(p):]
		if j := strings.IndexByte(line, '\n'); j >= 0 {
			line = line[:j]
		}
		confEndpoint = strings.TrimSpace(line)
	}
	return
}

// PUT /api/client-endpoint: адрес релея попадает в vpn://-ключи (и в cli.env), профиль и
// слоты остаются на реальном адресе сервера (ServerIP), а off возвращает собственный адрес.
func TestClientEndpointSetReissueReset(t *testing.T) {
	s, tok := slotsAuthServer(t)
	if _, err := s.upsertSlot("sen0", slotSEN, 51821, "10.10"); err != nil {
		t.Fatal(err)
	}
	base := DefaultParams()
	base.I1 = "I1-AWG1"
	s.c = Config{ServerIP: "1.2.3.4", ServerPort: 51820, ClientIP: "1.2.3.4", ClientPort: 51820, ServerName: "VPN",
		DNS1: "1.1.1.1", DNS2: "1.0.0.1", MTU: 1376, Keepalive: keepaliveByGen["2"], Subnet: "10.9", Gen: "2", Params: base}

	envFile := filepath.Join(t.TempDir(), "cli.env")
	if err := os.WriteFile(envFile, []byte("UI_PASS=secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLI_ENV_FILE", envFile)

	serverPub, err := s.getServerPublicKey()
	if err != nil {
		t.Fatal(err)
	}
	oldKey, err := EncodeVpnKey(s.keyEnv(), Keys{Private: "PRIV", Public: "PUB", PSK: "PSK"}, "10.9.0.2", serverPub)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("INSERT INTO users (name, ip, pub_key, vpn_key, psk_key, key_gen) VALUES ('ivan','10.9.0.2','PUB',?,'PSK','2')", oldKey); err != nil {
		t.Fatal(err)
	}

	code, resp := apiDo(t, s, tok, "PUT", "/api/client-endpoint", `{"endpoint":"relay.example.com:4433","reissue":true}`)
	if code != 200 {
		t.Fatalf("PUT /api/client-endpoint: %d %s", code, string(jsjson.MustMarshal(resp)))
	}
	if resp.Get2("endpoint") != "relay.example.com:4433" || resp.Get2("own_endpoint") != "1.2.3.4:51820" || resp.Get2("active") != true {
		t.Fatalf("ответ: %s", string(jsjson.MustMarshal(resp)))
	}
	re, _ := resp.Get2("reissue").(jsjson.Object)
	if re == nil || re.Get2("total") != float64(1) || re.Get2("reissued") != float64(1) {
		t.Fatalf("reissue: %v", resp.Get2("reissue"))
	}
	cfg := s.cfg()
	if cfg.ClientIP != "relay.example.com" || cfg.ClientPort != 4433 || cfg.ServerIP != "1.2.3.4" {
		t.Fatalf("cfg после установки: %+v", cfg)
	}
	raw, _ := os.ReadFile(envFile)
	if !strings.Contains(string(raw), "CLIENT_ENDPOINT=relay.example.com:4433") || !strings.Contains(string(raw), "UI_PASS=secret") {
		t.Fatalf("cli.env: %q", raw)
	}

	// Профиль и слоты отдают реальный адрес сервера, а не CLIENT_ENDPOINT.
	code, prof := apiDo(t, s, tok, "GET", "/api/profile", "")
	if code != 200 {
		t.Fatalf("GET /api/profile: %d", code)
	}
	if prof.Get2("endpoint") != "1.2.3.4:51820" {
		t.Fatalf("profile.endpoint = %v, ждём 1.2.3.4:51820", prof.Get2("endpoint"))
	}
	if ep := findSlot(t, prof, "awg1").Get2("endpoint"); ep != "1.2.3.4:51820" {
		t.Fatalf("awg1 endpoint = %v, ждём 1.2.3.4:51820", ep)
	}
	if ep := findSlot(t, prof, "sen0").Get2("endpoint"); ep != "1.2.3.4:51821" {
		t.Fatalf("sen0 endpoint = %v, ждём 1.2.3.4:51821", ep)
	}

	// Ключ пользователя перевыпущен с адресом релея.
	u, err := s.userGet("ivan")
	if err != nil || u == nil {
		t.Fatalf("userGet: %v", err)
	}
	outer, inner, confEp := vpnKeyFields(t, u.VpnKey)
	if outer != "relay.example.com" || inner != "relay.example.com" || confEp != "relay.example.com:4433" {
		t.Fatalf("новый ключ: hostName=%q/%q endpoint=%q", outer, inner, confEp)
	}

	// Сброс: cli.env без CLIENT_ENDPOINT, cfg вернулся к ServerIP/ownPort, active=false.
	code, resp = apiDo(t, s, tok, "PUT", "/api/client-endpoint", `{"endpoint":"off","reissue":true}`)
	if code != 200 || resp.Get2("endpoint") != "1.2.3.4:51820" || resp.Get2("own_endpoint") != "1.2.3.4:51820" || resp.Get2("active") != false {
		t.Fatalf("сброс: %d %s", code, string(jsjson.MustMarshal(resp)))
	}
	raw, _ = os.ReadFile(envFile)
	if strings.Contains(string(raw), "CLIENT_ENDPOINT") {
		t.Fatalf("CLIENT_ENDPOINT остался в cli.env: %q", raw)
	}
	cfg = s.cfg()
	if cfg.ClientIP != "1.2.3.4" || cfg.ClientPort != 51820 {
		t.Fatalf("cfg после сброса: %+v", cfg)
	}
	u, _ = s.userGet("ivan")
	outer, inner, confEp = vpnKeyFields(t, u.VpnKey)
	if outer != "1.2.3.4" || inner != "1.2.3.4" || confEp != "1.2.3.4:51820" {
		t.Fatalf("ключ после сброса: hostName=%q/%q endpoint=%q", outer, inner, confEp)
	}
}

func TestClientEndpointValidation(t *testing.T) {
	s, tok := slotsAuthServer(t)
	base := DefaultParams()
	s.c = Config{ServerIP: "1.2.3.4", ServerPort: 51820, ClientIP: "1.2.3.4", ClientPort: 51820, ServerName: "VPN",
		DNS1: "1.1.1.1", DNS2: "1.0.0.1", MTU: 1376, Keepalive: keepaliveByGen["2"], Subnet: "10.9", Gen: "2", Params: base}
	envFile := filepath.Join(t.TempDir(), "cli.env")
	t.Setenv("CLI_ENV_FILE", envFile)

	for _, body := range []string{
		`{"endpoint":"203.0.113.7"}`,
		`{"endpoint":"203.0.113.7:0"}`,
		`{"endpoint":"203.0.113.7:x"}`,
		`{"endpoint":123}`,
		`{}`,
	} {
		code, resp := apiDo(t, s, tok, "PUT", "/api/client-endpoint", body)
		if code != 400 {
			t.Errorf("%s: код %d, ждём 400 (%s)", body, code, string(jsjson.MustMarshal(resp)))
		}
		if msg, _ := resp.Get2("error").(string); msg == "" {
			t.Errorf("%s: нет текста ошибки", body)
		}
	}
	if cfg := s.cfg(); cfg.ClientIP != "1.2.3.4" || cfg.ClientPort != 51820 {
		t.Fatalf("cfg изменился при ошибках: %+v", cfg)
	}
	if _, err := os.Stat(envFile); err == nil {
		t.Fatalf("при ошибках создан cli.env")
	}

	// IPv6 нормализуется в скобки — и в ответе, и в cli.env.
	code, resp := apiDo(t, s, tok, "PUT", "/api/client-endpoint", `{"endpoint":"[2001:db8::1]:51820"}`)
	if code != 200 || resp.Get2("endpoint") != "[2001:db8::1]:51820" || resp.Get2("active") != true {
		t.Fatalf("IPv6 endpoint: %d %s", code, string(jsjson.MustMarshal(resp)))
	}
	raw, _ := os.ReadFile(envFile)
	if !strings.Contains(string(raw), "CLIENT_ENDPOINT=[2001:db8::1]:51820") {
		t.Fatalf("cli.env IPv6: %q", raw)
	}
}
