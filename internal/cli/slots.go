package cli

// Команда slots — каналы awg-ctrl: список, показ, создание и подъём/остановка.
// Читает и пишет тот же awg-ctrl, что и панель, через ctrlCall (internal-auth).
//
// GET /api/slots отдаёт {"slots":[...]}; отдельного GET /api/slots/:name в
// awg-ctrl нет, поэтому show выбирает канал из списка.

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/maeneko/forgetting/internal/jsjson"
)

var (
	reCtrlSlotName = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,32}$`)
	reSlotSubnet   = regexp.MustCompile(`^\d{1,3}\.\d{1,3}$`)
)

const slotsUsage = "Usage: awg-control slots [list|show <имя>|create <имя> [--kind vpn|sen] [--port N] [--subnet 10.x]|up <имя>|down <имя>] [--json]"

func (c *CLI) slotsCmd(args []string) {
	sub := "list"
	rest := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "--") {
		sub, rest = args[0], args[1:]
	}
	var err error
	switch sub {
	case "list":
		err = c.slotsList(rest)
	case "show":
		err = c.slotsShow(rest)
	case "create":
		err = c.slotsCreate(rest)
	case "up", "down":
		err = c.slotsAction(sub, rest)
	default:
		err = fmt.Errorf("неизвестное действие %q\n  %s", sub, slotsUsage)
	}
	if err != nil {
		errorf("  %v", err)
		os.Exit(1)
	}
}

// slotsData — тело GET /api/slots или ошибка awg-ctrl.
func (c *CLI) slotsData() (any, error) {
	r, err := c.ctrlCall("GET", "/api/slots", nil)
	if err != nil {
		return nil, fmt.Errorf("awg-ctrl недоступен: %w", err)
	}
	if r.status != 200 {
		return nil, ctrlError(r)
	}
	return r.data, nil
}

func (c *CLI) slotsList(args []string) error {
	f, err := parseCLIArgs(args, nil, []string{"json"})
	if err != nil {
		return err
	}
	data, err := c.slotsData()
	if err != nil {
		return err
	}
	if f.flag("json") {
		printJSON(data)
		return nil
	}
	lines := slotLines(data)
	fmt.Println()
	for _, line := range lines {
		fmt.Println(line)
	}
	fmt.Println()
	return nil
}

func (c *CLI) slotsShow(args []string) error {
	f, err := parseCLIArgs(args, nil, []string{"json"})
	if err != nil {
		return err
	}
	if len(f.pos) != 1 {
		return fmt.Errorf("нужно имя канала\n  %s", slotsUsage)
	}
	name := f.pos[0]
	data, err := c.slotsData()
	if err != nil {
		return err
	}
	slot := findSlot(data, name)
	if slot == nil {
		return fmt.Errorf("канал %s не найден", name)
	}
	if f.flag("json") {
		printJSON(slot)
		return nil
	}
	printSlot(slot)
	return nil
}

func (c *CLI) slotsCreate(args []string) error {
	f, err := parseCLIArgs(args, []string{"kind", "port", "subnet"}, []string{"json"})
	if err != nil {
		return err
	}
	if len(f.pos) != 1 {
		return fmt.Errorf("нужно имя канала\n  %s", slotsUsage)
	}
	name := f.pos[0]
	body, err := slotCreateBody(name, f)
	if err != nil {
		return err
	}
	r, err := c.ctrlCall("PUT", "/api/slots/"+name, body)
	if err != nil {
		return fmt.Errorf("awg-ctrl недоступен: %w", err)
	}
	if r.status == 409 && name == "awg1" {
		return fmt.Errorf("канал awg1 создаётся установщиком — через API его не создать. Другой канал: awg-control slots create sen0")
	}
	if r.status < 200 || r.status >= 300 {
		return ctrlError(r)
	}
	if f.flag("json") {
		printJSON(r.data)
		return nil
	}
	printSlot(r.data)
	return nil
}

func (c *CLI) slotsAction(action string, args []string) error {
	f, err := parseCLIArgs(args, nil, []string{"json"})
	if err != nil {
		return err
	}
	if len(f.pos) != 1 {
		return fmt.Errorf("нужно имя канала\n  %s", slotsUsage)
	}
	name := f.pos[0]
	r, err := c.ctrlCall("POST", "/api/slots/"+name+"/"+action, nil)
	if err != nil {
		return fmt.Errorf("awg-ctrl недоступен: %w", err)
	}
	if r.status < 200 || r.status >= 300 {
		return ctrlError(r)
	}
	if f.flag("json") {
		printJSON(r.data)
		return nil
	}
	printSlot(r.data)
	return nil
}

// slotCreateBody — тело PUT /api/slots/:name. Незаданные port/subnet не
// отправляем: awg-ctrl сам выберет свободные.
func slotCreateBody(name string, f *cliArgs) (jsjson.Object, error) {
	if !reCtrlSlotName.MatchString(name) {
		return nil, fmt.Errorf("имя канала: буквы, цифры, _ и -, до 32 символов")
	}
	if len(name) > 15 {
		return nil, fmt.Errorf("имя канала: до 15 символов — это имя интерфейса Linux")
	}
	kind := f.value("kind")
	switch kind {
	case "":
		kind = "sen"
	case "vpn", "sen":
	default:
		return nil, fmt.Errorf("--kind: vpn или sen")
	}
	body := jsjson.Object{{Key: "kind", Val: kind}}
	if f.has("port") {
		n, err := strconv.Atoi(f.value("port"))
		if err != nil || n < 1 || n > 65535 {
			return nil, fmt.Errorf("--port: целое число от 1 до 65535")
		}
		body = append(body, jsjson.KV{Key: "listen_port", Val: n})
	}
	if f.has("subnet") {
		sub := f.value("subnet")
		if !validSlotSubnet(sub) {
			return nil, fmt.Errorf("--subnet: два октета IPv4, например 10.10")
		}
		body = append(body, jsjson.KV{Key: "subnet", Val: sub})
	}
	return body, nil
}

// validSlotSubnet — та же проверка, что у awg-ctrl: два октета 1…254 без
// ведущих нулей.
func validSlotSubnet(v string) bool {
	if !reSlotSubnet.MatchString(v) {
		return false
	}
	for _, p := range strings.Split(v, ".") {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 254 || strconv.Itoa(n) != p {
			return false
		}
	}
	return true
}

// findSlot — канал по имени в ответе GET /api/slots.
func findSlot(data any, name string) any {
	list, _ := get(data, "slots").([]any)
	for _, item := range list {
		if n, _ := get(item, "name").(string); n == name {
			return item
		}
	}
	return nil
}

// slotLines — строки таблицы: имя, kind, state, port, subnet, peers.
func slotLines(data any) []string {
	list, _ := get(data, "slots").([]any)
	out := []string{fmt.Sprintf("  %s %s %s %s %s %s",
		pad("ИМЯ", 18), pad("KIND", 6), pad("STATE", 9), pad("PORT", 6), pad("SUBNET", 10), "PEERS")}
	if len(list) == 0 {
		return append(out, "  "+dim("Каналов нет"))
	}
	for _, item := range list {
		state := strOr(get(item, "state"), "?")
		if up, _ := get(item, "up").(bool); up && state != "up" {
			state = "up"
		}
		port := "—"
		if n, ok := get(item, "listen_port").(float64); ok && n > 0 {
			port = strconv.Itoa(int(n))
		}
		peers := 0
		if n, ok := get(item, "peers").(float64); ok {
			peers = int(n)
		}
		out = append(out, fmt.Sprintf("  %s %s %s %s %s %d",
			pad(strOr(get(item, "name"), "?"), 18),
			pad(strOr(get(item, "kind"), "?"), 6),
			pad(state, 9),
			pad(port, 6),
			pad(strOr(get(item, "subnet"), "—"), 10),
			peers))
	}
	return out
}

// printSlot — подробности одного канала (ответ show/create/up/down).
func printSlot(slot any) {
	name := strOr(get(slot, "name"), "?")
	state := strOr(get(slot, "state"), "?")
	if up, _ := get(slot, "up").(bool); up && state != "up" {
		state = "up"
	}
	port := "—"
	if n, ok := get(slot, "listen_port").(float64); ok && n > 0 {
		port = strconv.Itoa(int(n))
	}
	peers := 0
	if n, ok := get(slot, "peers").(float64); ok {
		peers = int(n)
	}
	fmt.Printf("\n  %s %s · %s · %s\n", bold(name), strOr(get(slot, "kind"), "?"), state, port)
	fmt.Printf("  %s\n", dim(fmt.Sprintf("subnet %s · пиров %d · endpoint %s",
		strOr(get(slot, "subnet"), "—"), peers, strOr(get(slot, "endpoint"), "—"))))
	if pub := strOr(get(slot, "public_key"), ""); pub != "" {
		fmt.Printf("  %s\n", dim("ключ сервера "+pub))
	}
	if ts, ok := get(slot, "created_at").(float64); ok && ts > 0 {
		fmt.Printf("  %s\n", dim("создан "+when(int64(ts))))
	}
	fmt.Println()
}
