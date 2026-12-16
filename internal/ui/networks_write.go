package ui

// Write API вкладки «Сети»: точки входа канала. Чтение — networks_api.go, слой хранения —
// networks.go. Всё пишется в ui.db и не требует связи с сервером: точка входа — это адрес,
// по которому клиенты/релеи ходят на сервер, и панель ведёт его сама.
//
// Ответ — только netEntrypointJSON: тела entrypoints секретов не содержат, но белый список
// полей держится и здесь, чтобы случайное поле таблицы не ушло наружу.

import (
	"database/sql"
	"fmt"
	"strings"

	"github.com/maeneko/forgetting/internal/jsjson"
)

// netEntrypointKinds — виды точки входа: прямой адрес, через релей и DNAT (порт проброса).
var netEntrypointKinds = []string{"direct", "relay", "dnat"}

// netEntrypointInput — применить тело запроса к строке точки входа. Непереданные поля
// остаются как были (при создании — из базы/умолчаний), состояние тела не меняется: им
// управляют publish/drain/retire. Возвращает текст ошибки и статус (0 — принято).
func (a *App) netEntrypointInput(c *Ctx, e *entrypointRow) (string, int) {
	o := c.Obj()

	if v, ok := o.Get2("slot").(string); ok {
		slot, err := normSlot(v)
		if err != nil {
			return err.Error(), 400
		}
		e.Slot = slot
	}
	if e.Slot == "" {
		e.Slot = slotDefault
	}

	if v, ok := o.Get2("kind").(string); ok {
		e.Kind = strings.TrimSpace(v)
	}
	okKind := false
	for _, k := range netEntrypointKinds {
		if e.Kind == k {
			okKind = true
			break
		}
	}
	if !okKind {
		return "вид точки входа: direct, relay или dnat", 400
	}

	if v, ok := o.Get2("host").(string); ok {
		e.Host = strings.TrimSpace(v)
	}
	e.Host = normHost(e.Host)
	if e.Host == "" {
		return "адрес точки входа не задан", 400
	}
	if !lenOK(e.Host, 1, 255) {
		return "адрес точки входа: до 255 символов", 400
	}

	if v, ok := o.Get("port"); ok {
		f := jsToNumberAny(v)
		if f != float64(int64(f)) || f < 1 || f > 65535 {
			return "порт точки входа: 1–65535", 400
		}
		e.Port = int64(f)
	}
	if e.Port < 1 || e.Port > 65535 {
		return "порт точки входа: 1–65535", 400
	}

	if v, ok := o.Get("relay_id"); ok {
		switch x := v.(type) {
		case nil:
			e.RelayID = sql.NullInt64{}
		case float64:
			if x != float64(int64(x)) || x <= 0 {
				return "relay_id: целое число релея", 400
			}
			e.RelayID = sql.NullInt64{Int64: int64(x), Valid: true}
		default:
			return "relay_id: целое число релея", 400
		}
	}
	if v, ok := o.Get2("label").(string); ok {
		e.Label = v
	}
	if !lenOK(e.Label, 0, 80) {
		return "подпись: до 80 символов", 400
	}
	if v, ok := o.Get2("provider").(string); ok {
		e.Provider = v
	}
	if !lenOK(e.Provider, 0, 64) {
		return "провайдер: до 64 символов", 400
	}
	if v, ok := o.Get("note"); ok {
		if s, isStr := v.(string); isStr {
			e.Note = sql.NullString{String: s, Valid: s != ""}
		} else if v == nil {
			e.Note = sql.NullString{}
		}
	}

	// relay_id имеет смысл только у relay: у direct/dnat он очищается, чтобы старая привязка
	// не влияла на маршрут.
	if e.Kind != "relay" {
		e.RelayID = sql.NullInt64{}
		return "", 0
	}
	if !e.RelayID.Valid {
		return "для relay нужен relay_id", 400
	}
	if a.nodes == nil {
		return "реестр релеев недоступен", 500
	}
	row := a.nodes.row(e.RelayID.Int64)
	if row == nil || !row.isRelay() {
		return "релей не найден", 400
	}
	publicHost := normHost(row.PublicHost.String)
	if publicHost == "" {
		return fmt.Sprintf("у релея «%s» не задан публичный адрес (public_host)", row.Name), 400
	}
	if !sameHost(e.Host, publicHost) {
		return fmt.Sprintf("адрес точки входа должен совпадать с публичным адресом релея %s", publicHost), 400
	}
	// Привязка vpn этого релея к серверу и каналу должна существовать, а порт точки входа —
	// совпадать с фактическим портом прослушивания привязки.
	var match []relayBind
	otherSlot := ""
	for _, b := range a.nodes.bindsOf(e.RelayID.Int64) {
		if b.Kind != "vpn" || !b.ServerID.Valid || b.ServerID.Int64 != e.ServerID {
			continue
		}
		slot := b.Slot
		if slot == "" {
			slot = slotDefault
		}
		if slot != e.Slot {
			otherSlot = slot
			continue
		}
		match = append(match, b)
	}
	if len(match) == 0 {
		if otherSlot != "" {
			return fmt.Sprintf("релей привязан к каналу %s сервера #%d", otherSlot, e.ServerID), 409
		}
		return fmt.Sprintf("у релея нет vpn-привязки к серверу #%d (канал %s)", e.ServerID, e.Slot), 400
	}
	portOK := false
	for _, b := range match {
		if b.Listen == int(e.Port) {
			portOK = true
			break
		}
	}
	if !portOK {
		return fmt.Sprintf("порт точки входа должен совпадать с портом прослушивания привязки (%d)", match[0].Listen), 400
	}
	return "", 0
}

// netWritableServer — сервер из пути для записи: как networkServer, но релей сервером не
// считается. Связь не требуется: точка входа живёт в ui.db и переживает офлайн ноды.
func (a *App) netWritableServer(c *Ctx) (int, bool) {
	server, ok := a.networkServer(c)
	if !ok {
		return 0, false
	}
	if server != 0 && a.nodes != nil {
		if r := a.nodes.row(int64(server)); r != nil && r.isRelay() {
			c.Error(404, "Сервер не найден")
			return 0, false
		}
	}
	return server, true
}

// netEntrypointOf — точка входа из пути, принадлежащая серверу: 400 — id не целое,
// 404 — точки нет или она чужого сервера.
func (a *App) netEntrypointOf(c *Ctx, server int) (*entrypointRow, bool) {
	id, ok := paramID(c.Params["id"])
	if !ok || id <= 0 {
		c.Error(400, "Неверный id точки входа")
		return nil, false
	}
	if a.sub == nil {
		c.Error(404, "Точка входа не найдена")
		return nil, false
	}
	e := a.sub.entrypoint(id)
	if e == nil || e.ServerID != int64(server) {
		c.Error(404, "Точка входа не найдена")
		return nil, false
	}
	return e, true
}

// networksEntrypointCreate — POST /ui/networks/:server/entrypoints. Новая точка входа
// публикуется сразу: published_at ставит saveEntrypoint.
func (a *App) networksEntrypointCreate(c *Ctx) bool {
	server, ok := a.netWritableServer(c)
	if !ok {
		return false
	}
	if a.sub == nil {
		return c.Error(503, "Подписка не настроена")
	}
	e := &entrypointRow{ServerID: int64(server), Slot: slotDefault, State: entrypointPublished}
	if msg, status := a.netEntrypointInput(c, e); msg != "" {
		return c.Error(status, msg)
	}
	return a.netEntrypointSave(c, e, 201)
}

// networksEntrypointUpdate — PUT /ui/networks/:server/entrypoints/:id. Тело правит
// сохранённую строку: состояние, время публикации и счётчики не сбрасываются.
func (a *App) networksEntrypointUpdate(c *Ctx) bool {
	server, ok := a.netWritableServer(c)
	if !ok {
		return false
	}
	e, ok := a.netEntrypointOf(c, server)
	if !ok {
		return false
	}
	if msg, status := a.netEntrypointInput(c, e); msg != "" {
		return c.Error(status, msg)
	}
	return a.netEntrypointSave(c, e, 200)
}

// netEntrypointSave — сохранить точку входа с инвариантом «один published на
// server_id+slot»: другой опубликованный entrypoint требует confirm_replace и переводится
// в draining в той же транзакции.
func (a *App) netEntrypointSave(c *Ctx, e *entrypointRow, status int) bool {
	confirm := c.Obj().Get2("confirm_replace") == true
	var conflict *entrypointRow
	err := a.tx(func(tx *sql.Tx) error {
		if e.State == entrypointPublished {
			others := a.sub.publishedEntrypointsQ(tx, e.ServerID, e.Slot, e.ID)
			if len(others) > 0 {
				if !confirm {
					conflict = others[0]
					return errEntrypointConflict
				}
				for _, o := range others {
					if _, err := tx.Exec("UPDATE entrypoints SET state = ? WHERE id = ?", entrypointDraining, o.ID); err != nil {
						return err
					}
				}
			}
		}
		return a.sub.saveEntrypointQ(tx, e)
	})
	if err == errEntrypointConflict {
		return c.JSON(409, jsjson.Object{
			{Key: "error", Val: "на канале уже есть опубликованная точка входа — подтвердите замену"},
			{Key: "old_entrypoint", Val: netEntrypointJSON(conflict)},
			{Key: "confirm_required", Val: true},
		})
	}
	if err != nil {
		return c.Error(400, err.Error())
	}
	return c.JSON(status, netEntrypointJSON(e))
}

// networksEntrypointAction — POST /publish, /drain, /retire: только смена состояния.
func (a *App) networksEntrypointAction(action string) handler {
	state := map[string]string{
		"publish": entrypointPublished,
		"drain":   entrypointDraining,
		"retire":  entrypointRetired,
	}[action]
	return func(c *Ctx) bool {
		server, ok := a.netWritableServer(c)
		if !ok {
			return false
		}
		e, ok := a.netEntrypointOf(c, server)
		if !ok {
			return false
		}
		if state == entrypointPublished {
			confirm := c.Obj().Get2("confirm_replace") == true
			var conflict *entrypointRow
			err := a.tx(func(tx *sql.Tx) error {
				others := a.sub.publishedEntrypointsQ(tx, e.ServerID, e.Slot, e.ID)
				if len(others) > 0 {
					if !confirm {
						conflict = others[0]
						return errEntrypointConflict
					}
					for _, o := range others {
						if _, err := tx.Exec("UPDATE entrypoints SET state = ? WHERE id = ?", entrypointDraining, o.ID); err != nil {
							return err
						}
					}
				}
				return a.sub.setEntrypointStateQ(tx, e.ID, entrypointPublished)
			})
			if err == errEntrypointConflict {
				return c.JSON(409, jsjson.Object{
					{Key: "error", Val: "на канале уже есть опубликованная точка входа — подтвердите замену"},
					{Key: "old_entrypoint", Val: netEntrypointJSON(conflict)},
					{Key: "confirm_required", Val: true},
				})
			}
			if err != nil {
				return c.Error(404, err.Error())
			}
			return c.JSON(200, netEntrypointJSON(a.sub.entrypoint(e.ID)))
		}
		if err := a.sub.setEntrypointState(e.ID, state); err != nil {
			return c.Error(404, err.Error())
		}
		return c.JSON(200, netEntrypointJSON(a.sub.entrypoint(e.ID)))
	}
}

// networksEntrypointDelete — DELETE /ui/networks/:server/entrypoints/:id. Идемпотентно:
// отсутствие строки — не ошибка. Точку входа другого сервера не удаляем.
func (a *App) networksEntrypointDelete(c *Ctx) bool {
	server, ok := a.netWritableServer(c)
	if !ok {
		return false
	}
	id, ok := paramID(c.Params["id"])
	if !ok || id <= 0 {
		return c.Error(400, "Неверный id точки входа")
	}
	if a.sub == nil {
		return c.JSON(200, jsjson.Object{{Key: "success", Val: true}, {Key: "id", Val: id}})
	}
	if e := a.sub.entrypoint(id); e != nil && e.ServerID != int64(server) {
		return c.Error(404, "Точка входа не найдена")
	}
	if err := a.sub.deleteEntrypoint(id); err != nil {
		return c.Error(500, "Internal server error")
	}
	return c.JSON(200, jsjson.Object{{Key: "success", Val: true}, {Key: "id", Val: id}})
}
