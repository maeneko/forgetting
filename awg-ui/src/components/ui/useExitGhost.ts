// Copyright (c) 2026 Ivan Vasilev
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.
import { useLayoutEffect, useRef, type RefObject } from 'react';

const EXIT_MS = 180;
const MIN_LIFE_MS = 50;

// Диалог/лист размонтирует родитель, поэтому CSS-анимация закрытия сама по себе
// не запустится. На выходе оставляем на 140–180 мс неподвижный клон подложки:
// он ничего не блокирует и не содержит обработчиков, только доигрывает fade/сдвиг.
// Клон не создаётся в StrictMode-«размонтировании» сразу после монтирования.
export function useExitGhost(ref: RefObject<HTMLElement>, enabled = true) {
    const mountedAt = useRef(0);

    useLayoutEffect(() => {
        mountedAt.current = performance.now();
    }, []);

    useLayoutEffect(() => {
        return () => {
            if (!enabled) return;
            if (performance.now() - mountedAt.current < MIN_LIFE_MS) return;
            if (window.matchMedia('(prefers-reduced-motion: reduce)').matches) return;

            const node = ref.current?.closest<HTMLElement>('.ui-scrim, .node-scrim, .qr-backdrop');
            if (!node) return;
            // Свайп-закрытие уже доиграло свой уход: клон с inline-сдвигом только
            // дёрнул бы лист вверх, поэтому второй анимации не нужно.
            if (node.dataset.exitGhost === 'none') return;

            const ghost = node.cloneNode(true) as HTMLElement;
            ghost.classList.add('ui-exit-ghost');
            ghost.setAttribute('aria-hidden', 'true');
            ghost.setAttribute('inert', '');
            document.body.appendChild(ghost);
            window.setTimeout(() => ghost.remove(), EXIT_MS);
        };
    }, [ref, enabled]);
}
