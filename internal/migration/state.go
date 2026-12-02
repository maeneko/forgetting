package migration

import (
	"fmt"
	"strings"
)

var transitions = map[State]map[State]bool{
	StateQueued: {
		StateRekeyed: true,
		StateFailed:  true,
		StateSkipped: true,
		StateDone:    true, // только если переносить нечего — проверяет MarkDone
	},
	StateRekeyed: {
		StateConfirmed: true,
		StateFailed:    true,
		StateSkipped:   true,
	},
	StateConfirmed: {
		StateDone:   true,
		StateFailed: true,
	},
	StateFailed: {
		StateQueued: true, // retry
	},
}

// CanTransition — допустим ли переход from → to. Переход в то же состояние не
// входит в таблицу: повторные Mark — идемпотентный no-op на уровне Move.
func CanTransition(from, to State) bool {
	return transitions[from][to]
}

// Transition проверяет переход и возвращает новое состояние. Неизвестное
// состояние — ErrInvalidState, недопустимый переход — ErrInvalidTransition.
// При ошибке возвращается from.
func Transition(from, to State) (State, error) {
	if !from.Valid() || !to.Valid() {
		return from, fmt.Errorf("%w: %q → %q", ErrInvalidState, from, to)
	}
	if !CanTransition(from, to) {
		return from, fmt.Errorf("%w: %s → %s", ErrInvalidTransition, from, to)
	}
	return to, nil
}

// mark — общий переход Move с идемпотентным no-op при совпадении состояния.
func (m *Move) mark(to State) error {
	if m == nil {
		return ErrNilMove
	}
	if !m.State.Valid() {
		return fmt.Errorf("%w: %q", ErrInvalidState, m.State)
	}
	if m.State == to {
		return nil
	}
	next, err := Transition(m.State, to)
	if err != nil {
		return err
	}
	m.State = next
	return nil
}

// Start отмечает начало работы над переносом. Состояние не меняется: rekey
// запускает слой выше, а rekeyed выставляется после ответа сервера. Повторный
// start для queued, done и skipped — no-op; уже начатый или failed перенос
// требуют соответственно дождаться MarkRekeyed или вызвать Retry.
func (m *Move) Start() error {
	if m == nil {
		return ErrNilMove
	}
	switch m.State {
	case StateQueued, StateDone, StateSkipped:
		return nil
	case StateFailed:
		return fmt.Errorf("%w: сначала Retry", ErrInvalidTransition)
	default:
		if !m.State.Valid() {
			return fmt.Errorf("%w: %q", ErrInvalidState, m.State)
		}
		return fmt.Errorf("%w: %s", ErrAlreadyStarted, m.State)
	}
}

// MarkRekeyed — сервер принял новый ключ. Только из queued; повторный вызов
// no-op. Устройству без rekey переход запрещён.
func (m *Move) MarkRekeyed() error {
	if m == nil {
		return ErrNilMove
	}
	if m.State == StateRekeyed {
		return nil
	}
	if !m.State.Valid() {
		return fmt.Errorf("%w: %q", ErrInvalidState, m.State)
	}
	if !CanTransition(m.State, StateRekeyed) {
		return fmt.Errorf("%w: %s → %s", ErrInvalidTransition, m.State, StateRekeyed)
	}
	if !m.SupportsRekey {
		return ErrRekeyUnsupported
	}
	m.State = StateRekeyed
	return nil
}

// MarkConfirmed — новый ключ дал handshake. Только из rekeyed; повторный
// вызов no-op. После этого старый пир можно чистить через Adoption.
func (m *Move) MarkConfirmed() error {
	return m.mark(StateConfirmed)
}

// MarkDone — перенос закончен: старый пир удалён, либо переносить было нечего.
// Из queued допустим только при NothingToMove. Повторный вызов no-op.
func (m *Move) MarkDone() error {
	if m == nil {
		return ErrNilMove
	}
	if m.State == StateDone {
		return nil
	}
	if m.State == StateQueued && !m.NothingToMove {
		return ErrMoveRequired
	}
	return m.mark(StateDone)
}

// MarkFailed — ошибка переноса с необязательной причиной. Допустим из queued,
// rekeyed и confirmed; повторный вызов no-op и не перезаписывает причину.
func (m *Move) MarkFailed(reason string) error {
	if m == nil {
		return ErrNilMove
	}
	if m.State == StateFailed {
		return nil
	}
	if err := m.mark(StateFailed); err != nil {
		return err
	}
	if reason != "" {
		m.Error = reason
	}
	return nil
}

// Retry — вернуть failed в queued. Повторный вызов для уже queued — no-op;
// причина ошибки очищается. Из остальных состояний переход запрещён.
func (m *Move) Retry() error {
	if m == nil {
		return ErrNilMove
	}
	if m.State == StateQueued {
		return nil
	}
	if err := m.mark(StateQueued); err != nil {
		return err
	}
	m.Error = ""
	return nil
}

// Abort — прервать перенос и оставить рабочее смешанное состояние: сделанный
// rekey не откатывается, старый и новый пиры остаются. Переводит queued,
// rekeyed или confirmed в failed с причиной. Повторный abort уже failed —
// no-op. done и skipped не трогаются.
func (m *Move) Abort(reason string) error {
	if m == nil {
		return ErrNilMove
	}
	if m.State == StateFailed {
		return nil
	}
	if strings.TrimSpace(reason) == "" {
		return ErrReasonRequired
	}
	if err := m.mark(StateFailed); err != nil {
		return err
	}
	m.Error = reason
	return nil
}

// CanRemoveOld — можно ли удалять старый пир. Порядок обязателен: handshake
// нового ключа, затем прочитанные счётчики старого, затем удаление. Уже
// удалённый пир считается безопасным (идемпотентность).
func (a Adoption) CanRemoveOld() error {
	if a.OldPeerRemoved {
		return nil
	}
	if !a.Confirmed {
		return ErrNotConfirmed
	}
	if !a.CountersRead {
		return ErrCountersNotRead
	}
	if a.OldPeer == "" {
		return ErrOldPeerMissing
	}
	return nil
}

// NeedsCleanup — держится ли ещё старый пир после подтверждения нового ключа.
// Счётчики при этом могут быть ещё не прочитаны: сначала ReadCounters, потом
// RemoveOld.
func (a Adoption) NeedsCleanup() bool {
	return a.Confirmed && !a.OldPeerRemoved
}

// ReadCounters запоминает счётчики старого пира. Читать их можно только после
// подтверждения нового ключа и до удаления старого пира.
func (a *Adoption) ReadCounters(c PeerCounters) error {
	if a == nil {
		return ErrNilAdoption
	}
	if a.OldPeerRemoved {
		return ErrAlreadyRemoved
	}
	if !a.Confirmed {
		return ErrNotConfirmed
	}
	a.Counters = c
	a.CountersRead = true
	return nil
}

// RemoveOld удаляет старый пир. Без подтверждения и без прочитанных
// счётчиков — ошибка; повторное удаление — no-op.
func (a *Adoption) RemoveOld() error {
	if a == nil {
		return ErrNilAdoption
	}
	if a.OldPeerRemoved {
		return nil
	}
	if err := a.CanRemoveOld(); err != nil {
		return err
	}
	a.OldPeerRemoved = true
	return nil
}
