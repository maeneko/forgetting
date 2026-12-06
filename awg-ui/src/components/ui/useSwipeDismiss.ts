// Copyright (c) 2026 Ivan Vasilev
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.
import { useEffect, useRef, type RefObject } from 'react';

// Свайп вниз по верхней зоне нижнего листа (телефон): лист идёт за пальцем,
// отпускание либо закрывает окно, либо плавно возвращает его на место.
//
// Жест живёт только при max-width: 599px — на десктопе обработчики простаивают.
// Начинается за ручку/заголовок (верхние ZONE px панели), а не за поля и контент:
// по ним работает обычная прокрутка. Прокрутка выигрывает и при движении вверх —
// touchmove гасим только тогда, когда палец явно пошёл вниз.

export interface SwipeDismissOptions {
    /** Вызывается, когда жест признан закрытием (лист уже уехал вниз). */
    onDismiss: () => void;
    enabled?: boolean;
    /** Подложка: пока лист тянут, она мягко теряет непрозрачность. */
    scrimRef?: RefObject<HTMLElement>;
}

const MOBILE_QUERY = '(max-width: 599px)';
const REDUCED_QUERY = '(prefers-reduced-motion: reduce)';

/** Верхняя зона панели (ручка + заголовок), за которую можно тянуть. */
const ZONE = 72;
/** Сдвиг, после которого отпускание закрывает лист. */
const THRESHOLD = 96;
/** Уверенная скорость вниз, px/мс. */
const VELOCITY = 0.55;
/** Ход до распознавания жеста (и до первого сдвига листа). */
const SLOP = 6;
const SNAP_MS = 220;
const CLOSE_MS = 180;
/** С чего свайп не начинается: ввод, кнопки, ссылки и собственные исключения. */
const INTERACTIVE = 'button, a, input, select, textarea, label, [contenteditable], [role="button"], [data-no-swipe]';

interface Drag {
    id: number;
    startX: number;
    startY: number;
    dy: number;
    height: number;
    dragging: boolean;
    samples: { y: number; t: number }[];
}

interface Rgba {
    r: number;
    g: number;
    b: number;
    a: number;
}

function parseRgba(raw: string): Rgba | null {
    const m = raw.match(/^rgba?\(\s*([\d.]+)[,\s]+([\d.]+)[,\s]+([\d.]+)(?:[,\s/]+([\d.]+))?\s*\)$/);
    if (!m) return null;
    return {
        r: Number(m[1]),
        g: Number(m[2]),
        b: Number(m[3]),
        a: m[4] === undefined ? 1 : Number(m[4]),
    };
}

export function useSwipeDismiss(ref: RefObject<HTMLElement>, options: SwipeDismissOptions) {
    const opts = useRef(options);
    opts.current = options;

    useEffect(() => {
        const root = ref.current;
        if (!root || !options.enabled) return;
        const panel: HTMLElement = root;

        let drag: Drag | null = null;
        let closing = false;
        let settleTimer = 0;
        let touchMoveBound = false;
        let base: Rgba | null = null;

        const scrim = () => (opts.current.scrimRef?.current ?? panel.parentElement) as HTMLElement | null;
        const mobile = () => window.matchMedia(MOBILE_QUERY).matches;
        const reduced = () => window.matchMedia(REDUCED_QUERY).matches;

        function baseColor(): Rgba | null {
            if (base) return base;
            const s = scrim();
            if (!s) return null;
            base = parseRgba(getComputedStyle(s).backgroundColor);
            return base;
        }

        function paint(d: Drag) {
            panel.style.transform = `translateY(${d.dy}px)`;
            const s = scrim();
            const c = baseColor();
            if (!s || !c) return;
            // Подложка гаснет, но не исчезает совсем — фон за листом не должен «прыгать».
            const fade = Math.max(0.3, 1 - (d.dy / Math.max(d.height, 1)) * 0.9);
            s.style.backgroundColor = `rgba(${c.r}, ${c.g}, ${c.b}, ${c.a * fade})`;
        }

        function swallowClick(e: Event) {
            e.stopPropagation();
            e.preventDefault();
        }

        function resetStyles() {
            window.clearTimeout(settleTimer);
            panel.style.transform = '';
            panel.style.transition = '';
            panel.classList.remove('ui-dialog--dragging');
            const s = scrim();
            if (s) {
                s.removeEventListener('click', swallowClick, true);
                s.style.backgroundColor = '';
                s.style.transition = '';
            }
        }

        function unbindTouchMove() {
            if (!touchMoveBound) return;
            panel.removeEventListener('touchmove', onTouchMove);
            touchMoveBound = false;
        }

        function velocity(d: Drag) {
            const now = performance.now();
            const recent = d.samples.filter(s => now - s.t <= 120);
            if (recent.length < 2) return 0;
            const first = recent[0];
            const last = recent[recent.length - 1];
            const dt = last.t - first.t;
            return dt > 0 ? (last.y - first.y) / dt : 0;
        }

        // Родитель мог не закрыть окно (например, ещё идёт запрос) — тогда лист
        // возвращаем на место, иначе он остался бы за нижней границей экрана.
        function guardStillOpen() {
            requestAnimationFrame(() => {
                if (!panel.isConnected) return;
                closing = false;
                resetStyles();
                const s = scrim();
                if (s) delete s.dataset.exitGhost;
            });
        }

        function settleBack() {
            const s = scrim();
            const c = baseColor();
            const ms = reduced() ? 0 : SNAP_MS;
            if (ms) {
                panel.style.transition = `transform ${ms}ms cubic-bezier(.2, .85, .3, 1)`;
                if (s) s.style.transition = `background-color ${ms}ms linear`;
            }
            panel.style.transform = 'translateY(0px)';
            if (s && c) s.style.backgroundColor = `rgba(${c.r}, ${c.g}, ${c.b}, ${c.a})`;
            settleTimer = window.setTimeout(() => {
                resetStyles();
                if (s) delete s.dataset.exitGhost;
            }, ms + 16);
        }

        function dismiss(d: Drag) {
            closing = true;
            const s = scrim();
            const height = Math.max(panel.getBoundingClientRect().height, d.dy + 24);
            // Уход уже проигран нашим сдвигом — useExitGhost не должен поверх него
            // тянуть лист обратно вверх (у него своя короткая анимация из текущей точки).
            if (s) s.dataset.exitGhost = 'none';
            // Пока лист уезжает, второй клик по подложке не должен закрывать его ещё раз.
            if (s) s.addEventListener('click', swallowClick, true);

            if (!reduced()) {
                panel.style.transition = `transform ${CLOSE_MS}ms cubic-bezier(.32, 0, .67, 0)`;
                panel.style.transform = `translateY(${height}px)`;
                if (s) {
                    const c = baseColor();
                    s.style.transition = `background-color ${CLOSE_MS}ms linear`;
                    if (c) s.style.backgroundColor = `rgba(${c.r}, ${c.g}, ${c.b}, 0)`;
                }
            }

            settleTimer = window.setTimeout(() => {
                // Трансформ не сбрасываем: если родитель закроет окно, лист исчезнет
                // уже за границей экрана, без кадра «вернулся на место».
                opts.current.onDismiss();
                guardStillOpen();
            }, reduced() ? 0 : CLOSE_MS + 10);
        }

        function canStart(target: EventTarget | null, clientY: number) {
            if (closing || drag) return false;
            if (!mobile()) return false;
            if (!(target instanceof Element) || !panel.contains(target)) return false;
            // Контент прокручен — ручки и заголовка в верхней зоне уже нет.
            if (panel.scrollTop > 1) return false;
            if (clientY - panel.getBoundingClientRect().top > ZONE) return false;
            return target.closest(INTERACTIVE) === null;
        }

        function onTouchMove(e: TouchEvent) {
            if (!drag || e.touches.length !== 1) return;
            const touch = e.touches[0];
            const dy = touch.clientY - drag.startY;
            const dx = Math.abs(touch.clientX - drag.startX);
            // Только явное движение вниз забираем у прокрутки; вверх и вбок — нет.
            if (drag.dragging || (dy > SLOP && dy > dx)) e.preventDefault();
        }

        function onPointerDown(e: PointerEvent) {
            if (!canStart(e.target, e.clientY)) return;
            if (!e.isPrimary) return;
            if (e.pointerType === 'mouse' && e.button !== 0) return;

            // В зоне ручки нет интерактивных элементов: гасим выделение заголовка.
            // На тач скролл от этого не блокируется (им управляет touchmove).
            if (e.pointerType === 'mouse') e.preventDefault();

            drag = {
                id: e.pointerId,
                startX: e.clientX,
                startY: e.clientY,
                dy: 0,
                height: panel.getBoundingClientRect().height,
                dragging: false,
                samples: [{ y: e.clientY, t: performance.now() }],
            };

            if (!touchMoveBound) {
                // Не passive: только так можно не отдать жест прокрутке, когда он наш.
                panel.addEventListener('touchmove', onTouchMove, { passive: false });
                touchMoveBound = true;
            }
        }

        function onPointerMove(e: PointerEvent) {
            if (!drag || drag.id !== e.pointerId) return;
            const dy = e.clientY - drag.startY;

            if (!drag.dragging) {
                if (dy <= 0) { drag = null; return; }               // вверх — пусть скроллит
                if (dy < SLOP) return;
                if (Math.abs(e.clientX - drag.startX) > dy) {       // вбок — не наш жест
                    drag = null;
                    return;
                }
                drag.dragging = true;
                panel.classList.add('ui-dialog--dragging');
                const s = scrim();
                if (s) s.dataset.exitGhost = 'none';
                try {
                    panel.setPointerCapture(e.pointerId);
                } catch { /* указатель уже мог уйти */ }
            }

            drag.dy = Math.max(0, dy);
            drag.samples.push({ y: e.clientY, t: performance.now() });
            if (drag.samples.length > 8) drag.samples.shift();
            paint(drag);
        }

        function onPointerUp(e: PointerEvent) {
            const d = drag;
            unbindTouchMove();
            if (!d || d.id !== e.pointerId) return;
            drag = null;
            if (panel.hasPointerCapture(d.id)) {
                try {
                    panel.releasePointerCapture(d.id);
                } catch { /* уже отпущен */ }
            }
            panel.classList.remove('ui-dialog--dragging');
            if (!d.dragging) return;

            const v = velocity(d);
            if (d.dy > THRESHOLD || (v > VELOCITY && d.dy > 12)) dismiss(d);
            else settleBack();
        }

        function onPointerCancel(e: PointerEvent) {
            const d = drag;
            unbindTouchMove();
            if (!d || d.id !== e.pointerId) return;
            drag = null;
            panel.classList.remove('ui-dialog--dragging');
            if (d.dragging) settleBack();
        }

        panel.addEventListener('pointerdown', onPointerDown);
        window.addEventListener('pointermove', onPointerMove);
        window.addEventListener('pointerup', onPointerUp);
        window.addEventListener('pointercancel', onPointerCancel);

        return () => {
            window.clearTimeout(settleTimer);
            unbindTouchMove();
            panel.removeEventListener('pointerdown', onPointerDown);
            window.removeEventListener('pointermove', onPointerMove);
            window.removeEventListener('pointerup', onPointerUp);
            window.removeEventListener('pointercancel', onPointerCancel);
            drag = null;
            panel.classList.remove('ui-dialog--dragging');
            panel.style.transform = '';
            panel.style.transition = '';
            const s = scrim();
            if (s) {
                s.removeEventListener('click', swallowClick, true);
                s.style.backgroundColor = '';
                s.style.transition = '';
            }
        };
    }, [ref, options.enabled]);
}
