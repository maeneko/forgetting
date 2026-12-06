package ui

// Глобальный выключатель ротации: сервер помнит, разрешена ли ротация вообще.
// Выключение не трогает политику и уже начатые проходы — планировщик перестаёт
// запускать новые и продолжать незавершённые, а ручной POST /ui/rotation/start
// отвечает 409. Уже запущенные worker'ы не отменяются: применение на полпути
// рвать нельзя.
//
// Хранение — sub_meta в ui.db, как tabs_disabled: без изменения схемы и без
// миграции. Ключа нет — ротация включена, то есть установленные панели ведут себя
// ровно как раньше. Значения "1"/"0" (включено/выключено); всё остальное считается
// включённым с предупреждением в журнал, чтобы мусор в базе не выключал функцию
// молча.

import (
	"database/sql"
	"strings"

	"github.com/maeneko/forgetting/internal/jsjson"
)

// rotationEnabledMetaKey — ключ sub_meta: "1" — ротация разрешена, "0" — выключена.
const rotationEnabledMetaKey = "rotation_enabled"

// rotationDisabledMessage — текст 409 ручного запуска при выключенной ротации.
const rotationDisabledMessage = "Ротация полностью отключена"

// rotationEnabled — разрешена ли ротация. Отсутствие ключа и неожиданное значение —
// true (поведение до появления выключателя), "0" — false. Ошибка чтения не ломает
// панель: предупреждение в журнал и ротация считается включённой.
func (a *App) rotationEnabled() bool {
	if a == nil || a.db == nil {
		return true
	}
	var raw string
	err := a.db.QueryRow("SELECT value FROM sub_meta WHERE key = ?", rotationEnabledMetaKey).Scan(&raw)
	if err == sql.ErrNoRows {
		return true
	}
	if err != nil {
		warnf("rotation: не прочитать %s — ротация включена: %v", rotationEnabledMetaKey, err)
		return true
	}
	switch strings.TrimSpace(raw) {
	case "1":
		return true
	case "0":
		return false
	default:
		warnf("rotation: неожиданное значение %s (%q) — ротация включена", rotationEnabledMetaKey, raw)
		return true
	}
}

// setRotationEnabled сохраняет выключатель в sub_meta одной записью. Ключ
// создаётся при первом сохранении; отсутствие ключа по-прежнему означает true.
func (a *App) setRotationEnabled(enabled bool) error {
	value := "0"
	if enabled {
		value = "1"
	}
	return a.tx(func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO sub_meta (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value",
			rotationEnabledMetaKey, value)
		return err
	})
}

// rotationEnabledPut — PUT /ui/rotation/enabled {"enabled": bool}: сохраняет
// глобальный выключатель и возвращает то, что сохранилось. Невалидное тело — 400.
func (a *App) rotationEnabledPut(c *Ctx) bool {
	if a == nil || a.db == nil {
		return c.Error(500, "Internal server error")
	}
	enabled, ok := c.Obj().Get2("enabled").(bool)
	if !ok {
		return c.Error(400, "enabled: true или false")
	}
	if err := a.setRotationEnabled(enabled); err != nil {
		warnf("rotation: не сохранить %s: %v", rotationEnabledMetaKey, err)
		return c.Error(500, "Internal server error")
	}
	return c.JSON(200, jsjson.Object{{Key: "enabled", Val: enabled}})
}
