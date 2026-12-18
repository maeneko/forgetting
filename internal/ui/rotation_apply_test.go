package ui

// P4d: матрица возможностей и настоящий Applier. harness — как у monitor/usage:
// настоящая ui.db, awg-ctrl сервера подменён через Sub.ctrlFor.

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/maeneko/forgetting/internal/jsjson"
	"github.com/maeneko/forgetting/internal/rotation"
)

// ── Фейковый awg-ctrl ───────────────────────────────────────────────────────

type fakePeer struct {
	pub       string
	ip        string
	psk       string
	handshake int64
}

// fakeRotationSlot — канал в фейке ctrl: профиль, порт, подсеть, ключ.
type fakeRotationSlot struct {
	kind   string
	pub    string
	subnet string
	port   int
	up     bool
}

type fakeRotationCtrl struct {
	mu       sync.Mutex
	peers    map[string]map[string]*fakePeer // slot → pub → пир
	slots    map[string]*fakeRotationSlot
	pskCalls []string // "slot/pub"
	masking  []string // slot
	clientEP []string // PUT /api/client-endpoint: endpoint
	down     bool
}

func newFakeRotationCtrl() *fakeRotationCtrl {
	return &fakeRotationCtrl{
		peers: map[string]map[string]*fakePeer{},
		slots: map[string]*fakeRotationSlot{
			slotDefault: {kind: "vpn", pub: "SRV", subnet: "10.9", port: 47619, up: true},
		},
	}
}

// addSlot заводит канал в фейке (и профиле): pub задаёт server_pub канала.
func (f *fakeRotationCtrl) addSlot(name, pub, subnet string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.slots[name] = &fakeRotationSlot{kind: "sen", pub: pub, subnet: subnet,
		port: f.nextFreePortLocked(), up: true}
	if f.peers[name] == nil {
		f.peers[name] = map[string]*fakePeer{}
	}
}

func (f *fakeRotationCtrl) slot(name string) *fakeRotationSlot {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.slots[name]
}

func (f *fakeRotationCtrl) peerCount(slot string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.peers[slot])
}

func (f *fakeRotationCtrl) nextFreePortLocked() int {
	for p := 51821; p <= 51860; p++ {
		used := false
		for _, s := range f.slots {
			if s.port == p {
				used = true
				break
			}
		}
		if !used {
			return p
		}
	}
	return 0
}

func (f *fakeRotationCtrl) nextFreeSubnetLocked() string {
	for n := 10; n <= 254; n++ {
		cand := "10." + itoa(int64(n))
		used := false
		for _, s := range f.slots {
			if s.subnet == cand {
				used = true
				break
			}
		}
		if !used {
			return cand
		}
	}
	return ""
}

// profileLocked — GET /api/profile: верхние поля — awg1, slots[] — все каналы.
func (f *fakeRotationCtrl) profileLocked() jsjson.Object {
	names := make([]string, 0, len(f.slots))
	for name := range f.slots {
		names = append(names, name)
	}
	slices.Sort(names)
	list := []any{}
	for _, name := range names {
		s := f.slots[name]
		list = append(list, jsjson.Object{
			{Key: "name", Val: name}, {Key: "kind", Val: s.kind},
			{Key: "endpoint", Val: "198.51.100.1:" + itoa(int64(s.port))},
			{Key: "server_pub", Val: s.pub}, {Key: "gen", Val: "3.1"},
			{Key: "subnet", Val: s.subnet}, {Key: "listen_port", Val: float64(s.port)},
			{Key: "up", Val: s.up},
		})
	}
	return jsjson.Object{
		{Key: "name", Val: "srv"}, {Key: "endpoint", Val: "198.51.100.1:47619"},
		{Key: "server_pub", Val: "SRV"}, {Key: "gen", Val: "3.1"},
		{Key: "subnet", Val: "10.9"}, {Key: "slots", Val: list},
	}
}

func (f *fakeRotationCtrl) slotViewLocked(name string) jsjson.Object {
	s := f.slots[name]
	return jsjson.Object{
		{Key: "name", Val: name}, {Key: "kind", Val: s.kind},
		{Key: "listen_port", Val: float64(s.port)}, {Key: "subnet", Val: s.subnet},
		{Key: "public_key", Val: s.pub}, {Key: "up", Val: s.up},
	}
}

func (f *fakeRotationCtrl) setPeer(slot, pub string, handshake int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.peers[slot] == nil {
		f.peers[slot] = map[string]*fakePeer{}
	}
	p := f.peers[slot][pub]
	if p == nil {
		p = &fakePeer{pub: pub, ip: "10.9.0.2", psk: "PSK"}
		f.peers[slot][pub] = p
	}
	p.handshake = handshake
}

func (f *fakeRotationCtrl) setDown(v bool) {
	f.mu.Lock()
	f.down = v
	f.mu.Unlock()
}

func (f *fakeRotationCtrl) peerList(slot string) []*fakePeer {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*fakePeer
	for _, p := range f.peers[slot] {
		out = append(out, p)
	}
	return out
}

func (f *fakeRotationCtrl) pskFor(slot string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, call := range f.pskCalls {
		if strings.HasPrefix(call, slot+"/") {
			out = append(out, strings.TrimPrefix(call, slot+"/"))
		}
	}
	slices.Sort(out)
	return out
}

func (f *fakeRotationCtrl) maskedSlots() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.masking...)
}

func (f *fakeRotationCtrl) ctrlFor(int) Ctrl {
	return func(method, path string, body any) (*CtrlResp, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.down {
			return nil, errors.New("сервер не отвечает")
		}
		u, _ := url.Parse(path)
		q := u.Query()
		switch {
		case method == "GET" && u.Path == "/api/profile":
			return &CtrlResp{Status: 200, Data: f.profileLocked()}, nil
		case method == "GET" && u.Path == "/api/slots":
			list := []any{}
			for name := range f.slots {
				list = append(list, f.slotViewLocked(name))
			}
			return &CtrlResp{Status: 200, Data: jsjson.Object{{Key: "slots", Val: list}}}, nil
		case method == "PUT" && strings.HasPrefix(u.Path, "/api/slots/"):
			name := strings.TrimPrefix(u.Path, "/api/slots/")
			o, _ := body.(jsjson.Object)
			if s := f.slots[name]; s != nil {
				if v, ok := o.Get2("subnet").(string); ok && v != "" && v != s.subnet {
					if len(f.peers[name]) > 0 {
						return &CtrlResp{Status: 409, Data: errObj("В канале есть пиры — подсеть не сменить")}, nil
					}
					s.subnet = v
				}
				if v, ok := o.Get2("listen_port").(float64); ok {
					if int(v) > 0 {
						s.port = int(v)
					} else {
						// ctrl: listen_port:0 — «следующий свободный».
						s.port = f.nextFreePortLocked()
					}
				}
				return &CtrlResp{Status: 200, Data: f.slotViewLocked(name)}, nil
			}
			kind, _ := o.Get2("kind").(string)
			if kind == "" {
				kind = "sen"
			}
			port := f.nextFreePortLocked()
			if v, ok := o.Get2("listen_port").(float64); ok && int(v) > 0 {
				port = int(v)
			}
			subnet, _ := o.Get2("subnet").(string)
			if subnet == "" {
				subnet = f.nextFreeSubnetLocked()
			}
			f.slots[name] = &fakeRotationSlot{kind: kind, pub: "PUB-" + name, subnet: subnet, port: port, up: false}
			f.peers[name] = map[string]*fakePeer{}
			return &CtrlResp{Status: 201, Data: f.slotViewLocked(name)}, nil
		case method == "POST" && strings.HasPrefix(u.Path, "/api/slots/"):
			rest := strings.TrimPrefix(u.Path, "/api/slots/")
			action := ""
			if i := strings.LastIndex(rest, "/"); i > 0 {
				rest, action = rest[:i], rest[i+1:]
			}
			s := f.slots[rest]
			if s == nil {
				return &CtrlResp{Status: 404, Data: errObj("Канал не найден")}, nil
			}
			switch action {
			case "up":
				s.up = true
			case "down":
				s.up = false
			case "rotate-key":
				if s.up {
					return &CtrlResp{Status: 409, Data: errObj("Канал поднят — останови его перед сменой ключа")}, nil
				}
				if len(f.peers[rest]) > 0 {
					return &CtrlResp{Status: 409, Data: errObj("В канале есть пиры — сначала удали их, потом меняй ключ")}, nil
				}
				s.pub = s.pub + "-new"
				return &CtrlResp{Status: 200, Data: jsjson.Object{
					{Key: "ok", Val: true}, {Key: "slot", Val: rest}, {Key: "pub_key", Val: s.pub}}}, nil
			default:
				return &CtrlResp{Status: 404, Data: errObj("нет такого пути")}, nil
			}
			return &CtrlResp{Status: 200, Data: f.slotViewLocked(rest)}, nil
		case method == "GET" && u.Path == "/api/peers":
			slot := q.Get("slot")
			if slot == "" {
				slot = slotDefault
			}
			list := []any{}
			for _, p := range f.peers[slot] {
				list = append(list, jsjson.Object{
					{Key: "pub_key", Val: p.pub},
					{Key: "ip", Val: p.ip}, {Key: "psk_key", Val: p.psk},
					{Key: "lastHandshake", Val: float64(p.handshake)},
					{Key: "last_handshake", Val: float64(p.handshake)},
				})
			}
			return &CtrlResp{Status: 200, Data: jsjson.Object{{Key: "peers", Val: list}}}, nil
		case method == "PUT" && u.Path == "/api/peers/sync":
			o, _ := body.(jsjson.Object)
			keep := arr(o.Get2("keep"))
			return &CtrlResp{Status: 200, Data: jsjson.Object{{Key: "present", Val: keep}}}, nil
		case method == "POST" && u.Path == "/api/peers":
			o, _ := body.(jsjson.Object)
			pub, _ := o.Get2("pub_key").(string)
			slot, _ := o.Get2("slot").(string)
			if slot == "" {
				slot = slotDefault
			}
			if f.slots[slot] == nil {
				return &CtrlResp{Status: 404, Data: errObj("Канал не найден")}, nil
			}
			if f.peers[slot] == nil {
				f.peers[slot] = map[string]*fakePeer{}
			}
			if p := f.peers[slot][pub]; p != nil {
				return &CtrlResp{Status: 409, Data: errObj("Публичный ключ уже используется")}, nil
			}
			f.peers[slot][pub] = &fakePeer{pub: pub, ip: "10.9.0.2", psk: "PSK"}
			return &CtrlResp{Status: 201, Data: jsjson.Object{
				{Key: "ip", Val: "10.9.0.2"}, {Key: "psk_key", Val: "PSK"}}}, nil
		case method == "POST" && strings.HasPrefix(u.Path, "/api/peers/") && strings.HasSuffix(u.Path, "/psk"):
			slot := q.Get("slot")
			pub := strings.TrimSuffix(strings.TrimPrefix(u.Path, "/api/peers/"), "/psk")
			f.pskCalls = append(f.pskCalls, slot+"/"+pub)
			return &CtrlResp{Status: 200, Data: jsjson.Object{
				{Key: "ip", Val: "10.9.0.2"}, {Key: "psk_key", Val: "NEWPSK"}}}, nil
		case method == "PUT" && u.Path == "/api/client-endpoint":
			o, _ := body.(jsjson.Object)
			ep, _ := o.Get2("endpoint").(string)
			f.clientEP = append(f.clientEP, ep)
			return &CtrlResp{Status: 200, Data: jsjson.Object{
				{Key: "endpoint", Val: ep}, {Key: "active", Val: true},
				{Key: "reissue", Val: jsjson.Object{{Key: "total", Val: 0}, {Key: "reissued", Val: 0}}}}}, nil
		case method == "POST" && u.Path == "/api/masking":
			f.masking = append(f.masking, q.Get("slot"))
			return &CtrlResp{Status: 200, Data: jsjson.Object{{Key: "i1", Val: "random"}}}, nil
		case method == "DELETE" && strings.HasPrefix(u.Path, "/api/peers/"):
			slot := q.Get("slot")
			if slot == "" {
				slot = slotDefault
			}
			pub := strings.TrimPrefix(u.Path, "/api/peers/")
			if f.peers[slot] == nil || f.peers[slot][pub] == nil {
				return &CtrlResp{Status: 404, Data: errObj("Пир не найден")}, nil
			}
			delete(f.peers[slot], pub)
			return &CtrlResp{Status: 200, Data: jsjson.Object{{Key: "success", Val: true}}}, nil
		}
		return &CtrlResp{Status: 404, Data: errObj("нет такого пути")}, nil
	}
}

// ── Стенд ───────────────────────────────────────────────────────────────────

const rotationApplyServer int64 = 1

// newRotationApplyFixture — сервер 1 (нода в сети) на sen1, пять устройств с пирами
// на sen1 и awg1 и серверная политика psk+device_key.
func newRotationApplyFixture(t *testing.T) (*App, *Sub, *fakeRotationCtrl) {
	t.Helper()
	// Прежние тесты применяют psk/device_key/endpoint/структурные: возвращаем
	// старый набор компонентов; новые тесты по умолчанию выключают флаг сами.
	t.Setenv("ROTATION_LEGACY_COMPONENTS", "on")
	a, s, _, _ := newUsageTest(t, 2)
	fake := newFakeRotationCtrl()
	s.ctrlFor = fake.ctrlFor
	fake.addSlot("sen1", "SRV1", "10.10")

	seedDevice(t, a.db) // устройства 1 и 2
	for id := int64(3); id <= 5; id++ {
		mustExec(t, a.db, `INSERT INTO devices (id, master_id, device_id, pub_key, auth_pub, created_at)
            VALUES (?, 1, ?, ?, ?, 1)`, id, "dev-"+string(rune('0'+id)), "PUB"+string(rune('0'+id)), "AUTH"+string(rune('0'+id)))
	}
	for id := int64(1); id <= 5; id++ {
		pub := "PUB" + string(rune('0'+id))
		for _, slot := range []string{"sen1", "awg1"} {
			mustExec(t, a.db, `INSERT INTO device_peers (device_id, server_id, slot, peer_pub, ip, psk)
                VALUES (?, ?, ?, ?, ?, 'PSK')`, id, rotationApplyServer, slot, pub, "10.9.0."+string(rune('0'+id)))
			fake.setPeer(slot, pub, 0)
		}
	}
	mustExec(t, a.db, "INSERT INTO master_servers (master_id, server_id) VALUES (1, ?)", rotationApplyServer)
	mustExec(t, a.db, "INSERT INTO server_state (server_id, active_slot, updated_at) VALUES (?, 'sen1', 1)", rotationApplyServer)
	mustExec(t, a.db, `INSERT INTO server_profiles (server_id, profile, updated_at) VALUES (?, ?, 1)`,
		rotationApplyServer, `{"name":"srv","endpoint":"198.51.100.1:47619","server_pub":"SRV","gen":"3.1"}`)

	p := &RotationPolicy{ScopeID: rotationApplyServer, Policy: rotation.Policy{
		Scope: rotation.ScopeServer, Enabled: true, Preset: rotation.PresetCustom,
		Components: []rotation.Component{rotation.CompPSK, rotation.CompDeviceKey}, CohortTotal: 2,
	}}
	if err := s.savePolicy(p); err != nil {
		t.Fatal(err)
	}
	return a, s, fake
}

// rotationTestScheduler — планировщик с сервером «в сети».
func rotationTestScheduler(s *Sub) *RotationScheduler {
	sc := NewRotationScheduler(s)
	sc.ServerOnline = func(int64) bool { return true }
	sc.ReserveReady = func(int64) bool { return false }
	sc.MigrationActive = func(int64) bool { return false }
	sc.ActiveCycle = func(int64) bool { return false }
	return sc
}

// ── Матрица возможностей ────────────────────────────────────────────────────

// rotationStructuralOn/Off — явно задают режим структурной ротации в тесте, чтобы
// результат не зависел от ROTATION_STRUCTURAL на машине.
func rotationStructuralOn(t *testing.T) {
	t.Helper()
	t.Setenv("ROTATION_STRUCTURAL", "on")
}

func rotationStructuralOff(t *testing.T) {
	t.Helper()
	t.Setenv("ROTATION_STRUCTURAL", "off")
}

func TestRotationSupportedComponents(t *testing.T) {
	rotationStructuralOn(t)
	t.Setenv("ROTATION_LEGACY_COMPONENTS", "off")
	structural := []rotation.Component{
		rotation.CompServerKey, rotation.CompListenPort, rotation.CompSubnet, rotation.CompIdentity,
	}
	// awg1: только i1. Релея и структурных нет — vpn:// не трогаем, резервного
	// канала тоже нет даже при включённой структурной ротации.
	awg := supportedComponents("awg1")
	if !slices.Equal(awg, []rotation.Component{rotation.CompI1}) {
		t.Fatalf("awg1: %v", awg)
	}
	for _, c := range append([]rotation.Component{
		rotation.CompRelay, rotation.CompPSK, rotation.CompDeviceKey, rotation.CompEndpoint,
	}, structural...) {
		if !slices.Contains(unsupportedComponents("awg1"), c) {
			t.Errorf("%s не указан неподдерживаемым на awg1", c)
		}
	}
	if reason := unsupportedReason(rotation.CompRelay, "awg1"); !strings.Contains(reason, "awg1") || !strings.Contains(reason, "SEN") {
		t.Errorf("relay на awg1: причина %q", reason)
	}
	for _, c := range []rotation.Component{
		rotation.CompPSK, rotation.CompDeviceKey, rotation.CompEndpoint,
	} {
		if reason := unsupportedReason(c, "awg1"); !strings.Contains(reason, "в разработке") || !strings.Contains(reason, "I1") || !strings.Contains(reason, "релей") {
			t.Errorf("%s на awg1: причина %q", c, reason)
		}
	}
	// SEN: только i1 и relay (релей по-прежнему только SEN).
	sen := supportedComponents("sen0")
	if !slices.Equal(sen, []rotation.Component{rotation.CompI1, rotation.CompRelay}) {
		t.Fatalf("sen0: %v", sen)
	}
	for _, c := range append([]rotation.Component{
		rotation.CompPSK, rotation.CompDeviceKey, rotation.CompEndpoint,
	}, structural...) {
		if !slices.Contains(unsupportedComponents("sen0"), c) {
			t.Errorf("%s не указан неподдерживаемым на sen0", c)
		}
		if reason := unsupportedReason(c, "sen0"); !strings.Contains(reason, "в разработке") || !strings.Contains(reason, "I1") || !strings.Contains(reason, "релей") {
			t.Errorf("%s на sen0: причина %q", c, reason)
		}
	}
	if slices.Contains(unsupportedComponents("sen0"), rotation.CompRelay) {
		t.Fatal("relay на sen0 попал в неподдерживаемые")
	}
	for _, c := range structural {
		if reason := unsupportedReason(c, "awg1"); !strings.Contains(reason, "awg1") {
			t.Errorf("%s на awg1: причина %q", c, reason)
		}
	}
}

// Скрытый флаг ROTATION_LEGACY_COMPONENTS=on возвращает прежний набор компонентов.
func TestRotationLegacyComponentsEnv(t *testing.T) {
	rotationStructuralOn(t)
	t.Setenv("ROTATION_LEGACY_COMPONENTS", "on")
	if got := supportedComponents("awg1"); !slices.Equal(got, []rotation.Component{
		rotation.CompPSK, rotation.CompDeviceKey, rotation.CompI1, rotation.CompEndpoint,
	}) {
		t.Fatalf("awg1 при legacy: %v", got)
	}
	if got := supportedComponents("sen0"); !slices.Equal(got, []rotation.Component{
		rotation.CompPSK, rotation.CompDeviceKey, rotation.CompI1, rotation.CompEndpoint, rotation.CompRelay,
		rotation.CompServerKey, rotation.CompListenPort, rotation.CompSubnet, rotation.CompIdentity,
	}) {
		t.Fatalf("sen0 при legacy: %v", got)
	}
	if got := unsupportedComponents("sen0"); len(got) != 0 {
		t.Fatalf("sen0 неподдерживаемые при legacy: %v", got)
	}

	rotationStructuralOff(t)
	if got := supportedComponents("sen0"); !slices.Equal(got, []rotation.Component{
		rotation.CompPSK, rotation.CompDeviceKey, rotation.CompI1, rotation.CompEndpoint, rotation.CompRelay,
	}) {
		t.Fatalf("sen0 в лайт-режиме при legacy: %v", got)
	}
	reason := unsupportedReason(rotation.CompServerKey, "sen0")
	if !strings.Contains(reason, "ROTATION_STRUCTURAL") {
		t.Fatalf("server_key на sen0 при legacy: причина %q", reason)
	}
}

// По умолчанию политики с отключёнными компонентами блокируются: Preview и Start
// дают UnsupportedComponentsError, HTTP-старт — 409 с unsupported_components.
func TestRotationDefaultBlocksDisabledComponents(t *testing.T) {
	now := time.Date(2026, time.March, 2, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		check rotation.Component
		comps []rotation.Component
	}{
		{rotation.CompPSK, []rotation.Component{rotation.CompPSK}},
		{rotation.CompEndpoint, []rotation.Component{rotation.CompEndpoint}},
		{rotation.CompDeviceKey, []rotation.Component{rotation.CompDeviceKey}},
		{rotation.CompServerKey, []rotation.Component{rotation.CompServerKey}},
		{rotation.CompListenPort, []rotation.Component{rotation.CompListenPort}},
		{rotation.CompSubnet, []rotation.Component{rotation.CompSubnet}},
		{rotation.CompIdentity, []rotation.Component{
			rotation.CompServerKey, rotation.CompListenPort, rotation.CompSubnet, rotation.CompIdentity}},
	} {
		c := tc.check
		t.Run(string(c), func(t *testing.T) {
			a, s, _ := newRotationApplyFixture(t)
			t.Setenv("ROTATION_LEGACY_COMPONENTS", "off")
			rotationSetComponents(t, s, tc.comps)
			sc := rotationTestScheduler(s)

			preview, err := sc.Preview(now, rotationApplyServer)
			if err != nil {
				t.Fatal(err)
			}
			if preview.WouldStart() {
				t.Fatalf("%s: план прошёл по умолчанию: %+v", c, preview.Blocked)
			}
			blockedByUnsupported := false
			for _, b := range preview.Blocked {
				var unsup *UnsupportedComponentsError
				if errors.As(b.Cause, &unsup) && slices.Contains(unsup.Components, c) {
					blockedByUnsupported = true
					break
				}
			}
			if !blockedByUnsupported {
				t.Fatalf("%s: причина блокировки не UnsupportedComponentsError(%s): %+v", c, c, preview.Blocked)
			}
			if !slices.Contains(preview.Unsupported, c) {
				t.Errorf("%s не указан неподдерживаемым в Preview: %v", c, preview.Unsupported)
			}

			var unsup *UnsupportedComponentsError
			if _, _, err := sc.Start(now, rotationApplyServer); !errors.As(err, &unsup) || !slices.Contains(unsup.Components, c) {
				t.Fatalf("%s: Start: %v, ожидали UnsupportedComponentsError(%s)", c, err, c)
			}
			if runs, _ := s.listServerRuns(rotationApplyServer, 0); len(runs) != 0 {
				t.Fatalf("%s: запуск создан для отключённого компонента: %+v", c, runs)
			}

			code, out := rotationCall(t, a.routes(), "POST", "/ui/rotation/start", a.sign(), `{"server_id":1}`)
			if code != 409 {
				t.Fatalf("%s: HTTP-старт: %d %v", c, code, out)
			}
			if bad := arr(field(out, "unsupported_components")); !rotationListHas(bad, string(c)) {
				t.Fatalf("%s: unsupported_components = %v", c, bad)
			}
		})
	}
}

// Значения флага: истина — только 1/true/yes/on без учёта регистра и пробелов.
func TestRotationStructuralEnabledValues(t *testing.T) {
	for _, v := range []string{"1", "true", "TRUE", " yes ", "on", "ON"} {
		t.Setenv("ROTATION_STRUCTURAL", v)
		if !rotationStructuralEnabled() {
			t.Errorf("%q: ожидали включённую структурную ротацию", v)
		}
	}
	for _, v := range []string{"", "0", "false", "no", "off", "yes please"} {
		t.Setenv("ROTATION_STRUCTURAL", v)
		if rotationStructuralEnabled() {
			t.Errorf("%q: структурная ротация должна быть выключена", v)
		}
	}
}

// Лайт-режим по умолчанию: структурные выключены даже на SEN, запуск с full
// блокируется, а расписание их не запускает.
func TestRotationStructuralLiteMode(t *testing.T) {
	rotationStructuralOff(t)
	s, _, sc := newRotationFixture(t)
	t.Setenv("ROTATION_LEGACY_COMPONENTS", "off")
	structural := []rotation.Component{
		rotation.CompServerKey, rotation.CompListenPort, rotation.CompSubnet, rotation.CompIdentity,
	}

	if got := supportedComponents("sen0"); !slices.Equal(got, []rotation.Component{
		rotation.CompI1, rotation.CompRelay,
	}) {
		t.Fatalf("sen0 в лайт-режиме: %v", got)
	}
	unsupported := unsupportedComponents("sen0")
	for _, c := range structural {
		if !slices.Contains(unsupported, c) {
			t.Errorf("%s не указан неподдерживаемым на sen0", c)
		}
		reason := unsupportedReason(c, "sen0")
		if !strings.Contains(reason, "в разработке") || !strings.Contains(reason, "I1") || !strings.Contains(reason, "релей") {
			t.Errorf("%s на sen0: причина %q", c, reason)
		}
	}
	// На awg1 причина прежняя — про резервный канал.
	if reason := unsupportedReason(rotation.CompServerKey, "awg1"); !strings.Contains(reason, "awg1") {
		t.Errorf("server_key на awg1: причина %q", reason)
	}

	now := time.Date(2026, time.March, 2, 12, 0, 0, 0, time.UTC)
	p := &RotationPolicy{ScopeID: rotationTestServer, Policy: rotation.Policy{
		Scope: rotation.ScopeServer, Enabled: true, Preset: rotation.PresetFull,
		CohortTotal: 2, NextAt: now.Add(-time.Hour),
	}}
	saveRotationTestPolicy(t, s, p)

	preview, err := sc.Preview(now, rotationTestServer)
	if err != nil {
		t.Fatal(err)
	}
	if preview.WouldStart() {
		t.Fatalf("full-план прошёл в лайт-режиме: %+v", preview.Blocked)
	}
	var unsup *UnsupportedComponentsError
	if len(preview.Blocked) == 0 || !errors.As(preview.Blocked[0].Cause, &unsup) {
		t.Fatalf("причина блокировки не UnsupportedComponentsError: %+v", preview.Blocked)
	}
	for _, c := range structural {
		if !slices.Contains(preview.Unsupported, c) {
			t.Errorf("%s не указан неподдерживаемым в Preview: %v", c, preview.Unsupported)
		}
	}

	if _, _, err := sc.Start(now, rotationTestServer); !errors.As(err, &unsup) {
		t.Fatalf("Start с full: %v, ожидали UnsupportedComponentsError", err)
	}
	if runs, _ := s.listServerRuns(rotationTestServer, 0); len(runs) != 0 {
		t.Fatalf("запуск создан в лайт-режиме: %+v", runs)
	}

	// Расписание структурные не запускает: Due пуст.
	if due, err := sc.Due(now); err != nil || len(due) != 0 {
		t.Fatalf("Due в лайт-режиме: %+v (%v)", due, err)
	}
}

// ── Applier ─────────────────────────────────────────────────────────────────

func TestRotationApplyPSKOnlyCohortOnActiveSlot(t *testing.T) {
	_, s, fake := newRotationApplyFixture(t)
	applier := NewRotationApplier(s)
	ctx := context.Background()

	if err := applier.ApplyPSK(ctx, rotationApplyServer, "sen1", []int64{1, 3}); err != nil {
		t.Fatalf("ApplyPSK: %v", err)
	}
	if got := fake.pskFor("sen1"); !slices.Equal(got, []string{"PUB1", "PUB3"}) {
		t.Fatalf("PSK сменён не той когорте: %v", got)
	}
	if got := fake.pskFor("awg1"); len(got) != 0 {
		t.Fatalf("PSK сменился на awg1: %v", got)
	}
	for id := int64(1); id <= 5; id++ {
		peer := s.devicePeer(id, rotationApplyServer, "sen1")
		if peer == nil {
			t.Fatalf("пир %d пропал", id)
		}
		wantPending := int64(0)
		wantPSK := "PSK"
		if id == 1 || id == 3 {
			wantPSK = "NEWPSK"
		}
		if peer.PSKPending != wantPending || peer.PSK.String != wantPSK {
			t.Errorf("пир %d: pending=%d psk=%q, ожидали %d/%q", id, peer.PSKPending, peer.PSK.String, wantPending, wantPSK)
		}
	}

	// Неактивный канал — окончательная ошибка, а не тихая запись.
	if err := applier.ApplyPSK(ctx, rotationApplyServer, "awg1", []int64{2}); !errors.Is(err, errRotationPermanent) {
		t.Fatalf("ApplyPSK на неактивном канале: %v", err)
	}
}

func TestRotationApplyI1AnyChannel(t *testing.T) {
	_, s, fake := newRotationApplyFixture(t)
	applier := NewRotationApplier(s)
	ctx := context.Background()

	// i1 — канальная операция: ctrl /api/masking?slot= умеет и SEN.
	if err := applier.ApplyI1(ctx, rotationApplyServer, "sen1"); err != nil {
		t.Fatalf("i1 на sen1: %v", err)
	}
	if err := applier.ApplyI1(ctx, rotationApplyServer, "awg1"); err != nil {
		t.Fatalf("i1 на awg1: %v", err)
	}
	if got := fake.maskedSlots(); !slices.Equal(got, []string{"sen1", "awg1"}) {
		t.Fatalf("masking: %v", got)
	}
	if err := applier.ApplyI1(ctx, rotationApplyServer, "sen1"); err != nil {
		t.Fatalf("повторный i1 на sen1: %v", err)
	}
}

func TestRotationConfirmPSKNeedsHandshakeAfterApplied(t *testing.T) {
	_, s, fake := newRotationApplyFixture(t)
	applier := NewRotationApplier(s)
	ctx := context.Background()
	dev := RotationDevice{ID: 1, AppliedAt: time.Unix(1_000, 0)}

	fake.setPeer("sen1", "PUB1", 999)
	if ok, err := applier.ConfirmPSK(ctx, rotationApplyServer, "sen1", dev); err != nil || ok {
		t.Fatalf("handshake до applied_at: ok=%v err=%v", ok, err)
	}
	fake.setPeer("sen1", "PUB1", 1_000)
	if ok, _ := applier.ConfirmPSK(ctx, rotationApplyServer, "sen1", dev); ok {
		t.Fatal("handshake ровно в applied_at засчитан (нужен запас +1 с)")
	}
	fake.setPeer("sen1", "PUB1", 1_001)
	if ok, err := applier.ConfirmPSK(ctx, rotationApplyServer, "sen1", dev); err != nil || !ok {
		t.Fatalf("handshake после applied_at: ok=%v err=%v", ok, err)
	}
	// Пир на другом канале не подтверждает: сравнивается активный канал.
	dev2 := RotationDevice{ID: 2, AppliedAt: time.Unix(1_000, 0)}
	fake.setPeer("awg1", "PUB2", 2_000)
	if ok, _ := applier.ConfirmPSK(ctx, rotationApplyServer, "sen1", dev2); ok {
		t.Fatal("handshake с awg1 подтвердил sen1")
	}
}

func TestRotationConfirmDeviceKeyNeedsNewKeyAndHandshake(t *testing.T) {
	_, s, fake := newRotationApplyFixture(t)
	applier := NewRotationApplier(s)
	ctx := context.Background()
	dev := RotationDevice{ID: 1, AppliedAt: time.Unix(1_000, 0)}

	// rekey_requested ещё стоит: нового ключа нет.
	mustExec(t, s.a.db, "UPDATE devices SET rekey_requested = 1, pub_key = 'PUB1NEW' WHERE id = 1")
	fake.setPeer("sen1", "PUB1NEW", 2_000)
	if ok, err := applier.ConfirmDeviceKey(ctx, rotationApplyServer, "sen1", dev); err != nil || ok {
		t.Fatalf("без нового ключа: ok=%v err=%v", ok, err)
	}

	mustExec(t, s.a.db, "UPDATE devices SET rekey_requested = 0 WHERE id = 1")
	if ok, err := applier.ConfirmDeviceKey(ctx, rotationApplyServer, "sen1", dev); err != nil || !ok {
		t.Fatalf("новый ключ + handshake: ok=%v err=%v", ok, err)
	}
	// Старый ключ на канале не подтверждает новый.
	if ok, _ := applier.ConfirmDeviceKey(ctx, rotationApplyServer, "sen1", RotationDevice{ID: 2, AppliedAt: time.Unix(1_000, 0)}); ok {
		t.Fatal("старый ключ устройства 2 подтвердил device_key")
	}
}

// 502 от ctrl при опросе пиров сохраняет причину в тексте ошибки для оператора.
func TestRotationPeerListErrorIncludesReason(t *testing.T) {
	_, err := rotationPeerList(func(string, string, any) (*CtrlResp, error) {
		return &CtrlResp{Status: 502, Data: errObj("Сервер недоступен")}, nil
	}, "sen0")
	if err == nil || !strings.Contains(err.Error(), "GET /api/peers?slot=sen0: 502 Сервер недоступен") {
		t.Fatalf("ошибка 502: %v", err)
	}
}

// Ошибка сети при подтверждении — временная: запуск не падает, ждёт следующего прохода.
func TestRotationConfirmOfflineIsTransient(t *testing.T) {
	_, s, fake := newRotationApplyFixture(t)
	fake.setDown(true)
	applier := NewRotationApplier(s)
	ok, err := applier.ConfirmPSK(context.Background(), rotationApplyServer, "sen1", RotationDevice{ID: 1})
	if ok || !errors.Is(err, errRotationTransient) {
		t.Fatalf("офлайн: ok=%v err=%v", ok, err)
	}
	if _, err := applier.ConfirmPSK(context.Background(), rotationApplyServer, "sen1", RotationDevice{ID: 1}); err == nil {
		t.Fatal("офлайн не дал временную ошибку")
	}
}
