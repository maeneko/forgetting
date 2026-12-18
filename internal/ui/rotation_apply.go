package ui

// P4d: что панель реально умеет менять при ротации, и как.
//
// PSK, device_key и endpoint — операции когорты: меняются у выбранных устройств на
// активном канале сервера. i1 — операция канала: POST /api/masking?slot= перегенерирует
// маскировку для всех клиентов канала (awg1 и SEN). Структурные компоненты
// (server_key, listen_port, subnet, identity) на SEN меняются не на месте, а через
// резервный канал: PrepareReserve готовит его и заводит пиры всех устройств активного
// канала, SwitchActive переключает active_slot, а когорта затем подтверждается уже на
// новом канале. awg1 структурно не ротируется — только sen0 ↔ sen1.
//
// Подтверждение — handshake после применённого изменения: у устройства на канале
// применения должен появиться peer с devices.pub_key и lastHandshake позже applied_at.
// PSK необратим: старого ключа нигде нет, офлайн-клиент получит новый из подписки при
// следующем контакте, а запуск к дедлайну 24 ч станет partial.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/maeneko/forgetting/internal/jsjson"
	"github.com/maeneko/forgetting/internal/rotation"
)

// errRotationTransient — применить сейчас не удалось, но это не отказ: повторим
// следующим проходом (сервер не отвечает, PSK ещё не дошёл). Устройство остаётся
// pending, запуск не падает.
var errRotationTransient = errors.New("rotation: применение отложено")

// errRotationPermanent — компонент нельзя применить в этом запуске; устройства
// уходят в failed.
var errRotationPermanent = errors.New("rotation: применить нельзя")

// transient оборачивает причину как временную.
func transient(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: %v", errRotationTransient, err)
}

// permanent оборачивает причину как окончательную.
func permanent(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errRotationPermanent, fmt.Sprintf(format, args...))
}

// ── Матрица возможностей ────────────────────────────────────────────────────

// rotationAllComponents — известные rotation компоненты в порядке отчёта.
func rotationAllComponents() []rotation.Component {
	return []rotation.Component{
		rotation.CompPSK, rotation.CompDeviceKey, rotation.CompI1,
		rotation.CompEndpoint, rotation.CompRelay, rotation.CompServerKey, rotation.CompListenPort,
		rotation.CompSubnet, rotation.CompIdentity,
	}
}

// rotationStructuralEnabled — временный лайт-режим: структурная ротация (server_key,
// listen_port, subnet, identity) по умолчанию выключена и включается только явно через
// ROTATION_STRUCTURAL=1|true|yes|on. Код структурной ротации при этом остаётся на месте.
func rotationStructuralEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("ROTATION_STRUCTURAL"))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// rotationLegacyComponentsEnabled — скрытый флаг возврата прежнего набора
// компонентов: ROTATION_LEGACY_COMPONENTS=1|true|yes|on включает psk, device_key,
// endpoint и (на SEN при ROTATION_STRUCTURAL=on) структурные. По умолчанию
// выключен: в ротации доступны только I1 и relay.
func rotationLegacyComponentsEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("ROTATION_LEGACY_COMPONENTS"))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// supportedComponents — что панель умеет применить на канале. По умолчанию в
// ротации включены только i1 и relay: relay — только на SEN-каналах (sen0/sen1),
// на awg1 он не поддерживается и vpn:// не трогает. Остальные компоненты (psk,
// device_key, endpoint и структурные server_key/listen_port/subnet/identity)
// временно отключены на любом канале. Прежний набор возвращает скрытый флаг
// ROTATION_LEGACY_COMPONENTS=on: psk, device_key, i1 и endpoint везде, relay на
// SEN, структурные на SEN при ROTATION_STRUCTURAL=on.
func supportedComponents(activeSlot string) []rotation.Component {
	slot := activeSlot
	if _, err := normSlot(slot); err != nil || slot == "" {
		slot = slotDefault
	}
	if !rotationLegacyComponentsEnabled() {
		if slot == slotDefault {
			return []rotation.Component{rotation.CompI1}
		}
		return []rotation.Component{rotation.CompI1, rotation.CompRelay}
	}
	out := []rotation.Component{
		rotation.CompPSK, rotation.CompDeviceKey, rotation.CompI1, rotation.CompEndpoint,
	}
	if slot != slotDefault {
		out = append(out, rotation.CompRelay)
	}
	if !rotationStructuralEnabled() {
		return out
	}
	if slot != slotDefault {
		out = append(out, rotation.CompServerKey, rotation.CompListenPort,
			rotation.CompSubnet, rotation.CompIdentity)
	}
	return out
}

// unsupportedComponents — известные, но не применяемые на канале компоненты.
func unsupportedComponents(activeSlot string) []rotation.Component {
	return unsupportedIn(rotationAllComponents(), supportedComponents(activeSlot))
}

// unsupportedIn — компоненты плана, которых нет среди поддерживаемых, в порядке плана.
func unsupportedIn(components, supported []rotation.Component) []rotation.Component {
	ok := make(map[rotation.Component]bool, len(supported))
	for _, c := range supported {
		ok[c] = true
	}
	var out []rotation.Component
	for _, c := range components {
		if !ok[c] {
			out = append(out, c)
		}
	}
	return out
}

// unsupportedReason — понятная причина отказа для конкретного компонента.
func unsupportedReason(c rotation.Component, slot string) string {
	if rotationLegacyComponentsEnabled() {
		return legacyUnsupportedReason(c, slot)
	}
	switch c {
	case rotation.CompRelay:
		if slot == "" || slot == slotDefault {
			return "relay не поддерживается на awg1: переключение релея доступно только на SEN-каналах (sen0/sen1)"
		}
		return fmt.Sprintf("%s не поддерживается", c)
	case rotation.CompServerKey, rotation.CompListenPort, rotation.CompSubnet, rotation.CompIdentity:
		if slot == "" || slot == slotDefault {
			return fmt.Sprintf("%s не поддерживается на awg1: структурная ротация идёт только через резервный SEN-канал", c)
		}
		return fmt.Sprintf("%s в разработке: в ротации доступны только I1 и релей", c)
	default:
		return fmt.Sprintf("%s в разработке: в ротации доступны только I1 и релей", c)
	}
}

// legacyUnsupportedReason — прежние причины отказа при ROTATION_LEGACY_COMPONENTS=on.
func legacyUnsupportedReason(c rotation.Component, slot string) string {
	switch c {
	case rotation.CompRelay:
		if slot == "" || slot == slotDefault {
			return "relay не поддерживается на awg1: переключение релея доступно только на SEN-каналах (sen0/sen1)"
		}
		return fmt.Sprintf("%s не поддерживается", c)
	case rotation.CompServerKey, rotation.CompListenPort, rotation.CompSubnet, rotation.CompIdentity:
		if slot == slotDefault {
			return fmt.Sprintf("%s не поддерживается на awg1: структурная ротация идёт только через резервный SEN-канал", c)
		}
		if !rotationStructuralEnabled() {
			return fmt.Sprintf("%s: структурная ротация временно отключена (ROTATION_STRUCTURAL=off)", c)
		}
		return fmt.Sprintf("%s не поддерживается", c)
	default:
		return fmt.Sprintf("%s не поддерживается", c)
	}
}

// ── Applier ─────────────────────────────────────────────────────────────────

// RotationDevice — устройство когорты и время применения. Подтверждение сравнивает
// handshake именно с AppliedAt, а не с «сейчас»: старый handshake не считается.
type RotationDevice struct {
	ID        int64
	AppliedAt time.Time
}

// Applier — реальные действия ротации.
type Applier interface {
	// ApplyI1 перегенерирует маскировку канала. Операция канальная, awg1 и SEN.
	ApplyI1(ctx context.Context, serverID int64, slot string) error
	// ApplyEndpoint назначает когорте опубликованную точку входа канала.
	ApplyEndpoint(ctx context.Context, serverID int64, slot string, devices []int64) error
	// ApplyRelay переключает опубликованную точку входа SEN-канала на другой подходящий
	// релей (своя привязка или наследование одной привязки старого релея); старый
	// остаётся draining, все active-пиры переводятся на новую точку.
	ApplyRelay(ctx context.Context, serverID int64, slot string, devices []int64, targets []int64) error
	// ApplyPSK ставит psk_pending когорте и сводит сервер одним проходом.
	ApplyPSK(ctx context.Context, serverID int64, slot string, devices []int64) error
	// ApplyDeviceKey просит устройства прислать новый ключ.
	ApplyDeviceKey(ctx context.Context, serverID int64, slot string, devices []int64) error
	// ConfirmPSK — handshake с новым PSK после применения.
	ConfirmPSK(ctx context.Context, serverID int64, slot string, device RotationDevice) (bool, error)
	// ConfirmDeviceKey — новый ключ устройства стоит на канале и дал handshake.
	ConfirmDeviceKey(ctx context.Context, serverID int64, slot string, device RotationDevice) (bool, error)
	// ConfirmEndpoint — handshake на канале с назначенной точкой входа.
	ConfirmEndpoint(ctx context.Context, serverID int64, slot string, device RotationDevice) (bool, error)
	// PrepareReserve готовит резервный канал и пиры всех устройств активного канала.
	// Идемпотентен: повторный вызов ничего не меняет.
	PrepareReserve(ctx context.Context, serverID int64, target string, comps []rotation.Component) error
	// SwitchActive переключает активный канал сервера и сводит конфиг.
	SwitchActive(ctx context.Context, serverID int64, from, to string) error
	// RollbackReserve — явный обратный переход to→from с дренажом target-пиров.
	RollbackReserve(ctx context.Context, serverID int64, from, to string) error
}

// RotationApplier — Applier поверх ui.db и awg-ctrl. clock нужен тестам.
type RotationApplier struct {
	store *Sub
	clock func() time.Time
}

func NewRotationApplier(s *Sub) *RotationApplier {
	return &RotationApplier{store: s, clock: nowFn}
}

func (r *RotationApplier) now() time.Time {
	if r.clock != nil {
		return r.clock()
	}
	return nowFn()
}

// activeSlot — канал, к которому применяется запуск; пустой трактуется как awg1.
func (r *RotationApplier) activeSlot(slot string) (string, error) {
	s, err := normSlot(slot)
	if err != nil {
		return "", err
	}
	return s, nil
}

// ApplyPSK — PSK когорты на активном канале. Применение батчем: один UPDATE
// psk_pending на всех и один reconcile сервера (rotatePskMany), а не reconcileAll на
// каждое устройство.
func (r *RotationApplier) ApplyPSK(ctx context.Context, serverID int64, slot string, devices []int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	slot, err := r.activeSlot(slot)
	if err != nil {
		return permanent("%v", err)
	}
	if len(devices) == 0 {
		return nil
	}
	if slot != r.store.activeSlot(serverID) {
		return permanent("канал %s не активен у сервера %d", slot, serverID)
	}
	return r.rotatePskMany(ctx, serverID, slot, devices)
}

// rotatePskMany — один UPDATE psk_pending=1 на когорту и один reconcile. Сверка после
// прохода отличает «сервер не отвечает» (повторим) от «применено»: psk_pending снова 0.
func (r *RotationApplier) rotatePskMany(ctx context.Context, serverID int64, slot string, devices []int64) error {
	args := []any{serverID, slot}
	for _, id := range devices {
		args = append(args, id)
	}
	if _, err := r.store.a.db.Exec(`UPDATE device_peers SET psk_pending = 1
        WHERE server_id = ? AND slot = ? AND device_id IN (`+placeholders(len(devices))+`)
          AND peer_pub IS NOT NULL`, args...); err != nil {
		return err
	}
	// Один проход на сервер: reconcile сериализован внутренним lock'ом и сам разошлёт
	// POST /api/peers/<pub>/psk каждому устройству когорты.
	r.store.reconcile(int(serverID))

	var pending int
	if err := r.store.a.db.QueryRow(`SELECT COUNT(*) FROM device_peers
        WHERE server_id = ? AND slot = ? AND psk_pending = 1 AND device_id IN (`+placeholders(len(devices))+`)`,
		args...).Scan(&pending); err != nil {
		return err
	}
	if pending > 0 {
		return transient(fmt.Errorf("PSK не применён у %d устройств — сервер недоступен или пир пропал", pending))
	}
	return nil
}

// ApplyDeviceKey — devices.rekey_requested=1. Новый ключ клиент присылает сам через
// /sub/v1/rekey; здесь только запрос.
func (r *RotationApplier) ApplyDeviceKey(ctx context.Context, serverID int64, slot string, devices []int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(devices) == 0 {
		return nil
	}
	args := make([]any, 0, len(devices))
	for _, id := range devices {
		args = append(args, id)
	}
	_, err := r.store.a.db.Exec("UPDATE devices SET rekey_requested = 1 WHERE id IN ("+
		placeholders(len(devices))+")", args...)
	return err
}

// ApplyI1 — POST /api/masking?slot=. Операция канальная: затрагивает всех клиентов
// канала, не только когорту. awg1 и SEN поддерживаются одинаково.
func (r *RotationApplier) ApplyI1(ctx context.Context, serverID int64, slot string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	slot, err := r.activeSlot(slot)
	if err != nil {
		return permanent("%v", err)
	}
	ctrl := r.store.ctrl(int(serverID))
	resp, err := ctrl("POST", "/api/masking?slot="+url.QueryEscape(slot), nil)
	if err != nil {
		return transient(err)
	}
	switch {
	case ok2xx(resp.Status):
		logf("rotation: i1 сменён на сервере %d (канал %s) — затронуты все клиенты канала", serverID, slot)
		return nil
	case gone(resp.Status):
		return transient(fmt.Errorf("POST /api/masking: %d", resp.Status))
	default:
		return permanent("POST /api/masking: %d", resp.Status)
	}
}

// ApplyEndpoint — назначить когорте опубликованную точку входа канала. Новым
// назначениям годится только published: draining не подключают, а retired уже выведен.
// Если published нет, а у пира была retired-точка — откатываемся на адрес из профиля
// канала (NULL) и предупреждаем: это не отказ. Вне когорты entrypoint_id не трогаем.
func (r *RotationApplier) ApplyEndpoint(ctx context.Context, serverID int64, slot string, devices []int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	slot, err := r.activeSlot(slot)
	if err != nil {
		return permanent("%v", err)
	}
	if len(devices) == 0 {
		return nil
	}
	if slot != r.store.activeSlot(serverID) {
		return permanent("канал %s не активен у сервера %d", slot, serverID)
	}
	picked := rotationPickEntrypoint(r.store.entrypoints(serverID), slot)
	for _, id := range devices {
		if err := ctx.Err(); err != nil {
			return err
		}
		if r.store.devicePeer(id, serverID, slot) == nil {
			return permanent("устройство %d: нет пира на канале %s", id, slot)
		}
		if picked != nil {
			if err := r.store.setPeerEntrypoint(id, serverID, slot,
				sql.NullInt64{Int64: picked.ID, Valid: true}); err != nil {
				return permanent("%v", err)
			}
			continue
		}
		var cur sql.NullInt64
		_ = r.store.a.db.QueryRow("SELECT entrypoint_id FROM device_peers WHERE device_id = ? AND server_id = ? AND slot = ?",
			id, serverID, slot).Scan(&cur)
		if cur.Valid {
			e := r.store.entrypoint(cur.Int64)
			// draining уже назначенному подходит: точка ещё принимает. retired — нет:
			// откатываемся на профиль и не падаем.
			if e != nil && e.State == entrypointDraining {
				continue
			}
			if e != nil && e.State == entrypointRetired {
				if err := r.store.setPeerEntrypoint(id, serverID, slot, sql.NullInt64{}); err != nil {
					return permanent("%v", err)
				}
				warnf("rotation: точка входа #%d канала %s выведена — устройство %d берёт адрес из профиля", e.ID, slot, id)
				continue
			}
		}
		return permanent("канал %s: нет опубликованной точки входа", slot)
	}
	return nil
}

// ConfirmEndpoint — у устройства на канале применения есть handshake позже applied_at.
// Адрес точки входа проверяется косвенно: клиент мог подключиться только по тому
// конфигу, который панель ему отдала после применения.
func (r *RotationApplier) ConfirmEndpoint(ctx context.Context, serverID int64, slot string, device RotationDevice) (bool, error) {
	dev := r.store.deviceByID(r.store.a.db, device.ID)
	if dev == nil {
		return false, fmt.Errorf("%w: устройство %d не найдено", errRotationPermanent, device.ID)
	}
	return r.handshakeAfter(ctx, serverID, slot, dev.PubKey, device.AppliedAt)
}

// ── Резервный канал ─────────────────────────────────────────────────────────

// PrepareReserve готовит резервный канал для структурной ротации:
//  1. канала нет в профиле/ctrl — создаёт его (PUT kind=sen, listen_port=0), пишет в
//     профиль и проверяет, что ctrl вернул server_pub;
//  2. нужен server_key/identity — опускает канал и меняет ключ (только 0 пиров);
//     listen_port — PUT listen_port=0; subnet — PUT следующего свободного «10.N»;
//  3. заводит пиры на target всем устройствам активного канала, а не только когорте;
//  4. назначает опубликованную точку входа всем подготовленным пирам (или снимает
//     привязку — тогда адрес берётся из slots[target].endpoint).
//
// Пиры создаются последним шагом: их наличие означает, что канал уже подготовлен,
// поэтому повторный вызов ничего не меняет (rotate-key и смена подсети ctrl требуют
// 0 пиров и на втором проходе невозможны).
func (r *RotationApplier) PrepareReserve(ctx context.Context, serverID int64, target string, comps []rotation.Component) error {
	return r.store.prepareReserve(ctx, serverID, target, comps)
}

func (s *Sub) prepareReserve(ctx context.Context, serverID int64, target string, comps []rotation.Component) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	target, err := normSlot(target)
	if err != nil {
		return permanent("%v", err)
	}
	if target == slotDefault {
		return permanent("резервный канал awg1 не создаётся")
	}
	if s.ctrlFor == nil && (s.a == nil || s.a.nodes == nil) {
		return transient(errors.New("реестр серверов недоступен"))
	}
	ctrl := s.ctrl(int(serverID))
	prof := s.storedProfile(int(serverID))
	if prof == nil {
		return transient(errors.New("у сервера нет профиля — канал не создать"))
	}

	// 1. Канал: профиль знает его объектом, иначе спрашиваем ctrl и создаём.
	created := false
	if slotProfile(prof, target) == nil {
		exists, err := rotationCtrlHasSlot(ctrl, target)
		if err != nil {
			return transient(err)
		}
		if !exists {
			if err := s.createReserveSlot(ctx, ctrl, serverID, target); err != nil {
				return err
			}
			created = true
		} else if err := s.addProfileSlot(serverID, target); err != nil {
			// Канал уже есть в ctrl, но профиль панели его не знает: без имени в
			// slots[] refreshProfile выбросил бы настройки канала.
			return err
		}
	}
	if _, err := s.refreshProfile(int(serverID), ctrl); err != nil {
		return transient(err)
	}
	prof = s.storedProfile(int(serverID))
	sp := slotProfile(prof, target)
	if sp == nil {
		return transient(fmt.Errorf("канал %s не появился в профиле", target))
	}
	if pub, _ := sp.Get2("server_pub").(string); pub == "" {
		return transient(fmt.Errorf("канал %s без server_pub", target))
	}

	// 2. Ключ/порт/подсеть. Старые draining-пиры target с истёкшим сроком дренажа
	// снимаем, чтобы sen0↔sen1 действительно меняли идентичность на каждом цикле.
	// Пока срок не истёк (или на канале есть active-пиры) уборка запрещена: смена
	// server_key тогда — понятная ошибка, а не тихий пропуск.
	active := s.activeSlot(serverID)
	needsSlot := rotationNeedsKey(comps) || rotationNeeds(comps, rotation.CompListenPort) ||
		rotationNeeds(comps, rotation.CompSubnet)
	peers, err := rotationPeerList(ctrl, target)
	if err != nil {
		return transient(err)
	}
	if target != active && needsSlot && len(peers) > 0 {
		cleaned, err := s.rotationRetireChannel(ctx, ctrl, serverID, target)
		if err != nil {
			return err
		}
		if cleaned {
			peers = nil
		}
	}
	switch {
	case target == active:
		// Канал уже активен: подготовка выполнена Start'ом или прошлым проходом.
	case len(peers) > 0:
		// Идемпотентный повтор: на канале уже стоят наши active-пиры, подготовка
		// выполнена Start'ом или прошлым проходом. Ключ/порт/подсеть не трогаем:
		// ctrl всё равно не даст менять их при пирах.
	default:
		changed := false
		if rotationNeedsKey(comps) {
			if err := rotationSlotDown(ctx, ctrl, target); err != nil {
				return err
			}
			if err := rotationRotateKey(ctx, ctrl, target); err != nil {
				return err
			}
			changed = true
		}
		if !created && rotationNeeds(comps, rotation.CompListenPort) {
			if err := rotationUpdateSlot(ctx, ctrl, target, jsjson.Object{
				{Key: "listen_port", Val: float64(0)}}); err != nil {
				return err
			}
			changed = true
		}
		if !created && rotationNeeds(comps, rotation.CompSubnet) {
			subnet := rotationNextFreeSubnet(prof)
			if subnet == "" {
				return permanent("канал %s: свободных подсетей 10.N не осталось", target)
			}
			if err := rotationUpdateSlot(ctx, ctrl, target, jsjson.Object{
				{Key: "subnet", Val: subnet}}); err != nil {
				return err
			}
			changed = true
		}
		if changed {
			// Ключ меняли на опущенном канале — поднимаем, иначе клиенты не подключатся.
			if err := rotationSlotUp(ctx, ctrl, target); err != nil {
				return err
			}
			if _, err := s.refreshProfile(int(serverID), ctrl); err != nil {
				return transient(err)
			}
		}
	}

	// 3. Пиры всех устройств активного канала (когорта — подмножество).
	ids, err := s.rotationActiveDeviceIDs(serverID)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return err
		}
		dev := s.deviceByID(s.a.db, id)
		if dev == nil {
			return permanent("устройство %d не найдено", id)
		}
		if _, err := s.migrationEnsurePeer(ctrl, dev, serverID, target); err != nil {
			return transient(err)
		}
	}

	// 4. Точка входа: опубликованная — всем подготовленным пирам, иначе адрес из
	// профиля (снимаем привязку, чтобы не остался чужой/retired id).
	picked := rotationPickEntrypoint(s.entrypoints(serverID), target)
	for _, id := range ids {
		var ep sql.NullInt64
		if picked != nil {
			ep = sql.NullInt64{Int64: picked.ID, Valid: true}
		} else {
			// Публиковать нечего: уже назначенную draining-точку оставляем (она ещё
			// принимает), retired/битую — снимаем, адрес возьмётся из профиля канала.
			var cur sql.NullInt64
			_ = s.a.db.QueryRow("SELECT entrypoint_id FROM device_peers WHERE device_id = ? AND server_id = ? AND slot = ?",
				id, serverID, target).Scan(&cur)
			if cur.Valid {
				if e := s.entrypoint(cur.Int64); e != nil && e.State == entrypointDraining {
					continue
				}
			}
		}
		if err := s.setPeerEntrypoint(id, serverID, target, ep); err != nil {
			return transient(err)
		}
	}
	return nil
}

// SwitchActive — общий переход active_slot для миграции и ротации плюс сведение:
// buildConfig сразу видит пиры нового активного канала.
func (r *RotationApplier) SwitchActive(ctx context.Context, serverID int64, from, to string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := r.store.switchActiveSlot(serverID, from, to); err != nil {
		return err
	}
	r.store.reconcile(int(serverID))
	return nil
}

// RollbackReserve — явный обратный переход: active_slot возвращается на from, пиры
// target уходят в draining, опубликованные точки target выводятся (по возможности).
// Автоматически не вызывается: abort, как и в миграции, оставляет рабочее состояние.
func (r *RotationApplier) RollbackReserve(ctx context.Context, serverID int64, from, to string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	fromSlot, err := normSlot(from)
	if err != nil {
		return err
	}
	toSlot, err := normSlot(to)
	if err != nil {
		return err
	}
	if fromSlot == toSlot {
		return permanent("откат с %s на тот же канал", toSlot)
	}
	if err := r.store.switchActiveSlot(serverID, toSlot, fromSlot); err != nil {
		return err
	}
	// source-пиры возвращаются в active: switchActiveSlot пометил draining только
	// target (from=toSlot), а прежний канал снова рабочий.
	if _, err := r.store.a.db.Exec("UPDATE device_peers SET state = ?, drain_until = NULL WHERE server_id = ? AND slot = ?",
		peerActive, serverID, fromSlot); err != nil {
		return err
	}
	for _, e := range r.store.entrypoints(serverID) {
		if e.Slot != toSlot || (e.State != entrypointPublished && e.State != entrypointDraining) {
			continue
		}
		if err := r.store.setEntrypointState(e.ID, entrypointRetired); err != nil {
			warnf("rotation: откат: точку входа #%d не вывести: %v", e.ID, err)
		}
	}
	r.store.reconcile(int(serverID))
	return nil
}

// rotationPickEntrypoint — опубликованная точка входа канала, первая по id (порядок
// входа в entrypoints стабилен). nil — публиковать нечего.
func rotationPickEntrypoint(eps []*entrypointRow, slot string) *entrypointRow {
	for _, e := range eps {
		if e.Slot == slot && e.State == entrypointPublished {
			return e
		}
	}
	return nil
}

// rotationNeeds — входит ли компонент в план.
func rotationNeeds(comps []rotation.Component, want rotation.Component) bool {
	for _, c := range comps {
		if c == want {
			return true
		}
	}
	return false
}

// rotationNeedsKey — план требует нового ключа канала (server_key или identity).
func rotationNeedsKey(comps []rotation.Component) bool {
	return rotationNeeds(comps, rotation.CompServerKey) || rotationNeeds(comps, rotation.CompIdentity)
}

// rotationCtrlHasSlot — знает ли ctrl канал (GET /api/slots).
func rotationCtrlHasSlot(ctrl Ctrl, target string) (bool, error) {
	resp, err := ctrl("GET", "/api/slots", nil)
	if err != nil {
		return false, err
	}
	if !ok2xx(resp.Status) {
		return false, fmt.Errorf("GET /api/slots: %d", resp.Status)
	}
	for _, v := range arr(field(resp.Data, "slots")) {
		if o, ok := v.(jsjson.Object); ok {
			if name, _ := o.Get2("name").(string); name == target {
				return true, nil
			}
		}
	}
	return false, nil
}

// createReserveSlot — PUT /api/slots/<target>: ctrl создаёт ключ, свободный порт и
// подсеть, панель добавляет имя в профиль. Повторный вызов идемпотентен.
func (s *Sub) createReserveSlot(ctx context.Context, ctrl Ctrl, serverID int64, target string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	resp, err := ctrl("PUT", "/api/slots/"+url.PathEscape(target), jsjson.Object{
		{Key: "kind", Val: "sen"}, {Key: "listen_port", Val: float64(0)},
	})
	if err != nil {
		return transient(err)
	}
	switch {
	case ok2xx(resp.Status):
	case gone(resp.Status):
		return transient(fmt.Errorf("PUT /api/slots/%s: %d", target, resp.Status))
	default:
		return permanent("создать канал %s: %d %s", target, resp.Status, ctrlErrorText(resp))
	}
	if err := s.addProfileSlot(serverID, target); err != nil {
		return err
	}
	return nil
}

// rotationRetireChannel — уборка старого канала перед новым циклом структурной
// ротации. Снимает только draining-пиры с истёкшим drain_until: до срока офлайн-
// устройство ещё может вернуться на старый канал, и такой пир трогать нельзя.
// cleaned=false — на канале уже стоят active-пиры: это подготовленный резерв
// (повторный PrepareReserve), его не трогаем. Незавершённый дренаж — понятная
// окончательная ошибка (Start отдаст 409), а не тихий пропуск server_key.
func (s *Sub) rotationRetireChannel(ctx context.Context, ctrl Ctrl, serverID int64, target string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	type targetPeer struct {
		pub   string
		state string
		drain sql.NullInt64
	}
	rows, err := s.a.db.Query("SELECT peer_pub, state, drain_until FROM device_peers WHERE server_id = ? AND slot = ?",
		serverID, target)
	if err != nil {
		return false, err
	}
	var list []targetPeer
	for rows.Next() {
		var p targetPeer
		var pub sql.NullString
		if err := rows.Scan(&pub, &p.state, &p.drain); err != nil {
			rows.Close()
			return false, err
		}
		p.pub = pub.String
		list = append(list, p)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return false, err
	}
	rows.Close()
	if len(list) == 0 {
		return false, nil
	}

	// Сначала проверяем весь канал целиком: ни одного удаления до этой проверки,
	// иначе незавершённый дренаж остался бы без части пиров.
	nowUnix := now()
	draining := 0
	for _, p := range list {
		switch p.state {
		case peerActive:
			// Active-пиры на target — это уже подготовленный резерв (повторный
			// PrepareReserve), а не старый канал. Его не удаляем и не ротируем.
			return false, nil
		case peerDraining:
			draining++
			if !p.drain.Valid {
				return false, permanent("канал %s: у draining-пира не известен срок дренажа — не удаляем", target)
			}
			if p.drain.Int64 > nowUnix {
				return false, permanent("канал %s: пиры дрейнятся до %s — новый цикл начнётся после этого срока",
					target, time.Unix(p.drain.Int64, 0).Format(time.RFC3339))
			}
		default:
			return false, permanent("канал %s: пир в состоянии %q — уборка невозможна", target, p.state)
		}
	}
	if draining == 0 {
		return false, nil
	}

	seen := map[string]bool{}
	for _, p := range list {
		if p.pub == "" || seen[p.pub] {
			continue
		}
		seen[p.pub] = true
		resp, err := ctrl("DELETE", "/api/peers/"+pubParam(p.pub)+"?slot="+url.QueryEscape(target), nil)
		if err != nil {
			return false, transient(err)
		}
		if !ok2xx(resp.Status) && resp.Status != 404 {
			return false, permanent("убрать пир %s канала %s: %d", p.pub, target, resp.Status)
		}
	}
	if _, err := s.a.db.Exec("DELETE FROM device_peers WHERE server_id = ? AND slot = ?", serverID, target); err != nil {
		return false, err
	}
	// Если на ctrl остались пиры, которых панель не знает, rotate-key всё равно
	// упрётся в 409; лучше сказать об этом сразу и не трогать канал.
	left, err := rotationPeerList(ctrl, target)
	if err != nil {
		return false, transient(err)
	}
	if len(left) > 0 {
		return false, permanent("канал %s: на сервере осталось %d пиров, которых нет в панели — уборка неполная", target, len(left))
	}
	// down: 404 — канала уже нет, 409 — нечего опускать. Для rotate-key нужен down.
	resp, err := ctrl("POST", "/api/slots/"+url.PathEscape(target)+"/down", nil)
	if err != nil {
		return false, transient(err)
	}
	if !ok2xx(resp.Status) && resp.Status != 404 && resp.Status != 409 {
		return false, permanent("опустить канал %s: %d %s", target, resp.Status, ctrlErrorText(resp))
	}
	return true, nil
}

// rotationSlotDown/Up — управление интерфейсом резерва. down идемпотентен.
func rotationSlotDown(ctx context.Context, ctrl Ctrl, target string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	resp, err := ctrl("POST", "/api/slots/"+url.PathEscape(target)+"/down", nil)
	if err != nil {
		return transient(err)
	}
	if !ok2xx(resp.Status) {
		return permanent("опустить канал %s: %d %s", target, resp.Status, ctrlErrorText(resp))
	}
	return nil
}

func rotationSlotUp(ctx context.Context, ctrl Ctrl, target string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	resp, err := ctrl("POST", "/api/slots/"+url.PathEscape(target)+"/up", nil)
	if err != nil {
		return transient(err)
	}
	if !ok2xx(resp.Status) {
		return transient(fmt.Errorf("поднять канал %s: %d %s", target, resp.Status, ctrlErrorText(resp)))
	}
	return nil
}

// rotationRotateKey — новый приватный ключ SEN-канала; ctrl разрешает только на
// опущенном канале без пиров, иначе — понятная окончательная ошибка.
func rotationRotateKey(ctx context.Context, ctrl Ctrl, target string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	resp, err := ctrl("POST", "/api/slots/"+url.PathEscape(target)+"/rotate-key", nil)
	if err != nil {
		return transient(err)
	}
	switch {
	case ok2xx(resp.Status):
		return nil
	case gone(resp.Status):
		return transient(fmt.Errorf("rotate-key %s: %d", target, resp.Status))
	case resp.Status == 409:
		return permanent("канал %s: ключ не сменить: %s", target, ctrlErrorText(resp))
	default:
		return permanent("rotate-key %s: %d", target, resp.Status)
	}
}

// rotationUpdateSlot — PUT /api/slots/<target> с новым портом или подсетью.
func rotationUpdateSlot(ctx context.Context, ctrl Ctrl, target string, body jsjson.Object) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	resp, err := ctrl("PUT", "/api/slots/"+url.PathEscape(target), body)
	if err != nil {
		return transient(err)
	}
	switch {
	case ok2xx(resp.Status):
		return nil
	case gone(resp.Status):
		return transient(fmt.Errorf("PUT /api/slots/%s: %d", target, resp.Status))
	case resp.Status == 409:
		return permanent("канал %s: %s", target, ctrlErrorText(resp))
	default:
		return permanent("PUT /api/slots/%s: %d", target, resp.Status)
	}
}

// rotationNextFreeSubnet — следующий свободный «10.N» по подсетям профиля и его slots[].
func rotationNextFreeSubnet(prof jsjson.Object) string {
	used := map[string]bool{}
	if sub, _ := prof.Get2("subnet").(string); sub != "" {
		used[sub] = true
	}
	for _, item := range arr(prof.Get2("slots")) {
		obj, ok := item.(jsjson.Object)
		if !ok {
			continue
		}
		if sub, _ := obj.Get2("subnet").(string); sub != "" {
			used[sub] = true
		}
	}
	for n := 10; n <= 254; n++ {
		cand := fmt.Sprintf("10.%d", n)
		if !used[cand] {
			return cand
		}
	}
	return ""
}

// ctrlErrorText — текст ошибки ctrl для понятного отказа; ошибки нет — пусто.
func ctrlErrorText(resp *CtrlResp) string {
	if resp == nil {
		return ""
	}
	if msg, _ := field(resp.Data, "error").(string); msg != "" {
		return msg
	}
	return ""
}

// rotationActiveDeviceIDs — устройства активного канала сервера без разбивки на
// когорты: резерв готовится для всех. Фильтр тот же, что у rotationDevices.
func (s *Sub) rotationActiveDeviceIDs(serverID int64) ([]int64, error) {
	rows, err := s.a.db.Query(`SELECT d.id FROM devices d
        JOIN master_keys m ON m.id = d.master_id
        JOIN device_peers l ON l.device_id = d.id AND l.server_id = ?
        WHERE m.blocked_reason IS NULL AND m.revoked_at IS NULL
          AND l.peer_pub IS NOT NULL AND l.state = ?
          AND l.slot = COALESCE((SELECT ss.active_slot FROM server_state ss WHERE ss.server_id = ?), 'awg1')
        ORDER BY d.id`, serverID, peerActive, serverID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// ConfirmPSK — у устройства на активном канале есть handshake позже applied_at.
func (r *RotationApplier) ConfirmPSK(ctx context.Context, serverID int64, slot string, device RotationDevice) (bool, error) {
	dev := r.store.deviceByID(r.store.a.db, device.ID)
	if dev == nil {
		return false, fmt.Errorf("%w: устройство %d не найдено", errRotationPermanent, device.ID)
	}
	return r.handshakeAfter(ctx, serverID, slot, dev.PubKey, device.AppliedAt)
}

// ConfirmDeviceKey — клиент прислал новый ключ (rekey_requested снят) и этот ключ дал
// handshake позже applied_at на активном канале. Без нового ключа подтверждения нет:
// старый handshake не считается.
func (r *RotationApplier) ConfirmDeviceKey(ctx context.Context, serverID int64, slot string, device RotationDevice) (bool, error) {
	dev := r.store.deviceByID(r.store.a.db, device.ID)
	if dev == nil {
		return false, fmt.Errorf("%w: устройство %d не найдено", errRotationPermanent, device.ID)
	}
	if dev.RekeyRequested != 0 {
		return false, nil // новый ключ ещё не пришёл
	}
	return r.handshakeAfter(ctx, serverID, slot, dev.PubKey, device.AppliedAt)
}

// handshakeAfter — сравнение lastHandshake пира с applied_at (unix-секунды, запас +1 с).
// Сетевые ошибки — временные: подтверждение повторится следующим проходом, запуск из-за
// молчащего сервера не падает.
func (r *RotationApplier) handshakeAfter(ctx context.Context, serverID int64, slot, pub string, since time.Time) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	slot, err := r.activeSlot(slot)
	if err != nil {
		return false, permanent("%v", err)
	}
	peers, err := rotationPeerList(r.store.ctrl(int(serverID)), slot)
	if err != nil {
		return false, transient(err)
	}
	peer := rotationFindPeer(peers, pub)
	if peer == nil {
		return false, nil
	}
	hs := int64(jsToNumberAny(field(peer, "lastHandshake")))
	if hs == 0 {
		hs = int64(jsToNumberAny(field(peer, "last_handshake")))
	}
	if since.IsZero() {
		return hs > 0, nil
	}
	return hs >= since.Unix()+1, nil
}

// rotationPeerList — пиры канала из GET /api/peers?slot=.
func rotationPeerList(ctrl Ctrl, slot string) ([]jsjson.Object, error) {
	resp, err := ctrl("GET", "/api/peers?slot="+url.QueryEscape(slot), nil)
	if err != nil {
		return nil, err
	}
	if !ok2xx(resp.Status) {
		if msg := ctrlErrorText(resp); msg != "" {
			return nil, fmt.Errorf("GET /api/peers?slot=%s: %d %s", slot, resp.Status, msg)
		}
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

func rotationFindPeer(peers []jsjson.Object, pub string) jsjson.Object {
	for _, p := range peers {
		if v, _ := p.Get2("pub_key").(string); v == pub {
			return p
		}
	}
	return nil
}

// placeholders — "?, ?, ?" для IN (...).
func placeholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.TrimSuffix(strings.Repeat("?, ", n), ", ")
}

// rotationNotes — честные оговорки запуска: i1 затрагивает весь канал, и по устройствам
// его не подтвердить; PSK необратим.
func rotationNotes(run *RotationRun) []string {
	var out []string
	for _, c := range run.Components {
		switch c {
		case rotation.CompI1:
			out = append(out, "i1 — операция канала: смена маскировки затронула всех клиентов "+run.Slot)
		case rotation.CompEndpoint:
			out = append(out, "endpoint — операция когорты: адрес берётся из опубликованной точки входа канала, остальные устройства не меняются")
		case rotation.CompRelay:
			out = append(out, "relay — опубликованная точка входа SEN-канала переключена на другой релей, старый оставлен draining на 24 ч; на новую точку переведены все активные устройства канала")
		case rotation.CompPSK:
			out = append(out, "psk необратим: старый ключ не сохраняется, офлайн-клиент получит новый из подписки при следующем контакте")
		}
	}
	if run.TargetSlot != "" {
		out = append(out, "структурная ротация: активный канал переключён на "+run.TargetSlot+", старые пиры "+run.Slot+" дрейнятся 24 ч")
	}
	return out
}
