// Copyright (c) 2026 Ivan Vasilev
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.
import {
    Fragment, useCallback, useEffect, useId, useLayoutEffect, useRef, useState, type ReactNode,
} from 'react';

export interface SegmentedOption<T extends string> {
    value: T;
    label: ReactNode;
    icon?: ReactNode;
    disabled?: boolean;
    /**
     * Причина блокировки. Заблокированный пункт с подсказкой остаётся в фокусе
     * (aria-disabled вместо нативного disabled): у disabled-кнопки причина не видна
     * ни мышью, ни с клавиатуры.
     */
    tip?: string;
}

export interface SegmentedProps<T extends string> {
    value: T;
    options: SegmentedOption<T>[];
    onChange: (value: T) => void;
    ariaLabel: string;
    className?: string;
}

// Один выбор из 2–5: капсула, выбранный сегмент — тональная подложка.
// Стрелки водят выбор внутри группы, как у WAI-ARIA radiogroup.
export default function Segmented<T extends string>({
    value,
    options,
    onChange,
    ariaLabel,
    className = '',
}: SegmentedProps<T>) {
    const boxRef = useRef<HTMLDivElement>(null);
    const idBase = useId();
    const [pill, setPill] = useState<{ x: number; w: number } | null>(null);
    const [ready, setReady] = useState(false);
    // Порядок значений без учёта подписей: пересчитываем пилюлю при смене выбора/набора,
    // а изменения ширины (шрифт, поворот) ловит ResizeObserver.
    const order = options.map(o => o.value).join('|');

    const measure = useCallback(() => {
        const box = boxRef.current;
        const active = box?.querySelector<HTMLElement>('.ui-segment[aria-checked="true"]');
        if (!box || !active) {
            setPill(null);
            return;
        }
        const b = box.getBoundingClientRect();
        const r = active.getBoundingClientRect();
        const border = parseFloat(getComputedStyle(box).borderLeftWidth) || 0;
        // Диалог/open-анимация может масштабировать контейнер: переводим визуальные px
        // в CSS-px по отношению ширины layout/visual, иначе пилюля уже сегмента на 4%.
        const k = b.width > 0 ? box.offsetWidth / b.width : 1;
        const next = { x: (r.left - b.left) * k - border, w: r.width * k };
        setPill(prev => (prev && Math.abs(prev.x - next.x) < 0.5 && Math.abs(prev.w - next.w) < 0.5
            ? prev
            : next));
    }, []);

    // Первый кадр — без перехода: пилюля уже стоит под выбранным сегментом, а не въезжает.
    useLayoutEffect(() => { measure(); }, [value, order, measure]);
    useEffect(() => {
        const raf = requestAnimationFrame(() => setReady(true));
        return () => cancelAnimationFrame(raf);
    }, []);

    useEffect(() => {
        const box = boxRef.current;
        if (!box || typeof ResizeObserver === 'undefined') return;
        const ro = new ResizeObserver(measure);
        ro.observe(box);
        box.querySelectorAll('.ui-segment').forEach(el => ro.observe(el));
        return () => ro.disconnect();
    }, [measure, order]);

    const move = (dir: 1 | -1) => {
        const enabled = options.filter(o => !o.disabled);
        if (enabled.length === 0) return;
        const at = enabled.findIndex(o => o.value === value);
        const next = enabled[(at + dir + enabled.length) % enabled.length];
        onChange(next.value);
    };

    return (
        <div
            ref={boxRef}
            className={`ui-segmented ${className}`.trim()}
            role="radiogroup"
            aria-label={ariaLabel}
            data-ready={ready ? 'true' : undefined}
            onKeyDown={e => {
                if (e.key === 'ArrowRight' || e.key === 'ArrowDown') { e.preventDefault(); move(1); }
                if (e.key === 'ArrowLeft' || e.key === 'ArrowUp') { e.preventDefault(); move(-1); }
            }}
        >
            <span
                className="ui-segment-pill"
                aria-hidden="true"
                style={pill
                    ? { transform: `translateX(${pill.x}px)`, width: pill.w, opacity: 1 }
                    : { opacity: 0 }}
            />
            {options.map(o => {
                // Лок с подсказкой: остаётся фокусируемым, клик гасим сами.
                const locked = !!o.disabled && !!o.tip;
                const tipId = `${idBase}-${o.value}-tip`;
                return (
                    <Fragment key={o.value}>
                        <button
                            type="button"
                            role="radio"
                            aria-checked={o.value === value}
                            disabled={o.disabled && !locked}
                            aria-disabled={locked || undefined}
                            aria-describedby={locked ? tipId : undefined}
                            className={`ui-segment${locked ? ' tip-wrap' : ''}`}
                            data-tip={locked ? o.tip : undefined}
                            onClick={() => { if (o.disabled) return; onChange(o.value); }}
                        >
                            {o.icon}
                            {o.label}
                        </button>
                        {locked && <span className="ui-sr" id={tipId}>{o.tip}</span>}
                    </Fragment>
                );
            })}
        </div>
    );
}
