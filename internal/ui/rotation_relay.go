package ui

// Ротация релея: переключение опубликованной точки входа SEN-канала на другой
// подходящий релей. Компонент действует на весь канал сервера (не на когорту):
// все активные пиры канала переводятся на новую точку входа, старый релей
// остаётся draining на 24 часа. На awg1 (vpn://) relay не поддерживается и
// никогда не трогает vpn:// ключи и CLIENT_ENDPOINT.
//
// Кандидат — online-релей без ошибки маршрутов, с public_host и либо собственной
// vpn-привязкой к этому серверу и каналу, либо наследованием ровно одной привязки
// текущей опубликованной точки-релея (порт старого слушателя переносится, если
// занят — берётся следующий свободный). Остальные привязки старого релея не
// переносятся и остаются у него до истечения дренажа.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// relayDrainSeconds — сколько старый релей остаётся draining после переключения.
const relayDrainSeconds int64 = 24 * 60 * 60

// relayBindsLimit — максимум пересылок у релея (как parseBinds).
const relayBindsLimit = 8

// errRotationRelayChanged — привязки/точка входа изменились между планированием и
// транзакцией: переключение откладывается (transient).
var errRotationRelayChanged = errors.New("relay: привязки изменились во время переключения")

// relayNoCandidateErr — понятная окончательная ошибка, когда переключаться не на что.
func relayNoCandidateErr(serverID int64, slot string) error {
	return permanent("relay: нет другого доступного релея для сервера #%d (канал %s)", serverID, slot)
}

// rotationRelayCandidate — релей, на который можно переключить точку входа.
type rotationRelayCandidate struct {
	RelayID   int64
	Name      string
	Host      string
	Port      int
	Inherited bool
	Bind      relayBind
	Label     string
	Provider  string

	// Снимок состояния на момент планирования — для перепроверки в транзакции.
	targetBinds []relayBind
	sourceEP    *entrypointRow
	sourceBinds []relayBind
}

// rotationPublishedEntrypoint — текущая опубликованная точка входа канала, первая по id.
func rotationPublishedEntrypoint(s *Sub, serverID int64, slot string) *entrypointRow {
	for _, e := range s.entrypoints(serverID) {
		if e.Slot == slot && e.State == entrypointPublished {
			return e
		}
	}
	return nil
}

// relayBindSlot — канал привязки с нормализацией пустого значения в awg1.
func relayBindSlot(b relayBind) string {
	if b.Slot == "" {
		return slotDefault
	}
	return b.Slot
}

// ownRelayBind — собственная подходящая vpn-привязка релея к серверу и каналу.
func ownRelayBind(binds []relayBind, serverID int64, slot string) (relayBind, bool) {
	for _, b := range binds {
		if b.Kind != "vpn" || !b.ServerID.Valid || b.ServerID.Int64 != serverID {
			continue
		}
		if relayBindSlot(b) != slot || b.Listen < 1 || b.Listen > 65535 {
			continue
		}
		return b, true
	}
	return relayBind{}, false
}

// sourceMatchingBind — привязка релея источника, соответствующая его точке входа.
func sourceMatchingBind(source *entrypointRow, binds []relayBind) (relayBind, bool) {
	if source == nil || source.Kind != "relay" || !source.RelayID.Valid {
		return relayBind{}, false
	}
	for _, b := range binds {
		if bindMatchesEntrypoint(b, source) && b.Listen >= 1 && b.Listen <= 65535 {
			return b, true
		}
	}
	return relayBind{}, false
}

// rotationRelayCandidates — подходящие релеи сервера для SEN-канала, кроме текущего
// опубликованного. Порядок — по id, начиная со следующего после текущего релея (по
// кругу): при двух релеях ротация просто переключает их туда-обратно.
//
// Собственная vpn-привязка кандидата важнее наследования. Если её нет, а текущая
// опубликованная точка канала — релей с vpn-привязкой к этому серверу и каналу,
// кандидат наследует именно эту одну привязку (target_host/target_port и listen
// старого; занятый порт заменяется следующим свободным вверх). Остальные привязки
// источника не переносятся. Лимит 8 привязок и проверка петель/self-loop отсеивают
// неподходящих.
func rotationRelayCandidates(s *Sub, serverID int64, slot string, targets []int64) []rotationRelayCandidate {
	if s == nil || s.a == nil || s.a.nodes == nil {
		return nil
	}
	slot, err := normSlot(slot)
	if err != nil {
		return nil
	}
	n := s.a.nodes
	allowed := map[int64]bool{}
	for _, id := range targets {
		allowed[id] = true
	}
	source := rotationPublishedEntrypoint(s, serverID, slot)
	var current int64
	var sourceBinds []relayBind
	var sourceLabel, sourceProvider string
	if source != nil {
		sourceLabel, sourceProvider = source.Label, source.Provider
		if source.Kind == "relay" && source.RelayID.Valid {
			current = source.RelayID.Int64
			sourceBinds = n.bindsOf(current)
		}
	}
	oldBind, canInherit := sourceMatchingBind(source, sourceBinds)

	var all []rotationRelayCandidate
	for _, r := range n.relayRows() {
		if current != 0 && r.ID == current {
			continue
		}
		if !n.IsOnline(int(r.ID)) || n.relayRouteError(r.ID) != "" {
			continue
		}
		if len(allowed) > 0 && !allowed[r.ID] {
			continue
		}
		host := normHost(r.PublicHost.String)
		if host == "" {
			continue
		}
		targetBinds := n.bindsOf(r.ID)
		var cand rotationRelayCandidate
		if own, ok := ownRelayBind(targetBinds, serverID, slot); ok {
			if len(targetBinds) > relayBindsLimit {
				continue
			}
			if err := n.checkRelayRoutes(r.ID, targetBinds, &host); err != nil {
				continue
			}
			cand = rotationRelayCandidate{RelayID: r.ID, Name: r.Name, Host: host, Port: own.Listen, Bind: own}
		} else if canInherit {
			if len(targetBinds)+1 > relayBindsLimit {
				continue
			}
			port, err := n.routeListen(targetBinds, oldBind.Listen, oldBind.Listen)
			if err != nil {
				continue
			}
			nb := oldBind
			nb.Kind = "vpn"
			nb.ServerID = sql.NullInt64{Int64: serverID, Valid: true}
			nb.Slot = slot
			nb.Listen = port
			combined := make([]relayBind, 0, len(targetBinds)+1)
			combined = append(combined, targetBinds...)
			combined = append(combined, nb)
			if err := n.checkRelayRoutes(r.ID, combined, &host); err != nil {
				continue
			}
			cand = rotationRelayCandidate{
				RelayID: r.ID, Name: r.Name, Host: host, Port: port,
				Inherited: true, Bind: nb,
			}
		} else {
			continue
		}
		cand.Label, cand.Provider = sourceLabel, sourceProvider
		cand.targetBinds = targetBinds
		cand.sourceEP = source
		if source != nil && source.Kind == "relay" && source.RelayID.Valid {
			cand.sourceBinds = sourceBinds
		}
		all = append(all, cand)
	}
	if len(all) <= 1 || current == 0 {
		return all
	}
	idx := 0
	for i, c := range all {
		if c.RelayID > current {
			idx = i
			break
		}
	}
	return append(all[idx:], all[:idx]...)
}

// sameBinds — списки привязок совпадают поэлементно (порядок тоже важен: он же idx).
func sameBinds(a, b []relayBind) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !sameBind(a[i], b[i]) {
			return false
		}
	}
	return true
}

// sourceUnchangedQ — текущая опубликованная точка входа и привязки релея-источника
// не изменились с момента планирования.
func sourceUnchangedQ(tx queryer, n *Nodes, serverID int64, slot string, source *entrypointRow, sourceBinds []relayBind) error {
	if source == nil {
		var cnt int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM entrypoints
            WHERE server_id = ? AND slot = ? AND state = ?`, serverID, slot, entrypointPublished).Scan(&cnt); err != nil {
			return err
		}
		if cnt > 0 {
			return errRotationRelayChanged
		}
		return nil
	}
	cur := scanEntrypoint(tx.QueryRow("SELECT "+entrypointCols+" FROM entrypoints WHERE id = ?", source.ID))
	if cur == nil || cur.State != entrypointPublished || cur.Kind != source.Kind ||
		cur.ServerID != source.ServerID || cur.Slot != source.Slot ||
		cur.Host != source.Host || cur.Port != source.Port ||
		cur.RelayID.Valid != source.RelayID.Valid ||
		(cur.RelayID.Valid && cur.RelayID.Int64 != source.RelayID.Int64) {
		return errRotationRelayChanged
	}
	if source.Kind == "relay" && source.RelayID.Valid {
		if !sameBinds(n.bindsOfQ(tx, source.RelayID.Int64), sourceBinds) {
			return errRotationRelayChanged
		}
	}
	return nil
}

// ApplyRelay — переключить опубликованную точку входа SEN-канала на следующий
// подходящий релей (собственная привязка или наследование одной привязки старого
// релея). targets — выбранные в политике целевые релеи (пусто — любой подходящий).
// Все прежние published-точки канала уходят в draining (текущая — с drain_until
// 24 ч), активные пиры канала получают entrypoint_id новой точки. devices не
// используется: смена релея — серверная операция, а не когортная. На awg1 relay
// не поддерживается; ctrl/vpn:// не вызывается.
func (r *RotationApplier) ApplyRelay(ctx context.Context, serverID int64, slot string, devices []int64, targets []int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	r.store.sweepRelayDrains(r.now())
	slot, err := r.activeSlot(slot)
	if err != nil {
		return permanent("%v", err)
	}
	if slot == slotDefault {
		return permanent("relay не поддерживается на awg1: переключение релея доступно только на SEN-каналах (sen0/sen1)")
	}
	if slot != r.store.activeSlot(serverID) {
		return permanent("канал %s не активен у сервера %d", slot, serverID)
	}
	cands := rotationRelayCandidates(r.store, serverID, slot, targets)
	if len(cands) == 0 {
		return relayNoCandidateErr(serverID, slot)
	}
	c := cands[0]
	n := r.store.a.nodes
	if n == nil {
		return transient(errors.New("реестр серверов недоступен"))
	}
	plannedBinds := c.targetBinds
	if c.Inherited {
		plannedBinds = make([]relayBind, 0, len(c.targetBinds)+1)
		plannedBinds = append(plannedBinds, c.targetBinds...)
		plannedBinds = append(plannedBinds, c.Bind)
	}
	if err := n.checkRelayRoutes(c.RelayID, plannedBinds, &c.Host); err != nil {
		return permanent("relay: маршруты релея «%s» (#%d) не собраны: %v", c.Name, c.RelayID, err)
	}
	udpNew, tcpNew, _, err := n.relayRoutesForBinds(plannedBinds)
	if err != nil {
		return permanent("relay: маршруты релея «%s» (#%d) не собраны: %v", c.Name, c.RelayID, err)
	}
	// Pre-push до транзакции: сырой пуш не пишет route_error и не меняет БД.
	if !n.IsOnline(int(c.RelayID)) {
		return transient(fmt.Errorf("relay: релей «%s» (#%d) не на связи — переключение отложено", c.Name, c.RelayID))
	}
	if err := n.sendRelay(c.RelayID, udpNew, tcpNew); err != nil {
		return transient(fmt.Errorf("relay: маршруты релея «%s» (#%d) не отправлены: %v", c.Name, c.RelayID, err))
	}
	// Пока пушили маршруты, запуск могли поставить на паузу/прервать: не коммитим
	// переключение и возвращаем цели её прежние маршруты.
	if err := ctx.Err(); err != nil {
		if udpOld, tcpOld, _, rerr := n.relayRoutesForBinds(c.targetBinds); rerr == nil {
			_ = n.sendRelay(c.RelayID, udpOld, tcpOld)
		}
		return err
	}

	nowUnix := r.now().Unix()
	err = r.store.a.tx(func(tx *sql.Tx) error {
		if !sameBinds(n.bindsOfQ(tx, c.RelayID), c.targetBinds) {
			return errRotationRelayChanged
		}
		if err := sourceUnchangedQ(tx, n, serverID, slot, c.sourceEP, c.sourceBinds); err != nil {
			return err
		}
		if c.Inherited {
			if err := n.setBindsQ(tx, c.RelayID, plannedBinds); err != nil {
				return err
			}
		}
		cur := scanEntrypoint(tx.QueryRow("SELECT "+entrypointCols+` FROM entrypoints
            WHERE server_id = ? AND slot = ? AND kind = 'relay' AND relay_id = ? ORDER BY id LIMIT 1`,
			serverID, slot, c.RelayID))
		rows, err := tx.Query("SELECT "+entrypointCols+` FROM entrypoints
            WHERE server_id = ? AND slot = ? AND state = ? ORDER BY id`, serverID, slot, entrypointPublished)
		if err != nil {
			return err
		}
		var others []*entrypointRow
		for rows.Next() {
			if e := scanEntrypoint(rows); e != nil && (cur == nil || e.ID != cur.ID) {
				others = append(others, e)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		for _, e := range others {
			drain := sql.NullInt64{}
			if c.sourceEP != nil && e.ID == c.sourceEP.ID {
				drain = sql.NullInt64{Int64: nowUnix + relayDrainSeconds, Valid: true}
			}
			if _, err := tx.Exec("UPDATE entrypoints SET state = ?, drain_until = ? WHERE id = ?",
				entrypointDraining, drain, e.ID); err != nil {
				return err
			}
		}
		wasPublished := cur != nil && cur.State == entrypointPublished
		ep := cur
		if ep == nil {
			ep = &entrypointRow{ServerID: serverID, Slot: slot, Kind: "relay",
				RelayID: sql.NullInt64{Int64: c.RelayID, Valid: true}}
		}
		ep.ServerID = serverID
		ep.Slot = slot
		ep.Kind = "relay"
		ep.RelayID = sql.NullInt64{Int64: c.RelayID, Valid: true}
		ep.Host = c.Host
		ep.Port = int64(c.Port)
		ep.State = entrypointPublished
		if !wasPublished || !ep.PublishedAt.Valid {
			ep.PublishedAt = sql.NullInt64{Int64: nowUnix, Valid: true}
		}
		ep.DrainUntil = sql.NullInt64{}
		if c.Label != "" {
			ep.Label = c.Label
		} else {
			ep.Label = c.Name
		}
		if c.Provider != "" {
			ep.Provider = c.Provider
		}
		if err := r.store.saveEntrypointQ(tx, ep); err != nil {
			return err
		}
		_, err = tx.Exec("UPDATE device_peers SET entrypoint_id = ? WHERE server_id = ? AND slot = ? AND state = ?",
			ep.ID, serverID, slot, peerActive)
		return err
	})
	if err != nil {
		// Транзакция не прошла после pre-push — best-effort возвращаем цели прежние маршруты.
		if udpOld, tcpOld, _, rerr := n.relayRoutesForBinds(c.targetBinds); rerr == nil {
			if serr := n.sendRelay(c.RelayID, udpOld, tcpOld); serr != nil {
				warnf("rotation: релей #%d: вернуть прежние маршруты не удалось: %v", c.RelayID, serr)
			}
		}
		if errors.Is(err, errRotationRelayChanged) {
			return transient(errors.New("relay: привязки релея изменились во время переключения — повторим"))
		}
		return permanent("%v", err)
	}
	logf("rotation: сервер %d канал %s: точка входа переключена на релей «%s» (#%d) %s:%d", serverID, slot, c.Name, c.RelayID, c.Host, c.Port)
	return nil
}

// sweepRelayDrains — убрать истёкшие draining-точки входа: перевести в retired, а
// для точки-релея удалить её vpn-привязку у старого релея (только если на ту же
// привязку не ссылается другая активная published|draining точка) и запушить
// релею оставшиеся маршруты. Ручные draining с drain_until IS NULL не трогаются.
// Блокировки не удерживаются во время пуша; ошибки логируются.
func (s *Sub) sweepRelayDrains(at time.Time) {
	if s == nil || s.a == nil || s.a.db == nil {
		return
	}
	rows, err := s.a.db.Query("SELECT "+entrypointCols+` FROM entrypoints
        WHERE state = ? AND drain_until IS NOT NULL AND drain_until <= ? ORDER BY id`,
		entrypointDraining, at.Unix())
	if err != nil {
		return
	}
	var expired []*entrypointRow
	for rows.Next() {
		if e := scanEntrypoint(rows); e != nil {
			expired = append(expired, e)
		}
	}
	rows.Close()
	if len(expired) == 0 {
		return
	}
	needPush := map[int64]bool{}
	for _, e := range expired {
		var pushID int64
		err := s.a.tx(func(tx *sql.Tx) error {
			pushID = 0
			cur := scanEntrypoint(tx.QueryRow("SELECT "+entrypointCols+" FROM entrypoints WHERE id = ?", e.ID))
			if cur == nil || cur.State != entrypointDraining || !cur.DrainUntil.Valid || cur.DrainUntil.Int64 > at.Unix() {
				return nil
			}
			if err := s.setEntrypointStateQ(tx, cur.ID, entrypointRetired); err != nil {
				return err
			}
			if cur.Kind != "relay" || !cur.RelayID.Valid || s.a.nodes == nil {
				return nil
			}
			n := s.a.nodes
			binds := n.bindsOfQ(tx, cur.RelayID.Int64)
			idx := -1
			for i := range binds {
				if bindMatchesEntrypoint(binds[i], cur) {
					idx = i
					break
				}
			}
			if idx < 0 {
				return nil
			}
			var cnt int
			if err := tx.QueryRow(`SELECT COUNT(*) FROM entrypoints
                WHERE relay_id = ? AND server_id = ? AND slot = ? AND port = ? AND id <> ? AND state IN (?, ?)`,
				cur.RelayID.Int64, cur.ServerID, cur.Slot, int64(binds[idx].Listen), cur.ID,
				entrypointPublished, entrypointDraining).Scan(&cnt); err != nil {
				return err
			}
			if cnt > 0 {
				return nil
			}
			rest := make([]relayBind, 0, len(binds)-1)
			rest = append(rest, binds[:idx]...)
			rest = append(rest, binds[idx+1:]...)
			if err := n.setBindsQ(tx, cur.RelayID.Int64, rest); err != nil {
				return err
			}
			pushID = cur.RelayID.Int64
			return nil
		})
		if err != nil {
			warnf("relays: уборка точки входа #%d: %v", e.ID, err)
			continue
		}
		if pushID != 0 {
			needPush[pushID] = true
		}
	}
	for id := range needPush {
		s.a.nodes.pushRelay(id)
	}
}
