// Copyright (c) 2026 Ivan Vasilev
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.

// IP сервера сам по себе — цель копирования: обычный текст, без кнопки, фона и рамки.
// Клик по нему (или Enter/Space с клавиатуры) кладёт адрес в буфер, но не выбирает сервер
// и не раскрывает меню — в карточке-строке для этого гасим всплытие.
// Снэкбар показывает App: сам компонент ничего не знает про сообщения.
export default function ServerIp({ ip, onCopy, className = 'server-card-ip', stopPropagation = false }: {
    ip: string;
    onCopy: (ip: string) => void;
    className?: string;
    /** внутри role="button" (карточка сервера в меню): клик и Enter не должны выбирать сервер */
    stopPropagation?: boolean;
}) {
    return (
        <span
            className={`${className} server-ip`}
            role="button"
            tabIndex={0}
            title="Скопировать IP"
            onClick={e => {
                if (stopPropagation) e.stopPropagation();
                onCopy(ip);
            }}
            onKeyDown={e => {
                if (e.key !== 'Enter' && e.key !== ' ') return;
                e.preventDefault();
                if (stopPropagation) e.stopPropagation();
                onCopy(ip);
            }}
        >
            {ip}
        </span>
    );
}
