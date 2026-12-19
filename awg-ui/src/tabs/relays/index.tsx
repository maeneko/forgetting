// Copyright (c) 2026 Ivan Vasilev
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.
import { useCallback, useEffect, useRef, useState } from 'react';
import {
    apiFetch, timeAgo, copyText, limitDate, needsUpdate, announceHub,
    type RelayInfo, type RelayBindInput, type RelayJoinResult, type NodeInfo, type PageProps,
} from '../../lib/shared';
import { getUpdateNoConfirm, requestUpdate, updateErrorText } from '../../lib/update';
import {
    IcoPlus, IcoRefresh, IcoTrash, IcoCopy, IcoSettings, IcoRelay,
} from '../../components/icons';
import { Chip, Field, Segmented, type ChipTone } from '../../components/ui';
import UpdateNodeModal from '../../components/UpdateNodeModal';
import { RelayModal, RetireConfirm } from './modal';
import {
    NBSP, bindsWord, relaysWord, epStateChip, errText, hostOk, portOk, replaceConflict, retireConflict,
    type EntrypointBrief,
} from './common';
import './relays.css';

// Виды привязок — те же, что в бэке (internal/ui/relays.go): vpn идёт UDP к VPN-порту
// выбранного сервера (или к внешнему UDP-адресу), остальные — TCP к тем же поверхностям
// этой панели.
type BindKind = NonNullable<RelayBindInput['kind']>;
const KINDS: { kind: BindKind; label: string; short: string; title: string }[] = [
    { kind: 'vpn', label: 'VPN-порт сервера', short: 'VPN',      title: 'UDP-порт endpoint сервера или внешний UDP-адрес (например, Amnezia Cascade): VPN-клиенты ходят через релей' },
    { kind: 'hub', label: 'Хаб нод',          short: 'Хаб',      title: 'TCP к NODE_PORT: ноды подключаются к панели через релей' },
    { kind: 'sub', label: 'Подписка sen://',  short: 'Подписка', title: 'TCP к SUB_PORT: выдача и регистрация устройств' },
    { kind: 'ui',  label: 'Панель',           short: 'Панель',   title: 'TCP к панели: администраторы заходят через релей' },
];
const kindLabel = (k: string): string => KINDS.find(x => x.kind === k)?.label ?? k;
const kindShort = (k: string): string => KINDS.find(x => x.kind === k)?.short ?? k;
const kindTitle = (k: string): string => KINDS.find(x => x.kind === k)?.title ?? '';

// ── Привязка в редакторе ─────────────────────────────────────────────────────
// vpn: адрес сервера (server_id + канал slot) или внешний UDP-адрес (target_host:target_port;
// server_id необязателен — чистый форвард или связь с сервером для клиентского адреса).
type BindTargetMode = 'server' | 'external';
interface BindForm {
    kind:        BindKind;
    serverId:    number | null;
    slot:        string;
    targetMode:  BindTargetMode;
    targetHost:  string;
    targetPort:  string;
    listen:      string;
}
const defaultBind = (): BindForm => ({
    kind: 'vpn', serverId: null, slot: 'awg1', targetMode: 'server', targetHost: '', targetPort: '', listen: '',
});
const isExternal = (b: RelayBindInput): boolean =>
    !!b.target_host && b.target_port != null;

// Список привязок релея → форма редактора; пусто — релей пока никуда не пересылает.
const formOf = (binds: RelayBindInput[] | undefined): BindForm[] =>
    binds?.length ? binds.map(b => ({
        kind: b.kind,
        serverId: b.server_id ?? null,
        slot: b.slot || 'awg1',
        targetMode: isExternal(b) ? 'external' : 'server',
        targetHost: b.target_host ?? '',
        targetPort: b.target_port != null ? String(b.target_port) : '',
        listen: b.listen ? String(b.listen) : '',
    })) : [];

// Форма → тело запроса. listen передаём всегда, если он есть: бэкенд сохранит занятый порт,
// а точки входа, ссылающиеся на привязку, сверяют именно фактический listen.
const bindToPayload = (b: BindForm): RelayBindInput => {
    const v: RelayBindInput = { kind: b.kind };
    if (b.listen !== '') v.listen = Number(b.listen);
    if (b.kind === 'vpn') {
        if (b.serverId !== null) {
            v.server_id = b.serverId;
            if (b.slot) v.slot = b.slot;
        }
        if (b.targetMode === 'external') {
            v.target_host = b.targetHost.trim();
            v.target_port = Number(b.targetPort);
        }
    }
    return v;
};

const bindError = (b: BindForm): string => {
    if (b.kind !== 'vpn') {
        if (b.listen !== '' && !portOk(b.listen)) return 'Порт на релее: целое число от 1 до 65535';
        return '';
    }
    if (b.listen !== '' && !portOk(b.listen)) return 'Порт на релее: целое число от 1 до 65535';
    if (b.targetMode === 'external') {
        if (!b.targetHost.trim()) return 'Укажите адрес внешней цели (UDP)';
        if (!hostOk(b.targetHost)) return 'Адрес внешней цели: домен или IP, без пробелов';
        if (!portOk(b.targetPort)) return 'UDP-порт внешней цели: целое число от 1 до 65535';
        return '';
    }
    if (b.serverId === null) return 'Выберите сервер для привязки VPN';
    return '';
};

// ── Состояние релея ──────────────────────────────────────────────────────────
// pending — запись есть, машина ещё ни разу не подключалась; offline — подключалась,
// но сейчас связи нет (последний контакт — в подписи под именем).
type RelayState = 'online' | 'offline' | 'pending';
const relayState = (r: RelayInfo): RelayState => r.pending ? 'pending' : r.online ? 'online' : 'offline';
const stateTone = (s: RelayState): ChipTone => s === 'online' ? 'success' : s === 'pending' ? 'warning' : 'neutral';
const stateText = (r: RelayInfo): string => r.pending ? 'ждёт подключения'
    : r.online ? 'на связи'
    : r.last_seen ? `${timeAgo(r.last_seen)} назад` : 'нет связи';

// Куда ведёт привязка: имя сервера (vpn), внешний адрес (vpn с target_host:target_port)
// или поверхность этой же панели.
interface BindTarget {
    name:      string;
    title:     string;
    slot?:     string;
    external?: boolean;
    missing?:  boolean;
    offline?:  boolean;
}
const bindTarget = (b: RelayBindInput, servers: NodeInfo[]): BindTarget => {
    if (b.kind !== 'vpn') return { name: 'эта панель', title: 'эта панель' };
    const s = b.server_id != null ? servers.find(x => x.id === b.server_id) : undefined;
    if (isExternal(b)) {
        const addr = `${b.target_host}:${b.target_port}`;
        return {
            name: addr,
            title: s ? `${addr} · сервер ${s.name}` : addr,
            slot: b.server_id != null ? (b.slot || 'awg1') : undefined,
            external: true,
            offline: s ? !s.online : false,
        };
    }
    if (!s) {
        return {
            name: b.server_id == null ? 'сервер не выбран' : `сервер #${b.server_id}`,
            title: kindLabel(b.kind),
            slot: b.slot || 'awg1',
            missing: true,
        };
    }
    return { name: s.name, title: s.name, slot: b.slot || 'awg1', offline: !s.online };
};

// ── Карточка релея ───────────────────────────────────────────────────────────
// Иерархия: имя → состояние и версия → публичный адрес → ошибка маршрутов → пересылки →
// действия. Действия всегда внизу слева, удаление — отдельно справа.
function RelayCard({ relay, servers, updateTarget, updating, onUpdate, onSettings, onJoin, onRemove, onClientAddress }: {
    relay:           RelayInfo;
    servers:         NodeInfo[];
    updateTarget?:   string | null;   // целевая версия: версия не ниже — кнопки обновления нет
    updating:        boolean;   // обновление релея запущено (ждём переподключения с новой версией)
    onUpdate:        () => void;
    onSettings:      () => void;
    onJoin:          () => void;
    onRemove:        () => void;
    onClientAddress: (bindIndex: number) => void;
}) {
    const binds = relay.binds ?? [];
    const state = relayState(relay);
    // Кнопка обновления — только у online-релея с агентом, умеющим обновляться по WSS,
    // и только когда есть куда обновляться (версия старше целевой). Пока обновление идёт
    // (релей может пропасть с сети, и can_update станет false, а версия уже смениться),
    // кнопка остаётся на месте заблокированной, чтобы было видно, что процесс запущен.
    const canUpdate = !!relay.can_update && relay.online && !relay.pending;
    const showUpdate = updating || (canUpdate && needsUpdate(relay.version, updateTarget));
    const nameId = `relay-${relay.id}-name`;
    const meta = relay.pending
        ? `id ${relay.id}${NBSP}· ещё не подключался`
        : relay.last_seen
            ? `id ${relay.id}${NBSP}· последний контакт ${limitDate(relay.last_seen)}`
            : `id ${relay.id}${NBSP}· не подключался`;
    const pub = (relay.public_host ?? '').trim();
    const obs = (relay.observed_host ?? '').trim();
    const obsDiff = !!obs && obs.toLowerCase() !== pub.toLowerCase();
    const noPublicTip = 'Сначала укажите публичный адрес релея в настройках';

    return (
        <article className="relay-card" aria-labelledby={nameId}>
            <header className={`relay-card-head${showUpdate ? '' : ' relay-card-head--no-update'}`}>
                <span className="relay-glyph" aria-hidden="true"><IcoRelay /></span>
                <h3 className="relay-name" id={nameId}>{relay.name}</h3>
                <div className="relay-state">
                    <Chip tone={stateTone(state)} dot>{stateText(relay)}</Chip>
                    {relay.version && (
                        <span className="relay-ver" title="Версия Forgetting на релее">v{relay.version}</span>
                    )}
                </div>
                <p className="relay-sub">{meta}</p>
                {showUpdate && (
                    <button
                        className={`btn btn--tonal relay-update-btn${updating ? ' is-busy' : ''}`}
                        disabled={updating}
                        aria-label={updating
                            ? `Релей ${relay.name}: обновление запущено`
                            : `Обновить релей ${relay.name}`}
                        onClick={onUpdate}
                    >
                        <IcoRefresh /> {updating ? 'Обновление…' : 'Обновить релей'}
                    </button>
                )}
            </header>

            {(pub || obs) && (
                <div className="relay-addr">
                    {pub ? (
                        <p className="relay-addr-row">
                            <span className="relay-addr-label">Публичный адрес</span>
                            <code className="relay-addr-value">{pub}</code>
                            {obsDiff && (
                                <span className="relay-addr-obs">агент подключается с <code>{obs}</code></span>
                            )}
                        </p>
                    ) : (
                        <p className="relay-addr-row">
                            <span className="relay-addr-obs">
                                Агент подключается с <code>{obs}</code> — можно подставить в настройках
                            </span>
                        </p>
                    )}
                </div>
            )}

            {!pub && (
                <p className="relay-warn" role="note">
                    Публичный адрес не задан — нельзя сделать адрес клиентским и использовать режим
                    {' '}«через наш релей». Укажите его в настройках релея.
                </p>
            )}

            {relay.route_error && (
                <p className="relay-route-err" role="alert">
                    <span className="relay-route-err-title">Маршруты не собраны</span>
                    <span>{relay.route_error}</span>
                </p>
            )}

            <section className="relay-binds" aria-label={`Пересылки релея «${relay.name}»`}>
                <div className="relay-binds-head">
                    <span className="relay-binds-title">Пересылки</span>
                    <span className="relay-binds-count">{bindsWord(binds.length)}</span>
                </div>
                {binds.length === 0 ? (
                    <p className="relay-binds-empty">
                        Привязок нет: релей подключён, но ничего не пересылает. Серверы выбираются в настройках.
                    </p>
                ) : (
                    <ul className="relay-bind-list">
                        {binds.map((b, i) => {
                            const target = bindTarget(b, servers);
                            const canClient = b.kind === 'vpn' && b.server_id != null;
                            return (
                                <li className="relay-bind" key={i}>
                                    <span className="relay-kind" title={kindTitle(b.kind)}>{kindShort(b.kind)}</span>
                                    <span className="relay-bind-target">
                                        <span className="relay-bind-name" title={`${kindLabel(b.kind)} · ${target.title}`}>{target.name}</span>
                                        {target.external && <Chip tone="accent" className="relay-bind-flag">внешний, UDP</Chip>}
                                        {target.slot && <Chip tone="neutral" className="relay-bind-flag">канал {target.slot}</Chip>}
                                        {target.missing && <Chip tone="error" className="relay-bind-flag">сервер недоступен</Chip>}
                                        {target.offline && <Chip tone="warning" className="relay-bind-flag">не на связи</Chip>}
                                    </span>
                                    <code className="relay-bind-port">{b.listen ? `:${b.listen}` : '—'}</code>
                                    {canClient && (
                                        <div className="relay-bind-act-row">
                                            {pub ? (
                                                <button className="relay-bind-act" onClick={() => onClientAddress(i)}>
                                                    Сделать клиентским адресом
                                                </button>
                                            ) : (
                                                <span className="tip-wrap tip-wrap--end relay-bind-tip" data-tip={noPublicTip}>
                                                    <button className="relay-bind-act" aria-disabled="true"
                                                        aria-label={`Сделать клиентским адресом — ${noPublicTip}`}
                                                        onClick={e => { e.preventDefault(); }}>
                                                        Сделать клиентским адресом
                                                    </button>
                                                </span>
                                            )}
                                        </div>
                                    )}
                                </li>
                            );
                        })}
                    </ul>
                )}
            </section>

            <footer className="relay-card-foot">
                <button className="btn btn--outline" onClick={onSettings}>
                    <IcoSettings /> Настройки
                </button>
                {relay.pending && (
                    <button className="btn btn--tonal" onClick={onJoin}>
                        <IcoCopy /> Строка подключения
                    </button>
                )}
                <button className="btn-icon btn-icon--danger relay-card-del" title="Удалить релей"
                    aria-label={`Удалить релей ${relay.name}`} onClick={onRemove}>
                    <IcoTrash />
                </button>
            </footer>
        </article>
    );
}

// ── Загрузка, ошибка, пусто ──────────────────────────────────────────────────
function RelaySkeleton() {
    return (
        <div className="relay-list" role="status" aria-live="polite">
            <span className="relay-sr">Загрузка релеев…</span>
            {[0, 1].map(i => (
                <div className="relay-card relay-card--skeleton" key={i} aria-hidden="true">
                    <div className="relay-sk-head">
                        <span className="relay-sk relay-sk-glyph" />
                        <span className="relay-sk-stack">
                            <span className="relay-sk relay-sk-line relay-sk-line--name" />
                            <span className="relay-sk relay-sk-line relay-sk-line--meta" />
                        </span>
                    </div>
                    <span className="relay-sk relay-sk-line" />
                    <span className="relay-sk relay-sk-line relay-sk-line--short" />
                </div>
            ))}
        </div>
    );
}

function RelayError({ onRetry }: { onRetry: () => void }) {
    return (
        <div className="relay-state-card" role="alert">
            <span className="relay-state-icon relay-state-icon--error" aria-hidden="true"><IcoRelay /></span>
            <p className="relay-state-title">Ошибка загрузки</p>
            <p className="relay-state-hint">Панель не ответила. Проверьте связь с сервером и попробуйте ещё раз.</p>
            <button className="btn btn--tonal" onClick={onRetry}><IcoRefresh /> Повторить</button>
        </div>
    );
}

function RelayEmpty({ hubOk, onCreate }: { hubOk: boolean; onCreate: () => void }) {
    return (
        <div className="relay-state-card">
            <span className="relay-state-icon" aria-hidden="true"><IcoRelay /></span>
            <p className="relay-state-title">Релеев нет</p>
            <p className="relay-state-hint">
                Релей — машина без VPN: принимает клиентов и пересылает их к серверам панели.
                Добавьте релей, выполните на нём строку подключения, а серверы выберите здесь —
                маршруты панель пришлёт сама.
            </p>
            <button className="btn btn--primary" onClick={onCreate} disabled={!hubOk}
                title={!hubOk ? 'Приём нод выключен — включите его кнопкой «Настроить» в баннере выше' : ''}>
                <IcoPlus /> Добавить релей
            </button>
        </div>
    );
}

// Общий хвост модалок: строка для `awg-ctrl join` на машине релея.
function JoinResult({ result, showMsg }: { result: RelayJoinResult; showMsg: (t: string) => void }) {
    const command = result.join ? `awg-ctrl join '${result.join}'` : '';
    const minutes = Math.max(1, Math.round((result.expires_in ?? 3600) / 60));
    return (
        <>
            <p className="node-modal-hint">
                Выполните на машине «{result.name}» от root. Строка одноразовая и действует
                {' '}{minutes}{NBSP}мин. Маршруты придут сами: привяжите ему серверы
                {' '}в настройках — панель сама пришлёт их агенту.
            </p>
            {command && (
                <div className="relay-cmd-row">
                    <code className="relay-cmd">{command}</code>
                    <button className="btn btn--tonal relay-cmd-copy"
                        onClick={() => copyText(command).then(() => showMsg('Команда скопирована'))}>
                        <IcoCopy /> Скопировать
                    </button>
                </div>
            )}
            <p className="node-modal-hint">
                Канал — TLS с проверкой отпечатка сертификата этой панели, как при добавлении сервера.
            </p>
        </>
    );
}

// ── Редактор привязок ────────────────────────────────────────────────────────
// Каждая привязка — компактная карточка: что пересылать и порт на релее в первой строке,
// для vpn — куда (адрес сервера или внешний UDP-адрес) и канал во второй. Поля с подписями
// на всех ширинах: в таблицу с шапкой выбор цели и канала не помещается.
function BindsEditor({ binds, serverList, slotsFor, onChange }: {
    binds:      BindForm[];
    serverList: NodeInfo[];
    slotsFor:   (serverId: number | null) => string[];
    onChange:   (v: BindForm[]) => void;
}) {
    const setAt = (i: number, patch: Partial<BindForm>) =>
        onChange(binds.map((b, j) => (j === i ? { ...b, ...patch } : b)));
    const removeAt = (i: number) => onChange(binds.filter((_, j) => j !== i));
    const invalid = binds.some(b => !!bindError(b));

    const changeServer = (i: number, b: BindForm, id: number | null) => {
        const opts = slotsFor(id);
        const slot = b.slot && opts.includes(b.slot) ? b.slot : (opts.includes('awg1') ? 'awg1' : opts[0] ?? 'awg1');
        setAt(i, { serverId: id, slot });
    };

    return (
        <div className="relay-editor">
            {binds.length === 0 ? (
                <p className="relay-editor-empty">
                    Пересылок нет: релей подключится, но трафик пересылать не будет.
                </p>
            ) : (
                <div className="relay-bind-rows">
                    {binds.map((b, i) => {
                        const err = bindError(b);
                        const slotOpts = slotsFor(b.serverId);
                        const shownSlots = b.slot && !slotOpts.includes(b.slot) ? [b.slot, ...slotOpts] : slotOpts;
                        const showSlot = b.kind === 'vpn' && !(b.targetMode === 'external' && b.serverId === null);
                        const num = i + 1;
                        return (
                            <div className="relay-bind-row" key={i}>
                                <div className="relay-bind-line">
                                    <label className="relay-edit-field relay-edit-kind">
                                        <span className="relay-edit-label">Что пересылать</span>
                                        <select
                                            className="field"
                                            value={b.kind}
                                            title={kindTitle(b.kind)}
                                            aria-label={`Пересылка ${num}: что пересылать`}
                                            onChange={e => setAt(i, { kind: e.target.value as BindKind })}
                                        >
                                            {KINDS.map(k => <option key={k.kind} value={k.kind}>{k.label}</option>)}
                                        </select>
                                    </label>
                                    {showSlot && (
                                        <label className="relay-edit-field relay-edit-slot">
                                            <span className="relay-edit-label">Канал</span>
                                            <select
                                                className="field"
                                                value={b.slot}
                                                aria-label={`Пересылка ${num}: канал сервера`}
                                                onChange={e => setAt(i, { slot: e.target.value })}
                                            >
                                                {shownSlots.map(n => <option key={n} value={n}>{n}</option>)}
                                            </select>
                                        </label>
                                    )}
                                    <label className="relay-edit-field relay-edit-listen">
                                        <span className="relay-edit-label">Порт на релее</span>
                                        <input
                                            className="field"
                                            placeholder="порт цели"
                                            inputMode="numeric"
                                            aria-label={`Пересылка ${num}: порт на релее`}
                                            value={b.listen}
                                            onChange={e => setAt(i, { listen: e.target.value.replace(/[^0-9]/g, '') })}
                                        />
                                    </label>
                                    <button className="btn-icon btn-icon--neutral relay-bind-del"
                                        title="Убрать пересылку" aria-label={`Убрать пересылку ${num}`}
                                        onClick={() => removeAt(i)}><IcoTrash /></button>
                                </div>

                                {b.kind === 'vpn' && (
                                    <div className="relay-bind-sub">
                                        <div className="relay-edit-field relay-edit-mode">
                                            <span className="relay-edit-label">Куда</span>
                                            <Segmented<BindTargetMode>
                                                value={b.targetMode}
                                                options={[
                                                    { value: 'server', label: 'Сервер' },
                                                    { value: 'external', label: 'Внешний адрес' },
                                                ]}
                                                onChange={m => setAt(i, { targetMode: m })}
                                                ariaLabel={`Пересылка ${num}: цель VPN-пересылки`}
                                            />
                                        </div>
                                        {b.targetMode === 'server' ? (
                                            <label className="relay-edit-field relay-edit-target">
                                                <span className="relay-edit-label">Сервер</span>
                                                <select
                                                    className="field"
                                                    value={b.serverId ?? ''}
                                                    aria-label={`Пересылка ${num}: сервер`}
                                                    onChange={e => changeServer(i, b, e.target.value === '' ? null : Number(e.target.value))}
                                                >
                                                    <option value="">Сервер…</option>
                                                    {serverList.map(s => (
                                                        <option key={s.id} value={s.id}>
                                                            {s.local ? `${s.name} (этот сервер)` : s.name}
                                                        </option>
                                                    ))}
                                                </select>
                                            </label>
                                        ) : (
                                            <>
                                                <label className="relay-edit-field relay-edit-host">
                                                    <span className="relay-edit-label">Адрес цели (UDP)</span>
                                                    <input
                                                        className="field"
                                                        placeholder="cascade.example.com"
                                                        autoComplete="off"
                                                        spellCheck={false}
                                                        aria-label={`Пересылка ${num}: адрес внешней цели`}
                                                        value={b.targetHost}
                                                        onChange={e => setAt(i, { targetHost: e.target.value })}
                                                    />
                                                </label>
                                                <label className="relay-edit-field relay-edit-tport">
                                                    <span className="relay-edit-label">UDP-порт</span>
                                                    <input
                                                        className="field"
                                                        placeholder="51820"
                                                        inputMode="numeric"
                                                        aria-label={`Пересылка ${num}: UDP-порт внешней цели`}
                                                        value={b.targetPort}
                                                        onChange={e => setAt(i, { targetPort: e.target.value.replace(/[^0-9]/g, '') })}
                                                    />
                                                </label>
                                            </>
                                        )}
                                    </div>
                                )}

                                {b.kind === 'vpn' && b.targetMode === 'external' && (
                                    <div className="relay-bind-extra">
                                        <label className="relay-edit-field relay-edit-srvopt">
                                            <span className="relay-edit-label">Сервер (необязательно)</span>
                                            <select
                                                className="field"
                                                value={b.serverId ?? ''}
                                                aria-label={`Пересылка ${num}: сервер для клиентского адреса`}
                                                onChange={e => changeServer(i, b, e.target.value === '' ? null : Number(e.target.value))}
                                            >
                                                <option value="">Без сервера — просто форвард</option>
                                                {serverList.map(s => (
                                                    <option key={s.id} value={s.id}>
                                                        {s.local ? `${s.name} (этот сервер)` : s.name}
                                                    </option>
                                                ))}
                                            </select>
                                        </label>
                                        <p className="relay-target-warn">
                                            Внешняя цель — только UDP, панель не проверяет, что там AmneziaWG.
                                            С сервером этот адрес можно сделать клиентским.
                                        </p>
                                    </div>
                                )}
                                {err && <p className="relay-bind-err" role="alert">{err}</p>}
                            </div>
                        );
                    })}
                </div>
            )}

            <p className="relay-editor-hint">
                Пустой порт — порт цели. Если он занят другой пересылкой, панель возьмёт следующий свободный.
                Канал есть только у серверов с несколькими сетями; у старых серверов это awg1.
            </p>
            <button className="btn btn--text relay-add-bind" disabled={binds.length >= 8}
                title={invalid ? 'Сначала заполните текущие привязки' : ''}
                onClick={() => onChange([...binds, defaultBind()])}>
                <IcoPlus /> Добавить пересылку{binds.length >= 8 ? ' (максимум 8)' : ''}
            </button>
        </div>
    );
}

// ── Настройка приёма нод ─────────────────────────────────────────────────────
// Включает хаб (NODE_PORT) прямо из вкладки: GET /ui/hub подставляет текущий порт,
// PUT /ui/hub { enabled: true, port } сохраняет NODE_PORT в cli.env и применяет сразу
// (TLS-сертификат при первом включении сервер создаёт сам). После сохранения новая
// строка подключения понадобится узлам и релеям только при смене порта.
function HubSettingsModal({ token, onClose, onSaved }: {
    token:   string;
    onClose: () => void;
    onSaved: (port: number) => void;
}) {
    const [port, setPort]       = useState('');
    const [enabled, setEnabled] = useState(false);
    const [loading, setLoading] = useState(true);
    const [busy, setBusy]       = useState(false);
    const [error, setError]     = useState('');

    useEffect(() => {
        let alive = true;
        apiFetch('GET', '/ui/hub', token)
            .then(d => {
                if (!alive) return;
                setEnabled(d?.enabled === true);
                setPort(d?.port != null ? String(d.port) : '');
            })
            .catch(e => { if (alive) setError(errText(e, 'Не удалось получить настройки приёма нод')); })
            .finally(() => { if (alive) setLoading(false); });
        return () => { alive = false; };
    }, [token]);

    const portErr = port !== '' && !portOk(port) ? 'Порт — целое число от 1 до 65535' : '';
    const canSave = !loading && !busy && portOk(port);

    const submit = async () => {
        if (!portOk(port)) { setError('Порт — целое число от 1 до 65535'); return; }
        setBusy(true); setError('');
        try {
            const n = Number(port.trim());
            const d = await apiFetch('PUT', '/ui/hub', token, { enabled: true, port: n });
            onSaved(typeof d?.port === 'number' ? d.port : n);
        } catch (e) {
            setError(errText(e, 'Не удалось включить приём нод'));
            setBusy(false);
        }
    };

    return (
        <RelayModal
            title="Подключение серверов и релеев"
            onClose={onClose}
            closeDisabled={busy}
            footer={(
                <>
                    <button className="btn btn--text" disabled={busy} onClick={onClose}>Отмена</button>
                    <button className="btn btn--primary" disabled={!canSave} onClick={() => void submit()}>
                        {busy ? 'Сохраняем…' : enabled ? 'Сохранить' : 'Включить'}
                    </button>
                </>
            )}
        >
            <p className="node-modal-hint">
                Серверы и релеи подключаются к панели сами — исходящим соединением на порт приёма нод.
                При первом включении панель создаст TLS-сертификат и начнёт принимать подключения сразу,
                без перезапуска.
            </p>
            <Field
                wrapLabel
                className="relay-field"
                labelClassName="relay-field-label"
                hintClassName="relay-field-hint"
                label="Порт"
                hint="Целое число от 1 до 65535. Порт должен быть открыт в фаерволе (UFW)."
                error={portErr || undefined}
                errorClassName="relay-field-error"
            >
                <input
                    className="field"
                    placeholder="8443"
                    inputMode="numeric"
                    autoFocus
                    value={port}
                    aria-label="Порт приёма нод"
                    onChange={e => setPort(e.target.value.replace(/[^0-9]/g, ''))}
                    onKeyDown={e => { if (e.key === 'Enter' && canSave) void submit(); }}
                />
            </Field>
            <p className="node-modal-hint">
                Если сменить порт, нодам и релеям понадобится новая строка подключения — они подключатся
                заново уже по ней.
            </p>
            {error && <p className="relay-form-error" role="alert">{error}</p>}
        </RelayModal>
    );
}

// ── Создание релея ───────────────────────────────────────────────────────────
// Релей описывается по имени и (необязательно) публичному адресу — строка выдаётся без
// маршрутов, серверы привяжутся из настроек после подключения.
function RelayCreateModal({ token, onClose, showMsg }: {
    token:   string;
    onClose: () => void;
    showMsg: (t: string) => void;
}) {
    const [name, setName]           = useState('');
    const [publicHost, setPublicHost] = useState('');
    const [busy, setBusy]           = useState(false);
    const [error, setError]         = useState('');
    const [result, setResult]       = useState<RelayJoinResult | null>(null);

    const pubErr = publicHost.trim() && !hostOk(publicHost)
        ? 'Домен или IP, без пробелов — например relay.example.com'
        : '';

    const submit = async () => {
        if (!name.trim() || pubErr) return;
        setBusy(true); setError('');
        try {
            const body: Record<string, unknown> = { name: name.trim(), host: window.location.hostname };
            if (publicHost.trim()) body.public_host = publicHost.trim();
            setResult(await apiFetch('POST', '/ui/relays', token, body));
        } catch (e) {
            setError(errText(e, 'Не удалось создать релей'));
        } finally { setBusy(false); }
    };

    return (
        <RelayModal
            title={result ? `Подключение · ${result.name}` : 'Добавить релей'}
            onClose={onClose}
            closeDisabled={busy}
            footer={result ? (
                <button className="btn btn--primary" onClick={onClose}>Готово</button>
            ) : (
                <>
                    <button className="btn btn--text" onClick={onClose}>Отмена</button>
                    <button className="btn btn--primary" onClick={submit} disabled={busy || !name.trim() || !!pubErr}>
                        {busy ? 'Собираем…' : 'Собрать строку'}
                    </button>
                </>
            )}
        >
            {!result && (
                <p className="node-modal-hint">
                    Релей — отдельная машина без VPN: пересылает клиентский трафик к серверам.
                </p>
            )}
            {!result && (
                <Field
                    wrapLabel
                    className="relay-field"
                    labelClassName="relay-field-label"
                    hintClassName="relay-field-hint"
                    label="Название релея"
                   
                >
                    <input
                        className="field"
                        placeholder="Например, Франкфурт"
                        value={name}
                        maxLength={40}
                        autoFocus
                        onChange={e => setName(e.target.value)}
                        onKeyDown={e => { if (e.key === 'Enter' && name.trim() && !busy) void submit(); }}
                    />
                </Field>
            )}
            {!result && (
                <Field
                    wrapLabel
                    className="relay-field"
                    labelClassName="relay-field-label"
                    hintClassName="relay-field-hint"
                    label={<>Публичный адрес <span className="relay-opt">необязательно</span></>}
                    hint="Домен или IP, по которому клиенты видят релей. Без него нельзя сделать адрес клиентским и использовать режим «через наш релей»; можно указать позже в настройках."
                    error={pubErr || undefined}
                    errorClassName="relay-field-error"
                >
                    <input
                        className="field"
                        placeholder="relay.example.com"
                        value={publicHost}
                        maxLength={253}
                        autoComplete="off"
                        spellCheck={false}
                        onChange={e => setPublicHost(e.target.value)}
                        onKeyDown={e => { if (e.key === 'Enter' && name.trim() && !busy) void submit(); }}
                    />
                </Field>
            )}
            {result && <JoinResult result={result} showMsg={showMsg} />}
            {error && <p className="relay-form-error" role="alert">{error}</p>}
        </RelayModal>
    );
}

// «Выдать строку» — для релея, который ещё ни разу не подключался
// (привязки при этом не меняются).
function RelayJoinModal({ token, relay, onClose, showMsg }: {
    token:   string;
    relay:   RelayInfo;
    onClose: () => void;
    showMsg: (t: string) => void;
}) {
    const [result, setResult] = useState<RelayJoinResult | null>(null);
    const [error, setError]   = useState('');
    const [busy, setBusy]     = useState(false);

    const issue = useCallback(async () => {
        setBusy(true); setError('');
        try {
            setResult(await apiFetch('POST', `/ui/relays/${relay.id}/join`, token, { host: window.location.hostname }));
        } catch (e) {
            setError(errText(e, 'Не удалось выдать строку'));
        } finally { setBusy(false); }
    }, [relay.id, token]);

    useEffect(() => {
        void issue();
    }, [issue]);

    return (
        <RelayModal
            title={`Подключение · ${result?.name ?? relay.name}`}
            onClose={onClose}
            footer={result ? (
                <button className="btn btn--primary" onClick={onClose}>Готово</button>
            ) : error ? (
                <>
                    <button className="btn btn--text" onClick={onClose}>Отмена</button>
                    <button className="btn btn--primary" onClick={issue} disabled={busy}>
                        <IcoRefresh /> Повторить
                    </button>
                </>
            ) : (
                <>
                    <button className="btn btn--text" onClick={onClose}>Отмена</button>
                    <button className="btn btn--primary" disabled>Выдаём…</button>
                </>
            )}
        >
            {result && <JoinResult result={result} showMsg={showMsg} />}
            {!result && !error && <p className="node-modal-hint">Панель готовит строку подключения…</p>}
            {error && <p className="relay-form-error" role="alert">{error}</p>}
        </RelayModal>
    );
}

// ── Настройки релея ──────────────────────────────────────────────────────────
// Имя, публичный адрес (с подсказкой observed_host) и привязки. У ещё не подключившегося
// релея сохранение привязок выдаёт строку заново (старый секрет одноразовый), у
// подключённого — пуш маршрутов агенту. Смена публичного адреса и изменение привязок,
// на которые ссылаются активные точки входа, спрашивают подтверждение (409 confirm_required).
interface SavePlan {
    nameChanged:   boolean;
    publicChanged: boolean;
    bindsChanged:  boolean;
    nextName:      string;
    nextPublic:    string;
    out:           RelayBindInput[];
}

function RelaySettingsModal({ token, relay, serverList, slotsFor, onClose, showMsg, onPatched }: {
    token:      string;
    relay:      RelayInfo;
    serverList: NodeInfo[];
    slotsFor:   (serverId: number | null) => string[];
    onClose:    () => void;
    showMsg:    (t: string) => void;
    onPatched:  (id: number, patch: Partial<RelayInfo>) => void;
}) {
    const initialBinds = useRef(formOf(relay.binds)).current;
    const [name, setName]             = useState(relay.name);
    const [publicHost, setPublicHost] = useState(relay.public_host ?? '');
    const [binds, setBinds]           = useState<BindForm[]>(initialBinds);
    const [busy, setBusy]             = useState(false);
    const [error, setError]           = useState('');
    const [result, setResult]         = useState<RelayJoinResult | null>(null);
    const [conflict, setConflict]     = useState<{ kind: 'public' | 'bind'; entrypoints: EntrypointBrief[] } | null>(null);
    const pendingPlan = useRef<SavePlan | null>(null);
    const appliedRef  = useRef(false);   // имя/адрес уже сохранены, остался шаг привязок

    const obs = (relay.observed_host ?? '').trim();
    const pubTrim = publicHost.trim();
    const publicErr = pubTrim && !hostOk(publicHost) ? 'Домен или IP, без пробелов и схемы' : '';
    const nameErr = !name.trim() ? 'Укажите название релея' : '';
    const invalidBind = binds.find(b => bindError(b));

    const makePlan = (): SavePlan | null => {
        if (nameErr) { setError(nameErr); return null; }
        if (publicErr) { setError(publicErr); return null; }
        if (invalidBind) { setError(bindError(invalidBind)); return null; }
        const nextName = name.trim();
        const nextPublic = pubTrim;
        const out = binds.map(bindToPayload);
        const initialOut = initialBinds.map(bindToPayload);
        return {
            nameChanged: nextName !== relay.name,
            publicChanged: nextPublic.toLowerCase() !== (relay.public_host ?? '').trim().toLowerCase(),
            bindsChanged: JSON.stringify(out) !== JSON.stringify(initialOut),
            nextName, nextPublic, out,
        };
    };

    const runSave = async (p: SavePlan, confirmPublic: boolean, confirmBind: boolean) => {
        setBusy(true); setError('');
        try {
            if (p.nameChanged || p.publicChanged) {
                const body: Record<string, unknown> = {};
                if (p.nameChanged) body.name = p.nextName;
                if (p.publicChanged) body.public_host = p.nextPublic;   // пустая строка — сбросить
                if (confirmPublic) body.confirm_retire = true;
                try {
                    await apiFetch('PUT', `/ui/relays/${relay.id}`, token, body);
                } catch (e) {
                    const eps = retireConflict(e);
                    if (!confirmPublic && eps) {
                        pendingPlan.current = p;
                        setConflict({ kind: 'public', entrypoints: eps });
                        return;
                    }
                    throw e;
                }
                appliedRef.current = true;
                onPatched(relay.id, {
                    ...(p.nameChanged ? { name: p.nextName } : {}),
                    ...(p.publicChanged ? { public_host: p.nextPublic || null } : {}),
                });
            }
            if (!p.bindsChanged) {
                showMsg(p.nameChanged || p.publicChanged ? 'Настройки релея сохранены' : 'Без изменений');
                onClose();
                return;
            }
            try {
                const r: RelayJoinResult = await apiFetch('POST', `/ui/relays/${relay.id}/bind`, token, {
                    binds: p.out, host: window.location.hostname,
                    ...(confirmBind ? { confirm_retire: true } : {}),
                });
                if (r.binds) {
                    // Фактические порты listen могли сдвинуться — показываем их в форме.
                    setBinds(formOf(r.binds));
                    onPatched(relay.id, { binds: r.binds });
                }
                if (r.join) {
                    setResult(r);
                    setConflict(null);
                } else {
                    showMsg(r.note ? r.note : r.pushed ? 'Привязки применены' : 'Привязки сохранены');
                    onClose();
                }
            } catch (e) {
                const eps = retireConflict(e);
                if (!confirmBind && eps) {
                    pendingPlan.current = p;
                    setConflict({ kind: 'bind', entrypoints: eps });
                    return;
                }
                throw e;
            }
        } catch (e) {
            setError(errText(e, 'Не удалось сохранить'));
            setConflict(null);
        } finally { setBusy(false); }
    };

    const submit = () => {
        const p = makePlan();
        if (!p) return;
        if (!p.nameChanged && !p.publicChanged && !p.bindsChanged) { onClose(); return; }
        appliedRef.current = false;
        pendingPlan.current = p;
        setConflict(null);
        void runSave(p, false, false);
    };

    const confirmConflict = () => {
        const p = pendingPlan.current;
        if (!p || !conflict) return;
        const kind = conflict.kind;
        setConflict(null);
        if (kind === 'public') void runSave(p, true, false);
        else void runSave(p, false, true);
    };

    const cancelConflict = () => {
        setConflict(null);
        pendingPlan.current = null;
        if (appliedRef.current) onClose();   // имя/адрес уже применены — закрываем и перечитываем
    };

    return (
        <RelayModal
            title={result ? `Подключение · ${result.name}` : conflict ? 'Нужно подтверждение' : `Настройки · ${relay.name}`}
            onClose={onClose}
            closeDisabled={busy}
            footer={result ? (
                <button className="btn btn--primary" onClick={onClose}>Готово</button>
            ) : conflict ? (
                <>
                    <button className="btn btn--text" disabled={busy} onClick={cancelConflict}>Назад</button>
                    <button className="btn btn--danger" disabled={busy} onClick={confirmConflict}>
                        {busy ? 'Сохраняем…' : 'Всё равно сохранить'}
                    </button>
                </>
            ) : (
                <>
                    <button className="btn btn--text" disabled={busy} onClick={onClose}>Отмена</button>
                    <button className="btn btn--primary" disabled={busy || !!invalidBind || !!publicErr || !!nameErr} onClick={submit}>
                        {busy ? 'Сохраняем…' : 'Сохранить'}
                    </button>
                </>
            )}
        >
            {!result && !conflict && (
                <p className="node-modal-hint">
                    {relay.pending
                        ? 'Релей ещё не подключался: выберите пересылки и сохраните — строка выдаётся заново.'
                        : 'Панель сама доставит маршруты агенту релея: тот перепишет cli.env и перезапустит awg-relay.'}
                </p>
            )}

            {!result && !conflict && (
                <div className="relay-form-grid">
                    <Field
                        wrapLabel
                        className="relay-field"
                        labelClassName="relay-field-label"
                        hintClassName="relay-field-hint"
                        label="Название релея"
                        error={nameErr || undefined}
                        errorClassName="relay-field-error"
                    >
                        <input
                            className="field"
                            placeholder="Например, Франкфурт"
                            value={name}
                            maxLength={40}
                            onChange={e => setName(e.target.value)}
                        />
                    </Field>
                    <Field
                        wrapLabel
                        className="relay-field"
                        labelClassName="relay-field-label"
                        hintClassName="relay-field-hint"
                        label={<>Публичный адрес <span className="relay-opt">необязательно</span></>}
                        hint={(
                            <>
                                Домен или IP, по которому клиенты видят релей.
                                {obs && obs.toLowerCase() !== pubTrim.toLowerCase() && (
                                    <>
                                        {' '}Агент подключается с <code className="relay-inline-code">{obs}</code>.
                                        {' '}<button type="button" className="relay-link-btn"
                                            onClick={() => setPublicHost(obs)}>Подставить</button>
                                    </>
                                )}
                            </>
                        )}
                        error={publicErr || undefined}
                        errorClassName="relay-field-error"
                    >
                        <input
                            className="field"
                            placeholder="relay.example.com"
                            value={publicHost}
                            maxLength={253}
                            autoComplete="off"
                            spellCheck={false}
                            onChange={e => setPublicHost(e.target.value)}
                        />
                    </Field>
                </div>
            )}
            {!result && !conflict && pubTrim === '' && (
                <p className="relay-warn" role="note">
                    Без публичного адреса нельзя сделать адрес клиентским и использовать режим
                    {' '}«через наш релей».
                </p>
            )}

            {!result && !conflict && (
                <BindsEditor binds={binds} serverList={serverList} slotsFor={slotsFor} onChange={setBinds} />
            )}

            {conflict && (
                <>
                    {conflict.kind === 'public' ? (
                        <RetireConfirm
                            text="На публичный адрес релея ссылаются активные точки входа. Сменить публичный адрес и перевести их в архив?"
                            entrypoints={conflict.entrypoints}
                        />
                    ) : (
                        <RetireConfirm
                            text="На изменяемые или удаляемые привязки ссылаются активные точки входа. Сохранить привязки и перевести их в архив?"
                            entrypoints={conflict.entrypoints}
                        />
                    )}
                </>
            )}

            {result && <JoinResult result={result} showMsg={showMsg} />}
            {error && <p className="relay-form-error" role="alert">{error}</p>}
        </RelayModal>
    );
}

// ── «Сделать клиентским адресом» ─────────────────────────────────────────────
// Публикует entrypoint kind='relay' с host = public_host релея и port = фактический listen
// vpn-привязки. Если на канале уже есть published-адрес — 409 old_entrypoint, спрашиваем
// замену (старый уходит в draining). assign_devices переводит активные устройства.
interface ClientAddressResult {
    entrypoint:        { id: number; host: string; port: number; state: string; slot?: string; label?: string; provider?: string };
    assigned:          number;
    old_entrypoint_id: number | null;
    old_state:         string | null;
    bind_listen:       number;
    relay_public_host: string;
    vpn_endpoint?: {
        endpoint:     string;
        own_endpoint: string;
        active:       boolean;
        reissue?:     { total: number; reissued: number; regenerated?: string[]; backup?: string };
    };
    vpn_endpoint_error?: string;
}

function ClientAddressModal({ token, relay, bindIndex, serverList, onClose, onChanged, showMsg }: {
    token:      string;
    relay:      RelayInfo;
    bindIndex:  number;
    serverList: NodeInfo[];
    onClose:    () => void;
    onChanged:  () => void;
    showMsg:    (t: string) => void;
}) {
    const bind = relay.binds?.[bindIndex];
    const serverId = bind?.server_id ?? null;
    const slot = bind?.slot || 'awg1';
    const serverName = (() => {
        const s = serverList.find(x => x.id === serverId);
        return s ? s.name : serverId === 0 ? 'локальный сервер' : `сервер #${serverId}`;
    })();
    const publicHost = (relay.public_host ?? '').trim();
    const listen = bind?.listen;

    const [assign, setAssign]   = useState(true);
    const [updateVpn, setUpdateVpn] = useState(true);
    const [busy, setBusy]       = useState(false);
    const [error, setError]     = useState('');
    const [old, setOld]         = useState<EntrypointBrief | null>(null);
    const [result, setResult]   = useState<ClientAddressResult | null>(null);

    if (!bind || bind.kind !== 'vpn' || serverId == null || !publicHost || listen == null) return null;

    const call = async (confirmReplace: boolean) => {
        setBusy(true); setError('');
        try {
            const r: ClientAddressResult = await apiFetch('POST', `/ui/relays/${relay.id}/client-address`, token, {
                server_id: serverId, slot, bind_index: bindIndex, assign_devices: assign,
                update_vpn: slot === 'awg1' && updateVpn,
                ...(confirmReplace ? { confirm_replace: true } : {}),
            });
            setOld(null);
            setResult(r);
            if (r.vpn_endpoint_error) {
                showMsg('Адрес опубликован, но ключи vpn:// не обновлены');
            } else if (r.vpn_endpoint?.reissue && r.vpn_endpoint.reissue.total > 0) {
                showMsg(`Ключи vpn:// перевыпущены: ${r.vpn_endpoint.reissue.reissued} из ${r.vpn_endpoint.reissue.total}`);
            }
            onChanged();   // список релеев перечитываем сразу; модалка остаётся с результатом
        } catch (e) {
            const conflict = replaceConflict(e);
            if (!confirmReplace && conflict) { setOld(conflict); return; }
            setError(errText(e, 'Не удалось сделать адрес клиентским'));
            setOld(null);
        } finally { setBusy(false); }
    };

    const address = result ? `${result.relay_public_host}:${result.bind_listen}` : '';
    const st = result ? epStateChip(result.entrypoint.state) : null;

    return (
        <RelayModal
            title={result ? 'Клиентский адрес опубликован' : old ? 'Нужно подтверждение' : 'Сделать клиентским адресом'}
            onClose={onClose}
            closeDisabled={busy}
            footer={result ? (
                <button className="btn btn--primary" onClick={onClose}>Готово</button>
            ) : old ? (
                <>
                    <button className="btn btn--text" disabled={busy} onClick={() => setOld(null)}>Назад</button>
                    <button className="btn btn--danger" disabled={busy} onClick={() => void call(true)}>
                        {busy ? 'Публикуем…' : 'Заменить адрес'}
                    </button>
                </>
            ) : (
                <>
                    <button className="btn btn--text" disabled={busy} onClick={onClose}>Отмена</button>
                    <button className="btn btn--primary" disabled={busy} onClick={() => void call(false)}>
                        {busy ? 'Публикуем…' : 'Сделать клиентским адресом'}
                    </button>
                </>
            )}
        >
            {result && st ? (
                <>
                    <div className="relay-result">
                        <p className="relay-result-label">Клиентский адрес</p>
                        <div className="relay-cmd-row">
                            <code className="relay-cmd">{address}</code>
                            <button className="btn btn--tonal relay-cmd-copy"
                                onClick={() => copyText(address).then(() => showMsg('Адрес скопирован'))}>
                                <IcoCopy /> Скопировать
                            </button>
                        </div>
                        <p className="relay-result-line">
                            <Chip tone={st.tone} dot>{st.text}</Chip>
                            <span>канал {result.entrypoint.slot || slot}{NBSP}· {serverName}</span>
                        </p>
                    </div>
                    {result.old_state && (
                        <p className="node-modal-hint">
                            Прежний адрес{result.old_entrypoint_id != null ? ` #${result.old_entrypoint_id}` : ''} переведён
                            в режим вывода{result.old_state === 'draining' ? ' (draining)' : ''}: новые клиенты его больше не получат.
                        </p>
                    )}
                    {result.assigned > 0 ? (
                        <p className="node-modal-hint">
                            Устройств переведено на новый адрес: {result.assigned}.
                        </p>
                    ) : (
                        <p className="node-modal-hint">
                            Существующие устройства не переводились: новые подхватят адрес автоматически,
                            а существующие можно перевести повторным действием с галочкой «Перевести существующие устройства»
                            или через ротацию.
                        </p>
                    )}
                    {result.vpn_endpoint ? (
                        <>
                            <p className="node-modal-hint">
                                Адрес выдан на канале {slot}. Клиенты SenAWG получат его в конфигурации (sen://),
                                а ключи vpn:// переведены на {result.vpn_endpoint.endpoint}.
                            </p>
                            <p className="node-modal-hint">
                                {result.vpn_endpoint.reissue
                                    ? result.vpn_endpoint.reissue.total === 0
                                        ? 'Ключей vpn:// нет — адрес сохранён для новых ключей.'
                                        : `Перевыпущено ключей vpn://: ${result.vpn_endpoint.reissue.reissued} из ${result.vpn_endpoint.reissue.total}. Импортируйте ключи заново в AmneziaVPN.`
                                    : 'Ключи vpn:// не перевыпускались.'}
                            </p>
                        </>
                    ) : result.vpn_endpoint_error ? (
                        <>
                            <p className="node-modal-hint">
                                Адрес выдан на канале {slot}. Клиенты SenAWG получат его в конфигурации (sen://),
                                а ключи vpn:// не обновлены.
                            </p>
                            <p className="relay-form-error" role="alert">
                                Точка входа опубликована, но ключи vpn:// не обновлены: {result.vpn_endpoint_error}
                            </p>
                        </>
                    ) : (
                        <p className="node-modal-hint">
                            Адрес выдан на канале {slot}. Клиенты SenAWG получат его в конфигурации (sen://),
                            а ключи vpn:// не меняются — их нужно перевыпустить или поправить вручную.
                        </p>
                    )}
                </>
            ) : old ? (
                <RetireConfirm
                    text={`На канале ${slot} сервера «${serverName}» уже опубликован другой адрес. Заменить его на ${publicHost}:${listen}?`}
                    entrypoints={[old]}
                    note={`Прежний адрес уйдёт в режим вывода (draining): новые клиенты перестанут его получать. Существующие устройства переведутся, только если отмечено «Перевести существующие устройства».${slot === 'awg1' && updateVpn ? ' Ключи vpn:// будут перевыпущены на новый адрес — их нужно заново импортировать в AmneziaVPN.' : ''}`}
                />
            ) : (
                <>
                    <p className="node-modal-hint">
                        Панель опубликует адрес <code className="relay-inline-code">{publicHost}:{listen}</code> как
                        клиентский для сервера «{serverName}», канал {slot}: он станет точкой входа через релей
                        и будет выдаваться клиентам канала.
                    </p>
                    <label className="relay-check">
                        <input type="checkbox" checked={assign} onChange={e => setAssign(e.target.checked)} />
                        <span className="relay-check-text">
                            <b>Перевести существующие устройства</b>
                            <span className="relay-check-hint">
                                Активные устройства сервера на этом канале переключатся на новый адрес.
                                Без галочки новые устройства подхватят адрес сами, а существующие останутся на прежнем.
                            </span>
                        </span>
                    </label>
                    {slot === 'awg1' ? (
                        <label className="relay-check">
                            <input type="checkbox" checked={updateVpn} onChange={e => setUpdateVpn(e.target.checked)} />
                            <span className="relay-check-text">
                                <b>Перевести ключи vpn:// на адрес релея</b>
                                <span className="relay-check-hint">
                                    Существующие ключи vpn:// будут перевыпущены с адресом {publicHost}:{listen},
                                    и их нужно заново импортировать в AmneziaVPN.
                                </span>
                            </span>
                        </label>
                    ) : (
                        <p className="node-modal-hint">
                            Ключи vpn:// работают только на канале awg1 — на канале {slot} они не меняются.
                        </p>
                    )}
                </>
            )}
            {error && <p className="relay-form-error" role="alert">{error}</p>}
        </RelayModal>
    );
}

// ── Вкладка ──────────────────────────────────────────────────────────────────
// Релей, у которого запущено обновление: с какой версии начинали, когда и пропадал ли он
// с сети за это время (перезапуск сервисов). По этим признакам понятно, что он обновился.
interface RelayUpdating {
    fromVersion: string | null;
    startedAt:   number;
    sawDown:     boolean;
}
const RELAY_UPDATE_POLL_MS = 3000;
const RELAY_UPDATE_TIMEOUT_MS = 5 * 60_000;

// Раздел «Amnezia Cascade» пока скрыт из интерфейса (переключатель вкладки убран);
// компонент CascadePanel и его API остались на месте.
export default function RelaysPage({ token, showMsg, updateTarget = null }: PageProps) {
    const [relays, setRelays]         = useState<RelayInfo[] | null>(null);
    const [updatingRelays, setUpdatingRelays] = useState<Record<number, RelayUpdating>>({});
    const updatingRef                 = useRef<Record<number, RelayUpdating>>({});
    const loadSeq                     = useRef(0);
    const [relayUpdateTarget, setRelayUpdateTarget] = useState<RelayInfo | null>(null);
    const [hubOk, setHubOk]           = useState(true);    // приём нод включён (NODE_PORT)
    const [hubModal, setHubModal]     = useState(false);   // диалог «Подключение серверов и релеев»
    const [serverList, setServerList] = useState<NodeInfo[]>([]);
    const [netSlots, setNetSlots]     = useState<Record<number, string[]>>({});
    const [failed, setFailed]         = useState(false);
    const [creating, setCreating]     = useState(false);
    const [settings, setSettings]     = useState<RelayInfo | null>(null);
    const [joining, setJoining]       = useState<RelayInfo | null>(null);
    const [clientAddr, setClientAddr] = useState<{ relayId: number; bindIndex: number } | null>(null);
    const [deleteConfirm, setDeleteConfirm] = useState<{ relay: RelayInfo; entrypoints: EntrypointBrief[] } | null>(null);
    const [deleteBusy, setDeleteBusy] = useState(false);

    // Слоты серверов для редактора привязок и Cascade: из GET /ui/networks. Нет связи
    // или старый бэкенд — не беда: предложим типовые awg1/sen0/sen1.
    const loadSlots = useCallback(async (tok: string) => {
        try {
            const d = await apiFetch('GET', '/ui/networks', tok);
            const m: Record<number, string[]> = {};
            for (const s of d?.servers ?? []) {
                const names = (Array.isArray(s?.slots) ? s.slots : [])
                    .map((x: any) => x?.name)
                    .filter((x: any): x is string => typeof x === 'string' && x !== '');
                if (names.length) m[s.server_id] = names;
            }
            setNetSlots(m);
        } catch { /* без данных о слотах */ }
    }, []);

    const load = useCallback(async (tok: string) => {
        const seq = ++loadSeq.current;
        try {
            const [relayData, nodeData] = await Promise.all([
                apiFetch('GET', '/ui/relays', tok),
                apiFetch('GET', '/ui/nodes', tok),   // серверы для привязок vpn (релеев в этом списке нет)
            ]);
            if (seq !== loadSeq.current) return;   // пришёл ответ на устаревший запрос
            setRelays(relayData.relays ?? []);
            setHubOk(!!relayData.hub);
            setServerList(nodeData.nodes ?? []);
            setFailed(false);
            void loadSlots(tok);
        } catch {
            if (seq !== loadSeq.current) return;
            setFailed(true); showMsg('Ошибка загрузки');
        }
    }, [loadSlots, showMsg]);

    useEffect(() => {
        if (!token) return;
        void load(token);
        const t = setInterval(() => void load(token), 15_000);
        return () => clearInterval(t);
    }, [token, load]);

    // Приём нод включили: баннер уходит сразу, «Добавить релей» становится доступной,
    // App узнаёт о хабе событием awg:hub, список перечитываем с сервера.
    const onHubSaved = useCallback((port: number) => {
        setHubModal(false);
        setHubOk(true);
        announceHub(true);
        showMsg(`Приём нод включён на порту ${port}`);
        void load(token);
    }, [load, token, showMsg]);

    const mutateUpdating = useCallback((fn: (prev: Record<number, RelayUpdating>) => Record<number, RelayUpdating>) => {
        const next = fn(updatingRef.current);
        updatingRef.current = next;
        setUpdatingRelays(next);
    }, []);

    // После 202 опрашиваем список релеев, пока у обновляющихся не появится новая версия.
    // Релей во время обновления пропадает с сети (sawDown) и возвращается с версией панели;
    // если версия сменилась или он переподключался и версия известна — обновление завершено.
    // Если релей пропал из списка или прошло 5 минут — просто снимаем пометку.
    const hasUpdating = Object.keys(updatingRelays).length > 0;
    useEffect(() => {
        if (!token || !hasUpdating) return;
        let alive = true;
        let timer = 0;
        const schedule = () => { if (alive) timer = window.setTimeout(() => void tick(), RELAY_UPDATE_POLL_MS); };

        const tick = async () => {
            if (!alive) return;
            const nowMs = Date.now();
            const stale = Object.entries(updatingRef.current)
                .filter(([, u]) => nowMs - u.startedAt >= RELAY_UPDATE_TIMEOUT_MS)
                .map(([id]) => Number(id));
            if (stale.length) {
                mutateUpdating(prev => {
                    const next = { ...prev };
                    for (const id of stale) delete next[id];
                    return next;
                });
            }
            if (Object.keys(updatingRef.current).length === 0) return;

            const seq = ++loadSeq.current;
            let list: RelayInfo[];
            let hub: boolean;
            try {
                const d = await apiFetch('GET', '/ui/relays', token);
                // Устаревший ответ (параллельный load/опрос) не применяем, но цикл не бросаем:
                // иначе опрос обновляющегося релея мог бы навсегда остановиться.
                if (!alive) return;
                if (seq !== loadSeq.current) { schedule(); return; }
                list = d?.relays ?? [];
                hub = !!d?.hub;
            } catch {
                schedule();
                return;
            }
            setRelays(list);
            setHubOk(hub);
            setFailed(false);

            const done: { name: string; version: string | null }[] = [];
            let changed = false;
            const next: Record<number, RelayUpdating> = {};
            for (const [key, u] of Object.entries(updatingRef.current)) {
                const id = Number(key);
                const r = list.find(x => x.id === id);
                if (!r) { changed = true; continue; }   // релей пропал из списка — снимаем пометку
                if (!r.online) {
                    if (!u.sawDown) changed = true;
                    next[id] = u.sawDown ? u : { ...u, sawDown: true };
                    continue;
                }
                const ver = r.version ?? null;
                if (ver !== u.fromVersion || (u.sawDown && ver != null)) {
                    changed = true;
                    done.push({ name: r.name, version: ver });
                    continue;
                }
                next[id] = u;
            }
            if (changed) mutateUpdating(() => next);
            for (const d of done) showMsg(`Релей «${d.name}» обновлён${d.version ? ` до v${d.version}` : ''}`);
            if (done.length) void load(token);
            if (Object.keys(next).length > 0) schedule();
        };

        schedule();
        return () => { alive = false; window.clearTimeout(timer); };
    }, [token, hasUpdating, load, mutateUpdating, showMsg]);

    const startRelayUpdate = useCallback((r: RelayInfo) => {
        setRelayUpdateTarget(null);
        mutateUpdating(prev => ({
            ...prev,
            [r.id]: { fromVersion: r.version ?? null, startedAt: Date.now(), sawDown: false },
        }));
        showMsg('Обновление релея запущено');
    }, [mutateUpdating, showMsg]);

    // «Больше не спрашивать»: обновляем релей сразу, без диалога подтверждения;
    // при ошибке — тост, состояние обновления не включаем.
    const onUpdateRelay = useCallback(async (r: RelayInfo) => {
        if (!getUpdateNoConfirm()) { setRelayUpdateTarget(r); return; }
        try {
            await requestUpdate(token, { kind: 'relay', id: r.id });
            startRelayUpdate(r);
        } catch (e) {
            showMsg(updateErrorText(e));
        }
    }, [token, startRelayUpdate, showMsg]);

    const retry = () => { setFailed(false); void load(token); };

    const slotsFor = useCallback((id: number | null): string[] => {
        if (id == null) return ['awg1'];
        const list = netSlots[id];
        return list && list.length ? list : ['awg1', 'sen0', 'sen1'];
    }, [netSlots]);

    const patchRelay = useCallback((id: number, patch: Partial<RelayInfo>) => {
        setRelays(prev => (prev ? prev.map(r => (r.id === id ? { ...r, ...patch } : r)) : prev));
    }, []);

    const closeAndReload = useCallback(() => {
        setCreating(false);
        setSettings(null);
        setJoining(null);
        void load(token);
    }, [token, load]);

    const doDelete = useCallback(async (r: RelayInfo, confirm: boolean) => {
        try {
            await apiFetch('DELETE', `/ui/relays/${r.id}${confirm ? '?confirm=1' : ''}`, token);
            showMsg('Релей удалён');
            setDeleteConfirm(null);
            await load(token);
        } catch (e) {
            const eps = retireConflict(e);
            if (!confirm && eps) { setDeleteConfirm({ relay: r, entrypoints: eps }); return; }
            showMsg(errText(e, 'Не удалось удалить'));
            setDeleteConfirm(null);
        }
    }, [token, load, showMsg]);

    const removeRelay = useCallback((r: RelayInfo) => {
        if (!window.confirm(`Удалить «${r.name}»? Запись и привязки уйдут вместе; awg-relay на машине отключится.`)) return;
        void doDelete(r, false);
    }, [doDelete]);

    const confirmDelete = async () => {
        if (!deleteConfirm) return;
        setDeleteBusy(true);
        try { await doDelete(deleteConfirm.relay, true); } finally { setDeleteBusy(false); }
    };

    const list = relays ?? [];
    const online = list.filter(r => r.online).length;
    const pending = list.filter(r => r.pending).length;
    const summary = list.length
        ? `${relaysWord(list.length)}${NBSP}· ${online}${NBSP}на связи${pending ? `${NBSP}· ${pending}${NBSP}ждёт подключения` : ''}`
        : '';
    const clientRelay = clientAddr && relays ? relays.find(r => r.id === clientAddr.relayId) ?? null : null;

    return (
        <>
            {!hubOk && (
                        <div className="relay-note relay-note--warn relay-hub-banner">
                            <p className="relay-hub-text">
                                Приём нод выключен — агенты серверов и релеев не смогут подключиться к панели.
                            </p>
                            <button className="btn btn--tonal" onClick={() => setHubModal(true)}>
                                <IcoSettings /> Настроить
                            </button>
                        </div>
                    )}

                    <div className="toolbar relay-toolbar">
                        {relays !== null && summary && <p className="relay-summary">{summary}</p>}
                        <div className="toolbar-btns">
                            <button
                                className="btn btn--primary"
                                onClick={() => setCreating(true)}
                                disabled={!hubOk}
                                title={!hubOk ? 'Приём нод выключен — включите его кнопкой «Настроить» в баннере выше' : ''}
                            >
                                <IcoPlus /> Добавить релей
                            </button>
                            <button className="btn btn--tonal" onClick={() => void load(token)}>
                                <IcoRefresh /> Обновить
                            </button>
                        </div>
                    </div>

                    {relays === null ? (
                        failed ? <RelayError onRetry={retry} /> : <RelaySkeleton />
                    ) : list.length === 0 ? (
                        failed ? <RelayError onRetry={retry} /> : <RelayEmpty hubOk={hubOk} onCreate={() => setCreating(true)} />
                    ) : (
                        <div className="relay-list">
                            {list.map(r => (
                                <RelayCard
                                    key={r.id}
                                    relay={r}
                                    servers={serverList}
                                    updateTarget={updateTarget}
                                    updating={!!updatingRelays[r.id]}
                                    onUpdate={() => void onUpdateRelay(r)}
                                    onSettings={() => setSettings(r)}
                                    onJoin={() => setJoining(r)}
                                    onRemove={() => removeRelay(r)}
                                    onClientAddress={i => setClientAddr({ relayId: r.id, bindIndex: i })}
                                />
                            ))}
                        </div>
                    )}

                    {relayUpdateTarget && (
                        <UpdateNodeModal
                            kind="relay"
                            token={token}
                            node={relayUpdateTarget}
                            onClose={() => setRelayUpdateTarget(null)}
                            onStarted={() => startRelayUpdate(relayUpdateTarget)}
                        />
                    )}
                    {hubModal && <HubSettingsModal token={token} onClose={() => setHubModal(false)} onSaved={onHubSaved} />}
                    {creating && <RelayCreateModal token={token} onClose={closeAndReload} showMsg={showMsg} />}
                    {settings && (
                        <RelaySettingsModal
                            token={token}
                            relay={settings}
                            serverList={serverList}
                            slotsFor={slotsFor}
                            onClose={closeAndReload}
                            showMsg={showMsg}
                            onPatched={patchRelay}
                        />
                    )}
                    {joining && <RelayJoinModal token={token} relay={joining} onClose={closeAndReload} showMsg={showMsg} />}
                    {clientAddr && clientRelay && (
                        <ClientAddressModal
                            token={token}
                            relay={clientRelay}
                            bindIndex={clientAddr.bindIndex}
                            serverList={serverList}
                            onClose={() => { setClientAddr(null); void load(token); }}
                            onChanged={() => void load(token)}
                            showMsg={showMsg}
                        />
                    )}
                    {deleteConfirm && (
                        <RelayModal
                            title={`Удалить релей «${deleteConfirm.relay.name}»?`}
                            onClose={() => { if (!deleteBusy) setDeleteConfirm(null); }}
                            closeDisabled={deleteBusy}
                            footer={(
                                <>
                                    <button className="btn btn--text" disabled={deleteBusy}
                                        onClick={() => setDeleteConfirm(null)}>Отмена</button>
                                    <button className="btn btn--danger" disabled={deleteBusy}
                                        onClick={() => void confirmDelete()}>
                                        {deleteBusy ? 'Удаляем…' : 'Удалить и перевести в архив'}
                                    </button>
                                </>
                            )}
                        >
                            <RetireConfirm
                                text="На релей ссылаются активные точки входа. Удалить релей и перевести их в архив?"
                                entrypoints={deleteConfirm.entrypoints}
                                note="Точки входа перейдут в архив (retired) и перестанут выдаваться клиентам. Запись релея и его привязки удалятся; awg-relay на машине отключится."
                            />
                        </RelayModal>
                    )}
        </>
    );
}
