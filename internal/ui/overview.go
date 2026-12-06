package ui

import "github.com/maeneko/forgetting/internal/jsjson"

// overview — один запрос вместо трёх: /health, /api/users и /api/users/stats.
// Для ноды Nodes.Batch отправляет req_batch по WSS; для локального awg-ctrl
// запросы идут параллельно по HTTP. Каждый ответ сохраняет свой status, чтобы
// фронтенд мог показать «сервер недоступен» отдельно от «нет VPN».
func (a *App) overview(c *Ctx) bool {
	id := a.serverIDOf(c)
	reqs := []RPCRequest{
		{Method: "GET", Path: "/health"},
		{Method: "GET", Path: "/api/users"},
		{Method: "GET", Path: "/api/users/stats"},
	}
	replies := a.nodes.Batch(id, reqs)
	out := jsjson.Object{{Key: "server_id", Val: id}}
	names := []string{"health", "users", "stats"}
	for i, name := range names {
		r := &CtrlResp{Status: 502, Data: jsjson.Object{{Key: "error", Val: "Сервер недоступен"}}}
		if i < len(replies) && replies[i] != nil {
			r = replies[i]
		}
		out = append(out, jsjson.KV{Key: name, Val: jsjson.Object{
			{Key: "status", Val: r.Status},
			{Key: "data", Val: r.Data},
		}})
	}
	return c.JSON(200, out)
}
