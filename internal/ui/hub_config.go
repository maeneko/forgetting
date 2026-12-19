package ui

import (
	"errors"
	"strconv"
	"strings"

	"github.com/maeneko/forgetting/internal/jsjson"
)

// errHubPort — ошибка входных данных при настройке приёма нод (400, а не 500).
var errHubPort = errors.New("недопустимый порт")

// hubSettingsJSON — состояние приёма нод для панели.
func (a *App) hubSettingsJSON() jsjson.Object {
	port, tlsCfg, pin := a.nodes.hubSnapshot()
	ready := port > 0 && tlsCfg != nil && len(pin) > 0
	var p any
	if port > 0 {
		p = port
	}
	return jsjson.Object{
		{Key: "enabled", Val: port > 0},
		{Key: "port", Val: p},
		{Key: "ready", Val: ready},
	}
}

func (a *App) hubGet(c *Ctx) bool {
	return c.JSON(200, a.hubSettingsJSON())
}

// hubPut — PUT /ui/hub: {enabled: true, port: 40500} включает/меняет порт приёма нод,
// {enabled: false} или {off: true} выключает. Порог проверяется до записи в cli.env;
// после сохранения хаб применяется сразу (старые соединения закрываются).
func (a *App) hubPut(c *Ctx) bool {
	o := c.Obj()
	enabled := true
	if v, ok := o.Get2("enabled").(bool); ok {
		enabled = v
	}
	if v, ok := o.Get2("off").(bool); ok && v {
		enabled = false
	}
	port := 0
	if enabled {
		p, ok := hubPortValue(o.Get2("port"))
		if !ok || p < 1 || p > 65535 {
			return c.Error(400, "Порт приёма нод — целое число от 1 до 65535")
		}
		port = p
	}
	if err := a.nodes.SetHubPort(port); err != nil {
		code := 500
		if errors.Is(err, errHubPort) {
			code = 400
		}
		return c.Error(code, err.Error())
	}
	out := a.hubSettingsJSON()
	return c.JSON(200, append(out, jsjson.KV{Key: "ok", Val: true}))
}

func hubPortValue(v any) (int, bool) {
	switch x := v.(type) {
	case float64:
		if x != float64(int(x)) {
			return 0, false
		}
		return int(x), true
	case int:
		return x, true
	case int64:
		return int(x), true
	case string:
		s := strings.TrimSpace(x)
		n, err := strconv.Atoi(s)
		return n, err == nil
	}
	return 0, false
}
