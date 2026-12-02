package cli

import (
	"strings"
	"testing"

	"github.com/maeneko/forgetting/internal/jsjson"
)

func TestMigrationSlotName(t *testing.T) {
	for _, ok := range []string{"sen0", "sen-1", "s2", "a234567890123456"} {
		if !reUISlotName.MatchString(ok) {
			t.Errorf("%q должен быть допустим", ok)
		}
	}
	for _, bad := range []string{"", "Sen0", "0sen", "sen.0", "a2345678901234567"} {
		if reUISlotName.MatchString(bad) {
			t.Errorf("%q не должен быть допустим", bad)
		}
	}
}

func TestMigrationStartFlags(t *testing.T) {
	f, err := parseCLIArgs([]string{"--server", "3", "--to", "sen1", "--hard", "--yes", "--json"},
		[]string{"server", "to"}, []string{"hard", "yes", "json"})
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := f.intFlag("server", 0); n != 3 {
		t.Errorf("server: %d", n)
	}
	if f.value("to") != "sen1" || !f.flag("hard") || !f.flag("yes") || !f.flag("json") {
		t.Errorf("флаги: %+v", f)
	}

	def, err := parseCLIArgs(nil, []string{"server", "to"}, []string{"hard", "yes", "json"})
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := def.intFlag("server", 0); n != 0 {
		t.Errorf("server по умолчанию: %d", n)
	}
	if def.value("to") != "" {
		t.Errorf("to по умолчанию: %q", def.value("to"))
	}
}

func TestMigrationState(t *testing.T) {
	v, err := jsjson.Decode([]byte(`{"id":7,"state":"running","done":2,"total":5,"failed":1}`))
	if err != nil {
		t.Fatal(err)
	}
	got := migrationState(v)
	for _, want := range []string{"running", "2/5", "ошибок 1"} {
		if !strings.Contains(got, want) {
			t.Errorf("migrationState = %q, нет %q", got, want)
		}
	}
}

func TestMigrationParams(t *testing.T) {
	v, err := jsjson.Decode([]byte(`{"server_id":3,"from":"awg1","to":"sen0","hard":true,"created_at":1700000000}`))
	if err != nil {
		t.Fatal(err)
	}
	got := migrationParams(v)
	for _, want := range []string{"awg1 → sen0", "сервер 3", "жёсткий"} {
		if !strings.Contains(got, want) {
			t.Errorf("migrationParams = %q, нет %q", got, want)
		}
	}
}

func TestMigrationActionWord(t *testing.T) {
	if got := migrationActionWord("retry"); got != "повтор запущен" {
		t.Errorf("retry: %q", got)
	}
	if got := migrationActionWord("abort"); got != "прервано" {
		t.Errorf("abort: %q", got)
	}
}
