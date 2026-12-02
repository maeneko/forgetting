// Copyright (c) 2026 Ivan Vasilev
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.
import { useEffect, useRef, type RefObject } from 'react';

// Общий слой модального окна: блокировка прокрутки, фокус-трап, Escape и возврат фокуса.
// Вынесен из Dialog/Sheet, чтобы оба примитива вели себя одинаково.

const FOCUSABLE = [
    'a[href]',
    'button:not([disabled])',
    'input:not([disabled])',
    'select:not([disabled])',
    'textarea:not([disabled])',
    '[tabindex]:not([tabindex="-1"])',
].join(',');

// Блокировка прокрутки считается по слоям: вложенный лист не разблокирует страницу раньше времени.
let lockDepth = 0;
let saved: { body: string; main: string | null; mainEl: HTMLElement | null } | null = null;

function lockScroll() {
    if (lockDepth++ > 0) return;
    const mainEl = document.querySelector<HTMLElement>('.main');
    saved = {
        body: document.body.style.overflow,
        main: mainEl ? mainEl.style.overflow : null,
        mainEl,
    };
    document.body.style.overflow = 'hidden';
    if (mainEl) mainEl.style.overflow = 'hidden';
}

function unlockScroll() {
    if (--lockDepth > 0) return;
    if (!saved) return;
    document.body.style.overflow = saved.body;
    if (saved.mainEl && saved.main !== null) saved.mainEl.style.overflow = saved.main;
    saved = null;
}

const visible = (el: HTMLElement) => el.getClientRects().length > 0;

export interface ModalLayerOptions {
    onClose: () => void;
    closeOnEscape?: boolean;
    /** Куда вернуть фокус. По умолчанию — элемент, который был активен при открытии. */
    returnFocusTo?: HTMLElement | null;
}

export function useModalLayer(ref: RefObject<HTMLElement>, options: ModalLayerOptions) {
    // Колбэк и настройки читаем через ref: их смена не должна перезапускать трап и
    // возвращать фокус посреди работы (например, когда календарь внутри диалога открыт).
    const opts = useRef(options);
    opts.current = options;

    useEffect(() => {
        const panel = ref.current;
        if (!panel) return;

        const previous = document.activeElement as HTMLElement | null;
        lockScroll();

        const focusables = () => [...panel.querySelectorAll<HTMLElement>(FOCUSABLE)]
            .filter(el => visible(el) && el.getAttribute('aria-hidden') !== 'true');

        // autoFocus уже мог поставить фокус в поле — тогда не перебиваем его.
        const raf = requestAnimationFrame(() => {
            if (panel.contains(document.activeElement)) return;
            const first = focusables()[0];
            (first ?? panel).focus({ preventScroll: true });
        });

        const onKey = (e: KeyboardEvent) => {
            if (e.defaultPrevented) return;
            const active = document.activeElement as HTMLElement | null;

            if (e.key === 'Escape') {
                if (!opts.current.closeOnEscape) return;
                // Открытый поверх диалога календарь — отдельный role="dialog": Esc закрывает
                // только его, а не модалку под ним.
                const other = active?.closest<HTMLElement>('[role="dialog"]');
                if (other && other !== panel && !panel.contains(other)) return;
                e.preventDefault();
                opts.current.onClose();
                return;
            }

            if (e.key !== 'Tab') return;
            // Фокус ушёл во вложенный портал (календарь) — не тянем его назад.
            if (!active || !panel.contains(active)) return;

            const list = focusables();
            if (list.length === 0) {
                e.preventDefault();
                panel.focus();
                return;
            }
            const first = list[0], last = list[list.length - 1];
            if (!e.shiftKey && active === last) {
                e.preventDefault();
                first.focus();
            } else if (e.shiftKey && (active === first || active === panel)) {
                e.preventDefault();
                last.focus();
            }
        };

        document.addEventListener('keydown', onKey);

        return () => {
            cancelAnimationFrame(raf);
            document.removeEventListener('keydown', onKey);
            unlockScroll();
            const target = opts.current.returnFocusTo ?? previous;
            // Кнопка-открыватель могла исчезнуть вместе с меню — тогда фокус просто не трогаем.
            requestAnimationFrame(() => {
                if (target?.isConnected) target.focus?.({ preventScroll: true });
            });
        };
    }, [ref]);
}
