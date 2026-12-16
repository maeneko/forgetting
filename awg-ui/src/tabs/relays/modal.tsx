// Copyright (c) 2026 Ivan Vasilev
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.
// Оболочка модалок вкладки «Релеи» и блок подтверждения перевода точек входа
// в архив. Общая для релеев и секции «Amnezia Cascade».
import { useId, type ReactNode } from 'react';
import { Dialog } from '../../components/ui';
import { IcoClose } from '../../components/icons';
import { epKindText, type EntrypointBrief } from './common';

// Одинаковая ширина (как у node-modal), заголовок с крестиком, прокручиваемое тело и
// футер с действиями. На телефоне диалог занимает весь экран, как остальные длинные
// диалоги панели.
export function RelayModal({ title, onClose, children, footer, closeDisabled }: {
    title:    string;
    onClose:  () => void;
    children: ReactNode;
    footer:   ReactNode;
    /** Идёт запрос: не закрываем по крестику/подложке, чтобы не потерять результат. */
    closeDisabled?: boolean;
}) {
    const titleId = useId();

    return (
        <Dialog
            onClose={() => { if (!closeDisabled) onClose(); }}
            labelledBy={titleId}
            className="node-modal relay-modal"
            scrimClassName="node-scrim relay-scrim"
            closeOnScrim={!closeDisabled}
            closeOnEscape={!closeDisabled}
            bare
        >
            <header className="relay-modal-head">
                <h3 className="node-modal-title relay-modal-title" id={titleId}>{title}</h3>
                <button className="btn-icon relay-modal-x" aria-label="Закрыть" onClick={onClose}
                    disabled={closeDisabled}><IcoClose /></button>
            </header>
            <div className="relay-modal-body">{children}</div>
            <div className="node-modal-actions relay-modal-foot">{footer}</div>
        </Dialog>
    );
}

// Список точек входа из ответа 409: что именно уйдёт в архив, если подтвердить.
export function EntrypointList({ items }: { items: EntrypointBrief[] }) {
    if (items.length === 0) return null;
    return (
        <ul className="relay-ep-list">
            {items.map((e, i) => {
                const parts: string[] = [];
                if (e.slot) parts.push(`канал ${e.slot}`);
                if (e.kind) parts.push(epKindText(e.kind));
                if (e.label) parts.push(e.label);
                if (e.state === 'draining') parts.push('выводится');
                return (
                    <li className="relay-ep-item" key={e.id ?? i}>
                        <code className="relay-ep-addr">{e.host}:{e.port}</code>
                        {parts.length > 0 && <span className="relay-ep-meta">{parts.join(' · ')}</span>}
                    </li>
                );
            })}
        </ul>
    );
}

// Подтверждение 409: что случится и с какими точками входа. Кнопки — в футере модалки.
export function RetireConfirm({ text, entrypoints, note }: {
    text:        string;
    entrypoints: EntrypointBrief[];
    note?:       string;
}) {
    return (
        <div className="relay-confirm" role="alert">
            <p className="relay-confirm-title">Нужно подтверждение</p>
            <p className="relay-confirm-text">{text}</p>
            <EntrypointList items={entrypoints} />
            <p className="relay-confirm-note">
                {note ?? 'Точки входа перейдут в архив (retired) и перестанут выдаваться клиентам. Подтвердите, если это сделано осознанно.'}
            </p>
        </div>
    );
}
