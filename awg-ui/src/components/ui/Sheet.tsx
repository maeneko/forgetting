// Copyright (c) 2026 Ivan Vasilev
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.
import { useId, useRef, type ReactNode } from 'react';
import { createPortal } from 'react-dom';
import { IcoClose } from '../icons';
import { useModalLayer } from './useModalLayer';

export interface SheetProps {
    onClose: () => void;
    children: ReactNode;
    title?: string;
    label?: string;
    describedBy?: string;
    className?: string;
    footer?: ReactNode;
    closeOnScrim?: boolean;
    closeOnEscape?: boolean;
    returnFocusTo?: HTMLElement | null;
}

// Нижний лист: используется на телефоне для навигации и вложенных действий.
// Прижат к низу, с ручкой, safe-area и тем же focus trap, что у Dialog.
export default function Sheet({
    onClose,
    children,
    title,
    label,
    describedBy,
    className = '',
    footer,
    closeOnScrim = true,
    closeOnEscape = true,
    returnFocusTo,
}: SheetProps) {
    const panelRef = useRef<HTMLDivElement>(null);
    const titleId = useId();
    useModalLayer(panelRef, { onClose, closeOnEscape, returnFocusTo });

    return createPortal(
        <div
            className="ui-scrim ui-sheet-scrim"
            onClick={e => {
                if (closeOnScrim && e.target === e.currentTarget) onClose();
            }}
        >
            <div
                ref={panelRef}
                className={`ui-sheet ${className}`.trim()}
                role="dialog"
                aria-modal="true"
                aria-label={title ? undefined : label}
                aria-labelledby={title ? titleId : undefined}
                aria-describedby={describedBy}
                tabIndex={-1}
            >
                <span className="ui-sheet-handle" aria-hidden="true" />
                {title && (
                    <header className="ui-sheet-head">
                        <h2 className="ui-sheet-title" id={titleId}>{title}</h2>
                        <button type="button" className="btn-icon" aria-label="Закрыть" onClick={onClose}>
                            <IcoClose />
                        </button>
                    </header>
                )}
                <div className="ui-sheet-body">{children}</div>
                {footer && <footer className="ui-sheet-foot">{footer}</footer>}
            </div>
        </div>,
        document.body,
    );
}
