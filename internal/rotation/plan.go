package rotation

import "fmt"

// Cohort — одна доля устройств. Index и Total берутся из политики, Devices —
// выбранные идентификаторы в порядке исходного слайса. Когорты нарезаются
// шагом: устройство i попадает в когорту i % Total. Так состав когорты не
// сдвигается, когда в сеть добавляют устройство.
type Cohort struct {
	Index   int
	Total   int
	Devices []string
}

// Plan — что именно сделает один запуск: набор компонентов, его структурная
// часть и одна когорта устройств. Пакет не ходит в БД: Devices приходят
// снаружи, а Plan лишь фиксирует выбор.
type Plan struct {
	Preset     Preset
	Components []Component
	Structural []Component
	Cohort     Cohort
}

// HasStructural — требует ли план резервного канала. Если да, запуск проходит
// через CanStartStructural.
func (p Plan) HasStructural() bool { return len(p.Structural) > 0 }

// CyclePlan собирает план запуска для одной когорты.
//
// devices — идентификаторы устройств в стабильном порядке (например, id из БД).
// cohortIndex — когорта, которую обрабатывает этот запуск; 0 <= index <
// CohortTotal. Политика проверяется целиком, включая набор компонентов.
func CyclePlan(p Policy, devices []string, cohortIndex int) (Plan, error) {
	if err := ValidatePolicy(p); err != nil {
		return Plan{}, err
	}

	q := p.withDefaults()
	if cohortIndex < 0 || cohortIndex >= q.CohortTotal {
		return Plan{}, fmt.Errorf("%w: индекс %d при total %d", ErrInvalidCohort, cohortIndex, q.CohortTotal)
	}

	comps := q.ResolvedComponents()
	structural := make([]Component, 0, len(structuralComponents))
	for _, c := range comps {
		if IsStructural(c) {
			structural = append(structural, c)
		}
	}

	selected := make([]string, 0, len(devices)/q.CohortTotal+1)
	for i, id := range devices {
		if i%q.CohortTotal == cohortIndex {
			selected = append(selected, id)
		}
	}

	return Plan{
		Preset:     q.Preset,
		Components: comps,
		Structural: structural,
		Cohort: Cohort{
			Index:   cohortIndex,
			Total:   q.CohortTotal,
			Devices: selected,
		},
	}, nil
}

// NextCohort — следующая когорта по кругу. Некорректный индекс нормализуется,
// total <= 0 даёт 0: одна когорта всегда существует.
func NextCohort(index, total int) int {
	if total <= 0 {
		return 0
	}
	index %= total
	if index < 0 {
		index += total
	}
	return (index + 1) % total
}

// CanStartStructural — ограничители структурного цикла. Структурные
// компоненты меняются только через готовый резервный канал, только если не
// идёт другой структурный цикл и не выполняется перенос SEN. Порядок проверок
// фиксирован: сначала готовность резерва, затем активный цикл, затем перенос.
func CanStartStructural(reserveReady bool, activeCycle bool, migrationActive bool) error {
	if !reserveReady {
		return ErrReserveNotReady
	}
	if activeCycle {
		return ErrStructuralCycleActive
	}
	if migrationActive {
		return ErrMigrationActive
	}
	return nil
}
