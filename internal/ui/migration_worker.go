package ui

// P3c: настоящий worker переноса SEN поверх migration_jobs.go (P3b) и ctrl API P1b.
//
// Задание проходит одной фоновой горутиной на job; шаги жёстко упорядочены:
//
//	prepare  — на целевом канале создаются пиры с текущими ключами устройств;
//	switch   — server_state.active_slot = to, старые пиры канала from уходят в draining;
//	rekey    — устройствам ставится rekey_requested, клиент присылает новый ключ;
//	confirm  — у нового ключа на to есть handshake;
//	cleanup  — счётчики старого пира прочитаны, пир и его строка удалены.
//
// Rekey/Confirm/Cleanup выполняет MigrationRunner из migration_jobs.go; здесь только
// внешние действия (ctrlRekeyer) и два шага, которых у P3b нет: prepare и switch.
// Прерывание до switch откатывает созданные target-пиры; после switch — оставляет
// рабочее смешанное состояние и помечает задание failed.
//
// Один worker на job: реестр ниже держит cancel по (App, job). Он не поле App, потому что
// App объявлен в server.go, а P3c правит там только маршруты.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"sync"

	"github.com/maeneko/forgetting/internal/jsjson"
	"github.com/maeneko/forgetting/internal/migration"
)

// migrationDrainSeconds — сколько старый пир ещё принимает после переключения. Сутки:
// клиент офлайн успевает получить конфиг и переподключиться, а awg-ctrl не удаляет пир
// до подтверждения нового ключа (cleanup делает это сам).
const migrationDrainSeconds = 24 * 60 * 60

// ── Реестр запущенных worker'ов ─────────────────────────────────────────────

type migrationRun struct {
	cancel context.CancelFunc
	done   chan struct{}
}

type migrationRunSet struct {
	mu    sync.Mutex
	byApp map[*App]map[int64]*migrationRun
}

var migrationRuns = migrationRunSet{byApp: map[*App]map[int64]*migrationRun{}}

func (m *migrationRunSet) add(a *App, jobID int64, r *migrationRun) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.byApp[a] == nil {
		m.byApp[a] = map[int64]*migrationRun{}
	}
	if _, ok := m.byApp[a][jobID]; ok {
		return false
	}
	m.byApp[a][jobID] = r
	return true
}

func (m *migrationRunSet) remove(a *App, jobID int64, r *migrationRun) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if jobs := m.byApp[a]; jobs != nil && jobs[jobID] == r {
		delete(jobs, jobID)
		if len(jobs) == 0 {
			delete(m.byApp, a)
		}
	}
}

// cancel — прервать worker задания; false — он уже не идёт.
func (m *migrationRunSet) cancel(a *App, jobID int64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.byApp[a][jobID]
	if r == nil {
		return false
	}
	r.cancel()
	return true
}

func (m *migrationRunSet) running(a *App, jobID int64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.byApp[a][jobID] != nil
}

// launchMigrationWorker запускает один проход задания в фоне. false — на это задание
// worker уже идёт: второй проход дублировал бы prepare и switch.
func (a *App) launchMigrationWorker(jobID int64) bool {
	if a == nil || a.sub == nil {
		return false
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := &migrationRun{cancel: cancel, done: make(chan struct{})}
	if !migrationRuns.add(a, jobID, r) {
		cancel()
		return false
	}
	go func() {
		defer close(r.done)
		defer migrationRuns.remove(a, jobID, r)
		defer cancel()
		a.runMigrationWorker(ctx, jobID)
	}()
	return true
}

// ── Проход задания ──────────────────────────────────────────────────────────

// runMigrationWorker — один проход задания: prepare → switch (если ещё не переключено) →
// MigrationRunner (rekey → confirm → cleanup). Ошибки пишутся в maintenance_jobs/device_moves;
// наружу ничего не возвращается, задание видно в GET /ui/migrations.
func (a *App) runMigrationWorker(ctx context.Context, jobID int64) {
	s := a.sub
	row := s.maintenanceJob(jobID)
	if row == nil || row.Kind != migrationJobKind {
		return
	}
	if row.State == jobDone || row.State == jobCancelled {
		return
	}
	job, err := s.loadJob(jobID)
	if err != nil {
		_ = s.updateJobState(jobID, jobFailed, err.Error())
		return
	}
	serverID, err := strconv.ParseInt(row.Scope, 10, 64)
	if err != nil || serverID < 0 {
		_ = s.updateJobState(jobID, jobFailed, "неверный id сервера в задании")
		return
	}
	// Сразу running: если процесс упадёт посреди прохода, resumeJobs найдёт задание.
	if err := s.updateJobState(jobID, jobRunning, ""); err != nil {
		return
	}

	switched := s.activeSlot(serverID) == job.Target.To
	if !switched {
		created, perr := a.prepareMigration(ctx, serverID, job)
		if perr != nil {
			a.rollbackMigrationPeers(serverID, job.Target.To, created)
			state := jobFailed
			if ctx.Err() != nil {
				state = jobCancelled
			}
			_ = s.updateJobState(jobID, state, perr.Error())
			return
		}
		if err := ctx.Err(); err != nil {
			a.rollbackMigrationPeers(serverID, job.Target.To, created)
			_ = s.updateJobState(jobID, jobCancelled, abortText(err))
			return
		}
		if serr := s.activateMigrationSlot(serverID, job.Target.From, job.Target.To); serr != nil {
			a.rollbackMigrationPeers(serverID, job.Target.To, created)
			_ = s.updateJobState(jobID, jobFailed, serr.Error())
			return
		}
		// Сведение после переключения: buildConfig сразу видит пиры нового активного канала,
		// а старый канал остаётся с draining-строками до cleanup.
		s.reconcile(int(serverID))
	}

	runner := NewMigrationRunner(s, newCtrlRekeyer(s, serverID))
	runErr := runner.Run(ctx, jobID)
	if ctx.Err() != nil {
		// Abort после switch: смешанное состояние остаётся рабочим, задание — failed.
		if cur := s.maintenanceJob(jobID); cur != nil && cur.State != jobDone {
			_ = s.updateJobState(jobID, jobFailed, abortText(ctx.Err()))
		}
		return
	}
	if runErr != nil {
		if cur := s.maintenanceJob(jobID); cur != nil && cur.State != jobDone && cur.State != jobFailed && cur.State != jobCancelled {
			_ = s.updateJobState(jobID, jobFailed, runErr.Error())
		}
	}
}

// prepareMigration создаёт пиры всех переносов на целевом канале. Возвращает ключи,
// созданные именно этим проходом: только их откатывает rollback при отмене.
func (a *App) prepareMigration(ctx context.Context, serverID int64, job *migration.Job) ([]string, error) {
	s := a.sub
	ctrl := s.ctrl(int(serverID))
	var created []string
	for _, move := range job.Moves() {
		if move.State.Terminal() || move.State == migration.StateFailed {
			continue
		}
		if err := ctx.Err(); err != nil {
			return created, err
		}
		devID, err := strconv.ParseInt(move.DeviceID, 10, 64)
		if err != nil {
			return created, fmt.Errorf("%w: %q", migration.ErrInvalidDevice, move.DeviceID)
		}
		dev := s.deviceByID(s.a.db, devID)
		if dev == nil {
			return created, fmt.Errorf("prepare: устройство %d не найдено", devID)
		}
		wasCreated, err := s.migrationEnsurePeer(ctrl, dev, serverID, move.To)
		if wasCreated {
			created = append(created, dev.PubKey)
		}
		if err != nil {
			return created, fmt.Errorf("prepare: устройство %d: %w", devID, err)
		}
	}
	return created, nil
}

// rollbackMigrationPeers снимает target-пиры, созданные прерванным prepare. Ошибки
// игнорируются: откат не должен прятать исходную причину отказа.
func (a *App) rollbackMigrationPeers(serverID int64, to string, pubs []string) {
	s := a.sub
	ctrl := s.ctrl(int(serverID))
	for _, pub := range pubs {
		_, _ = ctrl("DELETE", "/api/peers/"+pubParam(pub)+"?slot="+url.QueryEscape(to), nil)
		_, _ = s.a.db.Exec("DELETE FROM device_peers WHERE server_id = ? AND slot = ? AND peer_pub = ?", serverID, to, pub)
	}
}

// activateMigrationSlot — переключение переноса SEN. Тело вынесено в switchActiveSlot:
// тот же переход использует структурная ротация.
func (s *Sub) activateMigrationSlot(serverID int64, from, to string) error {
	return s.switchActiveSlot(serverID, from, to)
}

// switchActiveSlot — атомарное переключение: active_slot = to, старые пиры from
// получают draining до +24ч, служебные поля профиля обновляются в той же транзакции.
func (s *Sub) switchActiveSlot(serverID int64, from, to string) error {
	toSlot, err := normSlot(to)
	if err != nil {
		return err
	}
	fromSlot, err := normSlot(from)
	if err != nil {
		return err
	}
	drainUntil := now() + migrationDrainSeconds
	return s.a.tx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO server_state (server_id, active_slot, updated_at) VALUES (?, ?, ?)
            ON CONFLICT(server_id) DO UPDATE SET active_slot = excluded.active_slot, updated_at = excluded.updated_at`,
			serverID, toSlot, now()); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE device_peers SET state = ?, drain_until = ?
            WHERE server_id = ? AND slot = ?`, peerDraining, drainUntil, serverID, fromSlot); err != nil {
			return err
		}
		active, slots, found := s.profileSlotsQ(tx, serverID)
		if !found {
			return nil
		}
		if active == "" {
			active = slotDefault
		}
		if !containsString(slots, active) {
			slots = append(slots, active)
		}
		if !containsString(slots, toSlot) {
			slots = append(slots, toSlot)
		}
		return s.saveProfileSlotsQ(tx, serverID, toSlot, slots)
	})
}

func containsString(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// ── Внешние действия переноса (ctrl) ────────────────────────────────────────

// ctrlRekeyer — Rekeyer из migration_jobs.go поверх ctrl API P1b. Ходит через s.ctrl,
// поэтому в тестах подменяется Sub.ctrlFor.
type ctrlRekeyer struct {
	store    *Sub
	ctrl     Ctrl
	serverID int64
}

func newCtrlRekeyer(s *Sub, serverID int64) *ctrlRekeyer {
	return &ctrlRekeyer{store: s, ctrl: s.ctrl(int(serverID)), serverID: serverID}
}

// Rekey просит клиента сменить ключ и проверяет, что target-пир стоит с текущим ключом.
// Ожидание нового ключа и handshake — в Confirm: один проход не должен висеть на офлайн-
// устройстве, а job остаётся running до следующего контакта.
func (r *ctrlRekeyer) Rekey(ctx context.Context, deviceID, serverID int64, from, to string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	dev := r.store.deviceByID(r.store.a.db, deviceID)
	if dev == nil {
		return fmt.Errorf("rekey: устройство %d не найдено", deviceID)
	}
	if dev.RekeyRequested == 0 {
		if _, err := r.store.a.db.Exec("UPDATE devices SET rekey_requested = 1 WHERE id = ?", deviceID); err != nil {
			return err
		}
		dev.RekeyRequested = 1
	}
	// Повторный проход после падения мог не успеть сохранить target-строку: доводим её.
	_, err := r.store.migrationEnsurePeer(r.ctrl, dev, serverID, to)
	return err
}

// Confirm — у ключа устройства есть handshake на целевом канале. Пока ключ не сменился
// (не hard), перенос ждёт: старый handshake на target-пире не считается подтверждением.
func (r *ctrlRekeyer) Confirm(ctx context.Context, move migration.Move) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	devID, srvID, err := migrationMoveIDs(move)
	if err != nil {
		return false, err
	}
	dev := r.store.deviceByID(r.store.a.db, devID)
	if dev == nil {
		return false, fmt.Errorf("confirm: устройство %d не найдено", devID)
	}
	if !move.Hard {
		if old := r.store.devicePeer(devID, srvID, move.From); old != nil &&
			old.PeerPub.Valid && old.PeerPub.String == dev.PubKey {
			return false, nil // клиент ещё не прислал новый ключ
		}
	}
	peers, err := migrationPeerList(r.ctrl, move.To)
	if err != nil {
		return false, nil // сервер не отвечает — офлайн ждёт, это не failed
	}
	peer := migrationFindPeer(peers, dev.PubKey)
	if peer == nil {
		return false, nil
	}
	hs := jsToNumberAny(field(peer, "lastHandshake"))
	if hs == 0 {
		hs = jsToNumberAny(field(peer, "last_handshake"))
	}
	return hs > 0, nil
}

// Cleanup — счётчики старого пира читаются до удаления, затем пир снимается с канала
// from и удаляется его строка device_peers. 404 значит «уже снят» — идемпотентно.
func (r *ctrlRekeyer) Cleanup(ctx context.Context, move migration.Move) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	devID, srvID, err := migrationMoveIDs(move)
	if err != nil {
		return err
	}
	old := r.store.devicePeer(devID, srvID, move.From)
	if old == nil {
		return nil
	}
	if !old.PeerPub.Valid || old.PeerPub.String == "" {
		return r.store.deleteDevicePeer(devID, srvID, move.From)
	}
	oldPub := old.PeerPub.String
	peers, err := migrationPeerList(r.ctrl, move.From)
	if err != nil {
		return fmt.Errorf("cleanup: счётчики старого пира: %w", err)
	}
	if p := migrationFindPeer(peers, oldPub); p != nil {
		// Счётчики не теряем: читаем до удаления. Отдельного хранилища в схеме 0.6 нет,
		// поэтому фиксируем их в журнале панели.
		logf("migration: старый пир %s (d%d/s%d/%s) снят: rx=%v tx=%v",
			oldPub, devID, srvID, move.From, field(p, "rx"), field(p, "tx"))
	}
	resp, err := r.ctrl("DELETE", "/api/peers/"+pubParam(oldPub)+"?slot="+url.QueryEscape(move.From), nil)
	if err != nil {
		return err
	}
	if !ok2xx(resp.Status) && resp.Status != 404 {
		return fmt.Errorf("cleanup: DELETE старого пира: %d", resp.Status)
	}
	return r.store.deleteDevicePeer(devID, srvID, move.From)
}

// migrationMoveIDs — id из Move; нужны всем действиям ctrlRekeyer.
func migrationMoveIDs(move migration.Move) (deviceID, serverID int64, err error) {
	deviceID, err = strconv.ParseInt(move.DeviceID, 10, 64)
	if err != nil {
		return 0, 0, fmt.Errorf("%w: %q", migration.ErrInvalidDevice, move.DeviceID)
	}
	serverID, err = strconv.ParseInt(move.ServerID, 10, 64)
	if err != nil {
		return 0, 0, fmt.Errorf("%w: сервер %q", migration.ErrInvalidTarget, move.ServerID)
	}
	return deviceID, serverID, nil
}

// migrationEnsurePeer — идемпотентный target-пир: строка device_peers уже полная — no-op,
// иначе POST /api/peers со ключом устройства. created=true только для нового пира.
func (s *Sub) migrationEnsurePeer(ctrl Ctrl, dev *deviceRow, serverID int64, to string) (bool, error) {
	if dev == nil {
		return false, errors.New("prepare: устройство не задано")
	}
	cur := s.devicePeer(dev.ID, serverID, to)
	if cur != nil && cur.PeerPub.Valid && cur.PeerPub.String == dev.PubKey &&
		cur.IP.Valid && cur.IP.String != "" && cur.PSK.Valid && cur.PSK.String != "" &&
		cur.State == peerActive {
		return false, nil
	}
	// На целевом канале мог остаться пир от прошлой попытки с другим ключом: снимаем его,
	// иначе новый ключ займёт чужое место.
	if cur != nil && cur.PeerPub.Valid && cur.PeerPub.String != "" && cur.PeerPub.String != dev.PubKey {
		if resp, err := ctrl("DELETE", "/api/peers/"+pubParam(cur.PeerPub.String)+"?slot="+url.QueryEscape(to), nil); err == nil &&
			(ok2xx(resp.Status) || resp.Status == 404) {
			_ = s.deleteDevicePeer(dev.ID, serverID, to)
		}
	}

	owner := fmt.Sprintf("%s/m%d/d%d", s.panelID, dev.MasterID, dev.ID)
	resp, err := ctrl("POST", "/api/peers", jsjson.Object{
		{Key: "slot", Val: to}, {Key: "pub_key", Val: dev.PubKey}, {Key: "owner", Val: owner},
	})
	if err != nil {
		return false, err
	}
	created := false
	var ip, psk any
	switch {
	case ok2xx(resp.Status):
		created = true
		ip = field(resp.Data, "ip")
		psk = field(resp.Data, "psk_key")
	case resp.Status == 409:
		// Пир уже стоит (потерянный ответ прошлой попытки): берём его параметры, но
		// откат его не удаляет — он был не нашим.
		peers, lerr := migrationPeerList(ctrl, to)
		if lerr != nil {
			return false, lerr
		}
		p := migrationFindPeer(peers, dev.PubKey)
		if p == nil {
			return false, fmt.Errorf("prepare: POST /api/peers %s: 409, но пира нет в списке", to)
		}
		ip, psk = field(p, "ip"), field(p, "psk_key")
	case gone(resp.Status):
		return false, fmt.Errorf("prepare: сервер не отвечает (%d)", resp.Status)
	default:
		return false, fmt.Errorf("prepare: POST /api/peers %s: %d", to, resp.Status)
	}
	ipStr, _ := ip.(string)
	pskStr, _ := psk.(string)
	if ipStr == "" || pskStr == "" {
		return created, fmt.Errorf("prepare: сервер не вернул ip/psk для %s", to)
	}
	if err := s.upsertDevicePeer(&devicePeerRow{
		DeviceID: dev.ID, ServerID: serverID, Slot: to, State: peerActive,
		PeerPub: sql.NullString{String: dev.PubKey, Valid: true},
		IP:      sql.NullString{String: ipStr, Valid: true},
		PSK:     sql.NullString{String: pskStr, Valid: true},
	}); err != nil {
		return created, err
	}
	return created, nil
}

// migrationPeerList — пиры канала из GET /api/peers?slot=. Не-2xx — ошибка: вызывающий
// решает, ждать (Confirm) или падать (Cleanup).
func migrationPeerList(ctrl Ctrl, slot string) ([]jsjson.Object, error) {
	resp, err := ctrl("GET", "/api/peers?slot="+url.QueryEscape(slot), nil)
	if err != nil {
		return nil, err
	}
	if !ok2xx(resp.Status) {
		return nil, fmt.Errorf("GET /api/peers?slot=%s: %d", slot, resp.Status)
	}
	out := []jsjson.Object{}
	for _, p := range arr(field(resp.Data, "peers")) {
		if o, ok := p.(jsjson.Object); ok {
			out = append(out, o)
		}
	}
	return out, nil
}

func migrationFindPeer(peers []jsjson.Object, pub string) jsjson.Object {
	for _, p := range peers {
		if v, _ := p.Get2("pub_key").(string); v == pub {
			return p
		}
	}
	return nil
}
