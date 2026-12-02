package migration

import "errors"

var (
	// ErrInvalidTarget — цель переноса неполная или слоты совпадают.
	ErrInvalidTarget = errors.New("migration: недопустимая цель переноса")
	// ErrInvalidDevice — пустой id устройства.
	ErrInvalidDevice = errors.New("migration: пустой id устройства")
	// ErrDuplicateMove — устройство встречается в job дважды.
	ErrDuplicateMove = errors.New("migration: устройство указано в переносе дважды")
	// ErrMoveNotFound — переноса такого устройства в job нет.
	ErrMoveNotFound = errors.New("migration: перенос устройства не найден")
	// ErrInvalidState — состояние не из набора queued/rekeyed/confirmed/done/failed/skipped.
	ErrInvalidState = errors.New("migration: неизвестное состояние переноса")
	// ErrInvalidTransition — переход не разрешён таблицей состояний.
	ErrInvalidTransition = errors.New("migration: недопустимый переход состояния")
	// ErrNilMove — метод вызван для отсутствующего переноса.
	ErrNilMove = errors.New("migration: перенос не задан")
	// ErrNilAdoption — метод вызван для отсутствующего adoption.
	ErrNilAdoption = errors.New("migration: adoption не задан")
	// ErrRekeyUnsupported — устройство без rekey нельзя переводить в rekeyed.
	ErrRekeyUnsupported = errors.New("migration: клиент не поддерживает rekey")
	// ErrMoveRequired — queued нельзя закрыть в done, пока переносить есть что.
	ErrMoveRequired = errors.New("migration: сначала нужно перенести устройство")
	// ErrReasonRequired — abort без причины не принимается.
	ErrReasonRequired = errors.New("migration: abort требует причину")
	// ErrAlreadyStarted — повторный start уже начатого переноса.
	ErrAlreadyStarted = errors.New("migration: перенос уже начат")
	// ErrPreflight — проверка перед запуском не пройдена.
	ErrPreflight = errors.New("migration: проверка перед запуском не пройдена")
	// ErrMigrationActive — перенос уже идёт.
	ErrMigrationActive = errors.New("migration: перенос уже идёт")
	// ErrRotationActive — идёт структурная ротация.
	ErrRotationActive = errors.New("migration: идёт структурная ротация")
	// ErrNotConfirmed — новый ключ ещё не подтверждён handshake.
	ErrNotConfirmed = errors.New("migration: новый ключ ещё не подтверждён")
	// ErrCountersNotRead — счётчики старого пира не прочитаны.
	ErrCountersNotRead = errors.New("migration: счётчики старого пира не прочитаны")
	// ErrOldPeerMissing — в Adoption не указан старый пир.
	ErrOldPeerMissing = errors.New("migration: не указан старый пир")
	// ErrAlreadyRemoved — старый пир уже удалён, читать счётчики поздно.
	ErrAlreadyRemoved = errors.New("migration: старый пир уже удалён")
)
