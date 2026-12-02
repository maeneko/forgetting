// Copyright (c) 2026 Ivan Vasilev
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.
import type { ReactNode } from 'react';

export type Status = 'online' | 'offline' | 'warning' | 'error';

const LABEL: Record<Status, string> = {
    online: 'на связи',
    offline: 'нет связи',
    warning: 'внимание',
    error: 'ошибка',
};

export interface StatusDotProps {
    status: Status;
    /** Видимое слово рядом с точкой. Без него точка получает aria-label. */
    label?: ReactNode;
    className?: string;
    title?: string;
}

// Статус всегда озвучен: либо словом рядом, либо aria-label у точки.
export default function StatusDot({ status, label, className = '', title }: StatusDotProps) {
    if (label !== undefined) {
        return (
            <span className={`ui-status ${className}`.trim()} data-status={status} title={title}>
                <span className="ui-status-dot" aria-hidden="true" />
                <span className="ui-status-label">{label}</span>
            </span>
        );
    }
    return (
        <span
            className={`ui-status ${className}`.trim()}
            data-status={status}
            role="img"
            aria-label={LABEL[status]}
            title={title ?? LABEL[status]}
        >
            <span className="ui-status-dot" aria-hidden="true" />
        </span>
    );
}
