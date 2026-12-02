// Copyright (c) 2026 Ivan Vasilev
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.
import type { ReactNode } from 'react';

export interface SegmentedOption<T extends string> {
    value: T;
    label: ReactNode;
    icon?: ReactNode;
    disabled?: boolean;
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
    const move = (dir: 1 | -1) => {
        const enabled = options.filter(o => !o.disabled);
        if (enabled.length === 0) return;
        const at = enabled.findIndex(o => o.value === value);
        const next = enabled[(at + dir + enabled.length) % enabled.length];
        onChange(next.value);
    };

    return (
        <div
            className={`ui-segmented ${className}`.trim()}
            role="radiogroup"
            aria-label={ariaLabel}
            onKeyDown={e => {
                if (e.key === 'ArrowRight' || e.key === 'ArrowDown') { e.preventDefault(); move(1); }
                if (e.key === 'ArrowLeft' || e.key === 'ArrowUp') { e.preventDefault(); move(-1); }
            }}
        >
            {options.map(o => (
                <button
                    key={o.value}
                    type="button"
                    role="radio"
                    aria-checked={o.value === value}
                    disabled={o.disabled}
                    className="ui-segment"
                    onClick={() => onChange(o.value)}
                >
                    {o.icon}
                    {o.label}
                </button>
            ))}
        </div>
    );
}
