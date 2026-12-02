package ctrl

import (
	"strings"
	"testing"
)

// Имена правил: awg1 сохраняет прежние, SEN получает свои, каналы не пересекаются даже
// при именах, которые nft не принимает без кавычек.
func TestShapingNamesPerSlot(t *testing.T) {
	if got := ifbNameFor(slotAwg1); got != "ifb-awg" {
		t.Fatalf("ifb awg1 = %q, ждём прежнее ifb-awg", got)
	}
	if got := shapeTableFor(slotAwg1); got != "awg_shape" {
		t.Fatalf("nft-таблица awg1 = %q, ждём прежнюю awg_shape", got)
	}
	if got := ifbNameFor("sen0"); got != "ifb-sen0" {
		t.Fatalf("ifb sen0 = %q, ждём ifb-sen0", got)
	}
	if got := shapeTableFor("sen0"); got != "awg_shape_sen0" {
		t.Fatalf("nft-таблица sen0 = %q, ждём awg_shape_sen0", got)
	}
	if shapeTableFor("a-b") == shapeTableFor("a_b") {
		t.Fatalf("таблицы a-b и a_b совпали: очистка одного снесла бы правила другого")
	}
	if shapeTableFor("sen0") == shapeTableFor("sen1") {
		t.Fatalf("таблицы sen0 и sen1 совпали")
	}
	if n := len(ifbNameFor("abcdefghijklmno")); n > maxIfaceLen {
		t.Fatalf("имя ifb длиной %d > %d: Linux не примет", n, maxIfaceLen)
	}
}

// Скрипт nft одного канала не содержит правил другого.
func TestShapingScriptPerSlot(t *testing.T) {
	h := newShaping(&Server{iface: slotAwg1})

	awg := h.nftScript(slotAwg1, nil)
	if !strings.Contains(awg, "table inet awg_shape {") || !strings.Contains(awg, `oifname "awg1"`) {
		t.Fatalf("скрипт awg1 потерял прежние имя/oifname: %s", awg)
	}
	if strings.Contains(awg, "sen0") {
		t.Fatalf("в скрипт awg1 попал sen0: %s", awg)
	}

	sen := h.nftScript("sen0", []string{"10.10.0.2"})
	for _, want := range []string{"table inet awg_shape_sen0 {", `oifname "sen0"`, "10.10.0.2"} {
		if !strings.Contains(sen, want) {
			t.Fatalf("скрипт sen0 без %q: %s", want, sen)
		}
	}
	if strings.Contains(sen, `oifname "awg1"`) || strings.Contains(sen, "table inet awg_shape {") {
		t.Fatalf("скрипт sen0 смешал каналы: %s", sen)
	}
}

// «Тяжёлые»/фоновый класс считаются по каналу: адрес sen0 не становится меткой awg1 и
// наоборот.
func TestShapingPriorityPerSlot(t *testing.T) {
	h := newShaping(&Server{iface: slotAwg1})
	h.mu.Lock()
	h.stateLocked(slotAwg1).applied = setOf([]string{"10.9.0.2"})
	h.stateLocked("sen0").applied = setOf([]string{"10.10.0.2"})
	h.mu.Unlock()

	if got := h.PriorityOfSlot(slotAwg1, "10.9.0.2"); got != "background" {
		t.Fatalf("awg1/10.9.0.2 = %q, ждём background", got)
	}
	if got := h.PriorityOfSlot("sen0", "10.9.0.2"); got != "normal" {
		t.Fatalf("sen0 видит метку awg1: %q", got)
	}
	if got := h.PriorityOfSlot(slotAwg1, "10.10.0.2"); got != "normal" {
		t.Fatalf("awg1 видит метку sen0: %q", got)
	}
	if got := h.PriorityOf("10.10.0.2"); got != "background" {
		t.Fatalf("общая метка (для панели без привязки к каналу) = %q", got)
	}
}

// Таблицы nft торрента: awg1 — прежняя, SEN — своя; скрипт ловит только свой iifname.
func TestTorrentScriptPerSlot(t *testing.T) {
	if got := torrentTableFor(slotAwg1); got != "awg_torrent" {
		t.Fatalf("таблица awg1 = %q, ждём прежнюю awg_torrent", got)
	}
	if got := torrentTableFor("sen0"); got != "awg_torrent_sen0" {
		t.Fatalf("таблица sen0 = %q, ждём awg_torrent_sen0", got)
	}
	if torrentTableFor("a-b") == torrentTableFor("a_b") {
		t.Fatalf("таблицы a-b и a_b совпали: один канал снял бы блокировку другого")
	}

	tr := &Torrent{s: &Server{iface: slotAwg1}}
	awg := tr.script(slotAwg1, true)
	if !strings.Contains(awg, "table inet awg_torrent {") || !strings.Contains(awg, `iifname "awg1"`) {
		t.Fatalf("скрипт awg1 потерял прежние имя/iifname: %s", awg)
	}
	if strings.Contains(awg, "sen0") {
		t.Fatalf("в скрипт awg1 попал sen0: %s", awg)
	}

	sen := tr.script("sen0", true)
	for _, want := range []string{"table inet awg_torrent_sen0 {", `iifname "sen0"`, "hook forward"} {
		if !strings.Contains(sen, want) {
			t.Fatalf("скрипт sen0 без %q: %s", want, sen)
		}
	}
	if strings.Contains(sen, `iifname "awg1"`) || strings.Contains(sen, "table inet awg_torrent {") {
		t.Fatalf("скрипт sen0 смешал каналы: %s", sen)
	}
}
