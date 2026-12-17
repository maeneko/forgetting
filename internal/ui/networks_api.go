package ui

// Read-only API вкладки «Сети» (P2b): список серверов, детали сервера и канала. Ничего не
// пишет и не ходит в awg-ctrl: источники — последний известный профиль сервера
// (server_profiles), активный канал (server_state), точки входа (entrypoints), переносы
// устройств (device_moves) и пиры каналов (device_peers). Поэтому сервер без связи отвечает
// 200 с online:false и тем, что панель помнит, а не 503: вкладка «Сети» должна показывать
// сохранённое состояние и тогда, когда нода недоступна.
//
// Наружу уходят только настройки канала и публичные ключи. Приватные ключи, PSK, пути к
// ключевым файлам и auth_pub не отдаются никогда: JSON собирается из белого списка полей,
// а не копированием профиля целиком.

import (
	"database/sql"

	"github.com/maeneko/forgetting/internal/jsjson"
)

// netSlot — канал сервера в том виде, в каком он нужен API. Пустые kind/state/listen_port/
// subnet означают «профиль этого не сообщил»: нули и пустые строки здесь честнее выдуманных
// значений.
type netSlot struct {
	Name       string
	Kind       string
	State      string
	ListenPort int64
	Subnet     string
	Endpoint   string
	ServerPub  string
	Gen        string
	DNS        any
	Keepalive  any
	MTU        any
}

// profileSlotsOf — каналы из сохранённого профиля. Профиль 0.5 без slots[] знал только awg1:
// других интерфейсов у сервера тогда быть не могло, поэтому отдаём один awg1 (kind=vpn,
// state=active) без порта и подсети. slots[] из awg-ctrl — объекты настроек, а служебное
// поле server_profiles (withSlots) хранит только имена — обе формы допустимы.
func profileSlotsOf(prof jsjson.Object) []*netSlot {
	if prof == nil {
		return nil
	}
	var out []*netSlot
	seen := map[string]bool{}
	for _, item := range arr(prof.Get2("slots")) {
		var s *netSlot
		switch v := item.(type) {
		case string:
			if v == "" || seen[v] {
				continue
			}
			s = &netSlot{Name: v}
		case jsjson.Object:
			name, _ := v.Get2("name").(string)
			if name == "" || seen[name] {
				continue
			}
			s = &netSlot{Name: name}
			if x, ok := v.Get2("kind").(string); ok {
				s.Kind = x
			}
			if x, ok := v.Get2("state").(string); ok && x != "" {
				s.State = x
			} else if up, ok := v.Get2("up").(bool); ok {
				if up {
					s.State = "up"
				} else {
					s.State = "down"
				}
			}
			if f, ok := v.Get2("listen_port").(float64); ok && f >= 0 {
				s.ListenPort = int64(f)
			}
			if x, ok := v.Get2("subnet").(string); ok {
				s.Subnet = x
			}
			if x, ok := v.Get2("endpoint").(string); ok {
				s.Endpoint = x
			}
			if x, ok := v.Get2("server_pub").(string); ok {
				s.ServerPub = x
			}
			if x, ok := v.Get2("gen").(string); ok {
				s.Gen = x
			}
			s.DNS = v.Get2("dns")
			s.Keepalive = v.Get2("keepalive")
			s.MTU = v.Get2("mtu")
		default:
			continue
		}
		seen[s.Name] = true
		out = append(out, s)
	}
	if len(out) == 0 {
		return []*netSlot{{Name: slotDefault, Kind: "vpn", State: "active"}}
	}
	return out
}

// netSlotSummary — строка slots[] списка серверов.
func netSlotSummary(s *netSlot, published bool) jsjson.Object {
	return jsjson.Object{
		{Key: "name", Val: s.Name}, {Key: "kind", Val: s.Kind}, {Key: "state", Val: s.State},
		{Key: "listen_port", Val: s.ListenPort}, {Key: "subnet", Val: s.Subnet},
		{Key: "published", Val: published},
	}
}

// netSlotDetail — настройки канала для деталей сервера и канала. Публичный ключ канала и
// endpoint клиента секретами не являются; всё остальное из профиля сюда не копируется.
func netSlotDetail(s *netSlot, published bool) jsjson.Object {
	return jsjson.Object{
		{Key: "name", Val: s.Name}, {Key: "kind", Val: s.Kind}, {Key: "state", Val: s.State},
		{Key: "listen_port", Val: s.ListenPort}, {Key: "subnet", Val: s.Subnet},
		{Key: "endpoint", Val: s.Endpoint}, {Key: "server_pub", Val: s.ServerPub},
		{Key: "gen", Val: s.Gen}, {Key: "dns", Val: s.DNS}, {Key: "keepalive", Val: s.Keepalive},
		{Key: "mtu", Val: s.MTU}, {Key: "published", Val: published},
	}
}

// netEntrypointJSON — точка входа: адрес и её состояние. Секретов в таблице нет.
func netEntrypointJSON(e *entrypointRow) jsjson.Object {
	return jsjson.Object{
		{Key: "id", Val: e.ID}, {Key: "server_id", Val: e.ServerID}, {Key: "slot", Val: e.Slot}, {Key: "kind", Val: e.Kind},
		{Key: "host", Val: e.Host}, {Key: "port", Val: e.Port}, {Key: "relay_id", Val: nullInt(e.RelayID)},
		{Key: "label", Val: e.Label}, {Key: "provider", Val: e.Provider},
		{Key: "state", Val: e.State}, {Key: "published_at", Val: nullInt(e.PublishedAt)},
		{Key: "drain_until", Val: nullInt(e.DrainUntil)}, {Key: "last_ok_at", Val: nullInt(e.LastOKAt)},
		{Key: "last_handshake_at", Val: nullInt(e.LastHandshakeAt)}, {Key: "note", Val: nullStr(e.Note)},
	}
}

// netMoveJSON — перенос устройства между каналами: только ход, без служебных полей.
func netMoveJSON(m *deviceMoveRow) jsjson.Object {
	return jsjson.Object{
		{Key: "id", Val: m.ID}, {Key: "device_id", Val: m.DeviceID},
		{Key: "from_slot", Val: nullStr(m.FromSlot)}, {Key: "to_slot", Val: m.ToSlot},
		{Key: "state", Val: m.State}, {Key: "updated_at", Val: m.UpdatedAt},
	}
}

// netProfile — последний сохранённый профиль сервера; nil — профиля нет (сервер ещё ни разу
// не отвечал). Читается как есть: панель ничего не досчитывает.
func (a *App) netProfile(id int) jsjson.Object {
	if a.sub == nil {
		return nil
	}
	return a.sub.storedProfile(id)
}

// netOnline — есть ли связь с сервером прямо сейчас. Нет связи — не ошибка запроса: данные
// вкладки остаются доступны из БД.
func (a *App) netOnline(id int) bool {
	return a.nodes != nil && a.nodes.Exists(id) && a.nodes.IsOnline(id)
}

// netServerName — имя сервера: из профиля, затем из реестра нод. Пустое — панели оно
// неизвестно.
func (a *App) netServerName(id int, prof jsjson.Object) string {
	if prof != nil {
		if s, ok := prof.Get2("name").(string); ok && s != "" {
			return s
		}
	}
	if a.nodes != nil {
		if r := a.nodes.row(int64(id)); r != nil {
			return r.Name
		}
	}
	return ""
}

// netLastSeen — последнее подключение ноды; null — неизвестно (локальный сервер, нода ещё
// не подключалась).
func (a *App) netLastSeen(id int) any {
	if a.nodes == nil {
		return nil
	}
	if r := a.nodes.row(int64(id)); r != nil && r.LastSeen.Valid {
		return r.LastSeen.Int64
	}
	return nil
}

// netPublished — на каких каналах сервера есть опубликованная точка входа.
func (a *App) netPublished(id int) map[string]bool {
	out := map[string]bool{}
	if a.sub == nil {
		return out
	}
	for _, e := range a.sub.entrypoints(int64(id)) {
		if e.State == entrypointPublished {
			out[e.Slot] = true
		}
	}
	return out
}

// netPeerCounts — пиры канала по состояниям. active и draining считаются отдельно: пир,
// который ещё доигрывает (draining), не должен выглядеть рабочим.
func (a *App) netPeerCounts(id int) map[string][2]int {
	out := map[string][2]int{}
	rows, err := a.db.Query("SELECT slot, state, COUNT(*) FROM device_peers WHERE server_id = ? GROUP BY slot, state", id)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var slot, state string
		var n int
		if rows.Scan(&slot, &state, &n) != nil {
			continue
		}
		c := out[slot]
		switch state {
		case peerActive:
			c[0] = n
		case peerDraining:
			c[1] = n
		}
		out[slot] = c
	}
	return out
}

// netPendingMoves — незавершённые переносы сервера: запланированные и уже идущие. Счёт
// отдельным запросом, чтобы список не зависел от предела выборки deviceMoves.
func (a *App) netPendingMoves(id int) int {
	var n int
	a.db.QueryRow("SELECT COUNT(*) FROM device_moves WHERE server_id = ? AND state IN (?, ?)",
		id, movePending, moveRunning).Scan(&n)
	return n
}

// networkServerJSON — строка списка серверов. Без профиля: slots [] и active_slot "" —
// сервер известен реестру, но панель ещё не знает о нём ничего.
func (a *App) networkServerJSON(id int) jsjson.Object {
	prof := a.netProfile(id)
	active := ""
	var slots []*netSlot
	if prof != nil {
		if a.sub != nil {
			active = a.sub.activeSlot(int64(id))
		}
		slots = profileSlotsOf(prof)
	}
	published := a.netPublished(id)
	list := []any{}
	for _, s := range slots {
		list = append(list, netSlotSummary(s, published[s.Name]))
	}
	count := 0
	if a.sub != nil {
		count = len(a.sub.entrypoints(int64(id)))
	}
	return jsjson.Object{
		{Key: "server_id", Val: id}, {Key: "name", Val: a.netServerName(id, prof)},
		{Key: "online", Val: a.netOnline(id)}, {Key: "active_slot", Val: active},
		{Key: "slots", Val: list}, {Key: "entrypoints_count", Val: count},
		{Key: "pending_moves", Val: a.netPendingMoves(id)}, {Key: "last_seen", Val: a.netLastSeen(id)},
	}
}

// networkServer — сервер из пути: 400 — id не целое, 404 — такого сервера нет в реестре.
func (a *App) networkServer(c *Ctx) (int, bool) {
	id, ok := paramID(c.Params["server"])
	if !ok || id < 0 {
		c.Error(400, "Неверный id сервера")
		return 0, false
	}
	if a.nodes == nil || !a.nodes.Exists(int(id)) {
		c.Error(404, "Сервер не найден")
		return 0, false
	}
	return int(id), true
}

// networksList — GET /ui/networks[?server=<id>]. Без параметра — весь реестр серверов
// (релеи не серверы), с ним — один сервер: панели так проще обновлять вкладку.
func (a *App) networksList(c *Ctx) bool {
	ids := []int{}
	if a.nodes != nil {
		ids = a.nodes.IDs()
	}
	if raw := c.R.URL.Query().Get("server"); raw != "" {
		id, ok := paramID(raw)
		if !ok || id < 0 {
			return c.Error(400, "Неверный id сервера")
		}
		if a.nodes == nil || !a.nodes.Exists(int(id)) {
			return c.Error(404, "Сервер не найден")
		}
		ids = []int{int(id)}
	}
	out := []any{}
	for _, id := range ids {
		out = append(out, a.networkServerJSON(id))
	}
	return c.JSON(200, jsjson.Object{{Key: "servers", Val: out}})
}

// networksDetail — GET /ui/networks/:server: каналы с числом пиров, точки входа сервера,
// переносы устройств и возможности установки. 404 — сервера нет; отсутствие профиля —
// не ошибка: slots [] и active_slot "".
func (a *App) networksDetail(c *Ctx) bool {
	id, ok := a.networkServer(c)
	if !ok {
		return false
	}
	prof := a.netProfile(id)
	active := ""
	if prof != nil && a.sub != nil {
		active = a.sub.activeSlot(int64(id))
	}
	counts := a.netPeerCounts(id)
	published := a.netPublished(id)
	slots := []any{}
	for _, s := range profileSlotsOf(prof) {
		cnt := counts[s.Name]
		o := netSlotDetail(s, published[s.Name])
		o = append(o, jsjson.KV{Key: "peers", Val: jsjson.Object{
			{Key: "active", Val: cnt[0]}, {Key: "draining", Val: cnt[1]},
		}})
		slots = append(slots, o)
	}
	eps := []any{}
	moves := []any{}
	if a.sub != nil {
		for _, e := range a.sub.entrypoints(int64(id)) {
			eps = append(eps, netEntrypointJSON(e))
		}
		for _, m := range a.sub.deviceMoves(deviceMoveFilter{ServerID: int64(id)}) {
			moves = append(moves, netMoveJSON(m))
		}
	}
	return c.JSON(200, jsjson.Object{
		{Key: "server_id", Val: id}, {Key: "name", Val: a.netServerName(id, prof)},
		{Key: "online", Val: a.netOnline(id)}, {Key: "active_slot", Val: active},
		{Key: "last_seen", Val: a.netLastSeen(id)}, {Key: "slots", Val: slots},
		{Key: "entrypoints", Val: eps}, {Key: "moves", Val: moves},
		{Key: "capabilities", Val: jsjson.Object{{Key: "multi_network", Val: multiNetworkEnabled()}}},
	})
}

// networksSlot — GET /ui/networks/:server/slots/:slot: настройки канала, его пиры и его
// точки входа. 404 — канала нет в профиле. PSK и приватных ключей здесь нет, хотя
// device_peers их хранит.
func (a *App) networksSlot(c *Ctx) bool {
	id, ok := a.networkServer(c)
	if !ok {
		return false
	}
	name := c.Params["slot"]
	if !reSlot.MatchString(name) {
		return c.Error(400, "Неверное имя канала")
	}
	prof := a.netProfile(id)
	var slot *netSlot
	for _, s := range profileSlotsOf(prof) {
		if s.Name == name {
			slot = s
			break
		}
	}
	if slot == nil {
		return c.Error(404, "Канал не найден")
	}
	// Пиры выбранного канала и все сети каждого устройства на этом сервере (для подсказки
	// при наведении): при ротации у одного device_id может быть пир в нескольких каналах.
	type slotPeer struct {
		deviceID   int64
		ip         sql.NullString
		peerPub    sql.NullString
		state      string
		drainUntil sql.NullInt64
	}
	byDevice := map[int64][]any{}
	list := []slotPeer{}
	rows, err := a.db.Query("SELECT device_id, slot, ip, peer_pub, state, drain_until FROM device_peers WHERE server_id = ? ORDER BY device_id, slot", id)
	if err != nil {
		return c.Error(500, "Internal server error")
	}
	for rows.Next() {
		var deviceID int64
		var slotName string
		var ip, peerPub sql.NullString
		var state string
		var drainUntil sql.NullInt64
		if rows.Scan(&deviceID, &slotName, &ip, &peerPub, &state, &drainUntil) != nil {
			continue
		}
		byDevice[deviceID] = append(byDevice[deviceID], jsjson.Object{
			{Key: "slot", Val: slotName}, {Key: "ip", Val: nullStr(ip)},
			{Key: "state", Val: state}, {Key: "drain_until", Val: nullInt(drainUntil)},
		})
		if slotName == name {
			list = append(list, slotPeer{deviceID, ip, peerPub, state, drainUntil})
		}
	}
	rows.Close()
	peers := []any{}
	for _, p := range list {
		nets := byDevice[p.deviceID]
		if nets == nil {
			nets = []any{}
		}
		peers = append(peers, jsjson.Object{
			{Key: "device_id", Val: p.deviceID}, {Key: "ip", Val: nullStr(p.ip)},
			{Key: "peer_pub", Val: nullStr(p.peerPub)}, {Key: "state", Val: p.state},
			{Key: "drain_until", Val: nullInt(p.drainUntil)}, {Key: "networks", Val: nets},
		})
	}
	eps := []any{}
	if a.sub != nil {
		for _, e := range a.sub.entrypoints(int64(id)) {
			if e.Slot == name {
				eps = append(eps, netEntrypointJSON(e))
			}
		}
	}
	return c.JSON(200, jsjson.Object{
		{Key: "server_id", Val: id}, {Key: "slot", Val: netSlotDetail(slot, a.netPublished(id)[name])},
		{Key: "peers", Val: peers}, {Key: "entrypoints", Val: eps},
	})
}
