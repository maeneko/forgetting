package ctrl

import (
	"os"
	"strings"
	"testing"
)

// Первый SEN-канал берёт SEN_PORT/SEN_SUBNET из cli.env: так установщик готовит
// порт и подсеть заранее. SEN_SUBNET понимается и как октет, и как готовая подсеть.
func TestFirstSenSlotPrefersEnv(t *testing.T) {
	t.Setenv("SEN_PORT", "51999")
	t.Setenv("SEN_SUBNET", "20")

	s := slotsTestServer(t)
	sl, err := s.upsertSlot("sen0", "", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if sl.ListenPort != 51999 || sl.Subnet != "10.20" {
		t.Fatalf("sen0 = %d/%s, ждём 51999/10.20 из окружения", sl.ListenPort, sl.Subnet)
	}
	raw, err := os.ReadFile(s.confPathFor("sen0"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "ListenPort = 51999") ||
		!strings.Contains(string(raw), "Address = 10.20.0.1/16") {
		t.Fatalf("sen0.conf не отразил порт/подсеть из окружения:\n%s", raw)
	}
}

// SEN_SUBNET=10.20 — тоже допустимая форма (установщик пишет октет, но старые
// значения/ручные вызовы могут быть полной подсетью).
func TestFirstSenSlotDottedEnvSubnet(t *testing.T) {
	t.Setenv("SEN_PORT", "51999")
	t.Setenv("SEN_SUBNET", "10.20")

	s := slotsTestServer(t)
	sl, err := s.upsertSlot("sen0", "", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if sl.Subnet != "10.20" {
		t.Fatalf("sen0.Subnet = %q, ждём 10.20", sl.Subnet)
	}
}

// Занятые значения из окружения не роняют создание: порт/подсеть уходят к
// следующим свободным (awg1 — 10.9/51820, значит 10.10/51821).
func TestFirstSenSlotEnvBusyFallsBack(t *testing.T) {
	t.Setenv("SEN_PORT", "51820")
	t.Setenv("SEN_SUBNET", "10.9")

	s := slotsTestServer(t)
	sl, err := s.upsertSlot("sen0", "", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if sl.ListenPort != 51821 || sl.Subnet != "10.10" {
		t.Fatalf("sen0 = %d/%s, ждём свободные 51821/10.10", sl.ListenPort, sl.Subnet)
	}
}

// Явные port/subnet из API важнее окружения.
func TestSenSlotExplicitWinsEnv(t *testing.T) {
	t.Setenv("SEN_PORT", "51999")
	t.Setenv("SEN_SUBNET", "20")

	s := slotsTestServer(t)
	sl, err := s.upsertSlot("sen0", "", 51831, "10.30")
	if err != nil {
		t.Fatal(err)
	}
	if sl.ListenPort != 51831 || sl.Subnet != "10.30" {
		t.Fatalf("sen0 = %d/%s, ждём явные 51831/10.30", sl.ListenPort, sl.Subnet)
	}
}

// Окружение относится только к первому каналу: у второго свои порт и подсеть.
func TestSecondSenSlotIgnoresEnv(t *testing.T) {
	t.Setenv("SEN_PORT", "51999")
	t.Setenv("SEN_SUBNET", "20")

	s := slotsTestServer(t)
	if _, err := s.upsertSlot("sen0", "", 0, ""); err != nil {
		t.Fatal(err)
	}
	sl, err := s.upsertSlot("sen1", "", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if sl.ListenPort == 51999 || sl.Subnet == "10.20" {
		t.Fatalf("sen1 повторил окружение первого канала: %d/%s", sl.ListenPort, sl.Subnet)
	}
	if sl.ListenPort != 51821 || sl.Subnet != "10.10" {
		t.Fatalf("sen1 = %d/%s, ждём следующие свободные 51821/10.10", sl.ListenPort, sl.Subnet)
	}
}

// Испорченные значения окружения игнорируются без падения.
func TestSenSlotInvalidEnvIgnored(t *testing.T) {
	t.Setenv("SEN_PORT", "70000")
	t.Setenv("SEN_SUBNET", "0")

	s := slotsTestServer(t)
	sl, err := s.upsertSlot("sen0", "", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if sl.ListenPort != 51821 || sl.Subnet != "10.10" {
		t.Fatalf("sen0 = %d/%s, ждём 51821/10.10 при испорченном окружении", sl.ListenPort, sl.Subnet)
	}
}
