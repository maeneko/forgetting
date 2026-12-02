package rotation

import (
	"fmt"
	"math/rand/v2"
	"time"
)

// catchUpHorizon — предел поиска разрешённого времени после окна. Неделя плюс
// день: самый большой разрыв между разрешёнными днями недели — шесть дней,
// поэтому горизонт всегда содержит слот и поиск не может стать бесконечным.
const catchUpHorizon = 8 * 24 * time.Hour

type span struct {
	start time.Time
	end   time.Time
}

// NextRun возвращает время следующего запуска и признак догоняющего запуска.
//
// Если Policy.NextAt задан и ещё в будущем, он и возвращается: это сохранённое
// время, а не пересчёт. Если NextAt уже прошёл, возвращается now с catchUp =
// true — пропущенный запуск выполняется ровно один раз, после чего вызывающий
// обязан сдвинуть NextAt (иначе тот же пропуск будет догоняться снова).
//
// Без NextAt запуск выбирается случайно внутри [now+IntervalMin,
// now+IntervalMax] с учётом разрешённых дней недели и часов. Если в окне нет ни
// одного разрешённого часа (например, разрешена только пятница, а окно легло на
// выходные), возвращается первый разрешённый час после окна с catchUp = true:
// запуск не теряется и поиск ограничен catchUpHorizon. Дни и часы трактуются в
// локации now.
//
// rng может быть nil — тогда используется глобальный источник; для
// детерминизма передают rand.New(rand.NewPCG(...)). Валидность политики
// проверяется до планирования.
func NextRun(now time.Time, p Policy, rng *rand.Rand) (time.Time, bool, error) {
	if err := ValidatePolicy(p); err != nil {
		return time.Time{}, false, err
	}

	if !p.NextAt.IsZero() {
		if p.NextAt.After(now) {
			return p.NextAt, false, nil
		}
		return now, true, nil
	}

	q := p.withDefaults()
	earliest := now.Add(q.IntervalMin)
	latest := now.Add(q.IntervalMax)

	// IntervalMin == IntervalMax — окно вырождено в точку.
	if !earliest.Before(latest) {
		if q.allows(earliest) {
			return earliest, false, nil
		}
		return catchUpAfter(earliest, q)
	}

	spans := q.allowedSpans(earliest, latest)
	if len(spans) == 0 {
		return catchUpAfter(latest, q)
	}

	var total int64
	for _, s := range spans {
		total += int64(s.end.Sub(s.start))
	}
	if total <= 0 {
		return catchUpAfter(latest, q)
	}

	var offset int64
	if rng != nil {
		offset = rng.Int64N(total)
	} else {
		offset = rand.Int64N(total)
	}
	for _, s := range spans {
		d := int64(s.end.Sub(s.start))
		if offset < d {
			return s.start.Add(time.Duration(offset)), false, nil
		}
		offset -= d
	}

	// Недостижимо: сумма длин равна total, offset < total.
	return spans[len(spans)-1].end, false, nil
}

// allowedSpans нарезает [from, to] по часам и оставляет пересечения с
// разрешёнными днями и часами. Окно не больше пяти дней, поэтому цикл короткий.
func (p Policy) allowedSpans(from, to time.Time) []span {
	var out []span
	for t := hourStart(from); t.Before(to); t = t.Add(time.Hour) {
		s, e := t, t.Add(time.Hour)
		if s.Before(from) {
			s = from
		}
		if e.After(to) {
			e = to
		}
		if !s.Before(e) {
			continue
		}
		if p.allows(t) {
			out = append(out, span{start: s, end: e})
		}
	}
	return out
}

func (p Policy) allows(t time.Time) bool {
	if len(p.Days) > 0 {
		ok := false
		for _, d := range p.Days {
			if t.Weekday() == d {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	if len(p.Hours) > 0 {
		ok := false
		for _, h := range p.Hours {
			if t.Hour() == h {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	return true
}

// catchUpAfter ищет первый разрешённый момент не раньше after. Поиск ограничен
// catchUpHorizon; при корректных Days/Hours слот найдётся всегда.
func catchUpAfter(after time.Time, p Policy) (time.Time, bool, error) {
	limit := after.Add(catchUpHorizon)
	for t := hourStart(after); !t.After(limit); t = t.Add(time.Hour) {
		if !p.allows(t) {
			continue
		}
		at := t
		if at.Before(after) {
			at = after
		}
		return at, true, nil
	}
	return time.Time{}, false, fmt.Errorf("%w: после %s", ErrNoAllowedWindow, after)
}

func hourStart(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), 0, 0, 0, t.Location())
}
