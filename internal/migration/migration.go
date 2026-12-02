// Package migration — перенос SEN-устройств со старого слота awg1 на sen0.
//
// Пакет не знает ни БД, ни HTTP, ни UI. На вход идут цель переноса и
// устройства, на выход — план и проверка переходов состояния одного переноса.
// Всё остальное (хранение job, вызов rekey, чтение счётчиков, удаление старого
// пира, UI) подключает слой выше.
//
// Переезд идёт через rekey: старый и новый пиры с разными ключами какое-то
// время существуют одновременно. Пока новый ключ не подтверждён handshake,
// старый пир удалять нельзя. Счётчики старого пира читаются до удаления, чтобы
// не потерять трафик; офлайн-устройство ждёт следующего контакта.
//
// Job идемпотентен: повторный start для завершённого переноса и повторный
// вызов того же Mark — no-op. abort не откатывает уже сделанный rekey, а
// оставляет рабочее смешанное состояние и помечает перенос failed с причиной.
package migration

import "fmt"

// State — состояние одного переноса устройства.
//
//	queued    — поставлен в очередь;
//	rekeyed   — новый ключ принят сервером, старый пир ещё работает;
//	confirmed — новый ключ дал handshake, можно удалять старый пир;
//	done      — старый пир удалён (или переносить было нечего);
//	failed    — ошибка или abort; можно повторить через Retry;
//	skipped   — не переносим (у клиента нет rekey), терминальное.
type State string

const (
	StateQueued    State = "queued"
	StateRekeyed   State = "rekeyed"
	StateConfirmed State = "confirmed"
	StateDone      State = "done"
	StateFailed    State = "failed"
	StateSkipped   State = "skipped"
)

// Valid — известное ли состояние.
func (s State) Valid() bool {
	switch s {
	case StateQueued, StateRekeyed, StateConfirmed, StateDone, StateFailed, StateSkipped:
		return true
	}
	return false
}

// Terminal — закончено ли состояние. failed не терминально: его можно
// повторить. skipped и done — терминальны.
func (s State) Terminal() bool {
	switch s {
	case StateSkipped, StateDone:
		return true
	}
	return false
}

// Target — куда и в каком режиме переносим. Reason входит в ключ
// идемпотентности переноса. Hard разрешает жёсткий переезд устройств без
// поддержки rekey; по умолчанию такие устройства пропускаются.
type Target struct {
	ServerID string
	From     string
	To       string
	Reason   string
	Hard     bool
}

// Validate проверяет цель: сервер известен, слоты заданы и различаются.
func (t Target) Validate() error {
	switch {
	case t.ServerID == "":
		return fmt.Errorf("%w: пустой id сервера", ErrInvalidTarget)
	case t.From == "":
		return fmt.Errorf("%w: пустой исходный слот", ErrInvalidTarget)
	case t.To == "":
		return fmt.Errorf("%w: пустой целевой слот", ErrInvalidTarget)
	case t.From == t.To:
		return fmt.Errorf("%w: исходный и целевой слот совпадают", ErrInvalidTarget)
	}
	return nil
}

// Device — что пакету нужно знать об устройстве для планирования. SupportsRekey
// отражает, умеет ли клиент /sub/v1/rekey; без этого перенос невозможен, кроме
// явно разрешённого жёсткого переезда.
type Device struct {
	ID            string
	SupportsRekey bool
}

// Move — один перенос устройства. Move создаётся планом, но поля State,
// NothingToMove и Error меняет вызывающий слой по мере выполнения.
type Move struct {
	DeviceID      string
	ServerID      string
	From          string
	To            string
	Reason        string
	State         State
	SupportsRekey bool
	// Hard — устройство переносится жёстко, без rekey. Выставляется только
	// планом при Target.Hard.
	Hard bool
	// NothingToMove — переносить нечего: у устройства нет пира на старом слоте
	// или оно уже на целевом. Только в этом случае queued можно закрыть в done.
	NothingToMove bool
	// Error — причина failed. Retry очищает её.
	Error string
}

// Key — стабильный ключ идемпотентности этого переноса.
func (m Move) Key() string {
	return IdempotencyKey(m.DeviceID, m.ServerID, m.From, m.To, m.Reason)
}

// Plan — результат планирования. Moves идут в порядке входных устройств, без
// дублей; State уже queued или skipped.
type Plan struct {
	Target Target
	Moves  []Move
}

// PeerCounters — счётчики старого пира, прочитанные до его удаления.
type PeerCounters struct {
	Rx uint64
	Tx uint64
}

// Adoption — переход одного устройства со старого пира на новый. Пакет не
// ходит в БД: подтверждение handshake, чтение счётчиков и удаление пира
// отмечает вызывающий слой.
//
// Порядок жёсткий: сначала Confirmed, затем CountersRead, только затем
// OldPeerRemoved. NeedsCleanup говорит, что старый пир ещё держится, а
// CanRemoveOld — что удалять уже безопасно.
type Adoption struct {
	OldPeer string
	NewPeer string
	// Confirmed — новый ключ дал handshake.
	Confirmed bool
	// Counters — прочитанные счётчики старого пира.
	Counters PeerCounters
	// CountersRead — счётчики прочитаны; без этого старый пир не удаляется.
	CountersRead bool
	// OldPeerRemoved — старый пир удалён.
	OldPeerRemoved bool
}

// JobState — агрегат состояний переноса. Total — все переносы, включая
// незавершённые rekeyed и confirmed.
type JobState struct {
	Total     int
	Queued    int
	Rekeyed   int
	Confirmed int
	Done      int
	Failed    int
	Skipped   int
}

// Progress — доля завершённых переносов от 0 до 1. Завершённые здесь —
// терминальные done/skipped и уже обработанные failed; confirmed ещё ждёт
// удаления старого пира и в прогресс не входит. Пустой job считается
// завершённым.
func (s JobState) Progress() float64 {
	if s.Total <= 0 {
		return 1
	}
	finished := s.Done + s.Skipped + s.Failed
	if finished >= s.Total {
		return 1
	}
	return float64(finished) / float64(s.Total)
}
