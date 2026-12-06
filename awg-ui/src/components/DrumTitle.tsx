// Copyright (c) 2026 Ivan Vasilev
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.
import { useEffect, useState } from 'react';

// Заголовок-«барабан»: при смене текста старый уходит гранью барабана, новый выкатывается на его
// место. order — позиция вкладки в меню: дальше по списку — барабан крутится вверх, обратно — вниз.
// Первый показ — без анимации. Стили — App.css, «Заголовок-барабан».
export default function DrumTitle({ text, order }: { text: string; order: number }) {
    const [s, setS] = useState({ text, order, from: null as string | null, up: true, n: 0 });
    // Текст сменился — запоминаем прежний прямо в рендере, чтобы новый не мелькнул без анимации
    if (s.text !== text) setS({ text, order, from: s.text, up: order >= s.order, n: s.n + 1 });
    // После выхода старого текста убираем его из грида: иначе невидимый слой держит ширину
    // самого длинного прошлого названия и оставляет пустоту до плашки/соседних элементов.
    // Зависимости от s.n перезапускают таймер при быстрой смене, а проверка prev.from
    // не даёт старому таймеру очистить уже новый текст.
    const from = s.from;
    useEffect(() => {
        if (from === null) return;
        const t = setTimeout(() => {
            setS(prev => (prev.from === from ? { ...prev, from: null } : prev));
        }, 220);
        return () => clearTimeout(t);
    }, [from, s.n]);
    return (
        <span key={s.n} className={`drum${s.from !== null ? ` drum--roll drum--${s.up ? 'up' : 'down'}` : ''}`}>
            {s.from !== null && <span className="drum-out" aria-hidden="true">{s.from}</span>}
            <span className="drum-in">{text}</span>
        </span>
    );
}
