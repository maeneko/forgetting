// Copyright (c) 2026 Ivan Vasilev
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.
import { useEffect, useState } from 'react';
import axios from 'axios';
import { apiFetch, copyText, type NodeInfo } from '../lib/shared';
import { IcoCopy } from './icons';
import { Dialog } from './ui';

interface Joined { id: number; name: string; join: string; expires_in: number }

// Добавление ноды: имя → одноразовая join-строка, которую выполняют на самой ноде
// (`awg-ctrl join …`). С `node` открывается сразу за новой строкой для уже
// созданной, но ещё не подключавшейся ноды.
export default function AddServerModal({ token, node, onClose, onChanged, showMsg }: {
    token:     string;
    node?:     NodeInfo;
    onClose:   () => void;
    onChanged: () => void;
    showMsg:   (text: string) => void;
}) {
    const [name, setName]     = useState('');
    const [busy, setBusy]     = useState(false);
    const [result, setResult] = useState<Joined | null>(null);
    const [error, setError]   = useState('');

    const call = async (fn: () => Promise<Joined>) => {
        setBusy(true); setError('');
        try { setResult(await fn()); onChanged(); }
        catch (e) { setError(axios.isAxiosError(e) ? e.response?.data?.error ?? 'Не удалось' : 'Не удалось'); }
        finally { setBusy(false); }
    };
    const create = () => call(() =>
        apiFetch('POST', '/ui/nodes', token, { name: name.trim(), host: window.location.hostname }));

    useEffect(() => {
        if (node) void call(() => apiFetch('POST', `/ui/nodes/${node.id}/join`, token, { host: window.location.hostname }));
        // eslint-disable-next-line react-hooks/exhaustive-deps
    }, []);

    const command = result ? `awg-ctrl join '${result.join}'` : '';

    return (
        <Dialog onClose={onClose} labelledBy="add-server-title">
            <h3 className="ui-dialog-title" id="add-server-title">
                {node ? `Подключение: ${node.name}` : 'Добавить сервер'}
            </h3>

            {!node && !result && (
                <>
                    <p className="ui-dialog-hint">
                        Нода — обычный сервер с установленным Forgetting. Она сама подключится к этой панели,
                        открывать на ней порты не нужно.
                    </p>
                    <input
                        className="field"
                        placeholder="Название сервера"
                        value={name}
                        maxLength={40}
                        autoFocus
                        onChange={e => setName(e.target.value)}
                        onKeyDown={e => e.key === 'Enter' && name.trim() && !busy && create()}
                    />
                </>
            )}

            {result && (
                <>
                    <p className="ui-dialog-hint">
                        Выполните на сервере «{result.name}» от root. Ссылка одноразовая и действует
                        {' '}{Math.round(result.expires_in / 60)} мин.
                    </p>
                    <code className="node-modal-cmd">{command}</code>
                    <p className="ui-dialog-hint">
                        Канал шифруется TLS с проверкой отпечатка сертификата этой панели: подменить ноду
                        или панель по дороге не выйдет.
                    </p>
                </>
            )}

            {error && <p className="login-error">{error}</p>}

            <div className="ui-dialog-actions">
                <button className="btn btn--text" onClick={onClose}>{result ? 'Готово' : 'Отмена'}</button>
                {result ? (
                    <button className="btn btn--tonal" onClick={() => copyText(command).then(() => showMsg('Команда скопирована'))}>
                        <IcoCopy /> Скопировать
                    </button>
                ) : !node && (
                    <button className="btn btn--primary" onClick={create} disabled={busy || !name.trim()}>
                        Создать
                    </button>
                )}
            </div>
        </Dialog>
    );
}
