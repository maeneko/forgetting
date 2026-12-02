package migration

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
)

// IdempotencyKey — стабильный ключ переноса устройства. Одинаковые аргументы
// всегда дают один ключ, изменение любого поля (включая reason) — другой.
// Длина каждого поля входит в хеш, поэтому склейка вида ("a", "bc") и
// ("ab", "c") не совпадает. Префикс отделяет ключи переноса от других
// идентификаторов в БД.
func IdempotencyKey(deviceID, serverID, from, to, reason string) string {
	h := sha256.New()
	var size [8]byte
	for _, part := range []string{"move", "1", deviceID, serverID, from, to, reason} {
		binary.BigEndian.PutUint64(size[:], uint64(len(part)))
		h.Write(size[:])
		h.Write([]byte(part))
	}
	return "move:1:" + hex.EncodeToString(h.Sum(nil))
}

// CanStart — ограничители запуска переноса. Порядок проверок фиксирован:
// сначала preflight, затем уже идущий перенос, затем структурная ротация.
// Перенос и структурная ротация не пересекаются.
func CanStart(preflightOK, migrationActive, rotationActive bool) error {
	if !preflightOK {
		return ErrPreflight
	}
	if migrationActive {
		return ErrMigrationActive
	}
	if rotationActive {
		return ErrRotationActive
	}
	return nil
}

// PlanMoves собирает план переноса: устройства с rekey — queued, без rekey —
// skipped. При Target.Hard устройства без rekey тоже попадают в queued с
// Move.Hard: жёсткий переезд выполняется только по явной просьбе.
//
// Дубликаты устройств отбрасываются, первое вхождение задаёт порядок и
// поддержку rekey. Пустой id — ошибка: план не должен молча терять устройство.
func PlanMoves(devices []Device, target Target) (Plan, error) {
	if err := target.Validate(); err != nil {
		return Plan{}, err
	}

	plan := Plan{Target: target, Moves: make([]Move, 0, len(devices))}
	seen := make(map[string]bool, len(devices))
	for _, d := range devices {
		if d.ID == "" {
			return Plan{}, ErrInvalidDevice
		}
		if seen[d.ID] {
			continue
		}
		seen[d.ID] = true

		m := Move{
			DeviceID:      d.ID,
			ServerID:      target.ServerID,
			From:          target.From,
			To:            target.To,
			Reason:        target.Reason,
			SupportsRekey: d.SupportsRekey,
			State:         StateQueued,
		}
		if !d.SupportsRekey {
			if target.Hard {
				m.Hard = true
			} else {
				m.State = StateSkipped
			}
		}
		plan.Moves = append(plan.Moves, m)
	}
	return plan, nil
}
