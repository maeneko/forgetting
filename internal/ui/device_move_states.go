package ui

// Мост между состояниями device_moves (схема 0.6) и P3a state machine переноса.
// Схему не меняем: pending/running/confirmed/failed/cancelled — это хранение, а
// migration.State — правила перехода. Соответствие намеренно однозначное:
//
//	pending   ↔ queued
//	running   ↔ rekeyed
//	confirmed ↔ confirmed (в P2 нет done: завершённый P3a-перенос хранится как confirmed)
//	failed    ↔ failed
//	cancelled ↔ skipped
//
// P2-состояние done отсутствует, поэтому migration.StateDone при записи идёт в confirmed.

import "github.com/maeneko/forgetting/internal/migration"

// migrationMoveState — состояние хранения → состояние P3a.
func migrationMoveState(state string) (migration.State, bool) {
	switch state {
	case movePending:
		return migration.StateQueued, true
	case moveRunning:
		return migration.StateRekeyed, true
	case moveConfirmed:
		return migration.StateConfirmed, true
	case moveFailed:
		return migration.StateFailed, true
	case moveCancelled:
		return migration.StateSkipped, true
	}
	return "", false
}

// moveStateFromMigration — состояние P3a → состояние хранения.
func moveStateFromMigration(state migration.State) (string, bool) {
	switch state {
	case migration.StateQueued:
		return movePending, true
	case migration.StateRekeyed:
		return moveRunning, true
	case migration.StateConfirmed, migration.StateDone:
		return moveConfirmed, true
	case migration.StateFailed:
		return moveFailed, true
	case migration.StateSkipped:
		return moveCancelled, true
	}
	return "", false
}

// moveTransitionAllowed — можно ли перевести device_moves из from в to. Повтор того же
// состояния — no-op, как у Mark-методов P3a. Retry после failed в схеме P2 сразу идёт в
// running (rekeyed), поэтому failed → running разрешён явно.
func moveTransitionAllowed(from, to string) bool {
	if from == to {
		return true
	}
	f, ok := migrationMoveState(from)
	if !ok {
		return false
	}
	t, ok := migrationMoveState(to)
	if !ok {
		return false
	}
	if from == moveFailed && to == moveRunning {
		return true
	}
	return migration.CanTransition(f, t)
}
