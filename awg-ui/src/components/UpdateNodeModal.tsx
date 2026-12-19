// Copyright (c) 2026 Ivan Vasilev
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.
import { useId, useState } from 'react';
import { type NodeInfo, type RelayInfo } from '../lib/shared';
import { getUpdateNoConfirm, requestUpdate, setUpdateNoConfirm, updateErrorText } from '../lib/update';
import { IcoRefresh } from './icons';
import { Dialog } from './ui';

// Подтверждение обновления удалённой ноды/релея (и самой панели для локального #0):
// при запуске панель шлёт команду агенту (или установщику панели), сервисы
// перезапускаются — связь на пару минут пропадает. Галочка «Больше не спрашивать»
// запоминается в браузере только после успешного запуска: при следующем обновлении
// его кнопка (в App / «Релеях» / у бренда) сразу шлёт запрос без этого окна.
// Ошибку сервера (409 «не в сети», «уже запущено» и т.п.) показываем прямо в диалоге.
type UpdateNodeModalProps = {
    token:     string;
    onClose:   () => void;
    onStarted: () => void;
} & (
    | { kind?: 'node'; node: NodeInfo }
    | { kind: 'relay'; node: Pick<RelayInfo, 'id' | 'name'> }
);

export default function UpdateNodeModal(props: UpdateNodeModalProps) {
    const { token, onClose, onStarted } = props;
    const relayMode = props.kind === 'relay';
    const target = props.node;
    const info: NodeInfo | null = relayMode ? null : (target as NodeInfo);
    const [busy, setBusy]       = useState(false);
    const [error, setError]     = useState('');
    const [noConfirm, setNoConfirm] = useState(getUpdateNoConfirm);
    const titleId = useId();
    const textId  = useId();
    const name = info?.health?.server || target.name;
    const local = !!info?.local;

    const close = () => { if (!busy) onClose(); };

    const run = async () => {
        if (busy) return;
        setBusy(true);
        setError('');
        try {
            // Локальный #0 обновляется не по WSS (там он 404): сама панель запускает установщик.
            await requestUpdate(token, local
                ? { kind: 'panel' }
                : relayMode
                    ? { kind: 'relay', id: target.id }
                    : { kind: 'node', id: target.id });
            // Выбор «Больше не спрашивать» сохраняем только после успешного запуска:
            // снятая галочка убирает ключ, ошибка не меняет прежнее решение.
            setUpdateNoConfirm(noConfirm);
            onStarted();
        } catch (e) {
            setError(updateErrorText(e));
            setBusy(false);
        }
    };

    return (
        <Dialog onClose={close} labelledBy={titleId} describedBy={textId} role="alertdialog">
            <h3 className="ui-dialog-title" id={titleId}>
                {local
                    ? `Обновить панель «${name}»?`
                    : relayMode
                        ? `Обновить релей «${name}»?`
                        : `Обновить ноду «${name}»?`}
            </h3>
            {local ? (
                <>
                    <p className="ui-dialog-text" id={textId}>
                        Установщик обновит Forgetting и перезапустит сервисы панели (и VPN, если он
                        установлен на этом сервере). Панель станет недоступна на пару минут — страница
                        перезагрузится автоматически, когда обновление закончится.
                    </p>
                    <p className="ui-dialog-hint">
                        Настройки, ключи и пользователи сохранятся. VPN-клиенты могут кратковременно
                        потерять соединение.
                    </p>
                </>
            ) : relayMode ? (
                <>
                    <p className="ui-dialog-text" id={textId}>
                        На релее запустится установщик и обновит Forgetting до версии панели. Сервисы
                        релея перезапустятся, поэтому связь с ним оборвётся на пару минут — релей сам
                        переподключится, когда обновление закончится.
                    </p>
                    <p className="ui-dialog-hint">
                        Пока идёт обновление, релей недоступен в панели, а VPN-клиенты, идущие через
                        него, могут кратковременно потерять соединение. Настройки и привязки сохранятся.
                    </p>
                </>
            ) : (
                <>
                    <p className="ui-dialog-text" id={textId}>
                        На ноде запустится установщик и обновит Forgetting до версии панели. Сервисы ноды
                        перезапустятся, поэтому связь с ней оборвётся на пару минут — нода сама
                        переподключится, когда обновление закончится.
                    </p>
                    <p className="ui-dialog-hint">
                        Пока идёт обновление, нода недоступна в панели, а VPN-клиенты на ней могут
                        кратковременно потерять соединение.
                    </p>
                </>
            )}
            <label className="update-check">
                <input
                    type="checkbox"
                    checked={noConfirm}
                    disabled={busy}
                    onChange={e => setNoConfirm(e.target.checked)}
                />
                <span className="update-check-text">
                    <b>Больше не спрашивать</b>
                    <span className="update-check-hint">
                        Запускать обновления сразу, без подтверждения. Вернуть подтверждение
                        можно в «Настройки → О панели».
                    </span>
                </span>
            </label>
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
