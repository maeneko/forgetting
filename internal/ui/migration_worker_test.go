package ui

// P3c: worker переноса SEN с awg1 на sen0. Харнесс — newUsageTest (настоящая ui.db,
// полный a.routes() с JWT), awg-ctrl заменён фейком через Sub.ctrlFor. Фейк знает каналы
// и разрешает один и тот же публичный ключ на разных каналах — так ведёт себя P1b-контракт,
// на который рассчитан prepare.

import (
	"database/sql"
	"fmt"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/maeneko/forgetting/internal/jsjson"
)

// ── Фейковый awg-ctrl с каналами ────────────────────────────────────────────

type fakeMigrationPeer struct {
	Pub       string
	IP        string
	PSK       string
	Owner     string
	Handshake float64
	Rx        float64
	Tx        float64
}

type fakeMigrationCtrl struct {
	mu       sync.Mutex
	kinds    map[string]string // канал → kind
	peers    map[string]map[string]*fakeMigrationPeer
	added    map[string]int
	addedLog []string
	deleted  []string
	counters map[string][2]float64 // pub → rx/tx на момент удаления
	failAdd  int                   // сколько следующих POST /api/peers ответят 500
	addGate  chan struct{}         // если задан, POST ждёт закрытия
	entered  chan struct{}         // сигнал «POST начался» для addGate
	signaled bool                  // entered уже закрыт
	calls    []string              // "METHOD путь?query" для проверки канала
	synced   map[string][]any      // канал → последний keep из PUT /api/peers/sync
}

func newFakeMigrationCtrl() *fakeMigrationCtrl {
	return &fakeMigrationCtrl{
		kinds:    map[string]string{"awg1": "vpn", "sen0": "sen"},
		peers:    map[string]map[string]*fakeMigrationPeer{"awg1": {}, "sen0": {}},
		added:    map[string]int{},
		counters: map[string][2]float64{},
		synced:   map[string][]any{},
	}
}

func (f *fakeMigrationCtrl) addSlot(name, kind string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.kinds[name] = kind
	f.peers[name] = map[string]*fakeMigrationPeer{}
}

func (f *fakeMigrationCtrl) put(slot, pub, ip, psk string, hs, rx, tx float64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.peers[slot] == nil {
		f.peers[slot] = map[string]*fakeMigrationPeer{}
	}
	f.peers[slot][pub] = &fakeMigrationPeer{Pub: pub, IP: ip, PSK: psk, Handshake: hs, Rx: rx, Tx: tx}
}

// replace — rekey на канале: старый ключ заменяется новым, ip/psk сохраняются.
func (f *fakeMigrationCtrl) replace(slot, oldPub, newPub string, hs float64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	old := f.peers[slot][oldPub]
	if old == nil {
		return
	}
	delete(f.peers[slot], oldPub)
	old.Pub = newPub
	old.Handshake = hs
	f.peers[slot][newPub] = old
}

func (f *fakeMigrationCtrl) has(slot, pub string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.peers[slot][pub] != nil
}

func (f *fakeMigrationCtrl) peerCount(slot string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.peers[slot])
}

// keepFor — последний keep, отправленный sync'ом для канала; nil — sync канала не было.
func (f *fakeMigrationCtrl) keepFor(slot string) []any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.synced[slot]
}

// called — был ли запрос, путь которого содержит подстроку (method + " " + path).
func (f *fakeMigrationCtrl) called(substr string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if strings.Contains(c, substr) {
			return true
		}
	}
	return false
}

func (f *fakeMigrationCtrl) setFailAdd(n int) {
	f.mu.Lock()
	f.failAdd = n
	f.mu.Unlock()
}

func (f *fakeMigrationCtrl) deletedPubs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.deleted...)
}

func (f *fakeMigrationCtrl) deletedCounters(pub string) ([2]float64, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.counters[pub]
	return c, ok
}

func (f *fakeMigrationCtrl) ctrlFor(id int) Ctrl {
	return func(method, path string, body any) (*CtrlResp, error) {
		u, err := url.Parse(path)
		if err != nil {
			return nil, err
		}
		q := u.Query()
		slot := q.Get("slot")
		if slot == "" {
			slot = "awg1"
		}
		// requestSlot в awg-ctrl читает slot из тела раньше query.
		if o, ok := body.(jsjson.Object); ok {
			if v, _ := o.Get2("slot").(string); v != "" {
				slot = v
			}
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		f.calls = append(f.calls, method+" "+path)

		switch {
		case method == "GET" && u.Path == "/api/slots":
			list := []any{}
			for name, kind := range f.kinds {
				list = append(list, jsjson.Object{
					{Key: "name", Val: name}, {Key: "kind", Val: kind}, {Key: "state", Val: "up"},
				})
			}
			return &CtrlResp{Status: 200, Data: jsjson.Object{{Key: "slots", Val: list}}}, nil

		case method == "GET" && u.Path == "/api/profile":
			return &CtrlResp{Status: 200, Data: jsjson.Object{
				{Key: "name", Val: "VPN"}, {Key: "endpoint", Val: "198.51.100.1:51820"},
				{Key: "server_pub", Val: "S0"}, {Key: "gen", Val: "3.1"},
			}}, nil

		case method == "GET" && u.Path == "/api/peers":
			list := []any{}
			for _, p := range f.peers[slot] {
				list = append(list, jsjson.Object{
					{Key: "pub_key", Val: p.Pub}, {Key: "ip", Val: p.IP}, {Key: "psk_key", Val: p.PSK},
					{Key: "owner", Val: p.Owner}, {Key: "slot", Val: slot},
					{Key: "online", Val: p.Handshake > 0}, {Key: "lastHandshake", Val: p.Handshake},
					{Key: "rx", Val: p.Rx}, {Key: "tx", Val: p.Tx},
				})
			}
			return &CtrlResp{Status: 200, Data: jsjson.Object{{Key: "peers", Val: list}}}, nil

		case method == "POST" && u.Path == "/api/peers":
			if f.addGate != nil {
				if f.entered != nil && !f.signaled {
					close(f.entered)
					f.signaled = true
				}
				gate := f.addGate
				f.mu.Unlock()
				<-gate
				f.mu.Lock()
			}
			if f.failAdd > 0 {
				f.failAdd--
				return &CtrlResp{Status: 500, Data: errObj("awg set failed")}, nil
			}
			o, _ := body.(jsjson.Object)
			pub, _ := o.Get2("pub_key").(string)
			owner, _ := o.Get2("owner").(string)
			if f.peers[slot] == nil {
				return &CtrlResp{Status: 404, Data: errObj("Канал не найден")}, nil
			}
			if f.peers[slot][pub] != nil {
				return &CtrlResp{Status: 409, Data: errObj("Публичный ключ уже используется")}, nil
			}
			f.added[slot]++
			f.addedLog = append(f.addedLog, slot+":"+pub)
			p := &fakeMigrationPeer{
				Pub: pub, Owner: owner, PSK: "PSK-" + pub,
				IP: fmt.Sprintf("10.%d.0.%d", len(f.added), f.added[slot]+1),
			}
			f.peers[slot][pub] = p
			return &CtrlResp{Status: 201, Data: jsjson.Object{
				{Key: "ip", Val: p.IP}, {Key: "psk_key", Val: p.PSK},
			}}, nil

		case method == "PUT" && u.Path == "/api/peers/sync":
			o, _ := body.(jsjson.Object)
			keep := arr(o.Get2("keep"))
			f.synced[slot] = keep
			return &CtrlResp{Status: 200, Data: jsjson.Object{{Key: "present", Val: keep}}}, nil

		case method == "PUT" && strings.HasPrefix(u.Path, "/api/peers/"):
			oldPub := strings.TrimPrefix(u.Path, "/api/peers/")
			o, _ := body.(jsjson.Object)
			newPub, _ := o.Get2("pub_key").(string)
			old := f.peers[slot][oldPub]
			if old == nil || newPub == "" || f.peers[slot][newPub] != nil {
				return &CtrlResp{Status: 404, Data: errObj("Пир не найден")}, nil
			}
			delete(f.peers[slot], oldPub)
			old.Pub = newPub
			f.peers[slot][newPub] = old
			return &CtrlResp{Status: 200, Data: jsjson.Object{
				{Key: "ip", Val: old.IP}, {Key: "psk_key", Val: old.PSK},
			}}, nil

		case method == "DELETE" && strings.HasPrefix(u.Path, "/api/peers/"):
			pub := strings.TrimPrefix(u.Path, "/api/peers/")
			p := f.peers[slot][pub]
			if p == nil {
				return &CtrlResp{Status: 404, Data: errObj("Пир не найден")}, nil
			}
			f.counters[pub] = [2]float64{p.Rx, p.Tx}
			delete(f.peers[slot], pub)
			f.deleted = append(f.deleted, pub)
			return &CtrlResp{Status: 200, Data: jsjson.Object{{Key: "success", Val: true}}}, nil
		}
		return &CtrlResp{Status: 404, Data: errObj("нет такого пути")}, nil
	}
}

// ── Харнесс ─────────────────────────────────────────────────────────────────

func newMigrationAPITest(t *testing.T) (*App, *Sub, *fakeMigrationCtrl, *fakeAWG) {
	t.Helper()
	a, s, _, awg := newUsageTest(t, 1) // сервер 0 (локальный) в сети
	fake := newFakeMigrationCtrl()
	s.ctrlFor = fake.ctrlFor

	mustExec(t, a.db, `INSERT INTO server_profiles (server_id, profile, updated_at) VALUES (0, ?, 1)`,
		`{"name":"VPN","endpoint":"198.51.100.1:51820","server_pub":"S0",`+
			`"slots":[{"name":"awg1","kind":"vpn"},{"name":"sen0","kind":"sen"}],"active_slot":"awg1"}`)
	mustExec(t, a.db, "INSERT INTO server_state (server_id, active_slot, updated_at) VALUES (0, 'awg1', 1)")
	seedDevice(t, a.db)
	if _, err := a.db.Exec(`INSERT INTO device_peers (device_id, server_id, slot, state, peer_pub, ip, psk)
        VALUES (1, 0, 'awg1', 'active', 'PUB1', '10.9.0.2', 'PSK1')`); err != nil {
		t.Fatal(err)
	}
	fake.put("awg1", "PUB1", "10.9.0.2", "PSK1", 0, 0, 0)
	return a, s, fake, awg
}

func migrationHTTP(t *testing.T, app *Router, method, target, token, body string) (int, jsjson.Object, string) {
	t.Helper()
	var rd *strings.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	var r *httptest.ResponseRecorder
	if rd != nil {
		req := httptest.NewRequest(method, target, rd)
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		r = httptest.NewRecorder()
		app.ServeHTTP(r, req)
	} else {
		req := httptest.NewRequest(method, target, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		r = httptest.NewRecorder()
		app.ServeHTTP(r, req)
	}
	raw := r.Body.String()
	if raw == "" {
		return r.Code, nil, ""
	}
	v, err := jsjson.Decode([]byte(raw))
	if err != nil {
		t.Fatalf("%s %s: ответ не JSON (%d): %s", method, target, r.Code, raw)
	}
	o, _ := v.(jsjson.Object)
	return r.Code, o, raw
}

// waitWorkerDone ждёт, пока фоновый проход задания действительно завершится: состояние
// maintenance_jobs выставляется раньше, чем снимается запись реестра.
func waitWorkerDone(t *testing.T, a *App, jobID int64) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for migrationRuns.running(a, jobID) {
		if time.Now().After(deadline) {
			t.Fatalf("worker задания #%d не завершился", jobID)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func waitMigrationJob(t *testing.T, s *Sub, id int64, states ...string) *maintenanceJobRow {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		row := s.maintenanceJob(id)
		if row != nil {
			for _, want := range states {
				if row.State == want {
					return row
				}
			}
		}
		if time.Now().After(deadline) {
			if row == nil {
				t.Fatalf("задание #%d не найдено", id)
			}
			t.Fatalf("задание #%d в состоянии %q, ждали %v; options=%s", id, row.State, states, row.Options)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func createLegacyJobHTTP(t *testing.T, app *Router, token, serverID, to string, hard bool) (int, jsjson.Object) {
	t.Helper()
	body := fmt.Sprintf(`{"server_id":%s,"to_slot":%q`, serverID, to)
	if hard {
		body += `,"hard":true`
	}
	body += "}"
	code, out, _ := migrationHTTP(t, app, "POST", "/ui/migrations/legacy-sen", token, body)
	return code, out
}

func devicePeerRowAt(t *testing.T, s *Sub, deviceID int64, slot string) *devicePeerRow {
	t.Helper()
	return s.devicePeer(deviceID, 0, slot)
}

// ── prepare ─────────────────────────────────────────────────────────────────

func TestMigrationPrepareFailureDoesNotSwitch(t *testing.T) {
	a, s, ctrl, _ := newMigrationAPITest(t)
	// Два устройства: первый target-пир создаётся, второй POST падает — первый откатывается.
	mustExec(t, a.db, `INSERT INTO device_peers (device_id, server_id, slot, state, peer_pub, ip, psk)
        VALUES (2, 0, 'awg1', 'active', 'PUB2', '10.9.0.3', 'PSK2')`)
	ctrl.put("awg1", "PUB2", "10.9.0.3", "PSK2", 0, 0, 0)
	app := a.routes()
	if code, out := createLegacyJobHTTP(t, app, a.sign(), "0", "sen0", false); code != 202 {
		t.Fatalf("задание: %d %v", code, out)
	}
	row := s.maintenanceJob(1)
	jobID := row.ID
	ctrl.setFailAdd(1)
	if code, out, _ := migrationHTTP(t, app, "POST", fmt.Sprintf("/ui/migrations/%d/start", jobID), a.sign(), ""); code != 202 {
		t.Fatalf("start: %d %v", code, out)
	}
	waitMigrationJob(t, s, jobID, jobFailed)

	if got := s.activeSlot(0); got != "awg1" {
		t.Fatalf("активный канал после сбоя prepare = %q, ожидали awg1", got)
	}
	for _, dev := range []int64{1, 2} {
		if p := devicePeerRowAt(t, s, dev, "sen0"); p != nil {
			t.Fatalf("target-строка d%d не откачена: %+v", dev, p)
		}
	}
	if n := ctrl.peerCount("sen0"); n != 0 {
		t.Fatalf("target-пиров осталось %d, ожидали 0", n)
	}
	if p := devicePeerRowAt(t, s, 1, "awg1"); p == nil || p.State != peerActive {
		t.Fatalf("старый пир пострадал: %+v", p)
	}
}

func TestMigrationAbortBeforeSwitchRollsBack(t *testing.T) {
	a, s, ctrl, _ := newMigrationAPITest(t)
	app := a.routes()
	ctrl.addGate = make(chan struct{})
	ctrl.entered = make(chan struct{})
	code, out := createLegacyJobHTTP(t, app, a.sign(), "0", "sen0", false)
	if code != 202 {
		t.Fatalf("задание: %d %v", code, out)
	}
	jobID := s.maintenanceJob(1).ID
	if code, out, _ := migrationHTTP(t, app, "POST", fmt.Sprintf("/ui/migrations/%d/start", jobID), a.sign(), ""); code != 202 {
		t.Fatalf("start: %d %v", code, out)
	}
	select {
	case <-ctrl.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("prepare не дошёл до POST /api/peers")
	}
	if code, out, _ := migrationHTTP(t, app, "POST", fmt.Sprintf("/ui/migrations/%d/abort", jobID), a.sign(), ""); code != 202 {
		t.Fatalf("abort: %d %v", code, out)
	}
	close(ctrl.addGate)
	waitMigrationJob(t, s, jobID, jobCancelled, jobFailed)
	if got := s.activeSlot(0); got != "awg1" {
		t.Fatalf("active_slot после abort до switch = %q", got)
	}
	if p := devicePeerRowAt(t, s, 1, "sen0"); p != nil {
		t.Fatalf("target-строка после abort: %+v", p)
	}
}

// ── switch / rekey / confirm / cleanup ──────────────────────────────────────

func TestMigrationHappyPath(t *testing.T) {
	a, s, ctrl, _ := newMigrationAPITest(t)
	app := a.routes()
	code, out := createLegacyJobHTTP(t, app, a.sign(), "0", "sen0", false)
	if code != 202 || field(out, "total") != float64(1) {
		t.Fatalf("задание: %d %v", code, out)
	}
	jobID := s.maintenanceJob(1).ID
	if code, out, _ := migrationHTTP(t, app, "POST", fmt.Sprintf("/ui/migrations/%d/start", jobID), a.sign(), ""); code != 202 {
		t.Fatalf("start: %d %v", code, out)
	}
	// Офлайн-устройство: switch уже случился, rekey ждёт клиента.
	waitMigrationJob(t, s, jobID, jobRunning)
	waitWorkerDone(t, a, jobID)

	if got := s.activeSlot(0); got != "sen0" {
		t.Fatalf("active_slot = %q, ожидали sen0", got)
	}
	if p := devicePeerRowAt(t, s, 1, "awg1"); p == nil || p.State != peerDraining {
		t.Fatalf("старый пир не в draining: %+v", p)
	}
	if p := devicePeerRowAt(t, s, 1, "sen0"); p == nil || p.PeerPub.String != "PUB1" || p.State != peerActive {
		t.Fatalf("target-пир: %+v", p)
	}
	if dev := s.deviceByID(a.db, 1); dev == nil || dev.RekeyRequested != 1 {
		t.Fatalf("rekey не запрошен: %+v", dev)
	}
	// keepOf не должен отдавать старый пир на снятие, пока идёт перенос.
	if keep := s.keepOf(0); !containsStr(keep, "PUB1") {
		t.Fatalf("keep = %v, старый пир потерян", keep)
	}

	// Клиент прислал новый ключ: /sub/v1/rekey сменил devices.pub_key, reconcile — target-пир.
	ctrl.replace("sen0", "PUB1", "PUB1B", 1700000000)
	mustExec(t, a.db, "UPDATE devices SET pub_key = 'PUB1B', rekey_requested = 0 WHERE id = 1")
	mustExec(t, a.db, "UPDATE device_peers SET peer_pub = 'PUB1B' WHERE device_id = 1 AND server_id = 0 AND slot = 'sen0'")
	ctrl.put("awg1", "PUB1", "10.9.0.2", "PSK1", 1700000000, 1234, 5678)

	if code, out, _ := migrationHTTP(t, app, "POST", fmt.Sprintf("/ui/migrations/%d/start", jobID), a.sign(), ""); code != 202 {
		t.Fatalf("повторный start: %d %v", code, out)
	}
	row := waitMigrationJob(t, s, jobID, jobDone)
	if row.Done != 1 || row.Total != 1 {
		t.Fatalf("счётчики задания: %+v", row)
	}
	if p := devicePeerRowAt(t, s, 1, "awg1"); p != nil {
		t.Fatalf("старая строка не удалена: %+v", p)
	}
	if p := devicePeerRowAt(t, s, 1, "sen0"); p == nil || p.PeerPub.String != "PUB1B" || p.State != peerActive {
		t.Fatalf("target-строка после cleanup: %+v", p)
	}
	if ctrl.has("awg1", "PUB1") {
		t.Fatal("старый пир остался на awg1")
	}
	if c, ok := ctrl.deletedCounters("PUB1"); !ok || c[0] != 1234 || c[1] != 5678 {
		t.Fatalf("счётчики старого пира прочитаны неверно: %v %v", c, ok)
	}
	if got := s.activeSlot(0); got != "sen0" {
		t.Fatalf("active_slot после cleanup = %q", got)
	}
	if states := moveStates(t, s, jobID); states[1] != moveConfirmed {
		t.Fatalf("перенос = %v, ожидали confirmed", states)
	}
}

func TestMigrationOfflineAndAbortAfterSwitch(t *testing.T) {
	a, s, _, _ := newMigrationAPITest(t)
	app := a.routes()
	if code, out := createLegacyJobHTTP(t, app, a.sign(), "0", "sen0", false); code != 202 {
		t.Fatalf("задание: %d %v", code, out)
	}
	jobID := s.maintenanceJob(1).ID
	if code, _, _ := migrationHTTP(t, app, "POST", fmt.Sprintf("/ui/migrations/%d/start", jobID), a.sign(), ""); code != 202 {
		t.Fatalf("start: %d", code)
	}
	waitMigrationJob(t, s, jobID, jobRunning)
	waitWorkerDone(t, a, jobID)

	// Abort после switch: worker уже вернулся, задание закрывается как failed, состояние
	// остаётся смешанным и рабочим.
	if code, out, _ := migrationHTTP(t, app, "POST", fmt.Sprintf("/ui/migrations/%d/abort", jobID), a.sign(), ""); code != 202 {
		t.Fatalf("abort: %d %v", code, out)
	}
	waitMigrationJob(t, s, jobID, jobFailed)
	if got := s.activeSlot(0); got != "sen0" {
		t.Fatalf("active_slot после abort = %q", got)
	}
	if p := devicePeerRowAt(t, s, 1, "awg1"); p == nil || p.State != peerDraining {
		t.Fatalf("старый пир потерян после abort: %+v", p)
	}
	if p := devicePeerRowAt(t, s, 1, "sen0"); p == nil {
		t.Fatal("target-пир потерян после abort")
	}
}

func TestMigrationRetryAfterPrepareFailure(t *testing.T) {
	a, s, ctrl, _ := newMigrationAPITest(t)
	app := a.routes()
	if code, _ := createLegacyJobHTTP(t, app, a.sign(), "0", "sen0", false); code != 202 {
		t.Fatal("задание не создано")
	}
	jobID := s.maintenanceJob(1).ID
	ctrl.setFailAdd(1)
	if code, _, _ := migrationHTTP(t, app, "POST", fmt.Sprintf("/ui/migrations/%d/start", jobID), a.sign(), ""); code != 202 {
		t.Fatal("start")
	}
	waitMigrationJob(t, s, jobID, jobFailed)
	waitWorkerDone(t, a, jobID)
	if code, out, _ := migrationHTTP(t, app, "POST", fmt.Sprintf("/ui/migrations/%d/retry", jobID), a.sign(), ""); code != 202 {
		t.Fatalf("retry: %d %v", code, out)
	}
	waitMigrationJob(t, s, jobID, jobRunning)
	if got := s.activeSlot(0); got != "sen0" {
		t.Fatalf("после retry active_slot = %q", got)
	}
}

// ── keepOf ──────────────────────────────────────────────────────────────────

func TestKeepOfDraining(t *testing.T) {
	_, s, _, _ := newMigrationAPITest(t)
	if err := s.upsertDevicePeer(&devicePeerRow{
		DeviceID: 1, ServerID: 0, Slot: "sen0", State: peerDraining,
		DrainUntil: sql.NullInt64{Int64: now() + 60, Valid: true},
		PeerPub:    sql.NullString{String: "PUB-OLD", Valid: true},
		IP:         sql.NullString{String: "10.10.0.2", Valid: true},
		PSK:        sql.NullString{String: "PSK", Valid: true},
	}); err != nil {
		t.Fatal(err)
	}
	// Активный, но не draining пир другого канала в keep не входит: его не должно
	// тянуть в sync активного канала.
	if err := s.upsertDevicePeer(&devicePeerRow{
		DeviceID: 1, ServerID: 0, Slot: "awg2", State: peerActive,
		PeerPub: sql.NullString{String: "PUB-OTHER", Valid: true},
		IP:      sql.NullString{String: "10.11.0.2", Valid: true},
		PSK:     sql.NullString{String: "PSK", Valid: true},
	}); err != nil {
		t.Fatal(err)
	}
	keep := s.keepOf(0)
	if !containsStr(keep, "PUB1") {
		t.Fatalf("keep = %v, нет текущего ключа", keep)
	}
	if !containsStr(keep, "PUB-OLD") {
		t.Fatalf("keep = %v, draining-пир не сохранён", keep)
	}
	if containsStr(keep, "PUB-OTHER") {
		t.Fatalf("keep = %v, лишний неактивный канал", keep)
	}
}

// ── отмена до switch не оставляет target-строк даже при частичном prepare ───

func TestMigrationRollbackKeepsReusedTargetPeer(t *testing.T) {
	a, s, ctrl, _ := newMigrationAPITest(t)
	// Target-пир уже стоял (потерянный ответ прошлой попытки): 409-ветка не должна
	// удалять его при откате.
	ctrl.put("sen0", "PUB1", "10.10.0.2", "PSK-OLD", 0, 0, 0)
	app := a.routes()
	if code, _ := createLegacyJobHTTP(t, app, a.sign(), "0", "sen0", false); code != 202 {
		t.Fatal("задание")
	}
	jobID := s.maintenanceJob(1).ID
	if code, _, _ := migrationHTTP(t, app, "POST", fmt.Sprintf("/ui/migrations/%d/start", jobID), a.sign(), ""); code != 202 {
		t.Fatal("start")
	}
	waitMigrationJob(t, s, jobID, jobRunning)
	waitWorkerDone(t, a, jobID)
	if !ctrl.has("sen0", "PUB1") {
		t.Fatal("существовавший target-пир удалён")
	}
	if p := devicePeerRowAt(t, s, 1, "sen0"); p == nil || p.PSK.String != "PSK-OLD" {
		t.Fatalf("target-строка не переиспользована: %+v", p)
	}
}
