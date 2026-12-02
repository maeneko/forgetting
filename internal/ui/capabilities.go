package ui

// Возможности установки для интерфейса: один роут, по которому панель узнаёт, какие
// разделы ей доступны. Сейчас возможность одна — несколько сетей (MULTI_NETWORK).
// Значение читается из окружения на каждый запрос: это дешёвая проверка, а тесты
// могут менять переменную, не пересоздавая App.
//
// Поле называется multi_network, а не multiNetwork: JSON отдаёт ctrl-роут, и его
// читают как есть. Старые панели без этого роута отвечают 404 — фронтенд считает
// это значением false и работает как раньше.

import (
	"os"
	"strings"

	"github.com/maeneko/forgetting/internal/jsjson"
)

// multiNetworkEnabled — MULTI_NETWORK=1/true/yes/on включает режим нескольких сетей.
// Пустое значение, «0» и неизвестные строки — выключено: непонятая настройка не должна
// включать экспериментальный режим.
func multiNetworkEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("MULTI_NETWORK"))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// capabilities — GET /ui/capabilities. За авторизацией, как /ui/brand: по ответу
// нельзя опознать панель без входа.
func (a *App) capabilities(c *Ctx) bool {
	return c.JSON(200, jsjson.Object{{Key: "multi_network", Val: multiNetworkEnabled()}})
}
