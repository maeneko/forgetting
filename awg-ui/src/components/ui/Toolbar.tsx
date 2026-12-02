// Copyright (c) 2026 Ivan Vasilev
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.
import type { ReactNode } from 'react';

export interface ToolbarProps {
    children: ReactNode;
    ariaLabel?: string;
    className?: string;
}

// Панель над списком: поле, кнопки и подпись. Сохраняет общий .toolbar, чтобы адаптив
// (вертикально на телефоне) продолжал работать без дублирования правил.
export default function Toolbar({ children, ariaLabel, className = '' }: ToolbarProps) {
    return (
        <div className={`toolbar ui-toolbar ${className}`.trim()} role="group" aria-label={ariaLabel}>
            {children}
        </div>
    );
}
