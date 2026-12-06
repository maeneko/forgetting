// Copyright (c) 2026 Ivan Vasilev
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.
import { useEffect, useState } from 'react';

export type PresenceState = 'open' | 'closed';

// Поповеры/меню размонтируются вместе с open=false, поэтому закрытие не успевает
// проиграть. Держим элемент смонтированным ещё motion-exit (140 мс) с data-state="closed":
// CSS доигрывает fade/сдвиг, а pointer-events в этом состоянии уже выключены.
export function usePresence(open: boolean, exitMs = 140): { mounted: boolean; state: PresenceState } {
    const [mounted, setMounted] = useState(open);

    useEffect(() => {
        if (open) {
            setMounted(true);
            return;
        }
        if (!mounted) return;
        const reduce = window.matchMedia('(prefers-reduced-motion: reduce)').matches;
        const timer = window.setTimeout(() => setMounted(false), reduce ? 0 : exitMs);
        return () => window.clearTimeout(timer);
    }, [open, mounted, exitMs]);

    return { mounted, state: open ? 'open' : 'closed' };
}
