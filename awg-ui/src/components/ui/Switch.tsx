// Copyright (c) 2026 Ivan Vasilev
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.
export interface SwitchProps {
    on: boolean;
    onChange: (on: boolean) => void;
    label: string;
    disabled?: boolean;
    /** Компактная высота тач-цели (36 px вместо 44 px) — для плотных списков настроек. */
    compact?: boolean;
    className?: string;
}

// MD3 switch: дорожка 44×24 и бегунок внутри тач-цели 52×44 (compact — 52×36).
// Слой состояния рисуется по дорожке; на тач-устройствах цель всегда не меньше 44 px.
export default function Switch({
    on,
    onChange,
    label,
    disabled = false,
    compact = false,
    className = '',
}: SwitchProps) {
    return (
        <button
            type="button"
            role="switch"
            aria-checked={on}
            aria-label={label}
            className={`ui-switch${compact ? ' ui-switch--compact' : ''} ${className}`.trim()}
            disabled={disabled}
            onClick={() => onChange(!on)}
        >
            <span className="ui-switch-track" aria-hidden="true">
                <span className="ui-switch-thumb" />
            </span>
        </button>
    );
}
