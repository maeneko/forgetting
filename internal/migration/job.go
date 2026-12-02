package migration

import "fmt"

// Job — один запуск переноса: цель и переносы устройств. Job хранит указатели
// на Move, поэтому Mark-методы Move и Job видят одно состояние, а Job.State
// пересчитывается из него.
//
// NewJob копирует план: Plan остаётся снимком, Job — рабочим набором.
type Job struct {
	ID     string
	Target Target

	moves    []*Move
	byDevice map[string]*Move
	byKey    map[string]*Move
}

// NewJob собирает job из плана. Дубли устройств и ключей — ошибка. Пустые
// поля Move (сервер, слоты, причина) заполняются из Target.
func NewJob(plan Plan) (*Job, error) {
	if err := plan.Target.Validate(); err != nil {
		return nil, err
	}
	j := &Job{
		Target:   plan.Target,
		moves:    make([]*Move, 0, len(plan.Moves)),
		byDevice: make(map[string]*Move, len(plan.Moves)),
		byKey:    make(map[string]*Move, len(plan.Moves)),
	}
	for i := range plan.Moves {
		m := plan.Moves[i]
		if m.DeviceID == "" {
			return nil, ErrInvalidDevice
		}
		if !m.State.Valid() {
			return nil, fmt.Errorf("%w: %q (%s)", ErrInvalidState, m.State, m.DeviceID)
		}
		if m.ServerID == "" {
			m.ServerID = plan.Target.ServerID
		}
		if m.From == "" {
			m.From = plan.Target.From
		}
		if m.To == "" {
			m.To = plan.Target.To
		}
		if m.Reason == "" {
			m.Reason = plan.Target.Reason
		}

		key := m.Key()
		if _, ok := j.byDevice[m.DeviceID]; ok {
			return nil, fmt.Errorf("%w: %s", ErrDuplicateMove, m.DeviceID)
		}
		if _, ok := j.byKey[key]; ok {
			return nil, fmt.Errorf("%w: %s", ErrDuplicateMove, m.DeviceID)
		}

		mv := &m
		j.moves = append(j.moves, mv)
		j.byDevice[mv.DeviceID] = mv
		j.byKey[key] = mv
	}
	return j, nil
}

// Moves — копия списка переносов в порядке плана. Сами Move общие: их
// состояние меняется Mark-методами.
func (j *Job) Moves() []*Move {
	if j == nil {
		return nil
	}
	out := make([]*Move, len(j.moves))
	copy(out, j.moves)
	return out
}

// Len — сколько устройств в job.
func (j *Job) Len() int {
	if j == nil {
		return 0
	}
	return len(j.moves)
}

// Lookup находит перенос по id устройства.
func (j *Job) Lookup(deviceID string) (*Move, bool) {
	if j == nil {
		return nil, false
	}
	m, ok := j.byDevice[deviceID]
	return m, ok
}

// LookupKey находит перенос по ключу идемпотентности.
func (j *Job) LookupKey(key string) (*Move, bool) {
	if j == nil {
		return nil, false
	}
	m, ok := j.byKey[key]
	return m, ok
}

func (j *Job) move(deviceID string) (*Move, error) {
	m, ok := j.Lookup(deviceID)
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrMoveNotFound, deviceID)
	}
	return m, nil
}

// Start — проверка начала переноса устройства. Повторный start для queued,
// done и skipped — no-op; rekeyed/confirmed уже начаты, failed требует Retry.
func (j *Job) Start(deviceID string) error {
	m, err := j.move(deviceID)
	if err != nil {
		return err
	}
	return m.Start()
}

// MarkRekeyed — сервер принял новый ключ для устройства.
func (j *Job) MarkRekeyed(deviceID string) error {
	m, err := j.move(deviceID)
	if err != nil {
		return err
	}
	return m.MarkRekeyed()
}

// MarkConfirmed — новый ключ устройства дал handshake.
func (j *Job) MarkConfirmed(deviceID string) error {
	m, err := j.move(deviceID)
	if err != nil {
		return err
	}
	return m.MarkConfirmed()
}

// MarkDone — перенос устройства закончен.
func (j *Job) MarkDone(deviceID string) error {
	m, err := j.move(deviceID)
	if err != nil {
		return err
	}
	return m.MarkDone()
}

// MarkFailed — ошибка переноса устройства.
func (j *Job) MarkFailed(deviceID, reason string) error {
	m, err := j.move(deviceID)
	if err != nil {
		return err
	}
	return m.MarkFailed(reason)
}

// Retry — вернуть failed-перенос устройства в очередь.
func (j *Job) Retry(deviceID string) error {
	m, err := j.move(deviceID)
	if err != nil {
		return err
	}
	return m.Retry()
}

// Abort — прервать перенос устройства с причиной, оставив смешанное состояние.
func (j *Job) Abort(deviceID, reason string) error {
	m, err := j.move(deviceID)
	if err != nil {
		return err
	}
	return m.Abort(reason)
}

// State — текущий агрегат job.
func (j *Job) State() JobState {
	var s JobState
	if j == nil {
		return s
	}
	s.Total = len(j.moves)
	for _, m := range j.moves {
		switch m.State {
		case StateQueued:
			s.Queued++
		case StateRekeyed:
			s.Rekeyed++
		case StateConfirmed:
			s.Confirmed++
		case StateDone:
			s.Done++
		case StateFailed:
			s.Failed++
		case StateSkipped:
			s.Skipped++
		}
	}
	return s
}

// Progress — доля завершённых переносов, см. JobState.Progress.
func (j *Job) Progress() float64 { return j.State().Progress() }
