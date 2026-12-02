// Copyright (c) 2026 Ivan Vasilev
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.
import type { ReactNode } from 'react';

export interface EmptyStateProps {
    title: ReactNode;
    text?: ReactNode;
    icon?: ReactNode;
    actions?: ReactNode;
    className?: string;
}

// Пустое состояние: объясняет, почему здесь ничего нет, и что с этим делать.
export default function EmptyState({ title, text, icon, actions, className = '' }: EmptyStateProps) {
    return (
        <div className={`ui-empty ${className}`.trim()} role="status">
            {icon && <span className="ui-empty-icon" aria-hidden="true">{icon}</span>}
            <p className="ui-empty-title">{title}</p>
            {text && <p className="ui-empty-text">{text}</p>}
            {actions && <div className="ui-empty-actions">{actions}</div>}
        </div>
    );
}
