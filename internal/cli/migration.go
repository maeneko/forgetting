package cli

// Команда migrate-sen — перенос устройств с legacy-канала на SEN через панель.
//
// Панель сама делает строгий preflight: сервер в сети, целевой канал есть в
// живом awg-ctrl и он SEN, устройства на исходном канале есть, ротация не идёт.
// CLI проверяет то, что видно из списка сетей: сервер известен, а если целевой
// канал уже в профиле — он SEN. Отсутствие канала в профиле не блокирует:
// профиль может отставать, окончательное слово — за панелью.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"

	"github.com/maeneko/forgetting/internal/jsjson"
	"github.com/maeneko/forgetting/internal/panelapi"
)

var reUISlotName = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,15}$`)

const migrationUsage = "Usage: awg-control migrate-sen [list [--server N]|show <id>|start [--server N] [--to sen0] [--hard] [--yes]|retry <id>|abort <id>] [--json]"

func (c *CLI) migrateSENCmd(args []string) {
	sub, rest := "list", args
	if len(args) > 0 && !strings.HasPrefix(args[0], "--") {
		sub, rest = args[0], args[1:]
	}
	var err error
	switch sub {
	case "list":
		err = c.migrateSENList(rest)
	case "show":
		err = c.migrateSENShow(rest)
	case "start":
		err = c.migrateSENStart(rest)
	case "retry", "abort":
		err = c.migrateSENAction(sub, rest)
	default:
		err = fmt.Errorf("неизвестное действие %q\n  %s", sub, migrationUsage)
	}
	if err != nil {
		errorf("  %v", err)
		os.Exit(1)
	}
}

func (c *CLI) migrateSENList(args []string) error {
	f, err := parseCLIArgs(args, []string{"server"}, []string{"json"})
	if err != nil {
		return err
	}
	if len(f.pos) != 0 {
		return fmt.Errorf("лишний аргумент %q\n  %s", f.pos[0], migrationUsage)
	}
	serverID, err := serverFlag(f)
	if err != nil {
		return err
	}
	raw, err := mustPanel().Migrations(context.Background(), serverID)
	if err != nil {
		return err
	}
	if f.flag("json") {
		printJSON(raw)
		return nil
	}
	v, err := jsjson.Decode(raw)
	if err != nil {
		return fmt.Errorf("разбор списка переносов: %w", err)
	}
	printMigrationList(v)
	return nil
}

func (c *CLI) migrateSENShow(args []string) error {
	f, err := parseCLIArgs(args, nil, []string{"json"})
	if err != nil {
		return err
	}
	id, err := oneID(f, "задания")
	if err != nil {
		return err
	}
	raw, err := mustPanel().Migration(context.Background(), id)
	if err != nil {
		return err
	}
	if f.flag("json") {
		printJSON(raw)
		return nil
	}
	v, err := jsjson.Decode(raw)
	if err != nil {
		return fmt.Errorf("разбор задания: %w", err)
	}
	printMigrationJob(v)
	return nil
}

func (c *CLI) migrateSENStart(args []string) error {
	f, err := parseCLIArgs(args, []string{"server", "to"}, []string{"hard", "yes", "json"})
	if err != nil {
		return err
	}
	if len(f.pos) != 0 {
		return fmt.Errorf("лишний аргумент %q\n  %s", f.pos[0], migrationUsage)
	}
	serverID, err := serverFlag(f)
	if err != nil {
		return err
	}
	to := f.value("to")
	if to == "" {
		to = "sen0"
	}
	if !reUISlotName.MatchString(to) {
		return fmt.Errorf("--to: имя канала 1–16 символов [a-z0-9_-], начиная с буквы")
	}
	ctx := context.Background()
	cl := mustPanel()
	if err := migrationPreflight(ctx, cl, serverID, to); err != nil {
		return err
	}
	if !f.flag("yes") {
		mode := "мягкий"
		if f.flag("hard") {
			mode = "жёсткий (клиенты переключатся без rekey)"
		}
		fmt.Printf("\n  Перенос legacy-SEN: сервер %d → канал %s · %s\n", serverID, to, mode)
		if !c.confirmYes("  Продолжить?") {
			fmt.Println("  Отменено")
			return nil
		}
	}
	raw, err := cl.CreateLegacySEN(ctx, serverID, to, f.flag("hard"))
	if err != nil {
		return err
	}
	v, err := jsjson.Decode(raw)
	if err != nil {
		return fmt.Errorf("разбор ответа переноса: %w", err)
	}
	idf, _ := get(v, "job_id").(float64)
	if idf <= 0 {
		return fmt.Errorf("панель не вернула номер задания переноса")
	}
	jobID := int64(idf)
	// POST legacy-sen только создаёт задание; worker запускает отдельный
	// POST /ui/migrations/<id>/start (так же делает вкладка «Сети»).
	launched, err := migrationStartJob(ctx, cl, jobID)
	if err != nil {
		return fmt.Errorf("задание #%d создано, но не запустилось: %w", jobID, err)
	}
	if f.flag("json") {
		printJSON(raw)
		return nil
	}
	if launched {
		fmt.Printf("\n  %s Задание #%s запущено · устройств %s\n", green("✓"), jsNumber(v, "job_id"), jsNumber(v, "total"))
	} else {
		fmt.Printf("\n  %s Задание #%s уже выполняется\n", green("✓"), jsNumber(v, "job_id"))
	}
	fmt.Printf("  %s\n\n", dim(fmt.Sprintf("Ход: awg-control migrate-sen show %s", jsNumber(v, "job_id"))))
	return nil
}

// migrationStartJob — запуск worker'а задания. 409 значит, что он уже идёт:
// это не ошибка, а тот же результат.
func migrationStartJob(ctx context.Context, cl *panelapi.Client, id int64) (bool, error) {
	_, err := cl.MigrationAction(ctx, id, "start")
	if err == nil {
		return true, nil
	}
	var pe *panelapi.Error
	if errors.As(err, &pe) && pe.Status == 409 {
		return false, nil
	}
	return false, err
}

func (c *CLI) migrateSENAction(action string, args []string) error {
	f, err := parseCLIArgs(args, nil, []string{"json"})
	if err != nil {
		return err
	}
	id, err := oneID(f, "задания")
	if err != nil {
		return err
	}
	raw, err := mustPanel().MigrationAction(context.Background(), id, action)
	if err != nil {
		return err
	}
	if f.flag("json") {
		printJSON(raw)
		return nil
	}
	fmt.Printf("\n  %s Задание #%d: %s\n\n", green("✓"), id, migrationActionWord(action))
	return nil
}

func migrationActionWord(action string) string {
	switch action {
	case "retry":
		return "повтор запущен"
	case "abort":
		return "прервано"
	default:
		return action
	}
}

// migrationPreflight — проверки, доступные до POST. Сервер должен быть в
// реестре панели; если целевой канал уже в профиле, он обязан быть SEN.
func migrationPreflight(ctx context.Context, cl *panelapi.Client, serverID int64, to string) error {
	raw, err := cl.Networks(ctx, serverID)
	if err != nil {
		return err
	}
	v, err := jsjson.Decode(raw)
	if err != nil {
		return fmt.Errorf("разбор сетей панели: %w", err)
	}
	servers, _ := get(v, "servers").([]any)
	var found bool
	for _, srv := range servers {
		id, _ := get(srv, "server_id").(float64)
		if int64(id) != serverID {
			continue
		}
		found = true
		slots, _ := get(srv, "slots").([]any)
		for _, sl := range slots {
			if name, _ := get(sl, "name").(string); name != to {
				continue
			}
			kind, _ := get(sl, "kind").(string)
			if kind != "sen" {
				return fmt.Errorf("канал %s не SEN (kind=%s) — legacy-SEN переносится только на SEN-канал", to, strOr(kind, "?"))
			}
			return nil
		}
		break
	}
	if !found {
		return fmt.Errorf("сервер %d не найден в панели", serverID)
	}
	// Профиль панели мог ещё не увидеть только что созданный канал; панель
	// проверит его в живом awg-ctrl и вернет 404, если канала действительно нет.
	return nil
}

// ── Вывод ───────────────────────────────────────────────────────────────────

func printMigrationList(v any) {
	jobs, _ := get(v, "jobs").([]any)
	fmt.Println()
	for _, job := range jobs {
		fmt.Printf("  #%-5s %s %s\n", jsNumber(job, "id"), pad(migrationState(job), 10), migrationParams(job))
	}
	if len(jobs) == 0 {
		fmt.Println("  " + dim("Переносов нет"))
	}
	fmt.Println()
}

func migrationState(job any) string {
	state := strOr(get(job, "state"), "?")
	done := jsNumber(job, "done")
	total := jsNumber(job, "total")
	failed := jsNumber(job, "failed")
	tail := fmt.Sprintf("%s/%s", done, total)
	if failed != "0" {
		tail += " · ошибок " + failed
	}
	return state + " " + tail
}

func migrationParams(job any) string {
	from := strOr(get(job, "from"), "—")
	to := strOr(get(job, "to"), "—")
	mode := "мягкий"
	if hard, _ := get(job, "hard").(bool); hard {
		mode = "жёсткий"
	}
	server := jsNumber(job, "server_id")
	line := fmt.Sprintf("%s → %s · сервер %s · %s", from, to, server, mode)
	if ts, ok := get(job, "created_at").(float64); ok && ts > 0 {
		line += " · " + when(int64(ts))
	}
	if reason := strOr(get(job, "reason"), ""); reason != "" {
		line += " · " + reason
	}
	return line
}

func printMigrationJob(v any) {
	fmt.Println()
	fmt.Printf("  Задание #%s · сервер %s · %s\n", jsNumber(v, "id"), jsNumber(v, "server_id"), migrationState(v))
	fmt.Printf("  %s\n", migrationParams(v))
	if errText := strOr(get(v, "error"), ""); errText != "" {
		fmt.Printf("  %s\n", yellow("ошибка: "+errText))
	}
	if ts, ok := get(v, "finished_at").(float64); ok && ts > 0 {
		fmt.Printf("  %s\n", dim("завершено "+when(int64(ts))))
	}
	moves, _ := get(v, "moves").([]any)
	if len(moves) > 0 {
		fmt.Println()
		for _, m := range moves {
			tail := ""
			if e := strOr(get(m, "last_error"), ""); e != "" {
				tail = " · " + e
			}
			fmt.Printf("  %s %s → %s %s%s\n",
				pad(strOr(get(m, "device_id"), "?"), 12),
				pad(strOr(get(m, "from_slot"), "—"), 8),
				pad(strOr(get(m, "to_slot"), "—"), 8),
				pad(strOr(get(m, "state"), "?"), 12), dim(tail))
		}
	}
	fmt.Println()
}
