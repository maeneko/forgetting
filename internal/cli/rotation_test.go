package cli

import (
	"strings"
	"testing"
	"time"

	"github.com/maeneko/forgetting/internal/jsjson"
	rot "github.com/maeneko/forgetting/internal/rotation"
)

func parsePolicyJSON(t *testing.T, raw string) (any, error) {
	t.Helper()
	return jsjson.Decode([]byte(raw))
}

func flags(t *testing.T, args []string) *cliArgs {
	t.Helper()
	f, err := parseCLIArgs(args,
		[]string{"server", "channel", "preset", "components", "interval-min", "interval-max", "days", "hours", "cohorts"},
		[]string{"global", "enabled", "disabled", "json"})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestRotationScope(t *testing.T) {
	for _, c := range []struct {
		args    []string
		scope   rot.ScopeKind
		server  int64
		channel string
	}{
		{[]string{}, rot.ScopeGlobal, 0, ""},
		{[]string{"--global"}, rot.ScopeGlobal, 0, ""},
		{[]string{"--server", "3"}, rot.ScopeServer, 3, ""},
		{[]string{"--server", "0", "--channel", "sen0"}, rot.ScopeChannel, 0, "sen0"},
	} {
		scope, server, channel, err := rotationScope(flags(t, c.args))
		if err != nil {
			t.Errorf("%v: %v", c.args, err)
			continue
		}
		if scope != c.scope || server != c.server || channel != c.channel {
			t.Errorf("%v → %s %d %s", c.args, scope, server, channel)
		}
	}

	for _, args := range [][]string{
		{"--global", "--server", "1"},
		{"--channel", "sen0"},
		{"--server", "-1"},
	} {
		if _, _, _, err := rotationScope(flags(t, args)); err == nil {
			t.Errorf("%v: ожидалась ошибка", args)
		}
	}
}

func TestParseDayList(t *testing.T) {
	days, err := parseDayList("mon, wed,сб")
	if err != nil {
		t.Fatal(err)
	}
	want := []time.Weekday{time.Monday, time.Wednesday, time.Saturday}
	if len(days) != len(want) {
		t.Fatalf("дни: %v", days)
	}
	for i := range want {
		if days[i] != want[i] {
			t.Errorf("день %d: %v", i, days[i])
		}
	}
	if _, err := parseDayList("funday"); err == nil {
		t.Error("funday должен быть ошибкой")
	}
}

func TestParseHourList(t *testing.T) {
	hours, err := parseHourList("0,3,23")
	if err != nil {
		t.Fatal(err)
	}
	if len(hours) != 3 || hours[0] != 0 || hours[1] != 3 || hours[2] != 23 {
		t.Errorf("часы: %v", hours)
	}
	for _, bad := range []string{"24", "-1", "x"} {
		if _, err := parseHourList(bad); err == nil {
			t.Errorf("%q: ожидалась ошибка", bad)
		}
	}
}

func TestRotationPolicyFromFlags(t *testing.T) {
	base := rot.DefaultPolicy()

	p, err := rotationPolicyFromFlags(base, flags(t, []string{"--preset", "custom", "--components", "i1,endpoint", "--interval-min", "72", "--interval-max", "96", "--days", "mon,wed", "--hours", "3,4", "--cohorts", "4", "--disabled"}))
	if err != nil {
		t.Fatal(err)
	}
	if p.Preset != rot.PresetCustom || p.Enabled {
		t.Errorf("preset/enabled: %s %v", p.Preset, p.Enabled)
	}
	if p.IntervalMin != 72*time.Hour || p.IntervalMax != 96*time.Hour {
		t.Errorf("интервал: %s–%s", p.IntervalMin, p.IntervalMax)
	}
	if len(p.Components) != 2 || p.Components[0] != rot.CompI1 || p.Components[1] != rot.CompEndpoint {
		t.Errorf("компоненты: %v", p.Components)
	}
	if len(p.Days) != 2 || p.Days[0] != time.Monday || p.Days[1] != time.Wednesday {
		t.Errorf("дни: %v", p.Days)
	}
	if len(p.Hours) != 2 || p.CohortTotal != 4 {
		t.Errorf("часы/когорты: %v %d", p.Hours, p.CohortTotal)
	}
}

func TestRotationPolicyValidation(t *testing.T) {
	base := rot.DefaultPolicy()
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--preset", "custom"}, "custom без компонентов"},
		{[]string{"--preset", "wild"}, "safe, full или custom"},
		{[]string{"--interval-min", "10"}, "интервал"},
		{[]string{"--cohorts", "0"}, "больше нуля"},
		{[]string{"--enabled", "--disabled"}, "взаимоисключающие"},
		{[]string{"--preset", "custom", "--components", "nope"}, "неизвестный компонент"},
		{[]string{"--components", "i1"}, "только с --preset custom"},
		{[]string{"--preset", "custom", "--components", "i1,i1"}, "дважды"},
	} {
		if _, err := rotationPolicyFromFlags(base, flags(t, c.args)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v = %v, want %q", c.args, err, c.want)
		}
	}
}

func TestRotationPolicyBody(t *testing.T) {
	p := rot.Policy{
		Enabled: true, Preset: rot.PresetSafe,
		IntervalMin: 60 * time.Hour, IntervalMax: 120 * time.Hour,
		Days: []time.Weekday{time.Monday}, Hours: []int{3}, CohortTotal: 3,
	}
	body := rotationPolicyBody(rot.ScopeChannel, 7, "sen0", p)
	if v, _ := body.Get("scope"); v != "channel" {
		t.Errorf("scope: %v", v)
	}
	if v, _ := body.Get("server_id"); v != int64(7) {
		t.Errorf("server_id: %v", v)
	}
	if v, _ := body.Get("channel"); v != "sen0" {
		t.Errorf("channel: %v", v)
	}
	if v, _ := body.Get("components"); len(v.([]any)) != 1 || v.([]any)[0] != "i1" {
		t.Errorf("components: %v", v)
	}
	if v, _ := body.Get("days"); len(v.([]any)) != 1 || v.([]any)[0] != "mon" {
		t.Errorf("days: %v", v)
	}

	global := rotationPolicyBody(rot.ScopeGlobal, 0, "", p)
	if _, ok := global.Get("channel"); ok {
		t.Error("у глобальной политики не должно быть channel")
	}
}

func TestPolicyText(t *testing.T) {
	v, err := parsePolicyJSON(t, `{"enabled":true,"preset":"custom","components":["i1","endpoint"],
		"interval_min_hours":60,"interval_max_hours":120,"days":["mon"],"hours":[3],
		"cohort_total":3,"cohort_index":1,"next_at":null}`)
	if err != nil {
		t.Fatal(err)
	}
	text := policyText(v)
	for _, want := range []string{"вкл", "custom", "i1,endpoint", "60–120 ч", "когорта 1/3", "mon"} {
		if !strings.Contains(text, want) {
			t.Errorf("policyText = %q, нет %q", text, want)
		}
	}
	if got := policyText(nil); !strings.Contains(got, "не задана") {
		t.Errorf("nil: %q", got)
	}
}

func TestPolicyFromJSON(t *testing.T) {
	v, err := parsePolicyJSON(t, `{"enabled":true,"preset":"custom","components":["i1"],
		"interval_min_hours":72,"interval_max_hours":96,"days":["mon","wed"],"hours":[4,5],"cohort_total":2}`)
	if err != nil {
		t.Fatal(err)
	}
	p := policyFromJSON(v)
	if !p.Enabled || p.Preset != rot.PresetCustom || p.IntervalMin != 72*time.Hour || p.CohortTotal != 2 {
		t.Errorf("политика: %+v", p)
	}
	if len(p.Days) != 2 || p.Days[1] != time.Wednesday || len(p.Hours) != 2 || p.Hours[1] != 5 {
		t.Errorf("окно: %v %v", p.Days, p.Hours)
	}
}
