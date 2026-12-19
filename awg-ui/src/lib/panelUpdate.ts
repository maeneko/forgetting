// Copyright (c) 2026 Ivan Vasilev
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.
// Обновление самой панели из интерфейса (общий хук для App и «Настройки → О панели»).
// Подтверждение — UpdateNodeModal с синтетическим локальным сервером #0; после запуска
// опрашиваем /ui/brand, пока панель не пропадёт (ошибка запроса) и снова не ответит
// (или не сменится версия), затем перезагружаем страницу.
import { useCallback, useEffect, useRef, useState } from 'react';
import { BRAND_FALLBACK, apiFetch, type Brand } from './shared';
import { getUpdateNoConfirm, requestUpdate, updateErrorText } from './update';

export function usePanelUpdate({ token, version, onBrand, showMsg }: {
    token:    string;
    version:  string;                    // версия панели до запуска (из /ui/brand)
    onBrand?: (brand: Brand) => void;    // свежий бренд из /ui/brand на каждом опросе
    showMsg:  (text: string) => void;
}) {
    const [confirm, setConfirm]   = useState(false);   // открыто подтверждение UpdateNodeModal
    const [updating, setUpdating] = useState(false);
    const sawDown                 = useRef(false);
    const startVersion            = useRef('');
    const reloadTimer             = useRef<number | undefined>(undefined);
    const onBrandRef              = useRef(onBrand);
    onBrandRef.current = onBrand;

    const close = useCallback(() => setConfirm(false), []);
    const start = useCallback(() => {
        setConfirm(false);
        sawDown.current = false;
        startVersion.current = version || '';
        setUpdating(true);
        showMsg('Обновление панели запущено — страница перезагрузится после перезапуска');
    }, [version, showMsg]);
    // «Больше не спрашивать»: запускаем обновление панели сразу, без диалога;
    // ошибку показываем тостом и состояние обновления не включаем.
    const open = useCallback(() => {
        if (updating) return;
        if (!getUpdateNoConfirm()) { setConfirm(true); return; }
        requestUpdate(token, { kind: 'panel' }).then(start).catch(e => showMsg(updateErrorText(e)));
    }, [token, updating, start, showMsg]);

    useEffect(() => {
        if (!updating) return;
        // Сессия закончилась (выход/протух токен) — опрос прекращаем, кнопка снова доступна.
        if (!token) { setUpdating(false); return; }
        let alive = true;
        let timer = 0;
        let deadline = 0;
        const stop = () => {
            window.clearInterval(timer);
            window.clearTimeout(deadline);
        };
        const finish = (v: string) => {
            if (!alive) return;
            alive = false;
            stop();
            setUpdating(false);
            showMsg(`Панель обновлена${v ? ` до v${v}` : ''} — перезагружаю страницу`);
            reloadTimer.current = window.setTimeout(() => location.reload(), 1500);
        };
        const tick = () => {
            apiFetch('GET', '/ui/brand', token).then(data => {
                if (!alive) return;
                const v = data.version || '';
                onBrandRef.current?.({
                    brand: data.brand || BRAND_FALLBACK, channel: data.channel || '', version: v,
                    can_update: data.can_update === true,
                });
                if (sawDown.current || v !== startVersion.current) finish(v);
            }).catch(() => { if (alive) sawDown.current = true; });
        };
        // Первый опрос сразу: в моке панель «падает» уже в момент 202, в жизни — чуть позже.
        tick();
        timer = window.setInterval(tick, 2500);
        deadline = window.setTimeout(() => {
            if (!alive) return;
            alive = false;
            stop();
            setUpdating(false);
            showMsg('Панель не перезапустилась за 5 минут — проверьте её на сервере');
        }, 300_000);
        return () => { alive = false; stop(); };
    }, [updating, token, showMsg]);

    useEffect(() => () => { window.clearTimeout(reloadTimer.current); }, []);

    return { confirm, open, close, updating, start };
}
