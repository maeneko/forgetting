package cli

import (
	"strings"
	"testing"

	"github.com/maeneko/forgetting/internal/jsjson"
)

func TestParseCLIArgs(t *testing.T) {
	f, err := parseCLIArgs([]string{"sen0", "--kind", "sen", "--port=51821", "--json", "хвост"}, []string{"kind", "port"}, []string{"json"})
	if err != nil {
		t.Fatal(err)
	}
	if got := f.pos; len(got) != 2 || got[0] != "sen0" || got[1] != "хвост" {
		t.Errorf("позиционные: %v", got)
	}
	if f.value("kind") != "sen" || f.value("port") != "51821" || !f.flag("json") {
		t.Errorf("флаги: %+v", f)
	}
}

func TestParseCLIArgsErrors(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--nope"}, "неизвестный флаг --nope"},
		{[]string{"--kind"}, "флаг --kind требует значения"},
		{[]string{"--json=maybe"}, "нужно true или false"},
	} {
		if _, err := parseCLIArgs(c.args, []string{"kind"}, []string{"json"}); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("parseCLIArgs(%v) = %v, want %q", c.args, err, c.want)
		}
	}
}

func TestStringList(t *testing.T) {
	got := stringList("i1, endpoint device_key")
	if len(got) != 3 || got[0] != "i1" || got[1] != "endpoint" || got[2] != "device_key" {
		t.Errorf("stringList: %v", got)
	}
}

func TestSlotCreateBody(t *testing.T) {
	args, err := parseCLIArgs([]string{"sen0", "--kind", "sen", "--port", "51821", "--subnet", "10.10"}, []string{"kind", "port", "subnet"}, []string{"json"})
	if err != nil {
		t.Fatal(err)
	}
	body, err := slotCreateBody("sen0", args)
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := body.Get("kind"); v != "sen" {
		t.Errorf("kind: %v", v)
	}
	if v, _ := body.Get("listen_port"); v != 51821 {
		t.Errorf("listen_port: %v", v)
	}
	if v, _ := body.Get("subnet"); v != "10.10" {
		t.Errorf("subnet: %v", v)
	}

	// По умолчанию kind=sen, а порт/подсеть не отправляются — выберет awg-ctrl.
	def, err := parseCLIArgs([]string{"s1"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	body, err = slotCreateBody("s1", def)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := body.Get("listen_port"); ok {
		t.Error("listen_port не должен отправляться без флага")
	}
	if v, _ := body.Get("kind"); v != "sen" {
		t.Errorf("kind по умолчанию: %v", v)
	}
}

func TestSlotCreateBodyValidation(t *testing.T) {
	mk := func(args []string) error {
		f, err := parseCLIArgs(args, []string{"kind", "port", "subnet"}, []string{"json"})
		if err != nil {
			return err
		}
		_, err = slotCreateBody(f.pos[0], f)
		return err
	}
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"sen0", "--kind", "tap"}, "vpn или sen"},
		{[]string{"sen0", "--port", "0"}, "от 1 до 65535"},
		{[]string{"sen0", "--port", "70000"}, "от 1 до 65535"},
		{[]string{"sen0", "--subnet", "10.0"}, "два октета"},
		{[]string{"sen0", "--subnet", "10.300"}, "два октета"},
		{[]string{"verylongslotname1"}, "до 15 символов"},
		{[]string{"sen 0"}, "буквы, цифры"},
	} {
		if err := mk(c.args); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("slotCreateBody(%v) = %v, want %q", c.args, err, c.want)
		}
	}
}

func TestSlotLines(t *testing.T) {
	v, err := jsjson.Decode([]byte(`{"slots":[
		{"name":"awg1","kind":"vpn","state":"up","listen_port":47619,"subnet":"10.8","peers":3,"up":true},
		{"name":"sen0","kind":"sen","state":"down","listen_port":51821,"subnet":"10.10","peers":0,"up":false}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	lines := slotLines(v)
	if len(lines) != 3 {
		t.Fatalf("строк: %d, %v", len(lines), lines)
	}
	if !strings.Contains(lines[1], "awg1") || !strings.Contains(lines[1], "47619") || !strings.Contains(lines[1], "10.8") || !strings.Contains(lines[1], "3") {
		t.Errorf("строка awg1: %q", lines[1])
	}
	if !strings.Contains(lines[2], "sen0") || !strings.Contains(lines[2], "down") {
		t.Errorf("строка sen0: %q", lines[2])
	}
	if !strings.Contains(lines[0], "PORT") || !strings.Contains(lines[0], "PEERS") {
		t.Errorf("заголовок: %q", lines[0])
	}
}

func TestFindSlot(t *testing.T) {
	v, _ := jsjson.Decode([]byte(`{"slots":[{"name":"awg1"},{"name":"sen0"}]}`))
	if got := findSlot(v, "sen0"); got == nil {
		t.Fatal("sen0 не найден")
	}
	if got := findSlot(v, "sen9"); got != nil {
		t.Errorf("sen9 найден: %v", got)
	}
}
