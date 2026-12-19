package ui

// Настройка приёма нод из панели: GET/PUT /ui/hub, сохранение NODE_PORT в cli.env и
// применение хаба без перезапуска (включение, смена порта, выключение).

import (
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

// waitHubListen ждёт, пока порт начнёт (want=true) или перестанет (want=false) принимать
// TCP-соединения. Именно dial, а не listen: пробный bind мог бы занять порт раньше хаба.
func waitHubListen(t *testing.T, port int, want bool) {
	t.Helper()
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	for range 150 {
		c, err := net.DialTimeout("tcp", addr, 100*time.Millisecond)
		if err == nil {
			c.Close()
		}
		if (err == nil) == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("порт %d: ожидали доступность=%v", port, want)
}

func TestHubSettingsAPI(t *testing.T) {
	if _, err := exec.LookPath("openssl"); err != nil {
		t.Skip("нет openssl — сертификат хаба не создать")
	}
	p := newMovePanel(t, "off", "")
	t.Setenv("CLI_ENV_FILE", p.env)
	p.a.nodes.Start()
	t.Cleanup(p.a.nodes.Stop)
	app := p.a.routes()
	tok := p.a.sign()

	// Без авторизации настройки хаба недоступны.
	if code, _, _ := networksWriteCall(t, app, "GET", "/ui/hub", "", ""); code != 401 {
		t.Fatalf("GET /ui/hub без токена: %d, ожидали 401", code)
	}
	if code, _, _ := networksWriteCall(t, app, "PUT", "/ui/hub", "", `{"enabled":true,"port":40555}`); code != 401 {
		t.Fatalf("PUT /ui/hub без токена: %d, ожидали 401", code)
	}

	// Изначально NODE_PORT пуст — приём нод выключен.
	code, out, raw := networksWriteCall(t, app, "GET", "/ui/hub", tok, "")
	if code != 200 || field(out, "enabled") != false || field(out, "port") != nil || field(out, "ready") != false {
		t.Fatalf("GET /ui/hub выключенный: %d %s", code, raw)
	}
	if hub := p.a.nodes.hubReady(); hub {
		t.Fatal("хаб готов без NODE_PORT")
	}

	// Включение на свободном порту: создаётся TLS-идентичность, порт слушается,
	// NODE_PORT пишется в cli.env, списки /ui/nodes и /ui/relays видят hub:true.
	port1 := freePort(t)
	body := `{"enabled":true,"port":` + strconv.Itoa(port1) + `}`
	code, out, raw = networksWriteCall(t, app, "PUT", "/ui/hub", tok, body)
	if code != 200 || field(out, "enabled") != true || field(out, "port") != float64(port1) ||
		field(out, "ready") != true || field(out, "ok") != true {
		t.Fatalf("включение хаба: %d %s", code, raw)
	}
	if p.a.nodes.hubPort() != port1 || !p.a.nodes.hubReady() {
		t.Fatalf("хаб не применён в рантайме: port=%d ready=%v", p.a.nodes.hubPort(), p.a.nodes.hubReady())
	}
	envRaw, err := os.ReadFile(p.env)
	if err != nil || !strings.Contains(string(envRaw), "NODE_PORT="+strconv.Itoa(port1)+"\n") {
		t.Fatalf("NODE_PORT не записан в cli.env: %v %q", err, envRaw)
	}
	waitHubListen(t, port1, true)

	if code, out, raw := networksWriteCall(t, app, "GET", "/ui/hub", tok, ""); code != 200 ||
		field(out, "enabled") != true || field(out, "port") != float64(port1) || field(out, "ready") != true {
		t.Fatalf("GET /ui/hub включённый: %d %s", code, raw)
	}
	if code, out, raw := networksWriteCall(t, app, "GET", "/ui/nodes", tok, ""); code != 200 || field(out, "hub") != true {
		t.Fatalf("GET /ui/nodes hub: %d %s", code, raw)
	}
	if code, out, raw := networksWriteCall(t, app, "GET", "/ui/relays", tok, ""); code != 200 || field(out, "hub") != true {
		t.Fatalf("GET /ui/relays hub: %d %s", code, raw)
	}

	// Повторное сохранение того же порта — успешно, хаб не ломается.
	if code, out, raw := networksWriteCall(t, app, "PUT", "/ui/hub", tok, body); code != 200 ||
		field(out, "port") != float64(port1) || field(out, "ready") != true {
		t.Fatalf("повторное включение: %d %s", code, raw)
	}

	// Смена порта: старый освобождается, новый слушается, cli.env обновлён.
	port2 := freePort(t)
	code, out, raw = networksWriteCall(t, app, "PUT", "/ui/hub", tok, `{"enabled":true,"port":`+strconv.Itoa(port2)+`}`)
	if code != 200 || field(out, "port") != float64(port2) || p.a.nodes.hubPort() != port2 {
		t.Fatalf("смена порта: %d %s", code, raw)
	}
	waitHubListen(t, port1, false)
	waitHubListen(t, port2, true)
	if envRaw, _ := os.ReadFile(p.env); !strings.Contains(string(envRaw), "NODE_PORT="+strconv.Itoa(port2)+"\n") {
		t.Fatalf("cli.env после смены порта: %q", envRaw)
	}

	// Выключение: порт освобождается, NODE_PORT пуст, hub:false в списках.
	code, out, raw = networksWriteCall(t, app, "PUT", "/ui/hub", tok, `{"enabled":false}`)
	if code != 200 || field(out, "enabled") != false || field(out, "port") != nil || field(out, "ready") != false {
		t.Fatalf("выключение хаба: %d %s", code, raw)
	}
	if p.a.nodes.hubReady() || p.a.nodes.hubPort() != 0 {
		t.Fatalf("хаб не выключен: port=%d ready=%v", p.a.nodes.hubPort(), p.a.nodes.hubReady())
	}
	waitHubListen(t, port2, false)
	if envRaw, _ := os.ReadFile(p.env); !strings.Contains(string(envRaw), "NODE_PORT=\n") {
		t.Fatalf("NODE_PORT не очищен в cli.env: %q", envRaw)
	}
	if code, out, raw := networksWriteCall(t, app, "GET", "/ui/nodes", tok, ""); code != 200 || field(out, "hub") != false {
		t.Fatalf("GET /ui/nodes после выключения: %d %s", code, raw)
	}
	if code, out, raw := networksWriteCall(t, app, "GET", "/ui/relays", tok, ""); code != 200 || field(out, "hub") != false {
		t.Fatalf("GET /ui/relays после выключения: %d %s", code, raw)
	}

	// Выключение через {off:true} тоже работает.
	if code, _, raw := networksWriteCall(t, app, "PUT", "/ui/hub", tok, `{"enabled":true,"port":`+strconv.Itoa(port2)+`}`); code != 200 {
		t.Fatalf("повторное включение перед off: %d %s", code, raw)
	}
	if code, out, raw := networksWriteCall(t, app, "PUT", "/ui/hub", tok, `{"off":true}`); code != 200 || field(out, "enabled") != false {
		t.Fatalf("выключение через off: %d %s", code, raw)
	}
	waitHubListen(t, port2, false)

	// Валидация порта.
	for _, bad := range []string{`{"enabled":true,"port":0}`, `{"enabled":true,"port":1.5}`, `{"enabled":true,"port":70000}`,
		`{"enabled":true,"port":"abc"}`, `{"enabled":true}`, `{"enabled":true,"port":-1}`} {
		if code, _, raw := networksWriteCall(t, app, "PUT", "/ui/hub", tok, bad); code != 400 {
			t.Fatalf("неверный порт %s: %d %s, ожидали 400", bad, code, raw)
		}
		if p.a.nodes.hubReady() {
			t.Fatalf("после ошибки %s хаб включился", bad)
		}
	}

	// Конфликт с портами панели и подписки.
	busy := freePort(t)
	t.Setenv("PORT", strconv.Itoa(busy))
	if code, _, raw := networksWriteCall(t, app, "PUT", "/ui/hub", tok, `{"enabled":true,"port":`+strconv.Itoa(busy)+`}`); code != 400 || !strings.Contains(raw, "занят панелью") {
		t.Fatalf("порт панели: %d %s", code, raw)
	}
	t.Setenv("PORT", "")
	t.Setenv("SUB_PORT", strconv.Itoa(busy))
	if code, _, raw := networksWriteCall(t, app, "PUT", "/ui/hub", tok, `{"enabled":true,"port":`+strconv.Itoa(busy)+`}`); code != 400 || !strings.Contains(raw, "занят подпиской") {
		t.Fatalf("порт подписки: %d %s", code, raw)
	}
	if p.a.nodes.hubReady() {
		t.Fatal("хаб включился на занятом порту")
	}
}
