// Copyright (c) 2026 Ivan Vasilev
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.
import type { ReactNode } from 'react';

export type ChipTone = 'neutral' | 'success' | 'warning' | 'error' | 'accent';

export interface ChipProps {
    children: ReactNode;
    tone?: ChipTone;
    /** Точка слева. Цвет чипа и так несёт смысл, но точка помогает в списках. */
    dot?: boolean;
    className?: string;
    title?: string;
}

// Тональный чип: фон роли, текст on-роли, при желании — точка статуса.
export default function Chip({ children, tone = 'neutral', dot = false, className = '', title }: ChipProps) {
    return (
        <span className={`ui-chip ui-chip--${tone} ${className}`.trim()} title={title}>
            {dot && <span className="ui-chip-dot" aria-hidden="true" />}
            {children}
        </span>
    );
}
