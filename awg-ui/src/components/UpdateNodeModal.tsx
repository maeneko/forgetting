// Copyright (c) 2026 Ivan Vasilev
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.
import { useId, useState } from 'react';
import axios from 'axios';
import { apiFetch, type NodeInfo } from '../lib/shared';
import { IcoRefresh } from './icons';
import { Dialog } from './ui';

// Подтверждение обновления удалённой ноды по WSS: после согласия панель шлёт команду агенту,
// тот запускает установщик и перезапускает сервисы — связь с нодой на пару минут пропадает.
// Ошибку сервера (409 «не в сети», «агент не поддерживает» и т.п.) показываем прямо в диалоге.
export default function UpdateNodeModal({ token, node, onClose, onStarted }: {
    token:     string;
    node:      NodeInfo;
    onClose:   () => void;
    onStarted: () => void;
}) {
    const [busy, setBusy]   = useState(false);
    const [error, setError] = useState('');
    const titleId = useId();
    const textId  = useId();
    const name = node.health?.server || node.name;

    const close = () => { if (!busy) onClose(); };

    const run = async () => {
        if (busy) return;
        setBusy(true);
        setError('');
        try {
            await apiFetch('POST', `/ui/nodes/${node.id}/update`, token);
            onStarted();
        } catch (e) {
            setError(axios.isAxiosError(e)
                ? e.response?.data?.error ?? 'Не удалось запустить обновление'
                : 'Не удалось запустить обновление');
            setBusy(false);
        }
    };

    return (
        <Dialog onClose={close} labelledBy={titleId} describedBy={textId} role="alertdialog">
            <h3 className="ui-dialog-title" id={titleId}>Обновить ноду «{name}»?</h3>
            <p className="ui-dialog-text" id={textId}>
                На ноде запустится установщик и обновит Forgetting до версии панели. Сервисы ноды
                перезапустятся, поэтому связь с ней оборвётся на пару минут — нода сама
                переподключится, когда обновление закончится.
            </p>
            <p className="ui-dialog-hint">
                Пока идёт обновление, нода недоступна в панели, а VPN-клиенты на ней могут
                кратковременно потерять соединение.
            </p>
            {error && <p className="login-error" role="alert">{error}</p>}
            <div className="ui-dialog-actions">
                <button type="button" className="btn btn--text" onClick={close} disabled={busy}>Отмена</button>
                <button
                    type="button"
                    className={`btn btn--primary${busy ? ' is-busy' : ''}`}
                    onClick={() => void run()}
                    disabled={busy}
                >
                    <IcoRefresh /> {busy ? 'Запуск…' : 'Обновить'}
                </button>
            </div>
        </Dialog>
    );
}
