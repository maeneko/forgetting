// Copyright (c) 2026 Ivan Vasilev
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.
import { useEffect, useId, useRef, useState } from 'react';
import { MIN_NODE_VERSION, serversLabel, type NodeInfo } from '../lib/shared';
import { IcoChevronDown } from './icons';
import ServerBar from './ServerBar';
import ServerIp from './ServerIp';
import { StatusDot } from './ui';
import { usePresence } from './ui/usePresence';

export interface ServerSwitcherProps {
    nodes: NodeInfo[];
    serverId: number | null;
    hubEnabled: boolean;
    panelVersion: string | null;
    /** целевая версия обновления: у кого версия не ниже — кнопки обновления нет */
    updateTarget?: string | null;
    onSelect: (id: number) => void;
    onAdd: () => void;
    onJoin: (n: NodeInfo) => void;
    onDelete: (n: NodeInfo) => void;
    onSettings: (n: NodeInfo) => void;
    onRestartAwg: () => void;
    /** скопировать IP сервера (снэкбар показывает App) */
    onCopyIp: (ip: string) => void;
    restarting: boolean;
    showRestart?: boolean;
    onUpdateNode?: (n: NodeInfo) => void;
    updatingNodeIds?: number[];
    className?: string;
}

// Текущий сервер и выпадающий список. Один компонент на верхний бар телефона и на шапку
// страницы: у обоих одинаковые состояние, меню и доступность.
export default function ServerSwitcher({
    nodes,
    serverId,
    hubEnabled,
    panelVersion,
    updateTarget,
    onSelect,
    onAdd,
    onJoin,
    onDelete,
    onSettings,
    onRestartAwg,
    onCopyIp,
    restarting,
    showRestart = true,
    onUpdateNode,
    updatingNodeIds = [],
    className = '',
}: ServerSwitcherProps) {
    const [open, setOpen] = useState(false);
    const { mounted, state } = usePresence(open);
    const wrapRef = useRef<HTMLDivElement>(null);
    const menuId = useId();
    const current = nodes.find(n => n.id === serverId) ?? null;

    useEffect(() => {
        if (!open) return;
        const down = (e: MouseEvent) => {
            if (!wrapRef.current?.contains(e.target as Node)) setOpen(false);
        };
        const key = (e: KeyboardEvent) => { if (e.key === 'Escape') setOpen(false); };
        document.addEventListener('mousedown', down);
        document.addEventListener('keydown', key);
        return () => {
            document.removeEventListener('mousedown', down);
            document.removeEventListener('keydown', key);
        };
    }, [open]);

    const status = current ? (current.online ? 'online' : 'offline') : 'offline';
    // IP показываем (и даём скопировать) только когда сервер на связи и адрес известен:
    // у pending/offline/outdated его просто нет.
    const currentName = current ? (current.health?.server || current.name) : '';
    const currentIp = current && current.online && !current.pending && !current.outdated && !current.gen_outdated
        ? current.health?.ip ?? null
        : null;

    return (
        <div className={`server-select ${className}`.trim()} ref={wrapRef}>
            {/* Пилюля — обёртка, а не кнопка: внутри лежит подложка «открыть меню» на всю площадь,
                а адрес IP — обычный кликабельный текст поверх неё. Вложенной кнопки нет. */}
            <div className={`server-current${open ? ' server-current--open' : ''}`}>
                <button
                    type="button"
                    className="server-current-hit"
                    aria-expanded={open}
                    aria-controls={menuId}
                    aria-label={current ? `Сменить сервер: ${currentName}` : 'Выбрать сервер'}
                    onClick={() => setOpen(o => !o)}
                />
                <StatusDot status={status} />
                <span className="server-current-info">
                    <span className="server-card-name">
                        {current ? currentName : 'Сервер не выбран'}
                    </span>
                    {/* IP известен — это и есть цель копирования: клик кладёт адрес в буфер,
                        меню при этом не раскрывается. У pending/offline адреса нет. */}
                    {currentIp ? (
                        <ServerIp ip={currentIp} onCopy={onCopyIp} />
                    ) : (
                        <span className="server-card-ip">
                            {!current ? 'добавьте ноду'
                                : current.pending ? 'ждёт подключения'
                                : current.outdated ? `нужно обновить до ${MIN_NODE_VERSION}`
                                : current.gen_outdated ? 'нужен AWG 3.1'
                                : 'нет связи'}
                        </span>
                    )}
                </span>
                <span className="server-current-count">{serversLabel(nodes.length)}</span>
                <span className="server-current-caret"><IcoChevronDown /></span>
            </div>

            {mounted && (
                <div className="server-menu" id={menuId} aria-label="Серверы" data-state={state}>
                    <ServerBar
                        nodes={nodes}
                        serverId={serverId}
                        hubEnabled={hubEnabled}
                        panelVersion={panelVersion}
                        updateTarget={updateTarget}
                        onSelect={id => { onSelect(id); setOpen(false); }}
                        onAdd={() => { setOpen(false); onAdd(); }}
                        onJoin={n => { setOpen(false); onJoin(n); }}
                        onDelete={onDelete}
                        onSettings={n => { setOpen(false); onSettings(n); }}
                        onRestartAwg={onRestartAwg}
                        onCopyIp={onCopyIp}
                        restarting={restarting}
                        showRestart={showRestart}
                        onUpdateNode={onUpdateNode ? n => { setOpen(false); onUpdateNode(n); } : undefined}
                        updatingNodeIds={updatingNodeIds}
                    />
                </div>
            )}
        </div>
    );
}
