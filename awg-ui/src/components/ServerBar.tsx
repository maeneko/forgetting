// Copyright (c) 2026 Ivan Vasilev
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.
import { type NodeInfo, genLabel, cmpVersion, needsUpdate, MIN_NODE_VERSION, MIN_AWG_GEN } from '../lib/shared';
import { IcoRefresh, IcoPlus, IcoTrash, IcoCopy, IcoSettings } from './icons';

import ServerIp from './ServerIp';

// Сервер-бар: карточки серверов (core-локальный и ноды) + «Добавить сервер» и
// (на мобильной) перезапуск AWG под ними. Общий для вкладок — показывает
// серверы, между которыми переключается содержимое вкладки (пиры / абоненты).
// Версия Forgetting на сервере, три состояния: совпадает с панелью — нейтральный чип; нода отстаёт
// от панели (но не старше MIN_NODE_VERSION) или новее неё — жёлтый, стоит обновить; старше
// MIN_NODE_VERSION или не сообщает версию (агент старше 0.3.4) — красный: хаб такую ноду не подключает.
function versionChip(n: NodeInfo, panel: string | null) {
    if (n.pending) return null;
    let tip = '', level: '' | 'warn' | 'bad' = '';
    if (!n.version) {
        level = 'bad';
        tip = `Версия неизвестна: нода старше 0.3.4, панель с ней не работает — обнови её до ${MIN_NODE_VERSION} (install.sh → «Обновить»)`;
    } else if (!n.local && cmpVersion(n.version, MIN_NODE_VERSION) < 0) {
        level = 'bad';
        tip = `Слишком старая версия: панель с ней не работает, нужна не ниже ${MIN_NODE_VERSION} — обнови ноду (install.sh → «Обновить»)`;
    } else if (panel && !n.local) {
        const d = cmpVersion(n.version, panel);
        if (d < 0) { level = 'warn'; tip = `Устарела: панель на ${panel} — обнови ноду (install.sh → «Обновить»)`; }
        else if (d > 0) { level = 'warn'; tip = `Нода новее панели (${panel}) — обнови панель`; }
    }
    const chip = (
        <span className={`chip server-ver-chip${level ? ` server-ver-chip--${level}` : ''}`}>
            {n.version ? `v${n.version}` : 'v?.?.?'}
        </span>
    );
    return tip ? <span className="tip-wrap server-gen-wrap" data-tip={tip}>{chip}</span> : chip;
}

export default function ServerBar({
    nodes, serverId, hubEnabled, panelVersion, updateTarget, onSelect, onAdd, onJoin, onDelete, onSettings,
    onRestartAwg, onCopyIp, restarting, showRestart = true,
    onUpdateNode, updatingNodeIds = [],
}: {
    nodes: NodeInfo[];
    panelVersion: string | null;
    /** целевая версия обновления: у кого версия не ниже — кнопки обновления нет */
    updateTarget?: string | null;
    serverId: number | null;
    hubEnabled: boolean;
    onSelect: (id: number) => void;
    onAdd: () => void;
    onJoin: (n: NodeInfo) => void;
    onDelete: (n: NodeInfo) => void;
    onSettings: (n: NodeInfo) => void;
    onRestartAwg: () => void;
    onCopyIp: (ip: string) => void;
    restarting: boolean;
    showRestart?: boolean;
    /** запустить обновление сервера: удалённой ноды по WSS или самой панели у локального #0 (спрашивает подтверждение) */
    onUpdateNode?: (n: NodeInfo) => void;
    /** id нод, на которых уже запущено обновление: кнопка заблокирована до переподключения */
    updatingNodeIds?: number[];
}) {
    return (
        <div className="server-bar">
            {nodes.map(n => {
                const h = n.health;
                const active = n.id === serverId;
                const updating = updatingNodeIds.includes(n.id);
                // Есть ли куда обновляться: у локального #0 — сама панель (её версия против цели),
                // у ноды — версия сервера. Версия равна цели или новее — кнопки обновления нет.
                const hasUpdate = n.local
                    ? needsUpdate(panelVersion, updateTarget)
                    : needsUpdate(n.version, updateTarget);
                // Во время уже запущенного обновления кнопка остаётся (заблокирована), даже если
                // нода пропала с сети или версия уже сменилась до снятия пометки.
                const showUpdate = updating || (!!n.can_update && hasUpdate && !!onUpdateNode);
                // Версия отстала от цели или нода старше MIN_NODE_VERSION — кнопка обновления
                // становится заметнее (жёлтая заливка), чтобы это было первое, что видно.
                const versionBehind = !n.local && !n.pending && needsUpdate(n.version, updateTarget);
                const updateHighlight = !!n.outdated || versionBehind;
                return (
                    <div
                        key={n.id}
                        className={`server-card server-card--${active ? 'active' : 'inactive'}`}
                        role="button"
                        tabIndex={0}
                        aria-pressed={active}
                        onClick={() => onSelect(n.id)}
                        onKeyDown={e => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); onSelect(n.id); } }}
                    >
                        <span
                            className={`status-dot${n.online ? ' status-dot--online' : ''}`}
                            role="img"
                            aria-label={n.online ? 'на связи' : 'нет связи'}
                        />
                        <div className="server-card-info">
                            <span className="server-card-name">{h?.server || n.name}</span>
                            {n.pending ? (
                                <span className="server-card-ip">ждёт подключения</span>
                            ) : n.outdated ? (
                                <span className="server-card-ip server-card-ip--bad">нужно обновить до {MIN_NODE_VERSION}</span>
                            ) : n.gen_outdated ? (
                                // AmneziaWG старше, чем умеет панель: даже если нода уже отключена хабом,
                                // это не «нет связи», а то же обновление сервера, что и у отставшей по версии.
                                <span className="server-card-ip server-card-ip--bad">нужен {genLabel(MIN_AWG_GEN)}</span>
                            ) : !n.online ? (
                                <span className="server-card-ip">нет связи</span>
                            ) : h && (
                                <ServerIp ip={h.ip} onCopy={onCopyIp} stopPropagation />
                            )}
                            {/* Плашки: поколение AWG (только на связи) и версия Forgetting (известна и без связи) */}
                            {!n.pending && (
                                <span className="server-chips">
                                    {h && n.online && h.gen && ((h.module || h.tools) ? (
                                        <span
                                            className="tip-wrap tip-wrap--start server-gen-wrap"
                                            data-tip={`модуль ${h.module || '?'} · tools ${h.tools || '?'}`}
                                        >
                                            <span className={`chip server-gen-chip ${h.gen === '3.1' ? 'chip--offline' : 'chip--error'}`}>{genLabel(h.gen)}</span>
                                        </span>
                                    ) : (
                                        <span className={`chip server-gen-chip ${h.gen === '3.1' ? 'chip--offline' : 'chip--error'}`}>{genLabel(h.gen)}</span>
                                    ))}
                                    {versionChip(n, panelVersion)}
                                </span>
                            )}
                            {/* Обновление: у удалённой online-ноды с capability "update" — по WSS;
                                у локального сервера #0 — сама панель (POST /ui/panel/update, см. UpdateNodeModal).
                                Только когда есть куда обновляться (версия старше цели); у offline/pending-нод,
                                старых агентов и уже актуальных версий кнопки нет. */}
                            {showUpdate && (
                                <button
                                    type="button"
                                    className={`btn server-update-btn${updateHighlight ? ' server-update-btn--warn' : ''}${updating ? ' is-busy' : ''}`}
                                    disabled={updating}
                                    aria-label={updating
                                        ? (n.local ? `Обновление панели ${n.name} запущено` : `Обновление ноды ${n.name} запущено`)
                                        : (n.local ? `Обновить панель ${n.name}` : `Обновить ноду ${n.name}`)}
                                    onClick={e => { e.stopPropagation(); if (!updating) onUpdateNode?.(n); }}
                                    onKeyDown={e => e.stopPropagation()}
                                >
                                    <IcoRefresh />
                                    {updating
                                        ? (n.local ? 'Обновление панели запущено…' : 'Обновление запущено…')
                                        : (n.local ? 'Обновить панель' : 'Обновить ноду')}
                                </button>
                            )}
                        </div>
                        {h && n.online && <span className="server-card-peers">{h.peers} peers</span>}
                        {n.pending && (
                            <button
                                className="btn-icon btn-icon--neutral"
                                aria-label="Новая ссылка подключения"
                                onClick={e => { e.stopPropagation(); onJoin(n); }}
                            >
                                <IcoCopy />
                            </button>
                        )}
                        {/* Настройки сервера: у ноды, которая ещё не подключалась, настраивать нечего */}
                        {!n.pending && n.online && (
                            <button
                                className="btn-icon btn-icon--neutral"
                                aria-label={`Настройки сервера ${n.name}`}
                                onClick={e => { e.stopPropagation(); onSettings(n); }}
                            >
                                <IcoSettings />
                            </button>
                        )}
                        {!n.local && (
                            <button
                                className="btn-icon btn-icon--danger"
                                aria-label={`Удалить сервер ${n.name}`}
                                onClick={e => { e.stopPropagation(); onDelete(n); }}
                            >
                                <IcoTrash />
                            </button>
                        )}
                    </div>
                );
            })}
            {hubEnabled ? (
                <button className="btn server-add" onClick={onAdd}>
                    <IcoPlus /> Добавить сервер
                </button>
            ) : (
                <span
                    className="tip-wrap"
                    data-tip="Приём нод выключен — включите его в разделе «Релеи»"
                >
                    <button className="btn server-add" onClick={onAdd} disabled>
                        <IcoPlus /> Добавить сервер
                    </button>
                </span>
            )}
            {/* Перезапуск AWG — только на мобильной (на десктопе кнопка в углу). */}
            {showRestart && serverId !== null && (
                <button
                    className={`btn btn--tonal awg-restart-mobile${restarting ? ' spinning' : ''}`}
                    onClick={onRestartAwg}
                    disabled={restarting}
                >
                    <IcoRefresh /> {restarting ? 'Перезапуск…' : 'Перезапустить AWG'}
                </button>
            )}
        </div>
    );
}
