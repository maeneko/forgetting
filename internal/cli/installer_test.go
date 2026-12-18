package cli

import "testing"

// updateApplyEnviron — окружение установщика при обновлении по WSS: без параметров агента,
// маркеров systemd и старых ACTION/AUTO, но с ACTION=update AUTO=y.
func TestUpdateApplyEnviron(t *testing.T) {
	orig := []string{
		"PATH=/usr/bin",
		"HOME=/root",
		"ACTION=uninstall",
		"AUTO=n",
		"UNINSTALL=1",
		"INVOCATION_ID=abc",
		"NOTIFY_SOCKET=/run/systemd/notify",
		"JOURNAL_STREAM=1:2",
		"MANAGERPID=10",
		"WATCHDOG_PID=11",
		"WATCHDOG_USEC=12",
		"LISTEN_FDS=1",
		"LISTEN_PID=13",
		"LISTEN_FDNAMES=sock",
		"CORE_HOST=91.107.123.179",
		"CORE_PORT=40222",
		"CORE_ENDPOINT=wss://example",
		"CORE_PIN=pin",
		"NODE_ID=28",
		"NODE_KEY_FILE=/opt/awg-control/node.key",
		"JOIN_SECRET=secret",
		"CLI_ENV_FILE=/opt/awg-control/cli/cli.env",
		"AWGCTRL_PORT=3005",
		"INTERNAL_AUTH_KEY_FILE=/opt/awg-control/internal.key",
		"AGENT_METRICS_PORT=9100",
		"PROM_URL=http://127.0.0.1:9100",
		"MONITOR_HASH_FILE=/opt/awg-control/monitor.hash",
		// Окружение сервиса панели (fallback-запуск без systemd-run наследует его).
		"PORT=8080",
		"UI_PASS=secret",
		"JWT_SECRET=jwt",
		"SUB_HOST=sub.example.com",
		"LOCAL_NODE=on",
		"BRAND=Forgetting",
		"VERSION=0.6.3",
		// Не должно вырезаться: не служебные переменные агента/systemd.
		"ACTION_LIKE=keep",
		"NODE_ID_EXTRA=keep",
		"SERVER_NAME=keep",
	}
	got := updateApplyEnviron(orig)
	env := map[string]string{}
	for _, kv := range got {
		k, v, ok := cutKV(kv)
		if !ok {
			t.Fatalf("строка без =: %q", kv)
		}
		if _, dup := env[k]; dup {
			t.Fatalf("дубль %s", k)
		}
		env[k] = v
	}
	for _, k := range updateApplyEnv {
		if k == "ACTION" || k == "AUTO" {
			continue // эти две выставляются заново ниже
		}
		if _, exists := env[k]; exists {
			t.Errorf("%s не вырезана", k)
		}
	}
	want := map[string]string{
		"PATH": "/usr/bin", "HOME": "/root",
		"ACTION": "update", "AUTO": "y",
		"ACTION_LIKE": "keep", "NODE_ID_EXTRA": "keep", "SERVER_NAME": "keep",
	}
	for k, v := range want {
		if env[k] != v {
			t.Errorf("%s = %q, ожидали %q", k, env[k], v)
		}
	}
	if len(env) != len(want) {
		t.Errorf("лишние переменные: %v", env)
	}
}

func cutKV(kv string) (string, string, bool) {
	for i := 0; i < len(kv); i++ {
		if kv[i] == '=' {
			return kv[:i], kv[i+1:], true
		}
	}
	return kv, "", false
}
