// Copyright (c) 2026 Ivan Vasilev
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.
import type { ReactNode } from 'react';

export interface LoadStateProps {
    title?: ReactNode;
    text?: ReactNode;
    /** warm — «сервер не на связи»: данные могут вернуться, это не красная ошибка. */
    tone?: 'default' | 'warm';
    actions?: ReactNode;
    className?: string;
    role?: 'status' | 'alert';
}

// Состояние вместо списка: «здесь нет VPN», «сервер не на связи», сбой загрузки.
// Занимает место списка, чтобы «нет данных» и «правда ноль» не читались одинаково.
export default function LoadState({
    title,
    text,
    tone = 'default',
    actions,
    className = '',
    role = 'status',
}: LoadStateProps) {
    return (
        <div
            className={`ui-load-state ui-load-state--${tone} ${className}`.trim()}
            role={role}
        >
            {title && <p className="ui-load-state-title">{title}</p>}
            {text && <p className="ui-load-state-text">{text}</p>}
            {actions}
        </div>
    );
}
