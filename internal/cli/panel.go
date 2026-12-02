package cli

// Общее для команд, которые ходят в панель (slots, rotate, migrate-sen):
// клиент panelapi, разбор флагов и машинный вывод JSON.
//
// Ручные команды панели требуют UI_PASS: без него панель не примет логин.
// Адрес берётся из panelURL() — с секретным префиксом, если он задан.

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/maeneko/forgetting/internal/jsjson"
	"github.com/maeneko/forgetting/internal/panelapi"
)

// panelClient — клиент панели или понятная ошибка «панель не настроена».
// Ошибку печатаем сразу и выходим: без панели этим командам делать нечего.
func panelClient() (*panelapi.Client, error) {
	base := panelURL()
	if base == "" {
		return nil, fmt.Errorf("панель не настроена: нет UI_PORT — это нода без своей панели")
	}
	pass := os.Getenv("UI_PASS")
	if pass == "" {
		return nil, fmt.Errorf("панель не настроена: не задан пароль UI_PASS (awg-control credentials pass)")
	}
	return panelapi.New(panelapi.Config{
		BaseURL: base,
		User:    env("UI_USER", "admin"),
		Pass:    pass,
	}), nil
}

// mustPanel — panelClient с выходом при ошибке настройки.
func mustPanel() *panelapi.Client {
	cl, err := panelClient()
	if err != nil {
		errorf("  %v", err)
		os.Exit(1)
	}
	return cl
}

// printJSON — машинный вывод без баннеров и цветов. Сырой ответ панели
// печатается как есть (panelapi сохраняет тело), разобранный — компактно.
func printJSON(v any) {
	switch x := v.(type) {
	case json.RawMessage:
		if len(strings.TrimSpace(string(x))) == 0 {
			return
		}
		os.Stdout.Write(x)
		fmt.Println()
	default:
		fmt.Println(string(jsjson.MustMarshal(v)))
	}
}

// ── Разбор аргументов ───────────────────────────────────────────────────────

// cliArgs — позиционные аргументы и флаги команды. В отличие от flag,
// флаги можно ставить после позиционных (`slots create sen0 --kind sen`).
type cliArgs struct {
	pos   []string
	vals  map[string]string
	bools map[string]bool
	set   map[string]bool
}

// parseCLIArgs разбирает args по спискам известных флагов. Неизвестный флаг —
// ошибка, а не молчаливое игнорирование: опечатка не должна менять поведение.
func parseCLIArgs(args []string, valueFlags, boolFlags []string) (*cliArgs, error) {
	values := make(map[string]bool, len(valueFlags))
	for _, n := range valueFlags {
		values[n] = true
	}
	bools := make(map[string]bool, len(boolFlags))
	for _, n := range boolFlags {
		bools[n] = true
	}
	out := &cliArgs{
		vals:  map[string]string{},
		bools: map[string]bool{},
		set:   map[string]bool{},
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			out.pos = append(out.pos, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(a, "--") {
			out.pos = append(out.pos, a)
			continue
		}
		name := strings.TrimPrefix(a, "--")
		if eq := strings.IndexByte(name, '='); eq >= 0 {
			val := name[eq+1:]
			name = name[:eq]
			switch {
			case values[name]:
				out.vals[name], out.set[name] = val, true
			case bools[name]:
				b, err := strconv.ParseBool(val)
				if err != nil {
					return nil, fmt.Errorf("флаг --%s: нужно true или false", name)
				}
				out.bools[name], out.set[name] = b, true
			default:
				return nil, fmt.Errorf("неизвестный флаг --%s", name)
			}
			continue
		}
		switch {
		case values[name]:
			if i+1 >= len(args) {
				return nil, fmt.Errorf("флаг --%s требует значения", name)
			}
			i++
			out.vals[name], out.set[name] = args[i], true
		case bools[name]:
			out.bools[name], out.set[name] = true, true
		default:
			return nil, fmt.Errorf("неизвестный флаг --%s", name)
		}
	}
	return out, nil
}

func (a *cliArgs) has(name string) bool     { return a.set[name] }
func (a *cliArgs) flag(name string) bool    { return a.bools[name] }
func (a *cliArgs) value(name string) string { return a.vals[name] }

// intFlag — целое значение флага; отсутствие флага даёт def.
func (a *cliArgs) intFlag(name string, def int64) (int64, error) {
	if !a.has(name) {
		return def, nil
	}
	raw := strings.TrimSpace(a.value(name))
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("--%s: нужно целое число", name)
	}
	return n, nil
}

// stringList — список через запятую/пробел: «i1,endpoint» и «i1 endpoint».
func stringList(raw string) []string {
	return strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t'
	})
}
