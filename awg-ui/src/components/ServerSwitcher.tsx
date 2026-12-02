// Copyright (c) 2026 Ivan Vasilev
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.
import { useEffect, useId, useRef, useState } from 'react';
import { MIN_NODE_VERSION, serversLabel, type NodeInfo } from '../lib/shared';
import { IcoChevronDown } from './icons';
import ServerBar from './ServerBar';
import { StatusDot } from './ui';

export interface ServerSwitcherProps {
    nodes: NodeInfo[];
    serverId: number | null;
    hubEnabled: boolean;
    panelVersion: string | null;
    onSelect: (id: number) => void;
    onAdd: () => void;
    onJoin: (n: NodeInfo) => void;
    onDelete: (n: NodeInfo) => void;
    onSettings: (n: NodeInfo) => void;
    onRestartAwg: () => void;
    restarting: boolean;
    showRestart?: boolean;
    className?: string;
}

// Текущий сервер и выпадающий список. Один компонент на верхний бар телефона и на шапку
// страницы: у обоих одинаковые состояние, меню и доступность.
export default function ServerSwitcher({
    nodes,
    serverId,
    hubEnabled,
    panelVersion,
    onSelect,
    onAdd,
    onJoin,
    onDelete,
    onSettings,
    onRestartAwg,
    restarting,
    showRestart = true,
    className = '',
}: ServerSwitcherProps) {
    const [open, setOpen] = useState(false);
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

    return (
        <div className={`server-select ${className}`.trim()} ref={wrapRef}>
            <button
                type="button"
                className={`server-current${open ? ' server-current--open' : ''}`}
                aria-expanded={open}
                aria-controls={menuId}
                onClick={() => setOpen(o => !o)}
            >
                <StatusDot status={status} />
                <span className="server-current-info">
                    <span className="server-card-name">
                        {current ? (current.health?.server || current.name) : 'Сервер не выбран'}
                    </span>
                    <span className="server-card-ip">
                        {!current ? 'добавьте ноду'
                            : current.pending ? 'ждёт подключения'
                            : current.outdated ? `нужно обновить до ${MIN_NODE_VERSION}`
                            : !current.online ? 'нет связи'
                            : current.health?.ip}
                    </span>
                </span>
                <span className="server-current-count">{serversLabel(nodes.length)}</span>
                <span className="server-current-caret"><IcoChevronDown /></span>
            </button>

            {open && (
                <div className="server-menu" id={menuId} aria-label="Серверы">
                    <ServerBar
                        nodes={nodes}
                        serverId={serverId}
                        hubEnabled={hubEnabled}
                        panelVersion={panelVersion}
                        onSelect={id => { onSelect(id); setOpen(false); }}
                        onAdd={() => { setOpen(false); onAdd(); }}
                        onJoin={n => { setOpen(false); onJoin(n); }}
                        onDelete={onDelete}
                        onSettings={n => { setOpen(false); onSettings(n); }}
                        onRestartAwg={onRestartAwg}
                        restarting={restarting}
                        showRestart={showRestart}
                    />
                </div>
            )}
        </div>
    );
}
