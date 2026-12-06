// Copyright (c) 2026 Ivan Vasilev
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.
import { useRef, type ReactNode } from 'react';
import { createPortal } from 'react-dom';
import { useModalLayer } from './useModalLayer';
import { useExitGhost } from './useExitGhost';
import { useSwipeDismiss } from './useSwipeDismiss';

export interface DialogProps {
    onClose: () => void;
    children: ReactNode;
    /** aria-labelledby: id заголовка внутри диалога. */
    labelledBy?: string;
    /** aria-label: если заголовка-элемента нет. */
    label?: string;
    describedBy?: string;
    role?: 'dialog' | 'alertdialog';
    /** Дополнительный класс панели (например, готовая ширина вкладки). */
    className?: string;
    /** Дополнительный класс подложки. */
    scrimClassName?: string;
    /** Не навешивать стили примитива: старый диалог приносит свои классы (node-modal/qr-card). */
    bare?: boolean;
    /** Клик по подложке закрывает. По умолчанию да. */
    closeOnScrim?: boolean;
    /** Свайп вниз за верхнюю зону листа закрывает его на телефоне. По умолчанию да. */
    closeOnSwipe?: boolean;
    /** Escape закрывает. По умолчанию да. */
    closeOnEscape?: boolean;
    /** Куда вернуть фокус после закрытия. */
    returnFocusTo?: HTMLElement | null;
}

// Модальный диалог: портал в body, focus trap, Escape, возврат фокуса и блокировка прокрутки.
// На телефоне примитив сам становится нижним листом; старые диалоги (bare) сохраняют свою вёрстку.
export default function Dialog({
    onClose,
    children,
    labelledBy,
    label,
    describedBy,
    role = 'dialog',
    className = '',
    scrimClassName = '',
    bare = false,
    closeOnScrim = true,
    closeOnSwipe = true,
    closeOnEscape = true,
    returnFocusTo,
}: DialogProps) {
    const scrimRef = useRef<HTMLDivElement>(null);
    const panelRef = useRef<HTMLDivElement>(null);
    useModalLayer(panelRef, { onClose, closeOnEscape, returnFocusTo });
    useExitGhost(panelRef);
    // Старые диалоги (bare) на телефоне не превращаются в лист — им свайп не нужен.
    useSwipeDismiss(panelRef, { onDismiss: onClose, enabled: !bare && closeOnSwipe, scrimRef });

    const scrim = bare ? scrimClassName : ['ui-scrim', scrimClassName].filter(Boolean).join(' ');
    const panel = [bare ? '' : 'ui-dialog', className].filter(Boolean).join(' ');

    return createPortal(
        <div
            ref={scrimRef}
            className={scrim}
            onClick={e => {
                if (closeOnScrim && e.target === e.currentTarget) onClose();
            }}
        >
            <div
                ref={panelRef}
                className={panel}
                role={role}
                aria-modal="true"
                aria-label={labelledBy ? undefined : label}
                aria-labelledby={labelledBy}
                aria-describedby={describedBy}
                tabIndex={-1}
            >
                {children}
            </div>
        </div>,
        document.body,
    );
}
