// Package rotation — политика ротации sen-сети: что менять, когда и для какой
// когорты.
//
// Пакет не знает ни БД, ни HTTP, ни UI. На вход идут Policy и идентификаторы
// устройств, на выход — Plan, время следующего запуска и проверка переходов
// состояния запуска. Всё остальное (хранение next_at, публикация конфигов,
// adoption, UI) подключает слой выше.
//
// Компоненты делятся на две группы. i1, endpoint, relay, psk и device_key меняются на
// месте; server_key, listen_port, subnet и identity доступны только через
// резервный канал — для них нужен готовый standby-слот. identity — составной
// компонент: server_key + listen_port + subnet + i1, поэтому требует все три
// структурных компонента в наборе.
package rotation

import (
	"errors"
	"fmt"
	"time"
)

// Component — то, что может заменить один запуск ротации.
type Component string

const (
	CompI1         Component = "i1"
	CompEndpoint   Component = "endpoint"
	CompRelay      Component = "relay"
	CompPSK        Component = "psk"
	CompDeviceKey  Component = "device_key"
	CompServerKey  Component = "server_key"
	CompListenPort Component = "listen_port"
	CompSubnet     Component = "subnet"
	CompIdentity   Component = "identity"
)

// Preset — готовый набор компонентов. safe — только то, что не трогает
// идентичность сервера; full — всё; custom — список из Policy.Components.
type Preset string

const (
	PresetSafe   Preset = "safe"
	PresetFull   Preset = "full"
	PresetCustom Preset = "custom"
)

// ScopeKind — уровень, на котором задана политика.
type ScopeKind string

const (
	ScopeGlobal  ScopeKind = "global"
	ScopeServer  ScopeKind = "server"
	ScopeChannel ScopeKind = "channel"
)

// Valid — известный ли уровень.
func (s ScopeKind) Valid() bool {
	switch s {
	case ScopeGlobal, ScopeServer, ScopeChannel:
		return true
	}
	return false
}

// Границы интервала между запусками: 2.5 и 5 дней.
const (
	MinInterval = 60 * time.Hour
	MaxInterval = 120 * time.Hour
)

// DefaultCohortTotal — число когорт, когда политика его не задала: три, чтобы
// запуск по умолчанию не перезапускал всех клиентов сразу. Полный цикл — три
// запуска.
const DefaultCohortTotal = 3

// Policy — правило ротации. Нулевые IntervalMin/IntervalMax и CohortTotal
// заменяются значениями по умолчанию (2.5–5 дней, три когорты). Пустой
// Preset — ошибка: политика без набора компонентов не имеет смысла.
type Policy struct {
	// Scope — уровень политики; пустое значение трактуется как глобальный.
	Scope   ScopeKind
	Enabled bool
	Preset  Preset

	// Components используется только при PresetCustom. Для safe и full
	// набор определяется пресетом, а поле игнорируется.
	Components []Component

	// RelayIDs — на какие релеи можно переключать точку входа компоненту relay
	// (id строк nodes, только SEN-каналы). Пусто — любой подходящий online-релей
	// со своей vpn-привязкой или наследующий одну привязку текущей точки; иначе —
	// только перечисленные (по кругу по id).
	RelayIDs []int64

	// IntervalMin и IntervalMax задают окно, внутри которого выбирается
	// случайная точка следующего запуска. Оба должны лежать в [MinInterval,
	// MaxInterval], IntervalMin <= IntervalMax.
	IntervalMin time.Duration
	IntervalMax time.Duration

	// Days и Hours ограничивают окно запуска. Пустой список означает «любой»:
	// пустые Days — любой день недели, пустые Hours — любой час.
	Days  []time.Weekday
	Hours []int

	// CohortTotal >= 1; CohortIndex — текущая когорта, 0 <= index < total.
	// Один запуск обрабатывает ровно одну когорту.
	CohortTotal int
	CohortIndex int

	// NextAt — сохранённое время следующего запуска. Если оно в прошлом,
	// запуск догоняющий и выполняется один раз.
	NextAt time.Time
}

// DefaultPolicy — политика safe на глобальном уровне с интервалом 2.5–5 дней.
// Safe меняет только I1 — сразу на всём канале, поэтому волна одна. По умолчанию
// выключена: ротация не должна запускаться сама, пока её явно не включат.
func DefaultPolicy() Policy {
	return Policy{
		Scope:       ScopeGlobal,
		Enabled:     false,
		Preset:      PresetSafe,
		IntervalMin: MinInterval,
		IntervalMax: MaxInterval,
		CohortTotal: 1,
	}
}

// WithDefaults возвращает копию с подставленными значениями по умолчанию.
// Preset не подставляется: пустой пресет остаётся ошибкой валидации.
func (p Policy) WithDefaults() Policy { return p.withDefaults() }

func (p Policy) withDefaults() Policy {
	if p.IntervalMin == 0 {
		p.IntervalMin = MinInterval
	}
	if p.IntervalMax == 0 {
		p.IntervalMax = MaxInterval
	}
	if p.Preset == PresetSafe {
		// I1 действует на весь канал, делить его на волны нельзя. Старые
		// safe-политики с cohort_total=3 тоже приводим к одной волне.
		p.CohortTotal = 1
		p.CohortIndex = 0
	} else if p.CohortTotal == 0 {
		p.CohortTotal = DefaultCohortTotal
	}
	return p
}

// ResolvedComponents — итоговый набор компонентов: пресет для safe/full,
// Policy.Components для custom. Для неизвестного пресета возвращает nil;
// вызывающий должен сначала проверить политику через ValidatePolicy.
func (p Policy) ResolvedComponents() []Component {
	if p.Preset == PresetCustom {
		return append([]Component(nil), p.Components...)
	}
	comps, err := ComponentsForPreset(p.Preset)
	if err != nil {
		return nil
	}
	return comps
}

var (
	safeComponents = []Component{CompI1}
	allComponents  = []Component{
		CompI1, CompEndpoint, CompRelay, CompPSK, CompDeviceKey,
		CompServerKey, CompListenPort, CompSubnet, CompIdentity,
	}
	structuralComponents = []Component{CompServerKey, CompListenPort, CompSubnet, CompIdentity}
)

// ComponentsForPreset — компоненты готового пресета. safe — только i1;
// full — все девять; custom — nil, набор берётся из Policy.Components.
// Неизвестный или пустой пресет — ошибка.
func ComponentsForPreset(preset Preset) ([]Component, error) {
	switch preset {
	case PresetSafe:
		return append([]Component(nil), safeComponents...), nil
	case PresetFull:
		return append([]Component(nil), allComponents...), nil
	case PresetCustom:
		return nil, nil
	default:
		return nil, fmt.Errorf("%w: %q", ErrInvalidPreset, preset)
	}
}

// IsStructural — требует ли компонент резервного канала. psk, device_key, i1,
// endpoint и relay меняются на месте и структурными не являются.
func IsStructural(c Component) bool {
	for _, s := range structuralComponents {
		if c == s {
			return true
		}
	}
	return false
}

func componentKnown(c Component) bool {
	for _, k := range allComponents {
		if c == k {
			return true
		}
	}
	return false
}

var (
	ErrInvalidScope               = errors.New("rotation: неизвестный уровень политики")
	ErrInvalidPreset              = errors.New("rotation: неизвестный пресет")
	ErrInvalidInterval            = errors.New("rotation: интервал вне 2.5–5 дней")
	ErrInvalidDays                = errors.New("rotation: недопустимые дни недели")
	ErrInvalidHours               = errors.New("rotation: недопустимые часы")
	ErrInvalidCohort              = errors.New("rotation: недопустимая когорта")
	ErrInvalidComponent           = errors.New("rotation: неизвестный компонент")
	ErrDuplicateComponent         = errors.New("rotation: компонент указан дважды")
	ErrEmptyComponents            = errors.New("rotation: custom без компонентов")
	ErrInvalidRelayTarget         = errors.New("rotation: недопустимый целевой релей")
	ErrIdentityRequiresStructural = errors.New("rotation: identity требует структурные компоненты")
	ErrInvalidTransition          = errors.New("rotation: недопустимый переход состояния")
	ErrReserveNotReady            = errors.New("rotation: резервный канал не готов")
	ErrStructuralCycleActive      = errors.New("rotation: структурный цикл уже идёт")
	ErrMigrationActive            = errors.New("rotation: идёт перенос SEN")
	ErrNoAllowedWindow            = errors.New("rotation: в окне нет разрешённого времени")
)

// ValidatePolicy проверяет политику целиком: интервал, окно, дни и часы,
// когорты, набор компонентов и их конфликты. Нулевые поля интервала и размера
// когорты заменяются значениями по умолчанию, поэтому проверяется уже
// нормализованная копия.
//
// Компоненты safe/full задаются пресетом, и Policy.Components для них
// игнорируется. Для custom список обязателен, не содержит дублей и неизвестных
// компонентов. identity требует server_key, listen_port и subnet; psk и
// device_key структурными не считаются.
func ValidatePolicy(p Policy) error {
	// Сырые отрицательные значения не маскируем дефолтами: safe принудительно
	// ставит одну волну, но мусор в запросе всё равно должен быть ошибкой.
	if p.CohortTotal < 0 || p.CohortIndex < 0 ||
		(p.CohortTotal == 0 && p.CohortIndex != 0) ||
		(p.CohortTotal > 0 && p.CohortIndex >= p.CohortTotal) {
		return fmt.Errorf("%w: всего %d, индекс %d", ErrInvalidCohort, p.CohortTotal, p.CohortIndex)
	}
	q := p.withDefaults()

	if q.Scope != "" && !q.Scope.Valid() {
		return fmt.Errorf("%w: %q", ErrInvalidScope, q.Scope)
	}

	switch q.Preset {
	case PresetSafe, PresetFull, PresetCustom:
	default:
		return fmt.Errorf("%w: %q", ErrInvalidPreset, q.Preset)
	}

	if q.IntervalMin < MinInterval || q.IntervalMin > MaxInterval {
		return fmt.Errorf("%w: минимум %s", ErrInvalidInterval, q.IntervalMin)
	}
	if q.IntervalMax < MinInterval || q.IntervalMax > MaxInterval {
		return fmt.Errorf("%w: максимум %s", ErrInvalidInterval, q.IntervalMax)
	}
	if q.IntervalMin > q.IntervalMax {
		return fmt.Errorf("%w: минимум %s больше максимума %s", ErrInvalidInterval, q.IntervalMin, q.IntervalMax)
	}

	var seenDays [7]bool
	if len(q.Days) > 7 {
		return fmt.Errorf("%w: больше семи дней", ErrInvalidDays)
	}
	for _, d := range q.Days {
		if d < time.Sunday || d > time.Saturday {
			return fmt.Errorf("%w: %d", ErrInvalidDays, d)
		}
		if seenDays[d] {
			return fmt.Errorf("%w: %s дважды", ErrInvalidDays, d)
		}
		seenDays[d] = true
	}

	var seenHours [24]bool
	if len(q.Hours) > 24 {
		return fmt.Errorf("%w: больше 24 часов", ErrInvalidHours)
	}
	for _, h := range q.Hours {
		if h < 0 || h > 23 {
			return fmt.Errorf("%w: %d", ErrInvalidHours, h)
		}
		if seenHours[h] {
			return fmt.Errorf("%w: %d дважды", ErrInvalidHours, h)
		}
		seenHours[h] = true
	}

	if q.CohortTotal < 1 {
		return fmt.Errorf("%w: всего %d", ErrInvalidCohort, q.CohortTotal)
	}
	if q.CohortIndex < 0 || q.CohortIndex >= q.CohortTotal {
		return fmt.Errorf("%w: индекс %d при total %d", ErrInvalidCohort, q.CohortIndex, q.CohortTotal)
	}

	comps := q.ResolvedComponents()
	if q.Preset == PresetCustom && len(q.Components) == 0 {
		return ErrEmptyComponents
	}
	if len(comps) == 0 {
		return ErrEmptyComponents
	}

	seen := make(map[Component]bool, len(comps))
	for _, c := range comps {
		if !componentKnown(c) {
			return fmt.Errorf("%w: %q", ErrInvalidComponent, c)
		}
		if seen[c] {
			return fmt.Errorf("%w: %q", ErrDuplicateComponent, c)
		}
		seen[c] = true
	}

	if seen[CompIdentity] {
		for _, req := range []Component{CompServerKey, CompListenPort, CompSubnet} {
			if !seen[req] {
				return fmt.Errorf("%w: нет %s", ErrIdentityRequiresStructural, req)
			}
		}
	}

	seenRelay := map[int64]bool{}
	for _, id := range q.RelayIDs {
		if id <= 0 {
			return fmt.Errorf("%w: id %d", ErrInvalidRelayTarget, id)
		}
		if seenRelay[id] {
			return fmt.Errorf("%w: id %d указан дважды", ErrInvalidRelayTarget, id)
		}
		seenRelay[id] = true
	}
	return nil
}

// ResolvePolicy выбирает самую специфичную включённую политику: канал, затем
// сервер, затем глобальную. Отключённая или отсутствующая политика уровня не
// участвует; если не включена ни одна — nil.
func ResolvePolicy(global, server, channel *Policy) *Policy {
	if channel != nil && channel.Enabled {
		return channel
	}
	if server != nil && server.Enabled {
		return server
	}
	if global != nil && global.Enabled {
		return global
	}
	return nil
}
