// Copyright (c) 2026 Ivan Vasilev
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.
import { useCallback, useEffect, useId, useState } from 'react';
import { apiFetch, getServerId, limitDate, timeAgo, type PageProps } from '../../lib/shared';
import {
    IcoCheck, IcoGlobe, IcoHistory, IcoLogout, IcoMove, IcoPlus, IcoRefresh, IcoSettings, IcoTrash,
} from '../../components/icons';
import {
    Card, Chip, Dialog, EmptyState, KeyValue, Segmented, Skeleton, StatusDot, Toolbar,
    type ChipTone, type KeyValueItem,
} from '../../components/ui';
import './networks.css';

// Вкладка «Сети»: обзор каналов серверов — список серверов, каналы выбранного сервера
// (awg1 / sen0 / sen1), пиры канала, точки входа, перенос устройств и задания переноса SEN.
// Состояние каналов — read-only (GET /ui/networks*, internal/ui/networks_api.go): сервер без
// связи отдаёт online:false и данные из профиля, а не ошибку. Действия — перенос SEN
// (GET/POST /ui/migrations*, internal/ui/migration_api.go): панель ставит задание
// и запускает worker, ключи переставляет сервер, ссылки sen:// не меняются; и точки входа
// (POST/PUT/DELETE /ui/networks/:server/entrypoints*, internal/ui/networks_write.go):
// адрес и подпись правятся формой, состояние — только publish/drain/retire.
interface SlotSummary {
    name:       string;
    kind:       string;
    state:      string;
    listen_port: number;
    subnet:     string;
    published:  boolean;
}
interface SlotPeersCount { active: number; draining: number }
interface SlotDetail extends SlotSummary {
    endpoint:   string;
    server_pub: string;
    gen:        string;
    dns:        unknown;
    keepalive:  unknown;
    mtu:        unknown;
    peers:      SlotPeersCount;
}
interface ServerRow {
    server_id:        number;
    name:             string;
    online:           boolean;
    active_slot:      string;
    slots:            SlotSummary[];
    entrypoints_count: number;
    pending_moves:    number;
    last_seen:        number | null;
}
interface Entrypoint {
    id:                number;
    slot:              string;
    kind:              string;
    host:              string;
    port:              number;
    relay_id:          number | null;
    label:             string;
    provider:          string;
    state:             string;
    published_at:      number | null;
    drain_until:       number | null;
    last_ok_at:        number | null;
    last_handshake_at: number | null;
    note:              string | null;
}
interface Move {
    id:         number;
    device_id:  number;
    from_slot:  string | null;
    to_slot:    string;
    state:      string;
    updated_at: number;
}
interface ServerDetail {
    server_id:   number;
    name:        string;
    online:      boolean;
    active_slot: string;
    last_seen:   number | null;
    slots:       SlotDetail[];
    entrypoints: Entrypoint[];
    moves:       Move[];
    capabilities: { multi_network: boolean };
}
interface Peer {
    device_id:   number;
    ip:          string | null;
    peer_pub:    string | null;
    state:       string;
    drain_until: number | null;
}
// Задание переноса SEN (GET /ui/migrations): состояния хранения — pending/running/done/
// failed/cancelled, переносы — как у device_moves.
interface MigMove {
    id:           number;
    device_id:    number;
    from_slot:    string | null;
    to_slot:      string;
    state:        string;
    attempts:     number;
    last_error:   string | null;
    created_at:   number;
    updated_at:   number;
    started_at:   number | null;
    confirmed_at: number | null;
}
interface MigJob {
    id:          number;
    server_id:   number;
    state:       string;
    total:       number;
    done:        number;
    failed:      number;
    from:        string;
    to:          string;
    reason:      string;
    hard:        boolean;
    error:       string;
    created_at:  number;
    finished_at: number | null;
    moves:       MigMove[];
}

const errText = (e: any, fallback: string): string => e?.response?.data?.error ?? fallback;

// Числа и единицы не разрываются переносом: «2 точки входа» остаётся одной фразой.
const NBSP = '\u00A0';
const plural = (n: number, one: string, few: string, many: string): string => {
    const m10 = n % 10, m100 = n % 100;
    return m10 === 1 && m100 !== 11 ? one
        : m10 >= 2 && m10 <= 4 && (m100 < 12 || m100 > 14) ? few : many;
};
const serversWord    = (n: number) => `${n}${NBSP}${plural(n, 'сервер', 'сервера', 'серверов')}`;
const entrypointsWord = (n: number) => `${n}${NBSP}${plural(n, 'точка входа', 'точки входа', 'точек входа')}`;
const movesWord      = (n: number) => `${n}${NBSP}${plural(n, 'перенос', 'переноса', 'переносов')}`;
const queueWord      = (n: number) => `${movesWord(n)} в очереди`;

const pad2 = (n: number) => String(n).padStart(2, '0');
const clock = (ts: number): string => {
    const d = new Date(ts * 1000);
    return `${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
};

// Значение из профиля приходит любым (dns — строка или массив, mtu — число): показываем
// как есть, пустое не выводим вовсе, чтобы не плодить прочерки.
function anyText(v: unknown): string {
    if (v == null || v === '') return '';
    if (Array.isArray(v)) return v.map(x => String(x)).join(', ');
    if (typeof v === 'object') return JSON.stringify(v);
    return String(v);
}

const genText = (g: string): string => (g === '3.1' ? 'AWG 3.1' : g === '2' ? 'AWG 2.0' : g);
const kindText = (k: string): string => (k === 'vpn' ? 'VPN' : k === 'sen' ? 'SEN' : k);

// Состояние канала: сервер отдаёт active/standby/draining/retired/failed, а профиль 0.5 —
// up/down. И то и другое значит одно: канал работает, ждёт или выводится.
function slotChip(s: SlotSummary, active: string): { text: string; tone: ChipTone } {
    if (s.state === 'failed')   return { text: 'сбой', tone: 'error' };
    if (s.state === 'draining') return { text: 'выводится', tone: 'warning' };
    if (s.state === 'retired')  return { text: 'выведен', tone: 'neutral' };
    if (s.name === active)      return { text: 'активный', tone: 'accent' };
    if (s.state === 'standby' || s.state === 'down') return { text: 'резерв', tone: 'neutral' };
    if (s.state === 'up' || s.state === 'active')    return { text: 'работает', tone: 'success' };
    return { text: s.state || 'нет данных', tone: 'neutral' };
}

const epChip = (s: string): { text: string; tone: ChipTone } =>
    s === 'published' ? { text: 'опубликована', tone: 'success' }
        : s === 'draining' ? { text: 'выводится', tone: 'warning' }
        : s === 'retired' ? { text: 'выведена', tone: 'neutral' }
        : { text: s || 'нет данных', tone: 'neutral' };

const moveChip = (s: string): { text: string; tone: ChipTone } =>
    s === 'pending' ? { text: 'в очереди', tone: 'warning' }
        : s === 'running' ? { text: 'ждёт подтверждения', tone: 'accent' }
        : s === 'confirmed' ? { text: 'перенесён', tone: 'success' }
        : s === 'failed' ? { text: 'ошибка', tone: 'error' }
        : s === 'cancelled' ? { text: 'пропущен', tone: 'neutral' }
        : { text: s || 'нет данных', tone: 'neutral' };

// Состояние задания переноса. В БД завершённое задание лежит как done (старые записи —
// confirmed): оба читаются одинаково, человеку — «завершено».
const jobActive = (j: MigJob): boolean => j.state === 'pending' || j.state === 'running';
const jobChip = (s: string): { text: string; tone: ChipTone } =>
    s === 'pending' ? { text: 'ждёт запуска', tone: 'warning' }
        : s === 'running' ? { text: 'идёт', tone: 'accent' }
        : s === 'failed' ? { text: 'ошибка', tone: 'error' }
        : s === 'cancelled' ? { text: 'прервано', tone: 'neutral' }
        : s === 'done' || s === 'confirmed' ? { text: 'завершено', tone: 'success' }
        : { text: s || 'нет данных', tone: 'neutral' };
const jobsWord    = (n: number) => `${n}${NBSP}${plural(n, 'задание', 'задания', 'заданий')}`;
const devicesWord = (n: number) => `${n}${NBSP}${plural(n, 'устройство', 'устройства', 'устройств')}`;

const jobCounts = (j: MigJob): string =>
    `перенесено ${j.done} из ${j.total}${j.failed ? ` · ошибок ${j.failed}` : ''}`;

// options.error: у отмены без подробностей текст «прервано» дублирует чип, его не показываем.
const jobReason = (j: MigJob): string => {
    const text = (j.error || '').trim();
    return j.state === 'cancelled' && text === 'прервано' ? '' : text;
};

const peerChip = (s: string): { text: string; tone: ChipTone } =>
    s === 'active' ? { text: 'активен', tone: 'success' }
        : s === 'draining' ? { text: 'выводится', tone: 'warning' }
        : { text: s || 'нет данных', tone: 'neutral' };

// Тип точки входа: прямая на сервере, через релей панели или проброс порта (DNAT).
const entryKind = (k: string): string =>
    k === 'direct' ? 'прямая'
        : k === 'relay' ? 'через релей'
        : k === 'dnat' ? 'DNAT'
        : (k || '—');

// Действия строки: набор зависит от состояния. Состояние меняют только publish/drain/retire,
// поэтому правку в draining/retired не предлагаем — сначала точку нужно опубликовать.
type EpAct = 'publish' | 'drain' | 'retire' | 'edit' | 'delete';
// Действия, которые уходят на сервер: правка открывает форму, остальные — запрос.
type EpRun = Exclude<EpAct, 'edit'>;

const EP_ACT_LABEL: Record<EpAct, string> = {
    publish: 'Опубликовать',
    drain:   'Вывести',
    retire:  'В архив',
    edit:    'Изменить',
    delete:  'Удалить',
};

const epActions = (state: string): EpAct[] =>
    state === 'draining' ? ['publish', 'retire', 'delete']
        : state === 'retired' ? ['publish', 'delete']
            : state === 'published' ? ['drain', 'retire', 'edit', 'delete']
                : ['publish', 'delete'];

// Иконки действий: public — «опубликовать», logout — «вывести», history — «в архив»,
// tune — «изменить», delete — удаление. Подпись живёт в title и aria-label.
function EpActIcon({ act }: { act: EpAct }) {
    return act === 'publish' ? <IcoGlobe />
        : act === 'drain' ? <IcoLogout />
            : act === 'retire' ? <IcoHistory />
                : act === 'edit' ? <IcoSettings />
                    : <IcoTrash />;
}

const ago = (ts: number | null): string => {
    if (!ts) return '—';
    // Свежий ответ читается «5 мин назад», старый — датой: «72 ч назад» не помогает.
    return Math.floor(Date.now() / 1000) - ts >= 86400 ? limitDate(ts) : `${timeAgo(ts)} назад`;
};

// ── Заголовок раздела ────────────────────────────────────────────────────────
function Section({ id, title, note, actions, children }: {
    id:       string;
    title:    string;
    note?:    string;
    actions?: React.ReactNode;
    children: React.ReactNode;
}) {
    return (
        <section className="net-block" aria-labelledby={id}>
            <div className="net-block-head">
                <h4 className="net-h" id={id}>{title}</h4>
                {(note || actions) && (
                    <div className="net-block-tools">
                        {note && <span className="net-note">{note}</span>}
                        {actions}
                    </div>
                )}
            </div>
            {children}
        </section>
    );
}

// ── Загрузка ─────────────────────────────────────────────────────────────────
function PageSkeleton() {
    return (
        <>
            <p className="net-sr" role="status">Загрузка сетей…</p>
            <div className="net" aria-hidden="true">
                <div className="net-side">
                    <Skeleton width="38%" height={14} />
                    {[0, 1, 2].map(i => (
                        <div className="net-sk-card" key={i}>
                            <Skeleton width="62%" height={14} />
                            <Skeleton width="84%" height={10} />
                        </div>
                    ))}
                </div>
                <div className="net-detail">
                    <div className="net-sk-card">
                        <Skeleton width="42%" height={16} />
                        <Skeleton width="66%" height={10} />
                    </div>
                    <div className="net-slots">
                        {[0, 1].map(i => (
                            <div className="net-sk-card" key={i}>
                                <Skeleton width="34%" height={14} />
                                <Skeleton width="74%" height={10} />
                                <Skeleton width="58%" height={10} />
                            </div>
                        ))}
                    </div>
                </div>
            </div>
        </>
    );
}

function RowsSkeleton({ rows = 3 }: { rows?: number }) {
    return (
        <div className="net-sk-rows" aria-hidden="true">
            {Array.from({ length: rows }, (_, i) => (
                <div className="net-sk-card" key={i}>
                    <Skeleton width="52%" height={12} />
                    <Skeleton width="76%" height={10} />
                </div>
            ))}
        </div>
    );
}

// ── Ошибка ───────────────────────────────────────────────────────────────────
function LoadError({ text, onRetry }: { text: string; onRetry: () => void }) {
    return (
        <div className="net-error" role="alert">
            <p className="net-error-title">Не удалось загрузить сети</p>
            <p className="net-error-text">{text}</p>
            <button type="button" className="btn" onClick={onRetry}>
                <IcoRefresh /> Повторить
            </button>
        </div>
    );
}

function InlineError({ text, onRetry }: { text: string; onRetry: () => void }) {
    return (
        <div className="net-inline-error" role="alert">
            <span className="net-inline-text">{text}</span>
            <button type="button" className="btn btn--text" onClick={onRetry}>Повторить</button>
        </div>
    );
}

// ── Точки входа: таблица на десктопе, карточки на узком экране ───────────────
// Действия строки — иконки с подписью в title/aria-label: плотная таблица не растёт,
// на телефоне те же кнопки остаются тач-целями 44 px.
function EntrypointList({ list, busyId, onAct }: {
    list:   Entrypoint[];
    busyId: number | null;
    onAct:  (ep: Entrypoint, act: EpAct) => void;
}) {
    const actions = (e: Entrypoint) => (
        <div className="net-ep-actions">
            {epActions(e.state).map(a => (
                <button
                    key={a}
                    type="button"
                    className={`btn-icon net-ep-act${a === 'delete' ? ' btn-icon--danger' : a === 'edit' ? ' btn-icon--neutral' : ''}`}
                    title={EP_ACT_LABEL[a]}
                    aria-label={`${EP_ACT_LABEL[a]}: ${e.host}:${e.port}`}
                    disabled={busyId === e.id}
                    onClick={() => onAct(e, a)}
                >
                    <EpActIcon act={a} />
                </button>
            ))}
        </div>
    );

    return (
        <>
            <div className="table-card">
                <table className="net-table">
                    <thead>
                        <tr>
                            <th>Канал</th>
                            <th className="net-ep-addr">Адрес</th>
                            <th>Тип</th>
                            <th>Последний ответ</th>
                            <th>Состояние</th>
                            <th className="net-ep-th">Действия</th>
                        </tr>
                    </thead>
                    <tbody>
                        {list.map(e => {
                            const st = epChip(e.state);
                            const extra = e.label || e.provider;
                            return (
                                <tr key={e.id}>
                                    <td className="td-mono">{e.slot}</td>
                                    <td className="net-ep-addr">
                                        <span className="net-addr">
                                            <span className="net-host">{e.host}</span>:<span className="net-port">{e.port}</span>
                                        </span>
                                        {extra && <span className="net-cell-sub" title={e.note ?? undefined}>{extra}</span>}
                                    </td>
                                    <td>{entryKind(e.kind)}</td>
                                    <td>{e.last_ok_at
                                        ? <span title={limitDate(e.last_ok_at)}>{ago(e.last_ok_at)}</span>
                                        : '—'}</td>
                                    <td>
                                        <Chip tone={st.tone} dot>{st.text}</Chip>
                                        {e.state === 'draining' && e.drain_until && (
                                            <span className="net-cell-sub">до {limitDate(e.drain_until)}</span>
                                        )}
                                    </td>
                                    <td className="net-ep-cell">{actions(e)}</td>
                                </tr>
                            );
                        })}
                    </tbody>
                </table>
            </div>
            <ul className="net-cards net-only-narrow">
                {list.map(e => {
                    const st = epChip(e.state);
                    return (
                        <li className="net-row" key={e.id}>
                            <span className="net-row-top">
                                <span className="net-addr">
                                    <span className="net-host">{e.host}</span>:<span className="net-port">{e.port}</span>
                                </span>
                                <Chip tone={st.tone} dot>{st.text}</Chip>
                            </span>
                            <span className="net-row-sub">
                                канал <span className="net-mono">{e.slot}</span> · {entryKind(e.kind)}
                            </span>
                            {e.last_ok_at && (
                                <span className="net-row-sub">отвечала {ago(e.last_ok_at)}</span>
                            )}
                            {e.state === 'draining' && e.drain_until && (
                                <span className="net-row-sub">выводится до {limitDate(e.drain_until)}</span>
                            )}
                            {(e.label || e.provider) && (
                                <span className="net-row-sub">{e.label || e.provider}</span>
                            )}
                            {actions(e)}
                        </li>
                    );
                })}
            </ul>
        </>
    );
}

// ── Форма точки входа: создание и правка ─────────────────────────────────────
type EpKind = 'direct' | 'relay' | 'dnat';

const EP_KINDS: { value: EpKind; label: string }[] = [
    { value: 'direct', label: 'Прямая' },
    { value: 'relay',  label: 'Через релей' },
    { value: 'dnat',   label: 'DNAT' },
];

// Форма правит одну строку entrypoints: канал, вид, адрес и подпись. Состояние тела не
// трогает — им управляют кнопки строки. Ошибку сервера показываем здесь же и диалог не
// закрываем: человек исправляет поле и повторяет, ничего не набирая заново.
function EntrypointForm({ token, serverId, slots, activeSlot, entry, onClose, onSaved, showMsg }: {
    token:      string;
    serverId:   number;
    slots:      SlotSummary[];
    activeSlot: string;
    entry?:     Entrypoint;
    onClose:    () => void;
    onSaved:    () => void;
    showMsg:    (text: string) => void;
}) {
    const titleId = useId();
    const base = useId();
    const fieldId = (name: string) => `${base}-${name}`;

    // Точка входа живёт на канале сервера: awg1 или SEN. Прочие каналы из профиля не
    // предлагаем, а если фильтр ничего не оставил — показываем всё, что есть.
    // Профиля может не быть вовсе: тогда остаётся awg1 — умолчание бэкенда.
    const options: { name: string; kind: string }[] = (() => {
        const ok = slots.filter(s => s.name === 'awg1' || s.kind === 'sen');
        const list = (ok.length ? ok : slots).map(s => ({ name: s.name, kind: s.kind }));
        return list.length ? list : [{ name: 'awg1', kind: 'vpn' }];
    })();

    const initialSlot = entry?.slot
        ?? options.find(s => s.name === activeSlot)?.name
        ?? options[0].name;
    // Канал сохранённой точки мог исчезнуть из профиля: не теряем его из списка.
    const shownOptions = options.some(o => o.name === initialSlot)
        ? options
        : [{ name: initialSlot, kind: '' }, ...options];

    const [slot, setSlot] = useState(initialSlot);
    const [kind, setKind] = useState<EpKind>(() =>
        entry?.kind === 'relay' || entry?.kind === 'dnat' ? entry.kind : 'direct');
    const [host, setHost] = useState(entry?.host ?? '');
    const [port, setPort] = useState(entry ? String(entry.port) : '');
    const [relayId, setRelayId] = useState(entry?.relay_id ? String(entry.relay_id) : '');
    const [label, setLabel] = useState(entry?.label ?? '');
    const [provider, setProvider] = useState(entry?.provider ?? '');
    const [note, setNote] = useState(entry?.note ?? '');
    const [busy, setBusy] = useState(false);
    const [err, setErr] = useState('');
    const [fields, setFields] = useState<Record<string, string>>({});

    const submit = async () => {
        if (busy) return;
        const next: Record<string, string> = {};
        const hostText = host.trim();
        if (!hostText) next.host = 'Укажите адрес: домен или IP';
        const portNum = Number(port);
        if (!port.trim() || !Number.isInteger(portNum) || portNum < 1 || portNum > 65535) {
            next.port = 'Целое число от 1 до 65535';
        }
        const relayNum = Number(relayId);
        if (kind === 'relay' && (!relayId.trim() || !Number.isInteger(relayNum) || relayNum <= 0)) {
            next.relayId = 'Положительный ID релея';
        }
        setFields(next);
        if (Object.keys(next).length > 0) { setErr(''); return; }

        setBusy(true);
        setErr('');
        try {
            const body = {
                slot,
                kind,
                host:     hostText,
                port:     portNum,
                relay_id: kind === 'relay' ? relayNum : null,
                label:    label.trim(),
                provider: provider.trim(),
                note:     note.trim() || null,
            };
            await apiFetch(
                entry ? 'PUT' : 'POST',
                entry
                    ? `/ui/networks/${serverId}/entrypoints/${entry.id}`
                    : `/ui/networks/${serverId}/entrypoints`,
                token,
                body,
            );
            showMsg(entry ? 'Точка входа сохранена' : 'Точка входа добавлена');
            onSaved();
        } catch (e) {
            // 400/404/409 — текст сервера; диалог остаётся открытым.
            setErr(errText(e, 'Не удалось сохранить точку входа'));
        } finally {
            setBusy(false);
        }
    };

    return (
        <Dialog onClose={onClose} labelledBy={titleId} closeOnScrim={!busy} closeOnEscape={!busy}>
            <h3 className="ui-dialog-title" id={titleId}>
                {entry ? 'Изменить точку входа' : 'Добавить точку входа'}
            </h3>
            <p className="ui-dialog-text">
                Точка входа — адрес, по которому клиенты и релеи ходят на сервер.
                Состояние (опубликована, выводится, в архиве) меняется кнопками в списке.
            </p>

            <form
                className="net-form"
                noValidate
                onSubmit={e => { e.preventDefault(); void submit(); }}
            >
                <div className="net-form-row">
                    <label className="net-field net-field-grow">
                        <span className="net-field-label">Канал</span>
                        <select className="field" value={slot} onChange={e => setSlot(e.target.value)}>
                            {shownOptions.map(s => (
                                <option key={s.name} value={s.name}>
                                    {s.name}{s.kind ? ` · ${kindText(s.kind)}` : ''}
                                </option>
                            ))}
                        </select>
                    </label>
                    <div className="net-field net-field-kind">
                        <span className="net-field-label">Вид</span>
                        <Segmented<EpKind>
                            value={kind}
                            options={EP_KINDS}
                            onChange={setKind}
                            ariaLabel="Вид точки входа"
                        />
                    </div>
                </div>

                <div className="net-form-row">
                    <label className="net-field net-field-grow">
                        <span className="net-field-label">Адрес</span>
                        <input
                            className="field"
                            value={host}
                            placeholder="vpn.example.com"
                            autoComplete="off"
                            spellCheck={false}
                            aria-invalid={fields.host ? true : undefined}
                            aria-describedby={fields.host ? fieldId('host-err') : undefined}
                            onChange={e => { setHost(e.target.value); setFields(f => ({ ...f, host: '' })); }}
                        />
                        {fields.host && <span className="net-field-err" id={fieldId('host-err')}>{fields.host}</span>}
                    </label>
                    <label className="net-field net-field-port">
                        <span className="net-field-label">Порт</span>
                        <input
                            className="field"
                            type="number"
                            inputMode="numeric"
                            min={1}
                            max={65535}
                            placeholder="51820"
                            value={port}
                            aria-invalid={fields.port ? true : undefined}
                            aria-describedby={fields.port ? fieldId('port-err') : undefined}
                            onChange={e => { setPort(e.target.value); setFields(f => ({ ...f, port: '' })); }}
                        />
                        {fields.port && <span className="net-field-err" id={fieldId('port-err')}>{fields.port}</span>}
                    </label>
                </div>

                {kind === 'relay' && (
                    <label className="net-field net-field-narrow">
                        <span className="net-field-label">ID релея</span>
                        <input
                            className="field"
                            type="number"
                            inputMode="numeric"
                            min={1}
                            value={relayId}
                            placeholder="1"
                            aria-invalid={fields.relayId ? true : undefined}
                            aria-describedby={fields.relayId ? fieldId('relay-err') : undefined}
                            onChange={e => { setRelayId(e.target.value); setFields(f => ({ ...f, relayId: '' })); }}
                        />
                        {fields.relayId
                            ? <span className="net-field-err" id={fieldId('relay-err')}>{fields.relayId}</span>
                            : <span className="net-field-hint">Номер релея из вкладки «Релеи».</span>}
                    </label>
                )}

                <div className="net-form-grid">
                    <label className="net-field net-field-grow">
                        <span className="net-field-label">Подпись</span>
                        <input
                            className="field"
                            value={label}
                            maxLength={80}
                            placeholder="Основной вход, Франкфурт"
                            onChange={e => setLabel(e.target.value)}
                        />
                    </label>
                    <label className="net-field net-field-grow">
                        <span className="net-field-label">Провайдер</span>
                        <input
                            className="field"
                            value={provider}
                            maxLength={64}
                            placeholder="Hetzner"
                            onChange={e => setProvider(e.target.value)}
                        />
                    </label>
                </div>

                <label className="net-field">
                    <span className="net-field-label">Заметка</span>
                    <textarea
                        className="field net-textarea"
                        value={note}
                        rows={3}
                        placeholder="Что важно помнить об этом адресе"
                        onChange={e => setNote(e.target.value)}
                    />
                </label>

                {err && <p className="net-form-error" role="alert">{err}</p>}

                <div className="ui-dialog-actions">
                    <button type="button" className="btn btn--text" onClick={onClose} disabled={busy}>
                        Отмена
                    </button>
                    <button type="submit" className="btn btn--primary" disabled={busy}>
                        {busy ? 'Сохраняем…' : entry ? 'Сохранить' : 'Добавить'}
                    </button>
                </div>
            </form>
        </Dialog>
    );
}

// ── Подтверждение действия с точкой входа ────────────────────────────────────
const epConfirmText = (act: EpRun, ep: Entrypoint): string =>
    act === 'drain'
        ? `Точка ${ep.host}:${ep.port} перестанет выдаваться клиентам. Вернуть её можно кнопкой «Опубликовать».`
        : act === 'retire'
            ? `Точка ${ep.host}:${ep.port} уйдёт в архив. Клиенты, у которых этот адрес уже прописан, `
                + 'достучаться не смогут; вернуть её можно публикацией.'
            : `Точка ${ep.host}:${ep.port} удалится из профиля сервера без возможности вернуть.`;

function EntrypointConfirm({ ep, act, busy, onClose, onConfirm }: {
    ep:        Entrypoint;
    act:       EpRun;
    busy:      boolean;
    onClose:   () => void;
    onConfirm: () => void;
}) {
    const titleId = useId();
    const title = act === 'drain' ? 'Вывести точку входа?' : act === 'retire' ? 'Убрать в архив?' : 'Удалить точку входа?';
    return (
        <Dialog role="alertdialog" labelledBy={titleId} onClose={onClose} closeOnScrim={!busy} closeOnEscape={!busy}>
            <h3 className="ui-dialog-title" id={titleId}>{title}</h3>
            <p className="ui-dialog-text">{epConfirmText(act, ep)}</p>
            <div className="ui-dialog-actions">
                <button type="button" className="btn btn--text" onClick={onClose} disabled={busy}>
                    {act === 'delete' ? 'Оставить' : 'Отмена'}
                </button>
                <button
                    type="button"
                    className={`btn ${act === 'delete' ? 'btn--danger' : 'btn--primary'}`}
                    onClick={onConfirm}
                    disabled={busy}
                >
                    {busy ? 'Минуту…' : act === 'drain' ? 'Вывести' : act === 'retire' ? 'В архив' : 'Удалить'}
                </button>
            </div>
        </Dialog>
    );
}

// ── Переносы устройств ───────────────────────────────────────────────────────
function MoveList({ list }: { list: Move[] }) {
    return (
        <>
            <div className="table-card">
                <table className="net-table">
                    <thead>
                        <tr>
                            <th>Устройство</th>
                            <th>Перенос</th>
                            <th>Обновлён</th>
                            <th>Состояние</th>
                        </tr>
                    </thead>
                    <tbody>
                        {list.map(m => {
                            const st = moveChip(m.state);
                            return (
                                <tr key={m.id}>
                                    <td className="td-mono">#{m.device_id}</td>
                                    <td className="td-mono">{m.from_slot ?? '—'} → {m.to_slot}</td>
                                    <td>{m.updated_at
                                        ? <span title={limitDate(m.updated_at)}>{ago(m.updated_at)}</span>
                                        : '—'}</td>
                                    <td><Chip tone={st.tone} dot>{st.text}</Chip></td>
                                </tr>
                            );
                        })}
                    </tbody>
                </table>
            </div>
            <ul className="net-cards net-only-narrow">
                {list.map(m => {
                    const st = moveChip(m.state);
                    return (
                        <li className="net-row" key={m.id}>
                            <span className="net-row-top">
                                <span className="net-mono">#{m.device_id}</span>
                                <Chip tone={st.tone} dot>{st.text}</Chip>
                            </span>
                            <span className="net-row-sub">
                                <span className="net-mono">{m.from_slot ?? '—'} → {m.to_slot}</span>
                                {m.updated_at && <> · {ago(m.updated_at)}</>}
                            </span>
                        </li>
                    );
                })}
            </ul>
        </>
    );
}

// ── Пиры выбранного канала ───────────────────────────────────────────────────
function PeerList({ list }: { list: Peer[] }) {
    return (
        <>
            <div className="table-card">
                <table className="net-table">
                    <thead>
                        <tr>
                            <th>Устройство</th>
                            <th>IP</th>
                            <th>Состояние</th>
                            <th>Вывод до</th>
                        </tr>
                    </thead>
                    <tbody>
                        {list.map(p => {
                            const st = peerChip(p.state);
                            return (
                                <tr key={p.device_id}>
                                    <td className="td-mono">#{p.device_id}</td>
                                    <td className="td-mono">{p.ip || '—'}</td>
                                    <td><Chip tone={st.tone} dot>{st.text}</Chip></td>
                                    <td>{p.drain_until ? limitDate(p.drain_until) : '—'}</td>
                                </tr>
                            );
                        })}
                    </tbody>
                </table>
            </div>
            <ul className="net-cards net-only-narrow">
                {list.map(p => {
                    const st = peerChip(p.state);
                    return (
                        <li className="net-row" key={p.device_id}>
                            <span className="net-row-top">
                                <span className="net-mono">#{p.device_id}</span>
                                <Chip tone={st.tone} dot>{st.text}</Chip>
                            </span>
                            <span className="net-row-sub">
                                <span className="net-mono">{p.ip || 'IP неизвестен'}</span>
                                {p.drain_until && <> · до {limitDate(p.drain_until)}</>}
                            </span>
                        </li>
                    );
                })}
            </ul>
        </>
    );
}

// ── Настройки выбранного канала ──────────────────────────────────────────────
function SlotConfig({ slot }: { slot: SlotDetail }) {
    const items: KeyValueItem[] = [];
    if (slot.endpoint)   items.push({ label: 'Внешний адрес',  value: slot.endpoint, mono: true });
    if (slot.server_pub) items.push({ label: 'Публичный ключ', value: slot.server_pub, mono: true });
    if (slot.gen)        items.push({ label: 'Поколение',      value: genText(slot.gen) });
    const dns = anyText(slot.dns);
    if (dns)             items.push({ label: 'DNS',            value: dns, mono: true });
    const ka = anyText(slot.keepalive);
    if (ka)              items.push({ label: 'Keepalive',      value: ka, mono: true });
    const mtu = anyText(slot.mtu);
    if (mtu)             items.push({ label: 'MTU',            value: mtu, mono: true });
    if (items.length === 0) return null;
    return (
        <Card tone="sunken" title="Настройки канала" hint={slot.name} className="net-config">
            <KeyValue items={items} ariaLabel={`Настройки канала ${slot.name}`} />
        </Card>
    );
}

// ── Перенос SEN ──────────────────────────────────────────────────────────────
// Полоса прогресса: done — перенесённые, failed — неудавшиеся (их можно повторить).
function JobProgress({ job }: { job: MigJob }) {
    const total = job.total || job.moves.length;
    const settled = Math.min(job.done + job.failed, total);
    const donePct = total ? (job.done / total) * 100 : 0;
    const failPct = total ? (job.failed / total) * 100 : 0;
    return (
        <div className="net-progress-wrap">
            <div
                className="net-progress"
                role="progressbar"
                aria-label="Перенесено устройств"
                aria-valuemin={0}
                aria-valuemax={Math.max(total, 1)}
                aria-valuenow={settled}
            >
                <span className="net-progress-done" style={{ width: `${donePct}%` }} />
                {job.failed > 0 && <span className="net-progress-fail" style={{ width: `${failPct}%` }} />}
            </div>
            <p className="net-note">
                {job.done} из {total}
                {job.failed > 0 && <> · <span className="net-fail-text">ошибок {job.failed}</span></>}
                {job.state === 'running' && <> · перенос идёт, ждём подключения устройств</>}
            </p>
        </div>
    );
}

// Переносы задания: таблица на десктопе, карточки на узком экране. Причина отказа —
// last_error строкой, без ключей: их в ответе API нет.
function MigMoves({ moves }: { moves: MigMove[] }) {
    return (
        <>
            <div className="table-card">
                <table className="net-table">
                    <thead>
                        <tr>
                            <th>Устройство</th>
                            <th>Состояние</th>
                            <th>Обновлён</th>
                            <th>Ошибка</th>
                        </tr>
                    </thead>
                    <tbody>
                        {moves.map(m => {
                            const st = moveChip(m.state);
                            return (
                                <tr key={m.id}>
                                    <td>
                                        <span className="td-mono">#{m.device_id}</span>
                                        {m.attempts > 1 && <span className="net-cell-sub">попыток {m.attempts}</span>}
                                    </td>
                                    <td><Chip tone={st.tone} dot>{st.text}</Chip></td>
                                    <td>{m.updated_at
                                        ? <span title={limitDate(m.updated_at)}>{ago(m.updated_at)}</span>
                                        : '—'}</td>
                                    <td>{m.last_error
                                        ? <span className="net-move-error" title={m.last_error}>{m.last_error}</span>
                                        : '—'}</td>
                                </tr>
                            );
                        })}
                    </tbody>
                </table>
            </div>
            <ul className="net-cards net-only-narrow">
                {moves.map(m => {
                    const st = moveChip(m.state);
                    return (
                        <li className="net-row" key={m.id}>
                            <span className="net-row-top">
                                <span className="net-mono">#{m.device_id}</span>
                                <Chip tone={st.tone} dot>{st.text}</Chip>
                            </span>
                            <span className="net-row-sub">
                                {m.attempts > 1 && <>попыток {m.attempts} · </>}
                                {m.updated_at ? ago(m.updated_at) : '—'}
                            </span>
                            {m.last_error && <span className="net-move-error">{m.last_error}</span>}
                        </li>
                    );
                })}
            </ul>
        </>
    );
}

// История заданий: последние завершённые, компактно. Разбор переносов — у активного.
function JobHistory({ jobs }: { jobs: MigJob[] }) {
    return (
        <ul className="net-jobs">
            {jobs.map(j => {
                const st = jobChip(j.state);
                const reason = jobReason(j);
                return (
                    <li className="net-job-row" key={j.id}>
                        <span className="net-job-row-top">
                            <span className="net-mono">{j.from} → {j.to}</span>
                            <Chip tone={st.tone} dot>{st.text}</Chip>
                        </span>
                        <span className="net-row-sub">
                            {jobCounts(j)}
                            {j.hard && ' · жёсткий'}
                            {j.finished_at ? ` · ${limitDate(j.finished_at)}` : ''}
                        </span>
                        {reason && <span className="net-move-error" title={reason}>{reason}</span>}
                    </li>
                );
            })}
        </ul>
    );
}

// Задание переноса: ход, переносы и действия. «Паузы» нет: worker либо идёт, либо прерван.
function JobCard({ job, busy, onRetry, onAbort }: {
    job:     MigJob;
    busy:    boolean;
    onRetry: () => void;
    onAbort: () => void;
}) {
    const st = jobChip(job.state);
    const reason = jobReason(job);
    // «Завершено» — только у успешного: у failed/cancelled задание остановилось.
    const ended = job.state === 'failed' || job.state === 'cancelled' ? 'остановлено' : 'завершено';
    const hint = `задание #${job.id}${job.hard ? ' · жёсткий' : ''} · `
        + (job.finished_at ? `${ended} ${limitDate(job.finished_at)}` : `создано ${limitDate(job.created_at)}`);
    return (
        <Card
            title={`Перенос ${job.from} → ${job.to}`}
            hint={hint}
            actions={<Chip tone={st.tone} dot>{st.text}</Chip>}
            className="net-job"
        >
            <JobProgress job={job} />
            {reason && (
                <p className={`net-job-reason${job.state === 'failed' ? ' is-error' : ''}`} role="status">
                    {reason}
                </p>
            )}
            {job.moves.length > 0
                ? <MigMoves moves={job.moves} />
                : <p className="net-note">В задании нет переносов.</p>}
            {(job.state === 'failed' || jobActive(job)) && (
                <div className="net-job-foot">
                    {job.state === 'failed' && (
                        <button type="button" className="btn btn--tonal" onClick={onRetry} disabled={busy}>
                            <IcoRefresh /> Повторить
                        </button>
                    )}
                    {jobActive(job) && (
                        <button type="button" className="btn btn--danger" onClick={onAbort} disabled={busy}>
                            Прервать
                        </button>
                    )}
                </div>
            )}
        </Card>
    );
}

// Диалог создания: цель, жёсткий перенос и честное предупреждение, что ждём rekey.
function MigrateDialog({ token, serverId, from, targets, devices, onClose, onStarted, onReload, showMsg }: {
    token:     string;
    serverId:  number;
    from:      string;
    targets:   string[];
    devices:   number;
    onClose:   () => void;
    onStarted: () => void;
    onReload:  () => void;
    showMsg:   (text: string) => void;
}) {
    const titleId = useId();
    const [to, setTo]     = useState(targets[0] ?? '');
    const [hard, setHard] = useState(false);
    const [busy, setBusy] = useState(false);
    const [err, setErr]   = useState('');
    // Задание уже создано, а запуск не удался: повторяем только start, а не создание
    // (иначе смена цели дала бы 409 и задание осталось бы без запуска).
    const [jobId, setJobId] = useState<number | null>(null);

    const submit = async () => {
        if (!to || busy) return;
        setBusy(true);
        setErr('');
        try {
            let id = jobId;
            if (id === null) {
                const r = await apiFetch('POST', '/ui/migrations/legacy-sen', token, {
                    server_id: serverId, to_slot: to, hard,
                });
                id = Number(r?.job_id);
                if (!id) throw new Error('панель не вернула номер задания');
                setJobId(id);
            }
            try {
                await apiFetch('POST', `/ui/migrations/${id}/start`, token);
            } catch (e) {
                // 409 значит, что worker уже идёт, — это не ошибка.
                if ((e as any)?.response?.status === 409) {
                    showMsg('Перенос уже запущен');
                    onStarted();
                    return;
                }
                setErr(`Задание №${id} создано, но не запустилось: ${errText(e, 'сервер не ответил')}.`
                    + ' Нажмите «Запустить» — повтор вернёт то же задание.');
                onReload();
                return;
            }
            showMsg('Перенос запущен');
            onStarted();
        } catch (e) {
            // Ошибки создания: задание не появилось, повтор создаст то же (дедуп на сервере).
            setErr(errText(e, 'Не удалось создать перенос'));
            // 409 — обычно «уже идёт другой перенос»: показываем текст и перечитываем список.
            if ((e as any)?.response?.status === 409) onReload();
        } finally {
            setBusy(false);
        }
    };

    return (
        <Dialog onClose={onClose} labelledBy={titleId} closeOnScrim={!busy} closeOnEscape={!busy}>
            <h3 className="ui-dialog-title" id={titleId}>Перенести SEN</h3>
            <p className="ui-dialog-text">
                Устройства с канала <b className="net-mono">{from}</b> переедут на SEN-канал.
                Панель поставит задание и запустит его: ключи переставит сервер, ссылки
                {' '}<span className="net-mono">sen://</span> останутся прежними.
                Перенос завершится, когда устройства подключатся, — это не мгновенная смена.
            </p>
            <p className="net-dialog-note">
                На канале <span className="net-mono">{from}</span>: <b>{devicesWord(devices)}</b>.
            </p>

            <div className="net-field">
                <span className="net-field-label">Целевой SEN-канал</span>
                {targets.length > 1 ? (
                    <Segmented
                        value={to}
                        options={targets.map(t => ({
                            value: t,
                            label: <span className="net-mono">{t}</span>,
                            disabled: jobId !== null,
                        }))}
                        onChange={setTo}
                        ariaLabel="Целевой SEN-канал"
                    />
                ) : (
                    <span className="net-mono net-field-static">{to || '—'}</span>
                )}
            </div>

            <label className={`net-check${jobId !== null ? ' is-locked' : ''}`}>
                <input
                    type="checkbox"
                    checked={hard}
                    disabled={jobId !== null}
                    onChange={e => setHard(e.target.checked)}
                />
                <span className="net-check-text">
                    <b>Жёсткий перенос</b>
                    <span className="net-check-hint">
                        Разрешает перенос без клиентского rekey: старый пир снимается
                        после подтверждения. Обычно не нужен.
                    </span>
                </span>
            </label>

            {err && <p className="net-form-error" role="alert">{err}</p>}

            <div className="ui-dialog-actions">
                <button type="button" className="btn btn--text" onClick={onClose} disabled={busy}>
                    Отмена
                </button>
                <button type="button" className="btn btn--primary" onClick={() => void submit()} disabled={busy || !to}>
                    {busy ? (jobId !== null ? 'Запускаем…' : 'Создаём…') : jobId !== null ? 'Запустить' : 'Перенести и запустить'}
                </button>
            </div>
        </Dialog>
    );
}

// Подтверждение отмены: уже переехавшие устройства остаются на новом канале.
function AbortDialog({ job, busy, onClose, onConfirm }: {
    job:       MigJob;
    busy:      boolean;
    onClose:   () => void;
    onConfirm: () => void;
}) {
    const titleId = useId();
    return (
        <Dialog role="alertdialog" labelledBy={titleId} onClose={onClose} closeOnScrim={!busy} closeOnEscape={!busy}>
            <h3 className="ui-dialog-title" id={titleId}>Прервать перенос?</h3>
            <p className="ui-dialog-text">
                Задание #{job.id} ({job.from} → {job.to}) остановится. Устройства, которые уже переехали,
                останутся на новом канале; остальные не тронутся и продолжат работать на старом.
            </p>
            <div className="ui-dialog-actions">
                <button type="button" className="btn btn--text" onClick={onClose} disabled={busy}>
                    Не прерывать
                </button>
                <button type="button" className="btn btn--danger" onClick={onConfirm} disabled={busy}>
                    {busy ? 'Прерываем…' : 'Прервать'}
                </button>
            </div>
        </Dialog>
    );
}

// ── Вкладка ──────────────────────────────────────────────────────────────────
export default function NetworksPage({ token, showMsg }: PageProps) {
    const [rows, setRows]           = useState<ServerRow[] | null>(null);
    const [listErr, setListErr]     = useState('');
    const [sel, setSel]             = useState<number | null>(() => getServerId());
    const [picked, setPicked]       = useState(false);   // телефон: список или детали
    const [detail, setDetail]       = useState<ServerDetail | null>(null);
    const [detailErr, setDetailErr] = useState<{ id: number; text: string } | null>(null);
    const [slotName, setSlotName]   = useState<string | null>(null);
    const [peers, setPeers]         = useState<{ key: string; list: Peer[] } | null>(null);
    const [peersErr, setPeersErr]   = useState<{ key: string; text: string } | null>(null);
    const [updatedAt, setUpdatedAt] = useState<number | null>(null);
    const [tick, setTick]           = useState(0);

    // Задания переноса SEN. null — ещё не знаем (или сервер не выбран); gone — старый
    // backend ответил 404: блока и кнопки нет вовсе, панель остаётся read-only.
    const [jobs, setJobs]           = useState<MigJob[] | null>(null);
    const [jobsErr, setJobsErr]     = useState('');
    const [jobsGone, setJobsGone]   = useState(false);
    const [jobsTick, setJobsTick]   = useState(0);
    const [migrateOpen, setMigrateOpen] = useState(false);
    const [abortJob, setAbortJob]   = useState<MigJob | null>(null);
    const [acting, setActing]       = useState(false);

    // Точки входа: форма (создание или правка), подтверждение и занятая строка.
    const [epForm, setEpForm]       = useState<{ entry?: Entrypoint } | null>(null);
    const [epConfirm, setEpConfirm] = useState<{ ep: Entrypoint; act: EpRun } | null>(null);
    const [epBusy, setEpBusy]       = useState<number | null>(null);

    const refresh = useCallback(() => setTick(t => t + 1), []);
    const reloadJobs = useCallback(() => setJobsTick(t => t + 1), []);

    // Список серверов: он же навигация по вкладке. Сервер из шапки — начальный выбор;
    // если его нет в списке, берём первый. Смена сервера в шапке пересоздаёт вкладку (key в App).
    useEffect(() => {
        let alive = true;
        apiFetch('GET', '/ui/networks', token)
            .then(d => {
                if (!alive) return;
                const list: ServerRow[] = d?.servers ?? [];
                const head = getServerId();
                setRows(list);
                setListErr('');
                setUpdatedAt(Math.floor(Date.now() / 1000));
                setSel(cur => {
                    if (cur !== null && list.some(s => s.server_id === cur)) return cur;
                    if (head !== null && list.some(s => s.server_id === head)) return head;
                    return list[0]?.server_id ?? null;
                });
            })
            .catch(e => { if (alive) setListErr(errText(e, 'Панель не ответила')); });
        return () => { alive = false; };
    }, [token, tick]);

    // Тихий фон: раз в 30 с перечитываем всё, что на экране. Свёрнутая вкладка не дёргает сервер.
    useEffect(() => {
        const t = setInterval(() => { if (!document.hidden) setTick(v => v + 1); }, 30_000);
        return () => clearInterval(t);
    }, []);

    // Сменили сервер — канал, его пиры и задания принадлежали прежнему: сбрасываем до
    // ответа, иначе запросы уйдут с чужими id, а диалоги останутся открытыми.
    useEffect(() => {
        setSlotName(null); setPeers(null); setPeersErr(null);
        setJobs(null); setJobsErr(''); setJobsGone(false);
        setMigrateOpen(false); setAbortJob(null);
        setEpForm(null); setEpConfirm(null); setEpBusy(null);
    }, [sel]);

    // Детали сервера. При обновлении старые данные остаются на месте — экран не мигает;
    // ошибка обновления показывается строкой над содержимым, а не стирает его.
    useEffect(() => {
        if (sel === null) { setDetail(null); setDetailErr(null); return; }
        let alive = true;
        setDetail(prev => (prev && prev.server_id === sel ? prev : null));
        apiFetch('GET', `/ui/networks/${sel}`, token)
            .then(d => {
                if (!alive) return;
                const det = d as ServerDetail;
                const names = (det.slots ?? []).map(s => s.name);
                setDetail(det);
                setDetailErr(null);
                setSlotName(cur => (cur && names.includes(cur) ? cur
                    : names.includes(det.active_slot) ? det.active_slot
                        : names[0] ?? null));
            })
            .catch(e => {
                if (alive) setDetailErr({ id: sel, text: errText(e, 'Не удалось получить каналы сервера') });
            });
        return () => { alive = false; };
    }, [token, sel, tick]);

    // Пиры выбранного канала — отдельный запрос: их может быть много, и меняются они чаще.
    const peersKey = sel === null || !slotName ? '' : `${sel}:${slotName}`;
    useEffect(() => {
        if (!peersKey) { setPeers(null); setPeersErr(null); return; }
        const [sid, name] = peersKey.split(':');
        let alive = true;
        apiFetch('GET', `/ui/networks/${sid}/slots/${encodeURIComponent(name)}`, token)
            .then(d => {
                if (!alive) return;
                setPeers({ key: peersKey, list: (d?.peers ?? []) as Peer[] });
                setPeersErr(null);
            })
            .catch(e => {
                if (alive) setPeersErr({ key: peersKey, text: errText(e, 'Не удалось получить пиры канала') });
            });
        return () => { alive = false; };
    }, [token, peersKey, tick]);

    // Задания переноса сервера. 404 — панель без P3c: блок и кнопку не показываем совсем.
    // Для сервера 0 backend отдаёт задания всех серверов, поэтому фильтр по server_id ниже.
    useEffect(() => {
        if (sel === null) { setJobs(null); return; }
        let alive = true;
        apiFetch('GET', `/ui/migrations?server=${sel}`, token)
            .then(d => {
                if (!alive) return;
                setJobs((d?.jobs ?? []) as MigJob[]);
                setJobsErr('');
                setJobsGone(false);
            })
            .catch(e => {
                if (!alive) return;
                if ((e as any)?.response?.status === 404) {
                    setJobsGone(true); setJobs(null); setJobsErr('');
                    return;
                }
                setJobsErr(errText(e, 'Не удалось получить задания переноса'));
            });
        return () => { alive = false; };
    }, [token, sel, jobsTick]);

    // Пока есть pending/running, детали задания перечитываются каждые 2.5 с. Таймер живёт
    // только в этом эффекте: смена сервера, завершение задания и уход с экрана его снимают.
    const activeKey = (jobs ?? [])
        .filter(j => j.server_id === sel && jobActive(j))
        .map(j => j.id)
        .join(',');
    useEffect(() => {
        if (!activeKey) return;
        const ids = activeKey.split(',').map(Number);
        let alive = true;
        const pull = async () => {
            if (document.hidden) return;
            for (const id of ids) {
                try {
                    const j = await apiFetch('GET', `/ui/migrations/${id}`, token) as MigJob;
                    if (!alive) return;
                    setJobs(list => (list ? list.map(x => (x.id === j.id ? j : x)) : list));
                } catch { /* следующий тик */ }
            }
        };
        const t = setInterval(() => { void pull(); }, 2500);
        return () => { alive = false; clearInterval(t); };
    }, [activeKey, token]);

    // Действия с заданием. После любого исхода список перечитываем: 409 значит, что состояние
    // на сервере уже другое (обычно задание завершилось или пошёл другой перенос).
    const retryJob = async (job: MigJob) => {
        setActing(true);
        try {
            await apiFetch('POST', `/ui/migrations/${job.id}/retry`, token);
            showMsg('Повтор запущен');
            refresh();
        } catch (e) {
            showMsg(errText(e, 'Не удалось повторить перенос'));
        } finally {
            setActing(false);
            reloadJobs();
        }
    };

    const abortJobNow = async (job: MigJob) => {
        setActing(true);
        try {
            await apiFetch('POST', `/ui/migrations/${job.id}/abort`, token);
            showMsg('Перенос прерван');
            refresh();
        } catch (e) {
            showMsg(errText(e, 'Не удалось прервать перенос'));
        } finally {
            setActing(false);
            setAbortJob(null);
            reloadJobs();
        }
    };

    const migrationStarted = () => {
        setMigrateOpen(false);
        reloadJobs();
        refresh();
    };

    // Действия с точкой входа. Правка открывает форму, публикация идёт сразу, вывод,
    // архив и удаление спрашивают подтверждение. После успеха перечитываем сервер;
    // при ошибке состояние строки не подменяем — только текст в тосте.
    const epRun = async (ep: Entrypoint, act: EpRun) => {
        if (sel === null) return;
        setEpBusy(ep.id);
        try {
            if (act === 'delete') {
                await apiFetch('DELETE', `/ui/networks/${sel}/entrypoints/${ep.id}`, token);
                showMsg('Точка входа удалена');
            } else {
                await apiFetch('POST', `/ui/networks/${sel}/entrypoints/${ep.id}/${act}`, token);
                showMsg(act === 'publish' ? 'Точка входа опубликована'
                    : act === 'drain' ? 'Точка входа выведена'
                        : 'Точка входа убрана в архив');
            }
            refresh();
        } catch (e) {
            showMsg(errText(e, act === 'delete'
                ? 'Не удалось удалить точку входа'
                : 'Не удалось изменить точку входа'));
        } finally {
            setEpBusy(null);
            setEpConfirm(null);
        }
    };

    const epAct = (ep: Entrypoint, act: EpAct) => {
        if (act === 'edit') setEpForm({ entry: ep });
        else if (act === 'publish') void epRun(ep, act);
        else setEpConfirm({ ep, act });
    };

    const online   = rows?.filter(r => r.online).length ?? 0;
    const shownPeers = peers && peers.key === peersKey ? peers.list : null;
    const peersError = peersErr && peersErr.key === peersKey ? peersErr.text : '';
    const detailError = detailErr && detailErr.id === sel ? detailErr.text : '';
    const slot = detail && slotName ? detail.slots.find(s => s.name === slotName) ?? null : null;

    // Задания именно этого сервера (для 0 backend отдаёт все) и всё, что нужно для кнопки.
    const serverJobs = jobs && sel !== null ? jobs.filter(j => j.server_id === sel) : null;
    const activeJobs = serverJobs ? serverJobs.filter(jobActive) : [];
    // Неудавшееся задание — тоже текущее: его видно карточкой с причиной и кнопкой «Повторить».
    const currentJobs = serverJobs ? serverJobs.filter(j => jobActive(j) || j.state === 'failed') : [];
    const history    = serverJobs ? serverJobs.filter(j => !jobActive(j) && j.state !== 'failed').slice(0, 6) : [];
    const activeSlot = detail?.slots.find(s => s.name === detail.active_slot) ?? null;
    const devicesOnActive = activeSlot ? activeSlot.peers.active + activeSlot.peers.draining : 0;
    const senTargets = detail
        ? detail.slots.filter(s => s.kind === 'sen' && s.name !== detail.active_slot).map(s => s.name)
        : [];
    const migrateHint = !detail || jobsGone || jobs === null
        ? ''
        : !detail.online ? 'Сервер не в сети'
            : !detail.active_slot ? 'Активный канал неизвестен'
                : activeSlot?.kind === 'sen' ? 'Устройства уже на SEN-канале'
                    : senTargets.length === 0 ? 'В профиле нет SEN-канала'
                        : devicesOnActive === 0 ? `На канале ${detail.active_slot} нет устройств`
                            : activeJobs.length > 0 ? 'Уже идёт перенос SEN'
                                : '';

    return (
        <div className="net-page" data-picked={picked ? '1' : undefined}>
            <p className="net-intro">
                Каналы серверов: замороженный VPN-канал <span className="net-mono">awg1</span> и SEN-каналы
                {' '}<span className="net-mono">sen0</span>, <span className="net-mono">sen1</span>.
                Активный канал выбирает сервер. Перенос SEN запускается отсюда: ключи переставляет
                сервер, ссылки <span className="net-mono">sen://</span> остаются прежними.
            </p>

            {rows !== null && (
                <Toolbar ariaLabel="Сети" className="net-toolbar">
                    <p className="net-summary">
                        {serversWord(rows.length)} · {online} на связи
                        {updatedAt !== null && <> · обновлено в {clock(updatedAt)}</>}
                    </p>
                    <button type="button" className="btn btn--tonal" onClick={refresh}>
                        <IcoRefresh /> Обновить
                    </button>
                </Toolbar>
            )}

            {rows === null ? (
                listErr ? <LoadError text={listErr} onRetry={refresh} /> : <PageSkeleton />
            ) : rows.length === 0 ? (
                <EmptyState
                    title="Серверов нет"
                    text="Панель не знает ни об одном сервере: добавьте ноду, и её каналы появятся здесь."
                />
            ) : (
                <>
                    {listErr && <InlineError text={`Список серверов не обновился: ${listErr}`} onRetry={refresh} />}

                    <div className="net" data-picked={picked ? '1' : undefined}>
                        <aside className="net-side">
                            <div className="net-side-head">
                                <h3 className="net-h">Серверы</h3>
                                <span className="net-note">{serversWord(rows.length)}</span>
                            </div>
                            <ul className="net-servers">
                                {rows.map(r => {
                                    const on = r.server_id === sel;
                                    return (
                                        <li key={r.server_id}>
                                            <button
                                                type="button"
                                                className={`net-server${on ? ' is-on' : ''}`}
                                                aria-current={on ? 'true' : undefined}
                                                onClick={() => { setSel(r.server_id); setPicked(true); }}
                                            >
                                                <span className="net-server-top">
                                                    <span className="net-server-name">
                                                        {r.name || `Сервер ${r.server_id}`}
                                                    </span>
                                                    <StatusDot
                                                        status={r.online ? 'online' : 'offline'}
                                                        title={r.online ? 'на связи' : r.last_seen ? `последний контакт ${limitDate(r.last_seen)}` : 'ещё не подключался'}
                                                    />
                                                </span>
                                                <span className="net-server-meta">
                                                    <span>
                                                        {r.active_slot ? <>канал <b>{r.active_slot}</b></> : 'канала нет'}
                                                    </span>
                                                    <span>{entrypointsWord(r.entrypoints_count)}</span>
                                                    {r.pending_moves > 0 && (
                                                        <span className="net-queue">{queueWord(r.pending_moves)}</span>
                                                    )}
                                                </span>
                                            </button>
                                        </li>
                                    );
                                })}
                            </ul>
                        </aside>

                        <div className="net-detail">
                            <button type="button" className="btn btn--text net-back" onClick={() => setPicked(false)}>
                                <span aria-hidden="true">←</span> Все серверы
                            </button>

                            {sel === null ? (
                                <p className="net-note">Выберите сервер в списке слева.</p>
                            ) : detailError && detail === null ? (
                                <LoadError text={detailError} onRetry={refresh} />
                            ) : detail === null || detail.server_id !== sel ? (
                                <RowsSkeleton rows={4} />
                            ) : (
                                <>
                                    <header className="net-head">
                                        <div className="net-head-text">
                                            <h3 className="net-title">{detail.name || `Сервер ${detail.server_id}`}</h3>
                                            <p className="net-sub">
                                                <span>id <span className="net-mono">{detail.server_id}</span></span>
                                                <span>
                                                    {detail.active_slot
                                                        ? <>активный канал <span className="net-mono">{detail.active_slot}</span></>
                                                        : 'профиля нет'}
                                                </span>
                                                {!detail.online && (
                                                    <span>{detail.last_seen ? `последний контакт ${limitDate(detail.last_seen)}` : 'ещё не подключался'}</span>
                                                )}
                                            </p>
                                        </div>
                                        <StatusDot
                                            status={detail.online ? 'online' : 'offline'}
                                            label={detail.online ? 'на связи' : 'нет связи'}
                                        />
                                    </header>

                                    {detailError && (
                                        <InlineError text={`Данные сервера не обновились: ${detailError}`} onRetry={refresh} />
                                    )}

                                    {!detail.online && (
                                        <p className="net-warn" role="status">
                                            Сервер не на связи. Каналы, пиры и точки входа показаны по последнему
                                            сохранённому профилю и могут быть неполными.
                                        </p>
                                    )}

                                    <Section
                                        id="net-channels"
                                        title="Каналы"
                                        note={detail.slots.length ? `${detail.slots.length}${NBSP}${plural(detail.slots.length, 'канал', 'канала', 'каналов')}` : undefined}
                                        actions={jobs !== null && !jobsGone ? (
                                            <div className="net-action">
                                                <button
                                                    type="button"
                                                    className="btn btn--tonal"
                                                    disabled={!!migrateHint}
                                                    title={migrateHint || 'Перенести устройства с активного канала на SEN'}
                                                    onClick={() => setMigrateOpen(true)}
                                                >
                                                    <IcoMove /> Перенести SEN
                                                </button>
                                                {migrateHint && <span className="net-action-hint">{migrateHint}</span>}
                                            </div>
                                        ) : undefined}
                                    >
                                        {detail.slots.length === 0 ? (
                                            <EmptyState
                                                title="Каналов нет"
                                                text="Сервер ещё не присылал профиль: каналы появятся после первого подключения."
                                            />
                                        ) : (
                                            <div className="net-slots">
                                                {detail.slots.map(s => {
                                                    const on = s.name === slotName;
                                                    const st = slotChip(s, detail.active_slot);
                                                    return (
                                                        <button
                                                            key={s.name}
                                                            type="button"
                                                            className={`net-slot${on ? ' is-on' : ''}`}
                                                            aria-pressed={on}
                                                            onClick={() => setSlotName(s.name)}
                                                        >
                                                            <span className="net-slot-head">
                                                                <span className="net-slot-name">{s.name}</span>
                                                                {s.kind && <Chip>{kindText(s.kind)}</Chip>}
                                                                <Chip tone={st.tone} dot>{st.text}</Chip>
                                                                {on && (
                                                                    <span className="net-slot-check" aria-hidden="true">
                                                                        <IcoCheck />
                                                                    </span>
                                                                )}
                                                            </span>
                                                            <span className="net-slot-line">
                                                                <span>порт <b>{s.listen_port || '—'}</b></span>
                                                                <span>подсеть <b>{s.subnet || '—'}</b></span>
                                                            </span>
                                                            <span className="net-slot-line">
                                                                <span>пиров <b>{s.peers.active}</b></span>
                                                                {s.peers.draining > 0 && <span>в выводе <b>{s.peers.draining}</b></span>}
                                                                <span>{s.published ? 'точка входа опубликована' : 'точки входа нет'}</span>
                                                            </span>
                                                        </button>
                                                    );
                                                })}
                                            </div>
                                        )}
                                    </Section>

                                    {!jobsGone && (
                                        <Section
                                            id="net-migrations"
                                            title="Перенос SEN"
                                            note={serverJobs && serverJobs.length ? jobsWord(serverJobs.length) : undefined}
                                        >
                                            {jobs === null ? (
                                                jobsErr
                                                    ? <InlineError text={jobsErr} onRetry={reloadJobs} />
                                                    : <RowsSkeleton rows={2} />
                                            ) : (
                                                <>
                                                    {jobsErr && <InlineError text={jobsErr} onRetry={reloadJobs} />}
                                                    {serverJobs && serverJobs.length === 0 ? (
                                                        <EmptyState
                                                            title="Переносов не было"
                                                            text="Здесь появятся задания переноса устройств с активного канала на SEN-канал."
                                                        />
                                                    ) : (
                                                        <>
                                                            {currentJobs.map(job => (
                                                                <JobCard
                                                                    key={job.id}
                                                                    job={job}
                                                                    busy={acting}
                                                                    onRetry={() => void retryJob(job)}
                                                                    onAbort={() => setAbortJob(job)}
                                                                />
                                                            ))}
                                                            {history.length > 0 && (
                                                                <div className="net-history">
                                                                    <h5 className="net-h">История</h5>
                                                                    <JobHistory jobs={history} />
                                                                </div>
                                                            )}
                                                        </>
                                                    )}
                                                </>
                                            )}
                                        </Section>
                                    )}

                                    {migrateOpen && detail.online && senTargets.length > 0 && (
                                        <MigrateDialog
                                            token={token}
                                            serverId={detail.server_id}
                                            from={detail.active_slot}
                                            targets={senTargets}
                                            devices={devicesOnActive}
                                            onClose={() => setMigrateOpen(false)}
                                            onStarted={migrationStarted}
                                            onReload={reloadJobs}
                                            showMsg={showMsg}
                                        />
                                    )}

                                    {abortJob && (
                                        <AbortDialog
                                            job={abortJob}
                                            busy={acting}
                                            onClose={() => setAbortJob(null)}
                                            onConfirm={() => void abortJobNow(abortJob)}
                                        />
                                    )}

                                    {slot && (
                                        <Section
                                            id="net-peers"
                                            title={`Пиры канала ${slot.name}`}
                                            note={`активных ${slot.peers.active}${slot.peers.draining ? ` · в выводе ${slot.peers.draining}` : ''}`}
                                        >
                                            {peersError && <InlineError text={peersError} onRetry={refresh} />}
                                            {shownPeers !== null ? (
                                                shownPeers.length === 0 ? (
                                                    <EmptyState
                                                        title="Пиров нет"
                                                        text="На этом канале пока нет устройств."
                                                    />
                                                ) : (
                                                    <PeerList list={shownPeers} />
                                                )
                                            ) : !peersError && <RowsSkeleton />}
                                        </Section>
                                    )}

                                    {slot && <SlotConfig slot={slot} />}

                                    <Section
                                        id="net-entrypoints"
                                        title="Точки входа"
                                        note={detail.entrypoints.length ? entrypointsWord(detail.entrypoints.length) : undefined}
                                        actions={(
                                            <button
                                                type="button"
                                                className="btn btn--tonal net-ep-add"
                                                onClick={() => setEpForm({})}
                                            >
                                                <IcoPlus /> Добавить точку
                                            </button>
                                        )}
                                    >
                                        {detail.entrypoints.length === 0 ? (
                                            <EmptyState
                                                title="Точек входа нет"
                                                text="Панель ещё не публиковала точки входа для этого сервера."
                                            />
                                        ) : (
                                            <EntrypointList
                                                list={detail.entrypoints}
                                                busyId={epBusy}
                                                onAct={epAct}
                                            />
                                        )}
                                        {/* Телефон: кнопка дополнения — внизу секции, а не в шапке. */}
                                        <button
                                            type="button"
                                            className="btn btn--tonal btn--full net-ep-add-m"
                                            onClick={() => setEpForm({})}
                                        >
                                            <IcoPlus /> Добавить точку
                                        </button>
                                    </Section>

                                    {epForm && (
                                        <EntrypointForm
                                            token={token}
                                            serverId={detail.server_id}
                                            slots={detail.slots}
                                            activeSlot={detail.active_slot}
                                            entry={epForm.entry}
                                            onClose={() => setEpForm(null)}
                                            onSaved={() => { setEpForm(null); refresh(); }}
                                            showMsg={showMsg}
                                        />
                                    )}

                                    {epConfirm && (
                                        <EntrypointConfirm
                                            ep={epConfirm.ep}
                                            act={epConfirm.act}
                                            busy={epBusy === epConfirm.ep.id}
                                            onClose={() => setEpConfirm(null)}
                                            onConfirm={() => void epRun(epConfirm.ep, epConfirm.act)}
                                        />
                                    )}

                                    <Section
                                        id="net-moves"
                                        title="Переносы устройств"
                                        note={detail.moves.length ? movesWord(detail.moves.length) : undefined}
                                    >
                                        {detail.moves.length === 0 ? (
                                            <EmptyState
                                                title="Переносов нет"
                                                text="Устройства пока не переводили между каналами."
                                            />
                                        ) : (
                                            <MoveList list={detail.moves} />
                                        )}
                                    </Section>
                                </>
                            )}
                        </div>
                    </div>
                </>
            )}
        </div>
    );
}
