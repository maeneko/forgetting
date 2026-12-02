// Copyright (c) 2026 Ivan Vasilev
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.
import type { ReactNode } from 'react';

export interface KeyValueItem {
    label: ReactNode;
    value: ReactNode;
    mono?: boolean;
}

export interface KeyValueProps {
    items: KeyValueItem[];
    className?: string;
    ariaLabel?: string;
}

// Пары «подпись — значение»: технические данные моноширинным, значения справа.
export default function KeyValue({ items, className = '', ariaLabel }: KeyValueProps) {
    return (
        <dl className={`ui-kv ${className}`.trim()} aria-label={ariaLabel}>
            {items.map((it, i) => (
                <div className="ui-kv-row" key={i}>
                    <dt>{it.label}</dt>
                    <dd className={it.mono ? 'ui-mono' : undefined}>{it.value}</dd>
                </div>
            ))}
        </dl>
    );
}
