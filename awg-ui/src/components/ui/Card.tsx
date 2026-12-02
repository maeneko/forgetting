// Copyright (c) 2026 Ivan Vasilev
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.
import type { ReactNode } from 'react';

export interface CardProps {
    children: ReactNode;
    title?: ReactNode;
    hint?: ReactNode;
    actions?: ReactNode;
    /** default — рабочая карточка; sunken — вложенный блок; accent — выбранное/важное. */
    tone?: 'default' | 'sunken' | 'accent';
    className?: string;
}

// Карточка-контейнер: тональная поверхность и крупное скругление вместо тени.
export default function Card({ children, title, hint, actions, tone = 'default', className = '' }: CardProps) {
    return (
        <section className={`ui-card ui-card--${tone} ${className}`.trim()}>
            {(title || hint || actions) && (
                <header className="ui-card-head">
                    <div className="ui-card-titles">
                        {title && <span className="ui-card-title">{title}</span>}
                        {hint && <span className="ui-card-hint">{hint}</span>}
                    </div>
                    {actions && <div className="ui-card-actions">{actions}</div>}
                </header>
            )}
            {children}
        </section>
    );
}
