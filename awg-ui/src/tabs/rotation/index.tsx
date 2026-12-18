// Copyright (c) 2026 Ivan Vasilev
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.
import {
    Fragment, useEffect, useId, useMemo, useRef, useState,
    type CSSProperties, type Dispatch, type ReactNode, type SetStateAction,
} from 'react';
import axios from 'axios';
import { apiFetch, getServerId, limitDate, type PageProps } from '../../lib/shared';
import { IcoChevronDown, IcoHistory, IcoPulse, IcoRefresh, IcoSettings } from '../../components/icons';
import {
    Card, Chip, Dialog, EmptyState, Field, KeyValue, Segmented, Skeleton, StatusDot, Switch,
    type ChipTone,
} from '../../components/ui';
import './rotation.css';

// Вкладка «Ротация»: одна колонка — политика сервера с расписанием и последние
// запуски. Сервер выбирается глобально в шапке (ServerSwitcher), вкладка
// перемонтируется App при смене. Всё, что нужно для ручного запуска, — одна кнопка
// «Запустить сейчас»: сначала dry-run, причины отказа — строкой в карточке,
// подтверждение — только для готового плана.
// API: GET /ui/rotation?server&channel → { resolved, policies, next_at, runs };
//      PUT /ui/rotation/policy; POST /ui/rotation/start {server_id, dry_run};
//      GET /ui/rotation/runs/:id; POST /ui/rotation/runs/:id/{pause,resume,skip,abort}.
// policies в ответе — объект по уровням (global/server/channel), а не список.

type Scope = 'global' | 'server' | 'channel';
type Preset = 'safe' | 'full' | 'custom';
type ComponentId =
    | 'i1' | 'endpoint' | 'relay' | 'psk' | 'device_key'
    | 'server_key' | 'listen_port' | 'subnet' | 'identity';
type RunAction = 'pause' | 'resume' | 'skip' | 'abort';

interface Policy {
    id: number;
    scope: Scope;
    server_id: number;
    channel: string;
    enabled: boolean;
    preset: Preset;
    components: ComponentId[];
    relay_ids?: number[];
    interval_min_hours: number;
    interval_max_hours: number;
    days: string[];
    hours: number[];
    cohort_total: number;
    cohort_index: number;
    next_at: number | null;
}

interface Run {
    id: number;
    policy_id: number;
    server_id?: number | null;
    slot?: string;
    state: string;
    result: string;
    components: ComponentId[];
    cohort_index: number;
    started_at: number | null;
    finished_at: number | null;
    error: string;
    notes?: string[];
}

interface PolicySet {
    global: Policy | null;
    server: Policy | null;
    channel: Policy | null;
}

interface RelayBind {
    kind: string;
    listen: number;
    server_id: number | null;
    slot: string | null;
    target_host: string | null;
    target_port: number | null;
}

interface Relay {
    id: number;
    name: string;
    online: boolean;
    pending: boolean;
    public_host: string | null;
    route_error: string | null;
    binds: RelayBind[];
}

interface RotationData {
    server_id: number | null;
    channel: string;
    // Глобальный выключатель функции. Поля может не быть (старый сервер) — тогда true.
    enabled: boolean;
    resolved: Policy | null;
    policies: PolicySet;
    next_at: number | null;
    supported_components: string[];
    unsupported_components: string[];
    active_run: Run | null;
    runs: Run[];
}

// ── Запуск: контракт POST /ui/rotation/start и GET /ui/rotation/runs/:id ────

interface PlanCohort {
    index: number;
    total: number;
    devices: number[];
}

interface StartPlan {
    preset: string;
    components: string[];
    cohort: PlanCohort;
    supported: string[];
    unsupported: string[];
}

// Причина отказа: component пуст, когда блокировка общая (сервер офлайн, уже идёт запуск).
interface PlanBlock {
    component: string;
    reason: string;
}

interface StartPreview {
    plan: StartPlan | null;
    would_start: boolean;
    blocked: PlanBlock[];
}

interface RunDevice {
    device_id: number;
    state: string;
    applied_at: number | null;
    confirmed_at: number | null;
    last_error: string;
}

interface RunProgress {
    total: number;
    pending: number;
    applied: number;
    confirmed: number;
    timeout: number;
    failed: number;
}

interface RunDetail {
    run: Run | null;
    devices: RunDevice[];
    progress: RunProgress | null;
}

interface NetSlot {
    name: string;
    kind?: string;
    state?: string;
    listen_port?: number;
    subnet?: string;
    published?: boolean;
}

interface NetServer {
    server_id: number;
    name: string;
    online: boolean;
    active_slot?: string;
    slots?: NetSlot[];
    last_seen?: number | null;
}

// Опубликованная точка входа канала (GET /ui/networks/:server).
interface NetEntrypoint {
    id: number;
    slot: string;
    kind: string;
    host: string;
    port: number;
    relay_id: number | null;
    label: string;
    state: string;
}

// Терминальные состояния запуска в хранилище: skipped/aborted/done/failed.
const TERMINAL_RUN = new Set(['skipped', 'aborted', 'done', 'failed']);
const RUN_POLL_MS = 3000;

const HOUR_MIN = 60;
const HOUR_MAX = 120;
const COHORT_MIN = 1;
const COHORT_MAX = 10;

const DEVICE_STATE: Record<string, { label: string; tone: ChipTone }> = {
    pending:   { label: 'ждёт',              tone: 'neutral' },
    applied:   { label: 'применено',         tone: 'accent' },
    confirmed: { label: 'подтверждено',      tone: 'success' },
    timeout:   { label: 'нет подтверждения', tone: 'warning' },
    failed:    { label: 'ошибка',            tone: 'error' },
};

const COUNTERS: { key: keyof RunProgress; label: string; tone: string }[] = [
    { key: 'pending',   label: 'ждут',              tone: 'pending' },
    { key: 'applied',   label: 'применено',         tone: 'applied' },
    { key: 'confirmed', label: 'подтверждено',      tone: 'ok' },
    { key: 'timeout',   label: 'без подтверждения', tone: 'warn' },
    { key: 'failed',    label: 'ошибки',            tone: 'error' },
];

// ── Справочники формы ───────────────────────────────────────────────────────

const COMPONENTS: { id: ComponentId; label: string; short: string; hint: string; structural: boolean }[] = [
    { id: 'i1',         label: 'I1',                short: 'I1',          hint: 'Заголовок I1 — меняется на месте',                structural: false },
    { id: 'endpoint',   label: 'Точка входа',       short: 'Вход',        hint: 'Адрес и порт входа клиента',                      structural: false },
    { id: 'relay',      label: 'Релей',             short: 'Релей',       hint: 'Сменить опубликованную точку входа на другой релей сервера', structural: false },
    { id: 'psk',        label: 'PSK',               short: 'PSK',         hint: 'Общий ключ пира',                                  structural: false },
    { id: 'device_key', label: 'Ключ устройства',   short: 'Ключ устр.',  hint: 'Пара ключей отдельного устройства',                structural: false },
    { id: 'server_key', label: 'Ключ сервера',      short: 'Ключ серв.',  hint: 'Ключ сервера — меняется через резервный канал',    structural: true },
    { id: 'listen_port',label: 'Порт сервера',      short: 'Порт',        hint: 'Порт прослушивания — нужен резервный канал',       structural: true },
    { id: 'subnet',     label: 'Подсеть',           short: 'Подсеть',     hint: 'Адресация сети — нужен резервный канал',           structural: true },
    { id: 'identity',   label: 'Идентичность',      short: 'Идентичн.',   hint: 'Ключ, порт, подсеть и I1 вместе — только через резерв', structural: true },
];
const COMPONENT_IDS = COMPONENTS.map(c => c.id);
const COMPONENT_BY_ID = Object.fromEntries(COMPONENTS.map(c => [c.id, c])) as
    Record<ComponentId, (typeof COMPONENTS)[number]>;
const SAFE_COMPONENTS: ComponentId[] = ['i1'];
const LOCAL_COMPONENTS = COMPONENTS.filter(c => !c.structural);
const STRUCTURAL_COMPONENTS = COMPONENTS.filter(c => c.structural);

const DAYS: { id: string; label: string }[] = [
    { id: 'mon', label: 'Пн' },
    { id: 'tue', label: 'Вт' },
    { id: 'wed', label: 'Ср' },
    { id: 'thu', label: 'Чт' },
    { id: 'fri', label: 'Пт' },
    { id: 'sat', label: 'Сб' },
    { id: 'sun', label: 'Вс' },
];
const DAY_IDS = DAYS.map(d => d.id);
const HOURS = Array.from({ length: 24 }, (_, i) => i);

const PRESETS: { value: Preset; label: string }[] = [
    { value: 'safe',   label: 'Безопасный' },
    { value: 'full',   label: 'Полный' },
    { value: 'custom', label: 'Свой' },
];
const PRESET_LABEL: Record<Preset, string> = {
    safe: 'безопасный', full: 'полный', custom: 'свой набор',
};
const PRESET_HINT: Record<Preset, string> = {
    safe: 'I1: меняется сразу на всём канале, ключи, порт и подсеть не трогаются.',
    full: 'Все девять компонентов, включая ключ сервера, порт, подсеть и идентичность.',
    custom: 'Выберите компоненты сами. Структурные меняются только через резервный канал.',
};

const STATE_META: Record<string, { label: string; tone: ChipTone }> = {
    queued:  { label: 'в очереди', tone: 'neutral' },
    running: { label: 'идёт',      tone: 'accent' },
    paused:  { label: 'на паузе',  tone: 'neutral' },
    skipped: { label: 'пропущен',  tone: 'neutral' },
    aborted: { label: 'прерван',   tone: 'error' },
    done:    { label: 'завершён',  tone: 'success' },
    failed:  { label: 'ошибка',    tone: 'error' },
};
const RESULT_META: Record<string, { label: string; tone: ChipTone }> = {
    ok:      { label: 'успех',    tone: 'success' },
    partial: { label: 'частично', tone: 'neutral' },
    failed:  { label: 'ошибка',   tone: 'error' },
};
const ACTION_LABEL: Record<RunAction, string> = {
    pause: 'Пауза', resume: 'Продолжить', skip: 'Пропустить', abort: 'Прервать',
};
const ACTION_DONE: Record<RunAction, string> = {
    pause: 'Запуск приостановлен',
    resume: 'Запуск продолжен',
    skip: 'Запуск пропущен',
    abort: 'Запуск прерван',
};
const actionsFor = (state: string): RunAction[] =>
    state === 'running' ? ['pause', 'skip', 'abort']
        : state === 'paused' ? ['resume', 'abort']
        : state === 'queued' ? ['skip', 'abort']
        : [];

const NBSP = '\u00A0';

// ── Форма ───────────────────────────────────────────────────────────────────

interface FormState {
    enabled: boolean;
    preset: Preset;
    components: ComponentId[];
    relayIds: number[];
    min: string;
    max: string;
    days: string[];
    hours: number[];
    cohort: string;
}

interface FormErrors {
    min?: string;
    max?: string;
    cohort?: string;
    components?: string;
    context?: string;
}

const DEFAULT_FORM: FormState = {
    enabled: true,
    preset: 'safe',
    components: [...SAFE_COMPONENTS],
    relayIds: [],
    min: String(HOUR_MIN),
    max: String(HOUR_MAX),
    days: [],
    hours: [],
    cohort: '1',
};

// Релей работает только на SEN-каналах (sen0/sen1): на awg1 ключи vpn:// не трогаем.
const RELAY_TIP = 'Релей доступен только на SEN-каналах (sen0/sen1) — ключи vpn:// не затрагиваются';

// Доступные компоненты канала приходят из API (supported_components). I1 доступен всегда.
// Всё остальное (включая произвольный набор из API, например в legacy-режиме) считается
// по этому списку: UI ничего не скрывает сверх того, что сервер не поддерживает.
interface ChannelSupport {
    has: (id: ComponentId) => boolean;
    relay: boolean;
    structural: boolean;
    all: boolean;
    i1AndRelayOnly: boolean;
    i1Only: boolean;
    // Строка-ограничение без точки: «Доступны только I1 и релей» и т. п.
    limits: string;
    // Подсказка для отключённого компонента (кроме релея — у него своя, про SEN).
    offTip: string;
}

function supportFromComponents(raw: string[], channel = ''): ChannelSupport {
    const ids = new Set<ComponentId>(['i1']);
    for (const id of raw) {
        if (COMPONENT_BY_ID[id as ComponentId]) ids.add(id as ComponentId);
    }
    const has = (id: ComponentId) => ids.has(id);
    const relay = has('relay');
    const structural = STRUCTURAL_COMPONENTS.some(c => has(c.id));
    const all = COMPONENT_IDS.every(has);
    const onlyCore = !structural && !has('endpoint') && !has('psk') && !has('device_key');
    const i1AndRelayOnly = onlyCore && relay;
    const i1Only = onlyCore && !relay;
    const labels = COMPONENTS.filter(c => has(c.id)).map(c => c.label);
    const limits = i1AndRelayOnly
        ? 'Доступны только I1 и релей'
        : i1Only
            ? (channel && channel !== 'awg1'
                ? 'Доступен только I1 — релей только на SEN-каналах'
                : 'На awg1 доступен только I1 — релей работает только на SEN-каналах (sen0/sen1), ключи vpn:// не затрагиваются')
            : `Доступны: ${labels.join(', ')}`;
    const offTip = i1AndRelayOnly
        ? 'В разработке: доступны только I1 и релей'
        : i1Only
            ? 'В разработке: доступен только I1'
            : `В разработке: доступны ${labels.join(', ')}`;
    return { has, relay, structural, all, i1AndRelayOnly, i1Only, limits, offTip };
}

// Пока ответа API нет, доступен только I1 (как и при пустом supported_components).
const DEFAULT_SUPPORT = supportFromComponents([]);

const presetComponents = (preset: Preset, support: ChannelSupport): ComponentId[] => {
    if (preset === 'safe') return [...SAFE_COMPONENTS];
    if (preset !== 'full') return [];
    return COMPONENT_IDS.filter(id => support.has(id));
};

const normalizeRelayIds = (raw: unknown): number[] => {
    if (!Array.isArray(raw)) return [];
    const out: number[] = [];
    for (const item of raw) {
        const n = typeof item === 'number' ? item : Number(item);
        if (Number.isInteger(n) && n > 0 && !out.includes(n)) out.push(n);
    }
    return out.sort((a, b) => a - b);
};

function normalizeRelayBind(raw: any): RelayBind | null {
    if (!raw || typeof raw !== 'object') return null;
    const kind = typeof raw.kind === 'string' ? raw.kind : '';
    const listen = Number(raw.listen);
    if (!kind || !Number.isFinite(listen)) return null;
    const numOrNull = (v: unknown): number | null => {
        if (v === null || v === undefined || v === '') return null;
        const n = Number(v);
        return Number.isFinite(n) ? n : null;
    };
    return {
        kind,
        listen,
        server_id: numOrNull(raw.server_id),
        slot: typeof raw.slot === 'string' ? raw.slot : null,
        target_host: typeof raw.target_host === 'string' ? raw.target_host : null,
        target_port: numOrNull(raw.target_port),
    };
}

function normalizeRelay(raw: any): Relay | null {
    const id = typeof raw?.id === 'number' ? raw.id : Number(raw?.id);
    if (!Number.isInteger(id) || id <= 0) return null;
    const name = typeof raw?.name === 'string' && raw.name.trim() ? raw.name : `#${id}`;
    const binds = Array.isArray(raw?.binds)
        ? raw.binds.map(normalizeRelayBind).filter((b: RelayBind | null): b is RelayBind => b !== null)
        : [];
    const routeError = typeof raw?.route_error === 'string' && raw.route_error.trim() ? raw.route_error : null;
    return {
        id,
        name,
        online: raw?.online === true,
        pending: raw?.pending === true,
        public_host: typeof raw?.public_host === 'string' ? raw.public_host : null,
        route_error: routeError,
        binds,
    };
}

function normalizeEntrypoint(raw: any): NetEntrypoint | null {
    const id = Number(raw?.id);
    if (!Number.isInteger(id)) return null;
    const port = Number(raw?.port);
    const relayId = raw?.relay_id === null || raw?.relay_id === undefined ? null : Number(raw.relay_id);
    return {
        id,
        slot: typeof raw?.slot === 'string' ? raw.slot : '',
        kind: typeof raw?.kind === 'string' ? raw.kind : '',
        host: typeof raw?.host === 'string' ? raw.host : '',
        port: Number.isFinite(port) ? port : 0,
        relay_id: Number.isInteger(relayId) ? relayId : null,
        label: typeof raw?.label === 'string' ? raw.label.trim() : '',
        state: typeof raw?.state === 'string' ? raw.state : '',
    };
}

// host:port; IPv6-адрес в скобках, как в ссылках на точку входа.
function endpointAddress(host: string, port: number): string {
    const h = host.trim();
    if (!h) return '';
    if (port <= 0) return h;
    return h.includes(':') && !h.startsWith('[') ? `[${h}]:${port}` : `${h}:${port}`;
}

function relayTargetsLabel(ids: number[], relays: Relay[]): string {
    const list = normalizeRelayIds(ids);
    if (list.length === 0) return 'Любой подходящий';
    const names = list.map(id => relays.find(r => r.id === id)?.name || `#${id}`);
    return `Чередуются: ${names.join(', ')}`;
}

// Порядок чередования набора: текущий релей первым, дальше остальные по id по кругу —
// так же сервер выбирает следующую цель (следующий id, затем с начала списка).
function relayCycle(ids: number[], currentId: number | null): number[] {
    const list = normalizeRelayIds(ids);
    if (currentId === null || !list.includes(currentId)) return list;
    return [
        currentId,
        ...list.filter(id => id > currentId),
        ...list.filter(id => id < currentId),
    ];
}

// Форма под возможности канала: «Полный» без полного набора превращается в свой набор
// из поддерживаемых компонентов, custom теряет всё, что канал не поддерживает.
const channelForm = (f: FormState, support: ChannelSupport): FormState => {
    const keep = (ids: ComponentId[]) => ids.filter(id => support.has(id));
    if (f.preset === 'full' && !support.all) {
        const comps = keep(presetComponents('full', support));
        return { ...f, preset: 'custom', components: comps.length > 0 ? comps : [...SAFE_COMPONENTS] };
    }
    const comps = keep(f.components);
    if (f.preset !== 'full' && comps.length === f.components.length) return f;
    return {
        ...f,
        preset: f.preset === 'full' ? 'custom' : f.preset,
        components: comps.length > 0 ? comps : [...SAFE_COMPONENTS],
    };
};

const policyRawComponents = (p: Policy): ComponentId[] => {
    if (p.preset === 'safe') return [...SAFE_COMPONENTS];
    if (p.preset === 'full') return [...COMPONENT_IDS];
    return (p.components ?? []).filter((id): id is ComponentId => !!COMPONENT_BY_ID[id as ComponentId]);
};

// Компоненты сохранённой политики, которых нет в supported_components канала.
const policyUnsupported = (p: Policy | null | undefined, support: ChannelSupport): ComponentId[] => {
    if (!p) return [];
    const out: ComponentId[] = [];
    for (const id of policyRawComponents(p)) {
        if (!support.has(id) && !out.includes(id)) out.push(id);
    }
    return out;
};

const policyHasRelay = (p: Policy | null | undefined): boolean =>
    !!p && (p.preset === 'full' || (p.components ?? []).includes('relay'));

const formFromPolicy = (p: Policy | null | undefined, support: ChannelSupport): FormState => {
    if (!p) return { ...DEFAULT_FORM, components: [...DEFAULT_FORM.components], relayIds: [], days: [], hours: [] };
    const preset: Preset = p.preset === 'full' || p.preset === 'custom' ? p.preset : 'safe';
    const components = preset === 'custom'
        ? [...(p.components ?? [])]
        : presetComponents(preset, support);
    return {
        enabled: p.enabled !== false,
        preset,
        components,
        relayIds: normalizeRelayIds(p.relay_ids),
        min: String(p.interval_min_hours || HOUR_MIN),
        max: String(p.interval_max_hours || HOUR_MAX),
        days: (p.days ?? []).filter(d => DAY_IDS.includes(d)),
        hours: [...new Set((p.hours ?? []).filter(h => Number.isInteger(h) && h >= 0 && h <= 23))]
            .sort((a, b) => a - b),
        cohort: String(preset === 'safe' ? 1 : p.cohort_total || 3),
    };
};

// Подпись формы для сравнения с сохранённой: порядок галочек не должен делать форму «грязной».
const formSignature = (f: FormState): string => JSON.stringify({
    enabled: f.enabled,
    preset: f.preset,
    components: COMPONENT_IDS.filter(id => f.components.includes(id)),
    relayIds: normalizeRelayIds(f.relayIds),
    min: f.min,
    max: f.max,
    days: DAY_IDS.filter(d => f.days.includes(d)),
    hours: [...f.hours].sort((a, b) => a - b),
    cohort: f.cohort,
});

function componentsForPayload(f: FormState, support: ChannelSupport): ComponentId[] {
    const base = f.preset === 'custom'
        ? COMPONENT_IDS.filter(id => f.components.includes(id))
        : presetComponents(f.preset, support);
    return base.filter(id => support.has(id));
}

interface FormContext {
    scope: Scope;
    serverId: number | null;
    channel: string;
}

function validateForm(f: FormState, ctx: FormContext, support: ChannelSupport): FormErrors {
    const errors: FormErrors = {};
    const min = Number(f.min);
    const max = Number(f.max);
    const cohort = Number(f.cohort);

    if (!f.min.trim() || !Number.isFinite(min)) errors.min = 'Укажите минимум';
    else if (min < HOUR_MIN || min > HOUR_MAX) errors.min = `От ${HOUR_MIN} до ${HOUR_MAX}`;

    if (!f.max.trim() || !Number.isFinite(max)) errors.max = 'Укажите максимум';
    else if (max < HOUR_MIN || max > HOUR_MAX) errors.max = `От ${HOUR_MIN} до ${HOUR_MAX}`;
    else if (Number.isFinite(min) && min > max) errors.max = 'Максимум меньше минимума';

    if (!f.cohort.trim() || !Number.isFinite(cohort)) errors.cohort = 'Укажите число волн';
    else if (!Number.isInteger(cohort) || cohort < COHORT_MIN || cohort > COHORT_MAX) {
        errors.cohort = `Целое от ${COHORT_MIN} до ${COHORT_MAX}`;
    }

    if (f.preset === 'custom' && componentsForPayload(f, support).length === 0) {
        errors.components = 'Выберите хотя бы один компонент';
    }

    if (ctx.scope !== 'global' && ctx.serverId === null) {
        errors.context = 'Выберите сервер';
    } else if (ctx.scope === 'channel' && !ctx.channel) {
        errors.context = 'Выберите канал';
    }

    return errors;
}

// ── Подписи и форматирование ────────────────────────────────────────────────

const pad2 = (n: number) => String(n).padStart(2, '0');
const cohortNumber = (index: number) => (Number.isFinite(index) ? index : 0) + 1;
const clampInt = (raw: string, min: number, max: number): number => {
    const n = Number(raw);
    if (!Number.isFinite(n)) return min;
    return Math.min(max, Math.max(min, Math.round(n)));
};

function intervalLabel(min: number, max: number): string {
    if (!Number.isFinite(min) || !Number.isFinite(max)) return '—';
    return min === max ? `${min}${NBSP}ч` : `${min}–${max}${NBSP}ч`;
}

function daysLabel(days: string[]): string {
    const known = DAY_IDS.filter(d => (days ?? []).includes(d));
    if (known.length === 0) return 'любой день';
    if (known.length === DAY_IDS.length) return 'каждый день';
    return DAYS.filter(d => known.includes(d.id)).map(d => d.label).join(', ');
}

function hoursLabel(hours: number[]): string {
    const list = [...new Set((hours ?? []).filter(h => Number.isInteger(h) && h >= 0 && h <= 23))]
        .sort((a, b) => a - b);
    if (list.length === 0) return 'любой час';
    if (list.length === 24) return 'круглосуточно';
    const parts: string[] = [];
    let i = 0;
    while (i < list.length) {
        let j = i;
        while (j + 1 < list.length && list[j + 1] === list[j] + 1) j++;
        parts.push(list[i] === list[j] ? pad2(list[i]) : `${pad2(list[i])}–${pad2(list[j])}`);
        i = j + 1;
    }
    return parts.join(', ');
}

function untilLabel(ts: number): string {
    const sec = ts - Math.floor(Date.now() / 1000);
    if (sec < 60) return 'меньше минуты';
    const d = Math.floor(sec / 86400);
    const h = Math.floor((sec % 86400) / 3600);
    const m = Math.floor((sec % 3600) / 60);
    if (d > 0) return h > 0 ? `${d}${NBSP}д ${h}${NBSP}ч` : `${d}${NBSP}д`;
    if (h > 0) return m > 0 ? `${h}${NBSP}ч ${m}${NBSP}мин` : `${h}${NBSP}ч`;
    return `${m}${NBSP}мин`;
}

function runDuration(r: Run): string {
    if (!r.started_at || !r.finished_at || r.finished_at < r.started_at) return '';
    const sec = r.finished_at - r.started_at;
    if (sec < 60) return `${sec}${NBSP}с`;
    if (sec < 3600) return `${Math.floor(sec / 60)}${NBSP}мин`;
    return `${Math.floor(sec / 3600)}${NBSP}ч ${Math.floor((sec % 3600) / 60)}${NBSP}мин`;
}

function runStamp(ts: number | null | undefined): string {
    if (!ts || !Number.isFinite(ts)) return '—';
    const d = new Date(ts * 1000);
    if (Number.isNaN(d.getTime())) return '—';
    return `${pad2(d.getDate())}.${pad2(d.getMonth() + 1)} ${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
}

function runWhen(r: Run): string {
    if (!r.started_at) return r.state === 'queued' ? 'ещё не начинался' : 'время неизвестно';
    const dur = runDuration(r);
    return runStamp(r.started_at) + (dur ? ` · ${dur}` : '');
}

function plural(n: number, one: string, few: string, many: string): string {
    const m10 = n % 10, m100 = n % 100;
    return m10 === 1 && m100 !== 11 ? one
        : m10 >= 2 && m10 <= 4 && (m100 < 12 || m100 > 14) ? few : many;
}
const runsWord = (n: number) => `${n}${NBSP}${plural(n, 'запуск', 'запуска', 'запусков')}`;
const wavesWord = (n: number) => `${n}${NBSP}${plural(n, 'волна', 'волны', 'волн')}`;

// I1 меняет весь канал сразу: в истории и статусе это не «волна», а весь канал.
const runWholeChannel = (run: Run) =>
    (run.components?.length === 1 && run.components[0] === 'i1');
const runScopeLabel = (run: Run) =>
    runWholeChannel(run) ? 'весь канал' : `волна ${cohortNumber(run.cohort_index)}`;
const devicesWord = (n: number) => `${n}${NBSP}${plural(n, 'устройство', 'устройства', 'устройств')}`;

function serverName(servers: NetServer[], id: number): string {
    return servers.find(s => s.server_id === id)?.name || `#${id}`;
}

function stateMeta(state: string): { label: string; tone: ChipTone } {
    return STATE_META[state] ?? { label: state || 'неизвестно', tone: 'neutral' };
}

function resultMeta(result: string): { label: string; tone: ChipTone } | null {
    return RESULT_META[result] ?? null;
}

function sourceLabel(p: Policy, servers: NetServer[]): string {
    if (p.scope === 'global') return 'общая политика';
    if (p.scope === 'server') return `политика сервера ${serverName(servers, p.server_id)}`;
    return `политика канала ${p.channel || '—'}`;
}

function apiError(e: unknown): string {
    if (axios.isAxiosError(e)) {
        const message = (e.response?.data as { error?: unknown } | undefined)?.error;
        if (typeof message === 'string' && message.trim()) return message;
        return 'Сервер не ответил';
    }
    return 'Не удалось выполнить запрос';
}

// Тексты блокировок приходят из планировщика с техническим префиксом «rotation:».
// Снимаем только его — остальная причина остаётся ровно как в ответе.
function cleanReason(text: unknown): string {
    const raw = typeof text === 'string' ? text.trim() : '';
    if (!raw) return 'Причина не указана';
    const stripped = raw.replace(/^rotation:\s*/i, '');
    return stripped.charAt(0).toUpperCase() + stripped.slice(1);
}

function componentLabel(id: string): string {
    return COMPONENT_BY_ID[id as ComponentId]?.label ?? (id || '—');
}

// Причина блокировки может начинаться с имени компонента («psk: …») — рядом в списке
// уже стоит подпись, поэтому префикс снимаем, чтобы не повторять его дважды.
function cleanBlockReason(b: PlanBlock): string {
    const text = cleanReason(b.reason);
    if (!b.component) return text;
    const prefix = `${b.component.toLowerCase()}:`;
    if (!text.toLowerCase().startsWith(prefix)) return text;
    const rest = text.slice(prefix.length).trim();
    return rest ? rest.charAt(0).toUpperCase() + rest.slice(1) : text;
}

// 400 — битое тело, 404 — сервер, 409 — конфликт с причиной; run_id и
// unsupported_components приходят только в 409.
function conflictInfo(e: unknown): { message: string; runId: number | null; unsupported: string[] } {
    const data = axios.isAxiosError(e) ? e.response?.data as Record<string, unknown> | undefined : undefined;
    const message = typeof data?.error === 'string' && data.error.trim()
        ? cleanReason(data.error)
        : apiError(e);
    const runId = typeof data?.run_id === 'number' ? data.run_id : null;
    const unsupported = Array.isArray(data?.unsupported_components)
        ? (data.unsupported_components as unknown[]).filter((x): x is string => typeof x === 'string')
        : [];
    return { message, runId, unsupported };
}

function stringList(value: unknown): string[] {
    return Array.isArray(value) ? value.filter((x): x is string => typeof x === 'string') : [];
}

function finiteInt(value: unknown): number {
    return typeof value === 'number' && Number.isFinite(value) ? value : 0;
}

function normalizePreview(raw: any): StartPreview {
    const p = raw?.plan;
    const plan: StartPlan | null = p && typeof p === 'object' ? {
        preset: typeof p.preset === 'string' ? p.preset : '',
        components: stringList(p.components),
        cohort: {
            index: finiteInt(p.cohort?.index),
            total: finiteInt(p.cohort?.total),
            devices: Array.isArray(p.cohort?.devices)
                ? (p.cohort.devices as unknown[]).filter((x): x is number => typeof x === 'number')
                : [],
        },
        supported: stringList(p.supported),
        unsupported: stringList(p.unsupported),
    } : null;
    return {
        plan,
        would_start: raw?.would_start === true,
        blocked: Array.isArray(raw?.blocked)
            ? raw.blocked
                .filter((b: any) => b && typeof b === 'object')
                .map((b: any) => ({
                    component: typeof b.component === 'string' ? b.component : '',
                    reason: typeof b.reason === 'string' ? b.reason : '',
                }))
            : [],
    };
}

function normalizeRunDetail(raw: any): RunDetail {
    const progress = raw?.progress && typeof raw.progress === 'object' ? raw.progress : null;
    return {
        run: raw?.run && typeof raw.run === 'object' ? raw.run as Run : null,
        devices: Array.isArray(raw?.devices) ? raw.devices as RunDevice[] : [],
        progress: progress ? {
            total: finiteInt(progress.total),
            pending: finiteInt(progress.pending),
            applied: finiteInt(progress.applied),
            confirmed: finiteInt(progress.confirmed),
            timeout: finiteInt(progress.timeout),
            failed: finiteInt(progress.failed),
        } : null,
    };
}

function normalizeRotation(raw: any): RotationData {
    const rawPolicies = raw?.policies;
    const policy = (value: any): Policy | null =>
        value && typeof value === 'object' ? value as Policy : null;
    return {
        server_id: typeof raw?.server_id === 'number' ? raw.server_id : null,
        channel: typeof raw?.channel === 'string' ? raw.channel : '',
        enabled: raw?.enabled !== false,
        resolved: policy(raw?.resolved),
        policies: {
            global: policy(rawPolicies?.global),
            server: policy(rawPolicies?.server),
            channel: policy(rawPolicies?.channel),
        },
        next_at: typeof raw?.next_at === 'number' ? raw.next_at : null,
        supported_components: stringList(raw?.supported_components),
        unsupported_components: stringList(raw?.unsupported_components),
        active_run: raw?.active_run && typeof raw.active_run === 'object' ? raw.active_run as Run : null,
        runs: Array.isArray(raw?.runs) ? raw.runs as Run[] : [],
    };
}

// ── Мелкие блоки ────────────────────────────────────────────────────────────

// ── Локальные примитивы вкладки ─────────────────────────────────────────────
// Повторяющиеся строки формы, чипы компонентов и запусков, полосы прогресса и кнопки
// действий. Внешний вид и классы прежние — меняется только точка сборки.

function FormField(props: {
    label: ReactNode;
    aside?: ReactNode;
    hint?: ReactNode;
    children: ReactNode;
    className?: string;
}) {
    return (
        <Field
            className="rot-field"
            headClassName="rot-field-head"
            labelClassName="rot-label"
            hintClassName="rot-hint"
            errorClassName="rot-err"
            {...props}
        />
    );
}

function ErrorLine({ children, role = 'alert', className = '' }: {
    children: ReactNode;
    role?: 'alert' | 'note';
    className?: string;
}) {
    return <p className={`rot-err ${className}`.trim()} role={role}>{children}</p>;
}

function Hint({ children }: { children: ReactNode }) {
    return <p className="rot-hint">{children}</p>;
}

function Pill({ pressed, onClick, children, ariaLabel }: {
    pressed: boolean;
    onClick: () => void;
    children: ReactNode;
    ariaLabel?: string;
}) {
    return (
        <button
            type="button"
            className="rot-pill"
            aria-pressed={pressed}
            aria-label={ariaLabel}
            onClick={onClick}
        >
            {children}
        </button>
    );
}

// Заблокированный компонент нарисован выключенным (opacity), но остаётся фокусируемым:
// так «В разработке» видно и с клавиатуры. Нативный disabled фокус не даёт, а его
// подсказку часть браузеров не показывает вовсе. Клик гасим здесь же.
function ComponentCheck({ id, checked, onToggle, disabled = false, disabledTip }: {
    id: ComponentId;
    checked: boolean;
    onToggle: (id: ComponentId) => void;
    disabled?: boolean;
    disabledTip?: string;
}) {
    const meta = COMPONENT_BY_ID[id];
    const descId = useId();
    return (
        <>
            <label
                className={`rot-check${disabled ? ' rot-check--disabled tip-wrap' : ''}`}
                title={disabled ? undefined : meta.hint}
                data-tip={disabled ? disabledTip : undefined}
            >
                <input
                    type="checkbox"
                    checked={checked}
                    aria-disabled={disabled || undefined}
                    aria-describedby={disabled && disabledTip ? descId : undefined}
                    onChange={() => { if (!disabled) onToggle(id); }}
                />
                <span>{meta.label}</span>
            </label>
            {disabled && disabledTip && <span className="rot-sr" id={descId}>{disabledTip}. {meta.hint}</span>}
        </>
    );
}

function ComponentChips({ ids, tone, short = false, limit, className = 'rot-comp-chips' }: {
    ids: string[];
    tone?: (id: string) => ChipTone;
    short?: boolean;
    limit?: number;
    className?: string;
}) {
    if (ids.length === 0) return null;
    const shown = limit ? ids.slice(0, limit) : ids;
    return (
        <div className={className}>
            {shown.map(id => (
                <Chip key={id} tone={tone?.(id)} title={COMPONENT_BY_ID[id as ComponentId]?.hint}>
                    {short ? COMPONENT_BY_ID[id as ComponentId]?.short ?? id : componentLabel(id)}
                </Chip>
            ))}
            {limit && ids.length > limit && (
                <Chip title={ids.map(componentLabel).join(', ')}>+{ids.length - limit}</Chip>
            )}
        </div>
    );
}

function RunStateChips({ run }: { run: Run }) {
    const meta = stateMeta(run.state);
    const result = resultMeta(run.result);
    return (
        <>
            <Chip tone={meta.tone} dot>{meta.label}</Chip>
            {result && result.label !== meta.label && <Chip tone={result.tone}>{result.label}</Chip>}
        </>
    );
}

// Заполнение полосы — только завершённые состояния устройств. «Ждут» и «применено» —
// ещё не подтверждённый рукопожатием хвост: они занимают незаполненную часть трека,
// поэтому полоса не двигается на промежуточном applied, а растёт по мере подтверждений.
const RUN_BAR_DONE = new Set<keyof RunProgress>(['confirmed', 'timeout', 'failed']);

function RunBar({ progress, side = false }: { progress: RunProgress; side?: boolean }) {
    const label = COUNTERS.map(c => `${c.label}: ${progress[c.key]}`).join(', ')
        + `, всего: ${progress.total}`;
    const total = Math.max(0, Number(progress.total) || 0);
    const countOf = (key: keyof RunProgress) => Math.max(0, Number(progress[key]) || 0);
    const done = COUNTERS.filter(c => RUN_BAR_DONE.has(c.key));
    const rest = COUNTERS.filter(c => !RUN_BAR_DONE.has(c.key));
    const doneCounts = done.map(c => countOf(c.key));
    const first = doneCounts.findIndex(n => n > 0);
    return (
        <div className={`rot-bar${side ? ' rot-bar--side' : ''}`} role="img" aria-label={label}>
            {total > 0 && (
                <>
                    {done.map((c, i) => {
                        const n = doneCounts[i];
                        const cls = `rot-bar-seg is-${c.tone}${n > 0 ? '' : ' is-empty'}${i === first ? ' is-first' : ''}`;
                        return <span key={c.key} className={cls} style={{ flexGrow: n }} />;
                    })}
                    {rest.map(c => (
                        <span key={c.key} className="rot-bar-seg is-track" style={{ flexGrow: countOf(c.key) }} />
                    ))}
                </>
            )}
        </div>
    );
}

function RunActionButtons({ run, variant, busy, onAction }: {
    run: Run;
    variant: 'row' | 'panel';
    busy: boolean;
    onAction: (run: Run, action: RunAction) => void;
}) {
    const actions = actionsFor(run.state);
    return (
        <>
            {actions.map(a => (
                <button
                    key={a}
                    type="button"
                    className={variant === 'row'
                        ? `btn btn--text rot-run-btn${a === 'abort' ? ' rot-run-btn--danger' : ''}`
                        : `btn ${a === 'abort' ? 'btn--danger' : a === 'skip' ? 'btn--outline' : 'btn--tonal'}`}
                    disabled={busy}
                    aria-label={`${ACTION_LABEL[a]} · запуск #${run.id}`}
                    onClick={() => onAction(run, a)}
                >
                    {ACTION_LABEL[a]}
                </button>
            ))}
        </>
    );
}

function HistoryEmpty({ children }: { children: ReactNode }) {
    return (
        <p className="rot-history-empty">
            <IcoHistory />
            {children}
        </p>
    );
}

function SideRunHead({ title, run }: { title?: string; run: Run }) {
    return (
        <div className="rot-side-run-head">
            {title && <span className="rot-side-sec-title">{title}</span>}
            <span className="rot-side-run-id">#{run.id}</span>
            <RunStateChips run={run} />
        </div>
    );
}

function LoadError({ text, onRetry }: { text: string; onRetry: () => void }) {
    return (
        <Card className="rot-load-error" title="Не удалось загрузить" hint={text}>
            <div>
                <button type="button" className="btn btn--tonal" onClick={onRetry}>
                    <IcoRefresh /> Повторить
                </button>
            </div>
        </Card>
    );
}

function RotationSkeleton() {
    return (
        <div className="rot-skel" role="status" aria-live="polite">
            <span className="rot-sr">Загрузка политик ротации…</span>
            <Skeleton height={72} />
            <Skeleton height={320} />
            <Skeleton height={140} />
        </div>
    );
}

// ── Ползунки (MD3) ──────────────────────────────────────────────────────────
// Два нативных input type=range друг над другом: клавиатура и aria-атрибуты — от браузера,
// перетаскивание — по видимым ручкам. HTML-ручка 20 px, зона нажатия 44 px (прозрачная часть).

const rangeVars = (vars: Record<string, string | number>): CSSProperties => vars as CSSProperties;

function IntervalRange({ min, max, onChange }: {
    min: number;
    max: number;
    onChange: (min: number, max: number) => void;
}) {
    const [active, setActive] = useState<'min' | 'max' | null>(null);
    const from = (min - HOUR_MIN) / (HOUR_MAX - HOUR_MIN);
    const to = (max - HOUR_MIN) / (HOUR_MAX - HOUR_MIN);
    const bubble = active === 'min'
        ? { pos: from, text: `${min}${NBSP}ч` }
        : active === 'max'
            ? { pos: to, text: `${max}${NBSP}ч` }
            : null;

    const release = () => setActive(null);

    return (
        <div className="rot-slider">
            <div className="rot-dual" data-active={active ?? undefined}>
                <span className="rot-dual-track" aria-hidden="true">
                    <span
                        className="rot-dual-fill"
                        style={rangeVars({
                            '--from': `${from * 100}%`,
                            '--to': `${to * 100}%`,
                        })}
                    />
                </span>
                <input
                    type="range"
                    className="rot-range rot-range--min"
                    min={HOUR_MIN}
                    max={HOUR_MAX}
                    step={1}
                    value={min}
                    aria-label="Интервал от, часов"
                    aria-valuetext={`${min} часов`}
                    onPointerDown={() => setActive('min')}
                    onPointerUp={release}
                    onPointerCancel={release}
                    onFocus={() => setActive('min')}
                    onBlur={release}
                    onChange={e => {
                        const v = Number(e.target.value);
                        onChange(Math.min(v, max), max);
                    }}
                />
                <input
                    type="range"
                    className="rot-range rot-range--max"
                    min={HOUR_MIN}
                    max={HOUR_MAX}
                    step={1}
                    value={max}
                    aria-label="Интервал до, часов"
                    aria-valuetext={`${max} часов`}
                    onPointerDown={() => setActive('max')}
                    onPointerUp={release}
                    onPointerCancel={release}
                    onFocus={() => setActive('max')}
                    onBlur={release}
                    onChange={e => {
                        const v = Number(e.target.value);
                        onChange(min, Math.max(v, min));
                    }}
                />
                {bubble && (
                    <span className="rot-bubble-rail" aria-hidden="true">
                        <span
                            className="rot-bubble"
                            style={rangeVars({ '--pos': `${bubble.pos * 100}%` })}
                        >
                            {bubble.text}
                        </span>
                    </span>
                )}
            </div>
            <div className="rot-range-legend" aria-hidden="true">
                <span>от <b>{min}</b>{NBSP}ч</span>
                <span>до <b>{max}</b>{NBSP}ч</span>
            </div>
        </div>
    );
}

function WavesSlider({ value, onChange }: { value: number; onChange: (v: number) => void }) {
    const [active, setActive] = useState(false);
    const pos = (value - COHORT_MIN) / (COHORT_MAX - COHORT_MIN);
    const ticks = Array.from({ length: COHORT_MAX - COHORT_MIN + 1 }, (_, i) => COHORT_MIN + i);

    return (
        <div className="rot-slider">
            <div className="rot-single">
                <span className="rot-single-track" aria-hidden="true">
                    <span className="rot-single-fill" style={rangeVars({ '--to': `${pos * 100}%` })} />
                </span>
                <input
                    type="range"
                    className="rot-range rot-range--single"
                    min={COHORT_MIN}
                    max={COHORT_MAX}
                    step={1}
                    value={value}
                    aria-label="Количество волн"
                    aria-valuetext={wavesWord(value)}
                    onPointerDown={() => setActive(true)}
                    onPointerUp={() => setActive(false)}
                    onPointerCancel={() => setActive(false)}
                    onFocus={() => setActive(true)}
                    onBlur={() => setActive(false)}
                    onChange={e => onChange(Number(e.target.value))}
                />
                {active && (
                    <span className="rot-bubble-rail" aria-hidden="true">
                        <span
                            className="rot-bubble"
                            style={rangeVars({ '--pos': `${pos * 100}%` })}
                        >
                            {wavesWord(value)}
                        </span>
                    </span>
                )}
            </div>
            <div className="rot-scale" aria-hidden="true">
                {ticks.map(t => (
                    <span
                        key={t}
                        className={t <= value ? 'is-on' : undefined}
                        style={rangeVars({ '--pos': `${((t - COHORT_MIN) / (COHORT_MAX - COHORT_MIN)) * 100}%` })}
                    >
                        {t}
                    </span>
                ))}
            </div>
        </div>
    );
}

// ── Карточка политики ───────────────────────────────────────────────────────

function PolicyCard({
    scope, hint, form, setForm, errors, saveError, dirty, saving, loading,
    startBlocked, startError, startChecking, activeRunId, support, savedRelay,
    savedUnsupported, lightNotice, relays, rotationOn, onSave, onReset, onStart, onOpenRun, onOpenRelayTargets,
}: {
    scope: Scope;
    hint: string;
    form: FormState;
    setForm: Dispatch<SetStateAction<FormState>>;
    errors: FormErrors;
    saveError: string;
    dirty: boolean;
    saving: boolean;
    loading: boolean;
    startBlocked: PlanBlock[];
    startError: string;
    startChecking: boolean;
    activeRunId: number | null;
    support: ChannelSupport;
    savedRelay: boolean;
    savedUnsupported: ComponentId[];
    lightNotice: boolean;
    relays: Relay[];
    rotationOn: boolean;
    onSave: () => void;
    onReset: () => void;
    onStart: () => void;
    onOpenRun: (id: number) => void;
    onOpenRelayTargets: () => void;
}) {
    const id = useId();
    const [schedule, setSchedule] = useState(false);
    const min = clampInt(form.min, HOUR_MIN, HOUR_MAX);
    const max = Math.max(min, clampInt(form.max, HOUR_MIN, HOUR_MAX));
    const cohort = clampInt(form.cohort, COHORT_MIN, COHORT_MAX);
    const relayBlocked = !support.relay && savedRelay;
    const otherSavedUnsupported = savedUnsupported.filter(cid => cid !== 'relay');
    // I1 — операция всего канала: волны для него не имеют смысла.
    const i1Only = (() => {
        const ids = componentsForPayload(form, support);
        return ids.length === 1 && ids[0] === 'i1';
    })();

    const toggleComponent = (cid: ComponentId) => {
        if (!support.has(cid)) return;
        setForm(f => ({
            ...f,
            components: f.components.includes(cid)
                ? f.components.filter(x => x !== cid)
                : [...f.components, cid],
        }));
    };

    const choosePreset = (preset: Preset) => {
        if (preset === 'full' && !support.all) return;
        setForm(f => ({
            ...f,
            preset,
            components: preset === 'custom' && f.components.length === 0
                ? presetComponents(f.preset, support)
                : f.components,
        }));
    };

    const presetOptions = PRESETS.map(p => {
        const disabled = p.value === 'full' && !support.all;
        const tip = disabled
            ? `Полный набор недоступен: ${support.limits.charAt(0).toLowerCase()}${support.limits.slice(1)}.`
            : undefined;
        return { ...p, disabled, tip };
    });

    const toggleDay = (day: string) => setForm(f => ({
        ...f,
        days: f.days.includes(day) ? f.days.filter(d => d !== day) : [...f.days, day],
    }));

    const toggleHour = (hour: number) => setForm(f => ({
        ...f,
        hours: f.hours.includes(hour)
            ? f.hours.filter(h => h !== hour)
            : [...f.hours, hour].sort((a, b) => a - b),
    }));

    const summary = [
        intervalLabel(min, max),
        daysLabel(form.days),
        hoursLabel(form.hours),
        i1Only ? null : wavesWord(cohort),
    ].filter(Boolean).join(' · ');

    const actions = scope === 'global' ? undefined : activeRunId !== null ? (
        <button type="button" className="btn btn--tonal" onClick={() => onOpenRun(activeRunId)}>
            Открыть запуск
        </button>
    ) : (
        <button
            type="button"
            className="btn btn--primary"
            onClick={onStart}
            disabled={startChecking || saving || !rotationOn}
            title={rotationOn ? undefined : 'Ротация полностью отключена'}
        >
            <PlayIcon />
            {startChecking ? 'Проверяем…' : 'Запустить сейчас'}
        </button>
    );

    return (
        <Card
            className="rot-policy"
            title="Политика"
            hint={hint}
            actions={actions}
        >
            {(startBlocked.length > 0 || startError) && (
                <div className="rot-inline" role="status">
                    <p className="rot-inline-title">
                        {startBlocked.length > 0 ? 'Сейчас запуск не начнётся' : 'Запуск не удался'}
                    </p>
                    {startBlocked.length > 0 ? (
                        <ul className="rot-inline-list">
                            {startBlocked.map((b, i) => (
                                <li key={i}>
                                    {b.component && <b>{componentLabel(b.component)}</b>}
                                    <span>{cleanBlockReason(b)}</span>
                                </li>
                            ))}
                        </ul>
                    ) : (
                        <p className="rot-inline-text">{startError}</p>
                    )}
                </div>
            )}

            <fieldset className="rot-lock" disabled={!rotationOn}>
                <div className="rot-enable">
                <span className="rot-enable-text">
                    <span className="rot-enable-name">
                        Политика {form.enabled ? 'включена' : 'выключена'}
                    </span>
                </span>
                <Switch
                    on={form.enabled}
                    label={form.enabled ? 'Выключить политику' : 'Включить политику'}
                    disabled={!rotationOn}
                    onChange={on => setForm(f => ({ ...f, enabled: on }))}
                />
            </div>

            <div className="rot-group">
                <span className="rot-label">Что менять</span>
                <Segmented
                    value={form.preset}
                    options={presetOptions}
                    onChange={choosePreset}
                    ariaLabel="Набор компонентов"
                    className="rot-preset"
                />
                {support.all ? (
                    <Hint>{PRESET_HINT[form.preset]}</Hint>
                ) : lightNotice ? (
                    <p className="rot-warn" role="status">{support.limits}.</p>
                ) : (
                    <p className="rot-hint">{support.limits}.</p>
                )}

                {relayBlocked && (
                    <p className="rot-warn" role="status">
                        В сохранённой политике есть «Релей», но на этом сервере он доступен только на SEN-каналах
                        (sen0/sen1) — ключи vpn:// не затрагиваются. Запуск с релеем на awg1 будет заблокирован:
                        уберите «Релей» из набора и сохраните политику.
                    </p>
                )}

                {otherSavedUnsupported.length > 0 && (
                    <p className="rot-warn" role="status">
                        В сохранённой политике есть компоненты в разработке:{' '}
                        {otherSavedUnsupported.map(componentLabel).join(', ')}. При сохранении они будут
                        исключены, а запуск с ними будет заблокирован.
                    </p>
                )}

                {form.preset === 'custom' && (
                    <div className="rot-comps">
                        <div className="rot-comp-group" role="group" aria-label="Меняются на месте">
                            <span className="rot-group-title">На месте</span>
                            {LOCAL_COMPONENTS.map(c => c.id === 'relay' ? (
                                <div key={c.id} className="rot-relay">
                                    <div
                                        className={`rot-check rot-check--relay${support.relay ? '' : ' rot-check--disabled tip-wrap'}`}
                                        data-tip={support.relay ? undefined : RELAY_TIP}
                                    >
                                        <label className="rot-relay-main" title={support.relay ? c.hint : undefined}>
                                            <input
                                                type="checkbox"
                                                checked={support.relay && form.components.includes(c.id)}
                                                aria-disabled={!support.relay || undefined}
                                                onChange={() => { if (support.relay) toggleComponent(c.id); }}
                                            />
                                            <span>{c.label}</span>
                                        </label>
                                        <button
                                            type="button"
                                            className="btn-icon rot-relay-gear"
                                            aria-label="Релей: на что менять"
                                            title={support.relay ? 'Релей: на что менять' : RELAY_TIP}
                                            disabled={!support.relay}
                                            onClick={onOpenRelayTargets}
                                        >
                                            <IcoSettings />
                                        </button>
                                    </div>
                                    <span className="rot-relay-target">
                                        {support.relay ? relayTargetsLabel(form.relayIds, relays) : 'Только на SEN-каналах'}
                                    </span>
                                </div>
                            ) : (
                                <ComponentCheck
                                    key={c.id}
                                    id={c.id}
                                    checked={support.has(c.id) && form.components.includes(c.id)}
                                    onToggle={toggleComponent}
                                    disabled={!support.has(c.id)}
                                    disabledTip={support.offTip}
                                />
                            ))}
                        </div>
                        <div className="rot-comp-group" role="group" aria-label="Через резервный канал">
                            <span
                                className={`rot-group-title${!support.structural ? ' tip-wrap' : ''}`}
                                data-tip={!support.structural ? support.limits : undefined}
                            >
                                Через резервный канал{!support.structural && ' · в разработке'}
                            </span>
                            {STRUCTURAL_COMPONENTS.map(c => (
                                <ComponentCheck
                                    key={c.id}
                                    id={c.id}
                                    checked={support.has(c.id) && form.components.includes(c.id)}
                                    onToggle={toggleComponent}
                                    disabled={!support.has(c.id)}
                                    disabledTip={support.offTip}
                                />
                            ))}
                        </div>
                    </div>
                )}
                {form.preset === 'custom' && !support.relay && !relayBlocked && (
                    <Hint>{RELAY_TIP}.</Hint>
                )}
                {errors.components && <ErrorLine>{errors.components}</ErrorLine>}
            </div>

            <div className="rot-sched">
                <button
                    type="button"
                    className="rot-disc"
                    aria-expanded={schedule}
                    aria-controls={`${id}-sched`}
                    onClick={() => setSchedule(v => !v)}
                >
                    <span className="rot-disc-title">Расписание</span>
                    <span className="rot-disc-sum">{summary}</span>
                    <IcoChevronDown />
                </button>

                {schedule && (
                    <div className="rot-sched-body" id={`${id}-sched`}>
                        <FormField
                            label="Интервал между запусками"
                            aside={<span className="rot-value">{intervalLabel(min, max)}</span>}
                            hint={<>От {HOUR_MIN} до {HOUR_MAX}{NBSP}часов. {i1Only ? 'Один запуск меняет I1 на всём канале.' : 'Один запуск меняет одну волну.'}</>}
                        >
                            <IntervalRange
                                min={min}
                                max={max}
                                onChange={(nextMin, nextMax) => setForm(f => ({
                                    ...f,
                                    min: String(nextMin),
                                    max: String(nextMax),
                                }))}
                            />
                        </FormField>

                        <FormField
                            label="Дни недели"
                            aside={form.days.length > 0 ? (
                                <button
                                    type="button"
                                    className="rot-clear"
                                    onClick={() => setForm(f => ({ ...f, days: [] }))}
                                >
                                    Любой день
                                </button>
                            ) : undefined}
                            hint="Ничего не выбрано — любой день."
                        >
                            <div className="rot-pills rot-pills--days" role="group" aria-label="Дни недели">
                                {DAYS.map(d => (
                                    <Pill
                                        key={d.id}
                                        pressed={form.days.includes(d.id)}
                                        onClick={() => toggleDay(d.id)}
                                    >
                                        {d.label}
                                    </Pill>
                                ))}
                            </div>
                        </FormField>

                        <FormField
                            label="Часы запуска"
                            aside={form.hours.length > 0 ? (
                                <button
                                    type="button"
                                    className="rot-clear"
                                    onClick={() => setForm(f => ({ ...f, hours: [] }))}
                                >
                                    Любой час
                                </button>
                            ) : undefined}
                            hint="Ничего не выбрано — любой час."
                        >
                            <div className="rot-pills rot-pills--hours" role="group" aria-label="Часы запуска">
                                {HOURS.map(h => (
                                    <Pill
                                        key={h}
                                        pressed={form.hours.includes(h)}
                                        ariaLabel={`Час ${pad2(h)}`}
                                        onClick={() => toggleHour(h)}
                                    >
                                        {pad2(h)}
                                    </Pill>
                                ))}
                            </div>
                        </FormField>

                        {i1Only ? (
                            <p className="rot-hint">I1 меняется сразу на всём канале — волны не нужны.</p>
                        ) : (
                            <FormField
                                label="Количество волн"
                                aside={<span className="rot-value">{wavesWord(cohort)}</span>}
                                hint="Волны идут по кругу: один запуск обрабатывает одну."
                            >
                                <WavesSlider
                                    value={cohort}
                                    onChange={next => setForm(f => ({ ...f, cohort: String(next) }))}
                                />
                            </FormField>
                        )}
                    </div>
                )}
            </div>

            <footer className="rot-foot">
                <div className="rot-foot-msg">
                    {errors.context && <ErrorLine>{errors.context}</ErrorLine>}
                    {saveError && <ErrorLine>{saveError}</ErrorLine>}
                    {!errors.context && !saveError && dirty && (
                        <span className="rot-dirty">Есть несохранённые изменения</span>
                    )}
                </div>
                <div className="rot-foot-btns">
                    {dirty && (
                        <button type="button" className="btn btn--text" onClick={onReset} disabled={saving}>
                            Сбросить
                        </button>
                    )}
                    <button
                        type="button"
                        className={`btn ${dirty ? 'btn--primary' : 'btn--tonal'}`}
                        onClick={onSave}
                        disabled={saving || loading}
                    >
                        {saving ? 'Сохраняем…' : 'Сохранить'}
                    </button>
                </div>
            </footer>
            </fieldset>
        </Card>
    );
}

const SIDE_SOURCE: Record<Scope, string> = {
    global: 'всех серверах',
    server: 'всём сервере',
    channel: 'канале',
};

// Правая колонка: то, что сейчас происходит, — без дублей формы. Политика, следующий
// запуск, активный запуск с прогрессом (опрос идёт из общего эффекта страницы) или последний.
function StatusPanel({
    scope, body, loading, error, resolved, matched, nextAt, waveTotal,
    activeId, detail, onOpenRun, rotationOn,
    featureSaving, featureError, onToggleFeature,
    busy, refreshing, onAction, onRefresh, onOpenHistory,
}: {
    scope: Scope;
    body: RotationData | null;
    loading: boolean;
    error: string;
    resolved: Policy | null;
    matched: Policy | null;
    nextAt: number | null;
    waveTotal: number | null;
    activeId: number | null;
    detail: RunDetail | null;
    onOpenRun: (id: number) => void;
    rotationOn: boolean;
    featureSaving: boolean;
    featureError: string;
    onToggleFeature: (on: boolean) => void;
    busy: boolean;
    refreshing: boolean;
    onAction: (run: Run, action: RunAction) => void;
    onRefresh: () => void;
    onOpenHistory: () => void;
}) {
    if (!body) {
        return (
            <Card className="rot-side-card" title="Текущее состояние">
                {loading ? (
                    <div className="rot-side-skel" aria-hidden="true">
                        <Skeleton height={20} width="55%" />
                        <Skeleton height={16} width="85%" />
                        <Skeleton height={16} width="70%" />
                        <Skeleton height={48} />
                    </div>
                ) : (
                    <EmptyState
                        icon={<IcoPulse />}
                        title="Нет данных"
                        text={error || 'Выберите сервер, чтобы увидеть состояние ротации.'}
                    />
                )}
            </Card>
        );
    }

    // Общая политика — шаблон: активные и прошлые запуски принадлежат серверам,
    // поэтому в режиме «По умолчанию» их не показываем.
    const activeRun = scope === 'global' ? null : body.active_run;
    const lastRun = scope === 'global' ? null : body.runs[0] ?? null;
    const source = scope === 'global' ? body.policies.global : resolved ?? matched;
    const hasPolicy = !!source;
    const enabled = resolved ? resolved.enabled !== false : matched ? matched.enabled !== false : false;
    const preset = source ? PRESET_LABEL[source.preset] ?? 'набор' : null;
    const now = Math.floor(Date.now() / 1000);

    let dot: 'online' | 'offline' | 'warning' | 'error' = 'offline';
    let label = 'Ожидание';
    let hint = enabled
        ? 'Автоматика включена — ждём следующий запуск.'
        : 'Автоматическая ротация выключена.';

    if (activeRun) {
        if (activeRun.state === 'paused') {
            dot = 'warning';
            label = 'Пауза';
            hint = 'Запуск приостановлен — продолжите его в истории.';
        } else if (activeRun.state === 'failed') {
            dot = 'error';
            label = 'Ошибка';
            hint = 'Запуск остановился с ошибкой.';
        } else {
            dot = 'online';
            label = 'Идёт запуск';
            hint = 'Сервер применяет изменения одной волне.';
        }
    } else if (!hasPolicy) {
        label = 'Не настроено';
        hint = 'Сохраните политику, чтобы включить ротацию.';
    } else if (!rotationOn) {
        dot = 'offline';
        label = 'Отключено';
        hint = 'Ротация полностью отключена: расписание и ручные запуски не работают.';
    } else if (!enabled) {
        label = 'Ожидание';
        hint = 'Политика сохранена, но выключена.';
    } else if (lastRun?.result === 'failed') {
        dot = 'error';
        label = 'Ошибка';
        hint = 'Последний запуск завершился с ошибкой.';
    } else {
        hint = 'Автоматика включена — ждём следующий запуск.';
    }

    let nextValue: string;
    let nextDate: string;
    if (!rotationOn) {
        nextValue = 'Ротация отключена';
        nextDate = 'Функция выключена';
    } else if (!hasPolicy) {
        nextValue = 'Ротация выключена';
        nextDate = 'Политика не задана';
    } else if (!enabled) {
        nextValue = 'Ротация выключена';
        nextDate = 'Запусков по расписанию не будет';
    } else if (nextAt === null) {
        nextValue = 'Время не назначено';
        nextDate = '—';
    } else if (nextAt <= now) {
        nextValue = 'Пора запускать';
        nextDate = limitDate(nextAt);
    } else {
        nextValue = `через ${untilLabel(nextAt)}`;
        nextDate = limitDate(nextAt);
    }
    const nextIdle = !rotationOn || !hasPolicy || !enabled || nextAt === null;

    const activeDetail = detail && activeRun && detail.run?.id === activeRun.id ? detail : null;
    const progress = activeDetail?.progress ?? null;
    const activeDevices = activeDetail?.devices ?? [];
    const activeComponents = activeRun?.components ?? [];
    // Действия панели и истории берут одно и то же состояние и один askAction.
    const runForActions = activeRun;
    const controls = runForActions ? actionsFor(runForActions.state) : [];

    return (
        <Card className="rot-side-card" title="Текущее состояние">
            {/* Глобальный выключатель — сверху, рядом со статусом: он относится
                ко всей функции, а не к текущему запуску или политике. */}
            <div className={`rot-side-feature${rotationOn ? '' : ' rot-side-feature--off'}`}>
                <div className="rot-side-feature-main">
                    <span className="rot-side-feature-text">
                        <span className="rot-side-feature-name">Функция ротации</span>
                    </span>
                    <Switch
                        on={rotationOn}
                        label={rotationOn ? 'Выключить функцию ротации' : 'Включить функцию ротации'}
                        disabled={featureSaving}
                        onChange={onToggleFeature}
                    />
                </div>
                {!rotationOn && (
                    <p className="rot-feature-status" role="status">
                        Ротация полностью отключена
                    </p>
                )}
                {featureError && <ErrorLine>{featureError}</ErrorLine>}
            </div>

            <div className="rot-side-state">
                <StatusDot status={dot} label={label} />
                <p className="rot-side-hint">{hint}</p>
            </div>

            <div className={`rot-next${nextIdle ? ' rot-next--idle' : ''}`}>
                <span className="rot-next-label">Следующий запуск</span>
                <span className="rot-next-value">{nextValue}</span>
                <span className="rot-next-date">{nextDate}</span>
            </div>

            {scope === 'global' && (
                <p className="rot-side-note">
                    Общая политика — шаблон: ручной запуск идёт по политике сервера или канала.
                </p>
            )}

            <KeyValue
                className="rot-side-kv"
                items={[
                    { label: 'Действует на', value: source ? SIDE_SOURCE[source.scope] : '—' },
                    { label: 'Пресет', value: preset ?? '—' },
                    { label: 'Включена', value: hasPolicy ? (enabled ? 'да' : 'нет') : '—' },
                ]}
                ariaLabel="Действующая политика"
            />

            {scope !== 'global' && (activeRun ? (
                <section className="rot-side-sec" aria-label="Активный запуск">
                    <SideRunHead title="Активный запуск" run={activeRun} />
                    <p className="rot-side-meta">
                        {runScopeLabel(activeRun)}{!runWholeChannel(activeRun) && waveTotal ? ` из ${waveTotal}` : ''}
                        {activeRun.started_at ? ` · начат ${runStamp(activeRun.started_at)}` : ''}
                        {activeDevices.length > 0 ? ` · ${devicesWord(activeDevices.length)}` : ''}
                    </p>

                    {progress ? (
                        <>
                            <RunBar progress={progress} side />
                            <dl className="rot-side-progress">
                                <div><dt>Применено</dt><dd>{progress.applied}</dd></div>
                                <div><dt>Подтверждено</dt><dd>{progress.confirmed}</dd></div>
                                <div><dt>Ошибки</dt><dd>{progress.failed}</dd></div>
                                <div><dt>Всего</dt><dd>{progress.total}</dd></div>
                            </dl>
                        </>
                    ) : (
                        <Hint>Ждём отчёт сервера о прогрессе.</Hint>
                    )}

                    <ComponentChips ids={activeComponents} />
                    {activeRun.error && <ErrorLine>{cleanReason(activeRun.error)}</ErrorLine>}
                    <div>
                        <button
                            type="button"
                            className="btn btn--text rot-side-open"
                            onClick={() => onOpenRun(activeRun.id)}
                        >
                            Открыть прогресс
                        </button>
                    </div>
                </section>
            ) : (
                <section className="rot-side-sec" aria-label="Последний запуск">
                    <span className="rot-side-sec-title">Последний запуск</span>
                    {lastRun ? (
                        <>
                            <SideRunHead run={lastRun} />
                            <p className="rot-side-meta">
                                {runScopeLabel(lastRun)} · {runWhen(lastRun)}
                            </p>
                            {lastRun.error && <ErrorLine>{cleanReason(lastRun.error)}</ErrorLine>}
                        </>
                    ) : (
                        <Hint>Запусков ещё не было.</Hint>
                    )}
                </section>
            ))}

            <section
                className="rot-side-sec"
                aria-label="Управление"
                aria-busy={busy || refreshing || undefined}
            >
                <div className="rot-side-sec-head">
                    <span className="rot-side-sec-title">Управление</span>
                    {busy && <span className="rot-side-busy" role="status">Выполняем…</span>}
                </div>

                <div className="rot-side-actions">
                    {runForActions && controls.length > 0 ? (
                        <RunActionButtons
                            run={runForActions}
                            variant="panel"
                            busy={busy}
                            onAction={onAction}
                        />
                    ) : (
                        <>
                            <button
                                type="button"
                                className={`btn btn--tonal rot-side-refresh${refreshing ? ' is-busy' : ''}`}
                                onClick={onRefresh}
                                disabled={refreshing || !rotationOn}
                            >
                                <IcoRefresh />
                                {refreshing ? 'Обновляем…' : 'Обновить'}
                            </button>
                            {scope !== 'global' && (
                                <button type="button" className="btn btn--text" onClick={onOpenHistory} disabled={!rotationOn}>
                                    <IcoHistory /> Открыть историю
                                </button>
                            )}
                        </>
                    )}
                </div>

                {activeRun && controls.length === 0 && (
                    <Hint>Запуск завершён — обновите состояние.</Hint>
                )}
            </section>
        </Card>
    );
}

function PlayIcon() {
    return (
        <svg width="16" height="16" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true">
            <path d="M8 5v14l11-7z" />
        </svg>
    );
}

// ── Подтверждение запуска ───────────────────────────────────────────────────

function StartDialog({
    server, channel, mismatchedChannel, preview, starting, error, onCancel, onConfirm,
}: {
    server: NetServer | null;
    channel: string;
    mismatchedChannel: string;
    preview: StartPreview;
    starting: boolean;
    error: string;
    onCancel: () => void;
    onConfirm: () => void;
}) {
    const titleId = useId();
    const textId = useId();
    const plan = preview.plan;
    const devices = plan?.cohort.devices ?? [];
    const total = plan?.cohort.total ?? 0;
    const index = plan?.cohort.index ?? 0;
    const components = plan?.components ?? [];
    const unsupported = plan?.unsupported ?? [];
    const i1Only = components.length === 1 && components[0] === 'i1';

    return (
        <Dialog onClose={onCancel} labelledBy={titleId} describedBy={textId} role="alertdialog" className="rot-dialog">
            <h2 className="ui-dialog-title" id={titleId}>Запустить сейчас?</h2>
            <p className="ui-dialog-text" id={textId}>
                {server ? `Сервер «${server.name}»` : 'Сервер'}
                {channel ? ` · канал ${channel}` : ''}.{' '}
                {i1Only
                    ? 'Один запуск сменит I1 сразу на всём канале — '
                    : 'Один запуск изменит одну волну — '}
                {devices.length > 0 ? devicesWord(devices.length) : i1Only ? 'в канале нет устройств' : 'в волне нет устройств'}
                {!i1Only && total > 0 ? `, волна ${cohortNumber(index)} из ${total}` : ''}.
            </p>

            <div className="rot-facts">
                <span className="rot-fact">
                    <span className="rot-fact-label">Набор</span>
                    <span className="rot-fact-value">
                        {PRESET_LABEL[plan?.preset as Preset] ?? plan?.preset ?? '—'}
                    </span>
                </span>
                <span className="rot-fact">
                    <span className="rot-fact-label">Волна</span>
                    <span className="rot-fact-value">
                        {i1Only ? 'весь канал' : total > 0 ? `${cohortNumber(index)} из ${total}` : '—'}
                    </span>
                </span>
                <span className="rot-fact">
                    <span className="rot-fact-label">Устройства</span>
                    <span className="rot-fact-value">
                        {devices.length > 0
                            ? devices.slice(0, 8).map(d => `#${d}`).join(', ')
                                + (devices.length > 8 ? ` +${devices.length - 8}` : '')
                            : '—'}
                    </span>
                </span>
            </div>

            <ComponentChips
                ids={components}
                tone={id => (unsupported.includes(id) ? 'neutral' : 'accent')}
            />

            {unsupported.length > 0 && (
                <p className="rot-warn">
                    В 0.6 не меняются: {unsupported.map(componentLabel).join(', ')}.
                </p>
            )}
            {mismatchedChannel && (
                <p className="rot-warn">
                    Ручной запуск идёт по активному каналу {mismatchedChannel}, а не по выбранному.
                </p>
            )}
            <p className="ui-dialog-hint">
                Изменения начнутся сразу. Прервать запуск можно в истории.
            </p>
            {error && <ErrorLine>{error}</ErrorLine>}

            <div className="ui-dialog-actions">
                <button type="button" className="btn btn--text" onClick={onCancel} disabled={starting}>
                    Отмена
                </button>
                <button type="button" className="btn btn--primary" onClick={onConfirm} disabled={starting}>
                    {starting ? 'Запускаем…' : 'Запустить'}
                </button>
            </div>
        </Dialog>
    );
}

// ── Прогресс запуска ────────────────────────────────────────────────────────

function RunDialog({
    detail, fallback, loading, error, at, onClose,
}: {
    detail: RunDetail | null;
    fallback: Run | null;
    loading: boolean;
    error: string;
    at: number;
    onClose: () => void;
}) {
    const titleId = useId();
    const run = detail?.run ?? fallback;

    if (!run) {
        return (
            <Dialog onClose={onClose} labelledBy={titleId} className="rot-dialog">
                <h2 className="ui-dialog-title" id={titleId}>Запуск</h2>
                <p className="ui-dialog-text">Сервер не вернул данные запуска.</p>
                {error && <ErrorLine>{error}</ErrorLine>}
                <div className="ui-dialog-actions">
                    <button type="button" className="btn btn--primary" onClick={onClose}>Закрыть</button>
                </div>
            </Dialog>
        );
    }

    const meta = stateMeta(run.state);
    const active = !TERMINAL_RUN.has(run.state);
    const progress = detail?.progress ?? null;
    const devices = detail?.devices ?? [];

    return (
        <Dialog onClose={onClose} labelledBy={titleId} className="rot-dialog">
            <h2 className="ui-dialog-title" id={titleId}>Запуск #{run.id}</h2>
            <div className="rot-live-head">
                <RunStateChips run={run} />
                <span className="rot-live-count">
                    {run.started_at ? `${runStamp(run.started_at)}${run.slot ? ` · канал ${run.slot}` : ''}` : 'ещё не начинался'}
                </span>
            </div>

            {progress ? (
                <>
                    <RunBar progress={progress} />
                    <ul className="rot-stats">
                        {COUNTERS.map(c => (
                            <li key={c.key} className="rot-stat">
                                <span className="rot-stat-value">{progress[c.key]}</span>
                                <span className="rot-stat-label">
                                    <i className={`rot-dot is-${c.tone}`} aria-hidden="true" />
                                    {c.label}
                                </span>
                            </li>
                        ))}
                    </ul>
                </>
            ) : (
                <Hint>Сервер ещё не отметил устройства запуска.</Hint>
            )}

            {devices.length > 0 && (
                <ul className="rot-devices" aria-label="Устройства запуска">
                    {devices.map(d => {
                        const dm = DEVICE_STATE[d.state] ?? { label: d.state || 'неизвестно', tone: 'neutral' as ChipTone };
                        const times = [
                            d.applied_at ? `применено ${runStamp(d.applied_at)}` : '',
                            d.confirmed_at ? `подтверждено ${runStamp(d.confirmed_at)}` : '',
                        ].filter(Boolean).join(' · ');
                        return (
                            <li className="rot-device" key={d.device_id}>
                                <span className="rot-device-id">#{d.device_id}</span>
                                <Chip tone={dm.tone} dot>{dm.label}</Chip>
                                {times && <span className="rot-device-time">{times}</span>}
                                {d.last_error && <p className="rot-device-error">Ошибка: {d.last_error}</p>}
                            </li>
                        );
                    })}
                </ul>
            )}

            {run.error && <ErrorLine role="note">Ошибка запуска: {cleanReason(run.error)}</ErrorLine>}
            {error && <ErrorLine>Не удалось обновить: {error}</ErrorLine>}
            <p className="ui-dialog-hint">
                {active ? 'Прогресс обновляется каждые 3 секунды' : 'Запуск завершён'}
                {at ? ` · обновлено в ${runStamp(at)}` : ''}
                {loading ? ' · обновляем…' : ''}
            </p>

            <span className="rot-sr" aria-live="polite">
                {`Запуск ${run.id}: ${meta.label}. Подтверждено ${progress?.confirmed ?? 0} из ${progress?.total ?? 0}.`}
            </span>

            <div className="ui-dialog-actions">
                <button type="button" className={`btn ${active ? 'btn--text' : 'btn--primary'}`} onClick={onClose}>
                    {active ? 'Свернуть' : 'Готово'}
                </button>
            </div>
        </Dialog>
    );
}

// ── История ─────────────────────────────────────────────────────────────────

function HistoryList({ runs, busyId, onAsk }: {
    runs: Run[];
    busyId: number | null;
    onAsk: (run: Run, action: RunAction) => void;
}) {
    return (
        <ol className="rot-runs">
            {runs.map(run => {
                const components = run.components ?? [];
                const actions = actionsFor(run.state);
                return (
                    <li className="rot-run" key={run.id}>
                        <span className="rot-run-head">
                            <span className="rot-run-id">#{run.id}</span>
                            <RunStateChips run={run} />
                        </span>
                        <span className="rot-run-wave">{runScopeLabel(run)}</span>
                        <span className="rot-run-time">{runWhen(run)}</span>
                        {components.length > 0 ? (
                            <ComponentChips
                                ids={components}
                                short
                                limit={3}
                                className="rot-run-comps"
                            />
                        ) : (
                            <span className="rot-run-comps rot-muted">без компонентов</span>
                        )}
                        {actions.length > 0 && (
                            <span className="rot-run-acts">
                                <RunActionButtons
                                    run={run}
                                    variant="row"
                                    busy={busyId === run.id}
                                    onAction={onAsk}
                                />
                            </span>
                        )}
                        {run.error && <p className="rot-run-error">Ошибка: {cleanReason(run.error)}</p>}
                    </li>
                );
            })}
        </ol>
    );
}

function ConfirmRunDialog({ run, action, onCancel, onConfirm }: {
    run: Run;
    action: RunAction;
    onCancel: () => void;
    onConfirm: () => void;
}) {
    const titleId = useId();
    const textId = useId();
    const abort = action === 'abort';
    return (
        <Dialog onClose={onCancel} labelledBy={titleId} describedBy={textId} role="alertdialog" className="rot-dialog">
            <h2 className="ui-dialog-title" id={titleId}>
                {action === 'skip' ? 'Пропустить запуск?' : 'Прервать запуск?'}
            </h2>
            <p className="ui-dialog-text" id={textId}>
                {action === 'skip'
                    ? `Запуск #${run.id} не будет выполнен. Следующий — по расписанию политики.`
                    : `Запуск #${run.id} остановится. Это действие нельзя отменить.`}
            </p>
            <div className="ui-dialog-actions">
                <button type="button" className="btn btn--text" onClick={onCancel}>Отмена</button>
                <button
                    type="button"
                    className={`btn ${abort ? 'btn--danger' : 'btn--primary'}`}
                    onClick={onConfirm}
                >
                    {ACTION_LABEL[action]}
                </button>
            </div>
        </Dialog>
    );
}

// ── Кандидаты релея для канала ──────────────────────────────────────────────
// Как rotationRelayCandidates на сервере: online-релей без ошибки маршрута, с
// public_host и vpn-привязкой к серверу и активному каналу. Своей привязки может не
// быть — тогда она наследуется у текущего published-релея (если точка входа — релей).

const RELAY_BIND_SLOT_DEFAULT = 'awg1';

const relayBindSlot = (b: RelayBind): string => (b.slot && b.slot.trim()) || RELAY_BIND_SLOT_DEFAULT;
const relayListenOk = (n: number): boolean => Number.isInteger(n) && n >= 1 && n <= 65535;

function relayChannelBind(relay: Relay | null | undefined, serverId: number | null, channel: string): RelayBind | null {
    if (!relay || serverId === null || !channel) return null;
    return relay.binds.find(b =>
        b.kind === 'vpn' && b.server_id === serverId && relayBindSlot(b) === channel && relayListenOk(b.listen),
    ) ?? null;
}

// Порт наследуемой привязки: тот же, если он свободен у цели, иначе следующий свободный.
function inheritedRelayBind(target: Relay, source: RelayBind, serverId: number, channel: string): RelayBind | null {
    const used = new Set(target.binds.map(b => b.listen));
    let port = source.listen;
    while (used.has(port)) port++;
    if (!relayListenOk(port)) return null;
    return {
        kind: 'vpn',
        listen: port,
        server_id: serverId,
        slot: channel,
        target_host: source.target_host,
        target_port: source.target_port,
    };
}

type RelayChoice = {
    state: 'current' | 'configured' | 'inherit' | 'unavailable';
    label: string;
    tone: ChipTone;
    detail: string;
    bind: RelayBind | null;
    fromName?: string;
};

function describeRelayChoice(
    relay: Relay,
    opts: {
        currentRelayId: number | null;
        currentRelay: Relay | null;
        sourceBind: RelayBind | null;
        serverId: number | null;
        channel: string;
    },
): RelayChoice {
    const { currentRelayId, currentRelay, sourceBind, serverId, channel } = opts;
    const own = relayChannelBind(relay, serverId, channel);
    if (relay.id === currentRelayId) {
        return { state: 'current', label: 'текущий', tone: 'neutral', detail: '', bind: own };
    }
    const host = (relay.public_host ?? '').trim();
    if (!relay.online || relay.pending) {
        return {
            state: 'unavailable',
            label: 'недоступен',
            tone: 'neutral',
            detail: relay.pending ? 'релей ещё не подключён' : 'offline',
            bind: null,
        };
    }
    if (!host) {
        return { state: 'unavailable', label: 'недоступен', tone: 'neutral', detail: 'нет публичного адреса', bind: null };
    }
    if (relay.route_error) {
        return { state: 'unavailable', label: 'недоступен', tone: 'neutral', detail: 'ошибка маршрута', bind: null };
    }
    if (own) {
        return {
            state: 'configured',
            label: 'уже настроен',
            tone: 'success',
            detail: `своя привязка · порт ${own.listen}`,
            bind: own,
        };
    }
    if (sourceBind && currentRelay && serverId !== null && channel) {
        const bind = inheritedRelayBind(relay, sourceBind, serverId, channel);
        if (bind) {
            const portNote = bind.listen === sourceBind.listen
                ? `порт ${bind.listen}`
                : `порт ${sourceBind.listen} занят → ${bind.listen}`;
            return {
                state: 'inherit',
                label: 'наследует привязку',
                tone: 'accent',
                detail: `переедет с «${currentRelay.name}» · ${portNote}`,
                bind,
                fromName: currentRelay.name,
            };
        }
    }
    return {
        state: 'unavailable',
        label: 'недоступен',
        tone: 'neutral',
        detail: channel ? `нет привязки к каналу ${channel}` : 'нет привязки к каналу',
        bind: null,
    };
}

interface HopView {
    name: string;
    addr?: string;
    note?: string;
    muted?: boolean;
    chip?: { text: string; tone: ChipTone; dot?: boolean };
}

// Карточка одной стороны перехода «старый релей → новый релей».
function RelayHopCard({
    title, titleId, view, loading, accent,
}: {
    title: string;
    titleId: string;
    view: HopView;
    loading?: boolean;
    accent?: boolean;
}) {
    return (
        <section
            className={`rot-hop-card${accent ? ' is-accent' : ''}${view.muted ? ' is-muted' : ''}`}
            aria-labelledby={titleId}
            aria-busy={loading ? true : undefined}
        >
            <div className="rot-hop-top">
                <h3 className="rot-hop-label" id={titleId}>{title}</h3>
                {!loading && view.chip && (
                    <Chip tone={view.chip.tone} dot={view.chip.dot}>
                        {view.chip.text}
                    </Chip>
                )}
            </div>
            {loading ? (
                <div className="rot-hop-skeleton">
                    <Skeleton height={16} width="70%" />
                    <Skeleton height={14} width="90%" />
                </div>
            ) : (
                <div className="rot-hop-body">
                    <span className="rot-hop-name">{view.name}</span>
                    {view.addr && <span className="rot-hop-addr">{view.addr}</span>}
                    {view.note && <span className="rot-hop-note">{view.note}</span>}
                </div>
            )}
        </section>
    );
}

function RelayTargetsDialog({
    relays, loading, error, selected, serverId, channel, entry, entryLoading, entryError,
    currentRelayId, onReload, onCancel, onSave,
}: {
    relays: Relay[];
    loading: boolean;
    error: string;
    selected: number[];
    serverId: number | null;
    // Активный канал сервера (sen0/sen1/awg1): по нему ищем привязку релея.
    channel: string;
    entry: NetEntrypoint | null;
    entryLoading: boolean;
    entryError: string;
    // Текущий опубликованный релей канала; null — точка входа не релей (прямой адрес/DNAT/нет точки).
    currentRelayId: number | null;
    onReload: () => void;
    onCancel: () => void;
    onSave: (ids: number[]) => void;
}) {
    const titleId = useId();
    const descId = useId();
    const oldId = useId();
    const newId = useId();
    const listLabelId = useId();
    const currentHintId = useId();
    // Текущий релей всегда входит в набор чередующихся.
    const [pick, setPick] = useState<number[]>(() => normalizeRelayIds(
        currentRelayId !== null ? [...selected, currentRelayId] : selected,
    ));
    const loadedRef = useRef(false);

    // Список релеев перечитываем при каждом открытии диалога.
    useEffect(() => { onReload(); }, []);

    // Текущий релей мог появиться уже после открытия диалога (точки входа догружались) —
    // добавляем его в набор и не даём потерять.
    useEffect(() => {
        if (currentRelayId === null) return;
        setPick(prev => (
            prev.includes(currentRelayId)
                ? prev
                : normalizeRelayIds([...prev, currentRelayId])
        ));
    }, [currentRelayId]);

    // Удалённые релеи убираем из выбора, когда список успешно загружен. Текущий
    // релей оставляем, даже если в списке его не оказалось.
    useEffect(() => {
        if (loading) {
            loadedRef.current = true;
            return;
        }
        if (error || !loadedRef.current) return;
        setPick(prev => {
            const kept = prev.filter(id => id === currentRelayId || relays.some(r => r.id === id));
            return normalizeRelayIds(
                currentRelayId !== null && !kept.includes(currentRelayId)
                    ? [...kept, currentRelayId]
                    : kept,
            );
        });
    }, [loading, error, relays, currentRelayId]);

    const toggle = (id: number) => {
        if (id === currentRelayId) return;
        setPick(prev => (
            prev.includes(id)
                ? prev.filter(x => x !== id)
                : normalizeRelayIds([...prev, id])
        ));
    };

    const ordered = [...relays].sort((a, b) => a.id - b.id);
    const relayName = (id: number): string => relays.find(r => r.id === id)?.name || `#${id}`;
    const currentRelay = currentRelayId !== null ? relays.find(r => r.id === currentRelayId) ?? null : null;
    const sourceBind = relayChannelBind(currentRelay, serverId, channel);
    const choices = new Map<number, RelayChoice>();
    for (const r of ordered) {
        choices.set(r.id, describeRelayChoice(r, {
            currentRelayId, currentRelay, sourceBind, serverId, channel,
        }));
    }
    const isSuitable = (r: Relay): boolean => {
        const st = choices.get(r.id)?.state;
        return st === 'configured' || st === 'inherit';
    };
    const rotateAfterCurrent = (list: Relay[]): Relay[] => {
        if (currentRelayId === null) return list;
        const idx = list.findIndex(r => r.id > currentRelayId);
        return idx >= 0 ? [...list.slice(idx), ...list.slice(0, idx)] : list;
    };

    // Набор чередующихся: текущий первым, затем остальные по кругу (по id).
    const cycle = relayCycle(
        currentRelayId !== null ? [...pick, currentRelayId] : pick,
        currentRelayId,
    );
    const pickedOthers = pick.filter(id => id !== currentRelayId);
    // Следующая цель — как её выберет сервер: только подходящие релеи, по кругу
    // после текущего. Недоступные и без привязки в неё не попадают.
    let nextList: Relay[];
    if (currentRelayId !== null) {
        nextList = rotateAfterCurrent(ordered.filter(r => pickedOthers.includes(r.id) && isSuitable(r)));
    } else if (pick.length > 0) {
        nextList = ordered.filter(r => pick.includes(r.id) && isSuitable(r));
    } else {
        nextList = ordered.filter(isSuitable);
    }

    // Левая карточка: что опубликовано на активном канале сервера сейчас.
    let oldView: HopView;
    if (serverId === null) {
        oldView = { name: 'Сервер не выбран', note: 'Выберите сервер в шапке', muted: true };
    } else if (!entry) {
        oldView = {
            name: 'Нет опубликованной точки входа',
            note: entryError ? 'Не удалось проверить сервер' : undefined,
            muted: true,
        };
    } else if (entry.kind === 'relay' && entry.relay_id !== null) {
        const relay = relays.find(r => r.id === entry.relay_id);
        oldView = {
            name: relay?.name || entry.label || `#${entry.relay_id}`,
            addr: endpointAddress(entry.host, entry.port),
            chip: relay
                ? { text: relay.online ? 'online' : 'offline', tone: relay.online ? 'success' : 'neutral', dot: true }
                : undefined,
            note: relay ? undefined : 'релей не найден в списке',
        };
    } else {
        oldView = {
            name: entry.label || 'Прямой адрес',
            addr: endpointAddress(entry.host, entry.port),
            chip: { text: 'не релей', tone: 'neutral' },
            note: entry.kind === 'dnat' ? 'прямой адрес · DNAT' : 'прямой адрес',
        };
    }

    // Правая карточка: следующая цель относительно текущего релея. Текущий в неё
    // не попадает: он всегда в наборе, а переключаемся на остальных по кругу.
    let newView: HopView;
    const first = nextList[0] ?? null;
    if (first) {
        const info = choices.get(first.id);
        const rest = nextList.length - 1;
        const host = (first.public_host ?? '').trim();
        const statusNote = info?.state === 'inherit'
            ? `наследует привязку${info.fromName ? ` «${info.fromName}»` : ''} · порт ${info.bind?.listen ?? '—'}`
            : info?.state === 'configured'
                ? `своя привязка · порт ${info.bind?.listen ?? '—'}`
                : undefined;
        newView = {
            name: first.name,
            addr: host,
            chip: { text: first.online ? 'online' : 'offline', tone: first.online ? 'success' : 'neutral', dot: true },
            note: [statusNote, rest > 0 ? `и ещё ${rest}` : null].filter(Boolean).join(' · ') || undefined,
        };
    } else if (currentRelayId !== null && pickedOthers.length === 0) {
        newView = {
            name: 'Выберите ещё релей для чередования',
            note: 'Текущий релей остаётся в наборе',
            muted: true,
        };
    } else if (currentRelayId !== null) {
        newView = {
            name: 'Нет доступной цели',
            note: 'Отмеченные релеи недоступны — выберите другой',
            muted: true,
        };
    } else if (pick.length > 0) {
        newView = {
            name: 'Нет доступной цели',
            note: 'Отмеченные релеи недоступны — выберите подходящий',
            muted: true,
        };
    } else {
        newView = {
            name: 'Нет подходящего релея',
            note: 'Нужен online-релей с публичным адресом и привязкой к каналу',
            muted: true,
        };
    }

    return (
        <Dialog
            onClose={onCancel}
            labelledBy={titleId}
            describedBy={descId}
            className="rot-dialog rot-relay-dialog"
        >
            <h2 className="ui-dialog-title" id={titleId}>Релей: на что менять</h2>
            <p className="ui-dialog-text" id={descId}>
                Подходят online-релеи с публичным адресом. Если у релея нет своей привязки
                к этому каналу, она переедет с текущего (порт сохранится, если свободен).
                Другие каналы и привязки не переносятся. Старый релей остаётся резервным
                маршрутом 24 ч, затем его привязка канала удаляется.
            </p>

            <div className="rot-hop" role="group" aria-label="Смена точки входа">
                <RelayHopCard
                    title="Старый релей"
                    titleId={oldId}
                    view={oldView}
                    loading={serverId !== null && entryLoading && !entry}
                />
                <span className="rot-hop-arrow" role="img" aria-label="сменится на">
                    <svg
                        width="20"
                        height="20"
                        viewBox="0 0 24 24"
                        fill="none"
                        stroke="currentColor"
                        strokeWidth="2"
                        strokeLinecap="round"
                        strokeLinejoin="round"
                        aria-hidden="true"
                    >
                        <path d="M5 12h14" />
                        <path d="M13 6l6 6-6 6" />
                    </svg>
                </span>
                <RelayHopCard
                    title="Новый релей"
                    titleId={newId}
                    view={newView}
                    accent={nextList.length > 0}
                />
            </div>

            <div className="rot-relay-sum" aria-live="polite">
                <span className="rot-relay-sum-label">Чередуются:</span>
                {cycle.length === 0 ? (
                    <span className="rot-relay-sum-none">Любой подходящий</span>
                ) : (
                    <span className="rot-relay-sum-chain">
                        {cycle.map((id, i) => {
                            const isCurrent = id === currentRelayId;
                            const unavailable = !isCurrent && choices.get(id)?.state === 'unavailable';
                            return (
                                <Fragment key={id}>
                                    {i > 0 && (
                                        <span className="rot-relay-sum-arrow" aria-hidden="true">→</span>
                                    )}
                                    <span className={`rot-relay-sum-item${isCurrent ? ' is-current' : ''}${unavailable ? ' is-unavailable' : ''}`}>
                                        {relayName(id)}
                                        {isCurrent && <> <span className="rot-relay-sum-tag">(текущий)</span></>}
                                        {unavailable && <> <span className="rot-relay-sum-tag">(недоступен)</span></>}
                                    </span>
                                </Fragment>
                            );
                        })}
                    </span>
                )}
            </div>

            <div className="rot-relay-pick">
                <div className="rot-relay-pick-head">
                    <h3 className="rot-relay-pick-title" id={listLabelId}>Какие релеи чередуются</h3>
                    <p className="ui-dialog-hint">
                        {currentRelayId !== null
                            ? 'Текущий релей входит в чередование всегда. Отметьте остальные подходящие — ротация будет переключать их по кругу; недоступные не выбираются.'
                            : 'Отметьте подходящие релеи; пусто — ротация сама выберет подходящий online-релей; недоступные не выбираются.'}
                    </p>
                </div>

                {currentRelayId !== null && (
                    <span className="rot-sr" id={currentHintId}>
                        Текущий релей входит в чередование всегда — снять его нельзя.
                    </span>
                )}

                {error && <ErrorLine>Не удалось загрузить релеи: {error}</ErrorLine>}

                {loading && ordered.length === 0 ? (
                    <div className="rot-relay-loading" aria-hidden="true">
                        <Skeleton height={56} />
                        <Skeleton height={56} />
                    </div>
                ) : ordered.length === 0 ? (
                    <p className="rot-hint">
                        {error ? 'Список релеев недоступен.' : 'Релеев пока нет.'}
                    </p>
                ) : (
                    <ul className="rot-relay-list" aria-labelledby={listLabelId}>
                        {ordered.map(r => {
                            const isCurrent = r.id === currentRelayId;
                            const checked = isCurrent || pick.includes(r.id);
                            const host = (r.public_host ?? '').trim();
                            const info = choices.get(r.id);
                            const unavailable = info?.state === 'unavailable';
                            // Недоступный релей нельзя добавить, но уже отмеченный можно снять.
                            const locked = isCurrent || (unavailable && !pick.includes(r.id));
                            return (
                                <li key={r.id}>
                                    <label
                                        className={`rot-relay-item${r.online ? '' : ' is-offline'}${isCurrent ? ' is-current' : ''}${unavailable ? ' is-unavailable' : ''}`}
                                    >
                                        <input
                                            type="checkbox"
                                            checked={checked}
                                            aria-disabled={locked || undefined}
                                            aria-describedby={isCurrent ? currentHintId : undefined}
                                            onChange={() => { if (!locked) toggle(r.id); }}
                                        />
                                        <span className="rot-relay-item-main">
                                            <span className="rot-relay-item-name">{r.name}</span>
                                            <span className="rot-relay-item-host">
                                                {host || 'Публичный адрес не задан'}
                                            </span>
                                            {!isCurrent && info?.detail && (
                                                <span className="rot-relay-item-detail">{info.detail}</span>
                                            )}
                                        </span>
                                        <span className="rot-relay-item-chips">
                                            {isCurrent ? (
                                                <Chip tone="neutral" className="rot-relay-current-chip">
                                                    текущий
                                                </Chip>
                                            ) : info && (
                                                <Chip tone={info.tone} className={`rot-relay-state-chip rot-relay-state-chip--${info.state}`}>
                                                    {info.label}
                                                </Chip>
                                            )}
                                            <Chip tone={r.online ? 'success' : 'neutral'} dot>
                                                {r.online ? 'online' : 'offline'}
                                            </Chip>
                                        </span>
                                    </label>
                                </li>
                            );
                        })}
                    </ul>
                )}

                {loading && ordered.length > 0 && (
                    <p className="ui-dialog-hint" role="status">Обновляем список…</p>
                )}
                {error && (
                    <div>
                        <button type="button" className="btn btn--text" onClick={onReload}>
                            <IcoRefresh /> Повторить
                        </button>
                    </div>
                )}
            </div>

            <div className="ui-dialog-actions">
                <button type="button" className="btn btn--text" onClick={onCancel}>
                    Отмена
                </button>
                <button
                    type="button"
                    className="btn btn--primary"
                    onClick={() => onSave(normalizeRelayIds(
                        currentRelayId !== null ? [...pick, currentRelayId] : pick,
                    ))}
                >
                    Сохранить
                </button>
            </div>
        </Dialog>
    );
}

// ── Экран ───────────────────────────────────────────────────────────────────

export default function RotationPage({ token, showMsg }: PageProps) {
    // 0.6.0: временно действует только серверная политика. Область фиксирована:
    // канальный и глобальный уровни сохранены в API/БД, но в UI недоступны.
    const scope: Scope = 'server';
    // Сервер — глобальный выбор в шапке (ServerSwitcher). App перемонтирует вкладку
    // с key=tab:serverId, поэтому локального выбора внутри страницы нет.
    const serverId = getServerId();
    const [servers, setServers] = useState<NetServer[]>([]);
    const [relays, setRelays] = useState<Relay[]>([]);
    const [relaysLoading, setRelaysLoading] = useState(false);
    const [relaysError, setRelaysError] = useState('');
    const [relayDialog, setRelayDialog] = useState(false);
    // Точки входа сервера — из них берём опубликованную на активном канале.
    const [entrypoints, setEntrypoints] = useState<NetEntrypoint[]>([]);
    const [entryActiveSlot, setEntryActiveSlot] = useState('');
    const [entryLoading, setEntryLoading] = useState(serverId !== null);
    const [entryError, setEntryError] = useState('');
    const [baseLoaded, setBaseLoaded] = useState(false);
    const [baseLoading, setBaseLoading] = useState(true);
    const [baseError, setBaseError] = useState('');

    const [data, setData] = useState<{ key: string; body: RotationData } | null>(null);
    const [rotLoading, setRotLoading] = useState(false);
    const [rotError, setRotError] = useState('');
    const [reloadSeq, setReloadSeq] = useState(0);

    const [form, setForm] = useState<FormState>(() => formFromPolicy(null, DEFAULT_SUPPORT));
    const [baseline, setBaseline] = useState(() => formSignature(formFromPolicy(null, DEFAULT_SUPPORT)));
    const [errors, setErrors] = useState<FormErrors>({});
    const [saveError, setSaveError] = useState('');
    const [saving, setSaving] = useState(false);
    // Глобальный выключатель функции ротации (GET/PUT /ui/rotation/enabled) —
    // отдельно от enabled политики: форма политики остаётся доступной.
    const [rotationOn, setRotationOn] = useState(true);
    const [featureSaving, setFeatureSaving] = useState(false);
    const [featureError, setFeatureError] = useState('');

    const [acting, setActing] = useState<number | null>(null);
    const [confirm, setConfirm] = useState<{ run: Run; action: RunAction } | null>(null);
    const [, setClock] = useState(0);

    // Запуск: dry-run → подтверждение → прогресс.
    const [preview, setPreview] = useState<StartPreview | null>(null);
    const [startChecking, setStartChecking] = useState(false);
    const [starting, setStarting] = useState(false);
    const [startError, setStartError] = useState('');
    const [startBlocked, setStartBlocked] = useState<PlanBlock[]>([]);
    const [runFocus, setRunFocus] = useState<number | null>(null);
    const [runDetail, setRunDetail] = useState<RunDetail | null>(null);
    const [runError, setRunError] = useState('');
    const [runAt, setRunAt] = useState(0);
    const [runLoading, setRunLoading] = useState(false);
    const [detailSeq, setDetailSeq] = useState(0);

    const pendingInit = useRef(true);
    const dirty = formSignature(form) !== baseline;

    // «Через 1 д 4 ч» не должно застывать, пока экран открыт.
    useEffect(() => {
        const t = setInterval(() => setClock(v => v + 1), 30_000);
        return () => clearInterval(t);
    }, []);

    const loadBase = async () => {
        setBaseLoading(true);
        setBaseError('');
        try {
            const net = await apiFetch('GET', '/ui/networks', token);
            const list: NetServer[] = Array.isArray(net?.servers) ? net.servers : [];
            setServers(list);
            setBaseLoaded(true);
        } catch (e) {
            setBaseError(apiError(e));
        } finally {
            setBaseLoading(false);
        }
    };

    const loadRelays = async () => {
        setRelaysLoading(true);
        setRelaysError('');
        try {
            const raw = await apiFetch('GET', '/ui/relays', token);
            const list = Array.isArray(raw?.relays) ? raw.relays : [];
            setRelays(list.map(normalizeRelay).filter((r: Relay | null): r is Relay => r !== null));
        } catch (e) {
            setRelaysError(apiError(e));
        } finally {
            setRelaysLoading(false);
        }
    };

    const loadEntrypoints = async () => {
        if (serverId === null) {
            setEntrypoints([]);
            setEntryActiveSlot('');
            setEntryError('');
            setEntryLoading(false);
            return;
        }
        setEntryLoading(true);
        setEntryError('');
        try {
            const raw = await apiFetch('GET', `/ui/networks/${serverId}`, token);
            const list: NetEntrypoint[] = Array.isArray(raw?.entrypoints)
                ? raw.entrypoints
                    .map(normalizeEntrypoint)
                    .filter((e: NetEntrypoint | null): e is NetEntrypoint => e !== null)
                : [];
            setEntrypoints(list);
            setEntryActiveSlot(typeof raw?.active_slot === 'string' ? raw.active_slot : '');
        } catch (e) {
            setEntrypoints([]);
            setEntryError(apiError(e));
        } finally {
            setEntryLoading(false);
        }
    };

    useEffect(() => {
        if (token) void loadBase();
    }, [token]);

    useEffect(() => {
        if (token) void loadRelays();
    }, [token]);

    useEffect(() => {
        if (token) void loadEntrypoints();
    }, [token, serverId]);

    // Сервер выбран в шапке; App перемонтирует вкладку при его смене, поэтому здесь
    // достаточно ключа по серверу для перезагрузки политики и истории.
    const rotationKey = `server:${serverId === null ? 'none' : serverId}`;

    useEffect(() => {
        if (!token) return;
        if (serverId === null) return;
        const query = `?server=${serverId}`;
        let alive = true;
        setRotLoading(true);
        setRotError('');
        apiFetch('GET', `/ui/rotation${query}`, token)
            .then(raw => {
                if (!alive) return;
                setData({ key: rotationKey, body: normalizeRotation(raw) });
                setRotLoading(false);
            })
            .catch(e => {
                if (!alive) return;
                setRotError(apiError(e));
                setRotLoading(false);
            });
        return () => { alive = false; };
    }, [token, rotationKey, reloadSeq]);

    // Смена области — другой контекст: старые причины и прогресс к ней не относятся.
    useEffect(() => {
        setPreview(null);
        setStartError('');
        setStartBlocked([]);
        setRunFocus(null);
        setRunDetail(null);
        setRunError('');
        setRunAt(0);
    }, [rotationKey]);

    const body = data && data.key === rotationKey ? data.body : null;

    // Сервер — источник истины для глобального выключателя: после каждой загрузки
    // берём enabled из ответа (старый сервер без поля считается включённым).
    useEffect(() => {
        if (!body) return;
        setRotationOn(body.enabled);
        setFeatureError('');
    }, [body]);

    const policies = body?.policies;
    const resolved = body?.resolved ?? null;
    const runs = body?.runs ?? [];
    const matched = policies ? policies[scope] ?? null : null;
    // Доступность компонентов — из API (supported_components); I1 есть всегда.
    const support = useMemo(
        () => supportFromComponents(body?.supported_components ?? [], body?.channel ?? ''),
        [body],
    );
    const savedUnsupported = policyUnsupported(matched, support);
    const lightNotice = savedUnsupported.length > 0;
    const savedRelay = policyHasRelay(matched) || policyHasRelay(resolved);
    const selectedServer = servers.find(s => s.server_id === serverId) ?? null;
    const activeSlot = selectedServer?.active_slot ?? '';
    const entrySlot = activeSlot || entryActiveSlot;
    const publishedEntry = entrypoints.find(e => e.slot === entrySlot && e.state === 'published') ?? null;
    // Текущий опубликованный релей канала: он всегда входит в набор чередующихся.
    // Нет published-точки или она прямая/DNAT — текущего релея нет.
    const currentRelayId = publishedEntry?.kind === 'relay' && publishedEntry.relay_id != null
        ? publishedEntry.relay_id
        : null;

    // Заполнение формы сохранённой политикой — один раз на контекст (не затирает правки
    // при фоновом обновлении после действий с запусками).
    useEffect(() => {
        if (!pendingInit.current || rotLoading || rotError) return;
        if (!body) return;
        const raw = formFromPolicy(matched, support);
        const next = channelForm(raw, support);
        setForm(next);
        setBaseline(formSignature(next));
        setErrors({});
        setSaveError('');
        pendingInit.current = false;
    }, [body, rotLoading, rotError, matched, rotationKey, support]);

    // Если возможности канала изменились после загрузки, не оставляем в форме
    // недоступные компоненты.
    useEffect(() => {
        setForm(f => {
            const next = channelForm(f, support);
            return formSignature(next) === formSignature(f) ? f : next;
        });
    }, [support]);

    // Ошибки полей снимаются, как только оператор снова меняет форму.
    useEffect(() => {
        setErrors(prev => (Object.keys(prev).length ? {} : prev));
        setSaveError(prev => (prev ? '' : prev));
    }, [form]);

    const reload = () => setReloadSeq(n => n + 1);

    const openHistory = () => {
        const el = document.querySelector('.rot-history');
        if (!el) return;
        const reduce = window.matchMedia('(prefers-reduced-motion: reduce)').matches;
        el.scrollIntoView({ behavior: reduce ? 'auto' : 'smooth', block: 'start' });
    };

    const resetToSaved = () => {
        const raw = formFromPolicy(matched, support);
        const next = channelForm(raw, support);
        setForm(next);
        setBaseline(formSignature(next));
        setErrors({});
        setSaveError('');
    };

    // Глобальное выключение функции: переключатель меняем сразу, при ошибке —
    // возвращаем назад и показываем причину сообщением. Сохранение политики не трогаем.
    const toggleFeature = async (on: boolean) => {
        if (featureSaving || !body) return;
        const prev = rotationOn;
        setRotationOn(on);
        setFeatureSaving(true);
        setFeatureError('');
        if (!on) {
            setPreview(null);
            setStartError('');
            setStartBlocked([]);
        }
        try {
            const raw = await apiFetch('PUT', '/ui/rotation/enabled', token, { enabled: on });
            const next = raw && typeof raw.enabled === 'boolean' ? raw.enabled : on;
            setRotationOn(next);
            setData(d => (d && d.key === rotationKey
                ? { ...d, body: { ...d.body, enabled: next } }
                : d));
            showMsg(next ? 'Функция ротации включена' : 'Функция ротации выключена');
        } catch (e) {
            setRotationOn(prev);
            const msg = apiError(e);
            setFeatureError(msg);
            showMsg(msg);
        } finally {
            setFeatureSaving(false);
        }
    };

    const save = async () => {
        const source = channelForm(form, support);
        const components = componentsForPayload(source, support);
        const i1Only = components.length === 1 && components[0] === 'i1';
        const checked = i1Only ? { ...source, cohort: '1' } : source;
        const found = validateForm(checked, { scope, serverId, channel: '' }, support);
        setErrors(found);
        if (Object.keys(found).length) return;

        setSaving(true);
        setSaveError('');
        const payload = {
            scope: 'server' as const,
            server_id: serverId ?? 0,
            channel: '',
            enabled: source.enabled,
            preset: source.preset,
            components,
            relay_ids: support.relay && (form.components.includes('relay') || components.includes('relay'))
                ? normalizeRelayIds(source.relayIds)
                : [],
            interval_min_hours: Number(source.min),
            interval_max_hours: Number(source.max),
            days: DAY_IDS.filter(d => source.days.includes(d)),
            hours: [...source.hours].sort((a, b) => a - b),
            cohort_total: i1Only ? 1 : Number(source.cohort),
        };
        try {
            const saved = await apiFetch('PUT', '/ui/rotation/policy', token, payload) as Policy;
            const raw = formFromPolicy(saved, support);
            const next = channelForm(raw, support);
            setForm(next);
            setBaseline(formSignature(next));
            setSaveError('');
            pendingInit.current = false;
            showMsg('Политика сохранена');
            reload();
        } catch (e) {
            setSaveError(apiError(e));
        } finally {
            setSaving(false);
        }
    };

    const act = async (run: Run, action: RunAction) => {
        setActing(run.id);
        try {
            await apiFetch('POST', `/ui/rotation/runs/${run.id}/${action}`, token);
            showMsg(ACTION_DONE[action]);
            reload();
        } catch (e) {
            const status = axios.isAxiosError(e) ? e.response?.status : undefined;
            if (status === 409) {
                showMsg('Состояние запуска уже изменилось — обновляем');
                reload();
            } else {
                showMsg(apiError(e));
            }
        } finally {
            setActing(null);
        }
    };

    const askAction = (run: Run, action: RunAction) => {
        if (action === 'skip' || action === 'abort') setConfirm({ run, action });
        else void act(run, action);
    };

    // ── Запуск ──────────────────────────────────────────────────────────────
    const activeRunId = body?.active_run?.id ?? null;

    const startPreview = async () => {
        if (!rotationOn) {
            setStartError('Ротация полностью отключена');
            setStartBlocked([]);
            return;
        }
        if (serverId === null) {
            setStartError('Сначала выберите сервер');
            setStartBlocked([]);
            return;
        }
        setStartChecking(true);
        setStartError('');
        setStartBlocked([]);
        try {
            const raw = await apiFetch('POST', '/ui/rotation/start', token, {
                server_id: serverId,
                dry_run: true,
            });
            const next = normalizePreview(raw);
            if (!next.would_start) {
                setStartBlocked(next.blocked);
                if (next.blocked.length === 0) setStartError('Сервер сейчас не начнёт запуск.');
                return;
            }
            setPreview(next);
        } catch (e) {
            const info = conflictInfo(e);
            setStartError(info.message);
            if (info.runId !== null) setRunFocus(info.runId);
        } finally {
            setStartChecking(false);
        }
    };

    const startRun = async () => {
        if (serverId === null) return;
        if (!rotationOn) {
            setPreview(null);
            setStartError('Ротация полностью отключена');
            return;
        }
        setStarting(true);
        setStartError('');
        try {
            const raw = await apiFetch('POST', '/ui/rotation/start', token, {
                server_id: serverId,
                dry_run: false,
            });
            const run = raw?.run && typeof raw.run === 'object' ? raw.run as Run : null;
            setPreview(null);
            if (run && typeof run.id === 'number') {
                setRunDetail({ run, devices: [], progress: null });
                setRunAt(Math.floor(Date.now() / 1000));
                setRunFocus(run.id);
                showMsg(`Ротация запущена: #${run.id}`);
            } else {
                showMsg('Ротация запущена');
            }
            reload();
        } catch (e) {
            const info = conflictInfo(e);
            setStartError(info.message);
            if (info.runId !== null) {
                setPreview(null);
                setRunFocus(info.runId);
            }
            showMsg(info.message);
            reload();
        } finally {
            setStarting(false);
        }
    };

    // Прогресс: опрос каждые 3 с до терминального состояния; ошибка сети не обрывает опрос.
    // Опрашиваем активный запуск сервера (правая колонка) и запуск, открытый в диалоге.
    const pollRunId = activeRunId ?? runFocus;
    useEffect(() => {
        if (!token || pollRunId === null) return;
        let alive = true;
        let timer = 0;
        setRunLoading(true);
        const tick = async () => {
            try {
                const raw = await apiFetch('GET', `/ui/rotation/runs/${pollRunId}`, token);
                if (!alive) return;
                const next = normalizeRunDetail(raw);
                setRunDetail(next);
                setRunError('');
                setRunAt(Math.floor(Date.now() / 1000));
                setRunLoading(false);
                if (next.run && !TERMINAL_RUN.has(next.run.state)) {
                    timer = window.setTimeout(() => void tick(), RUN_POLL_MS);
                }
            } catch (e) {
                if (!alive) return;
                setRunError(apiError(e));
                setRunLoading(false);
                timer = window.setTimeout(() => void tick(), RUN_POLL_MS * 2);
            }
        };
        void tick();
        return () => { alive = false; window.clearTimeout(timer); };
    }, [token, pollRunId, detailSeq]);

    // Завершённый запуск меняет active_run и историю — перечитываем один раз.
    const runTerminal = runDetail?.run ? TERMINAL_RUN.has(runDetail.run.state) : false;
    useEffect(() => {
        if (!runTerminal) return;
        setReloadSeq(n => n + 1);
    }, [runTerminal, runFocus]);

    const closeRun = () => {
        setRunFocus(null);
        setRunError('');
        if (activeRunId === null) {
            setRunDetail(null);
            setRunAt(0);
        }
    };

    const focusRun = runDetail?.run ?? body?.runs.find(r => r.id === runFocus)
        ?? (body?.active_run?.id === runFocus ? body.active_run : null);

    // ── Статус политики ─────────────────────────────────────────────────────
    // resolved и next_at приходят только по серверной политике.
    const nextAt = resolved ? resolved.next_at ?? body?.next_at ?? null : null;
    const runPolicy = policies?.server && policies.server.id === body?.active_run?.policy_id
        ? policies.server
        : null;
    const waveTotal = runPolicy?.cohort_total ?? resolved?.cohort_total ?? matched?.cohort_total ?? null;
    const cardHint = selectedServer?.name ?? 'Сервер';

    const startChannel = activeSlot || body?.channel || '';
    const mismatchedChannel = '';

    // Канал и общая политика временно отключены на уровне API — говорим об этом
    // строкой, а не тремя сегментами с двумя неактивными.
    const scopeNote = selectedServer
        ? `Действует на всех каналах сервера ${selectedServer.name}.`
        : 'Действует на всех каналах выбранного сервера.';

    const initialLoading = !body && !rotError;
    const displayedRuns = runs.slice(0, 5);

    // Общая оболочка страницы: ошибка базового списка важнее содержимого.
    if (baseError && !baseLoaded) {
        return (
            <div className="rot-page">
                <div className="rot-main"><LoadError text={baseError} onRetry={() => void loadBase()} /></div>
            </div>
        );
    }
    if (baseLoading && !baseLoaded) {
        return (
            <div className="rot-page">
                <div className="rot-main"><RotationSkeleton /></div>
            </div>
        );
    }
    // Панель без локального VPN и без нод: вкладка теперь видна всегда, но запускать
    // ротацию не на чем — честное пустое состояние вместо вечного скелетона.
    if (serverId === null) {
        return (
            <div className="rot-page">
                <div className="rot-main">
                    <EmptyState
                        title="Серверов пока нет"
                        text="Добавьте ноду — ротация появится для каждого сервера в шапке."
                    />
                </div>
            </div>
        );
    }

    return (
        <div className="rot-page">
            <div className="rot-main">
                <section className="rot-top" aria-label="Политика сервера">
                    <div className="rot-top-head">
                        <span className="rot-top-title">Политика сервера</span>
                        <div className="rot-top-tools">
                            <button
                                type="button"
                                className={`btn-icon rot-refresh${rotLoading ? ' is-busy' : ''}`}
                                onClick={reload}
                                disabled={rotLoading || !rotationOn}
                                aria-label={rotLoading ? 'Обновляем данные ротации' : 'Обновить данные ротации'}
                                title={rotationOn ? 'Обновить' : 'Ротация полностью отключена'}
                            >
                                <IcoRefresh />
                            </button>
                        </div>
                    </div>

                    <div className="rot-top-body">
                        <div className="rot-top-scope">
                            <p className="rot-top-note" aria-live="polite">{scopeNote}</p>
                        </div>
                    </div>
                </section>

                {rotError ? (
                    <LoadError text={rotError} onRetry={reload} />
                ) : initialLoading ? (
                    <RotationSkeleton />
                ) : (
                    <PolicyCard
                        scope={scope}
                        hint={cardHint}
                        form={form}
                        setForm={setForm}
                        errors={errors}
                        saveError={saveError}
                        dirty={dirty}
                        saving={saving}
                        loading={rotLoading}
                        startBlocked={startBlocked}
                        startError={startError}
                        startChecking={startChecking}
                        activeRunId={activeRunId}
                        support={support}
                        savedRelay={savedRelay}
                        savedUnsupported={savedUnsupported}
                        lightNotice={lightNotice}
                        relays={relays}
                        rotationOn={rotationOn}
                        onSave={() => void save()}
                        onReset={resetToSaved}
                        onStart={() => void startPreview()}
                        onOpenRun={setRunFocus}
                        onOpenRelayTargets={() => setRelayDialog(true)}
                    />
                )}

                {!rotError && !initialLoading && (
                    <Card
                        className="rot-history"
                        title="История"
                        hint={displayedRuns.length > 0
                            ? (runs.length > 5 ? 'пять последних' : runsWord(displayedRuns.length))
                            : undefined}
                    >
                        {displayedRuns.length > 0 ? (
                            <HistoryList runs={displayedRuns} busyId={acting} onAsk={askAction} />
                        ) : (
                            <HistoryEmpty>
                                Запусков ещё не было. Первый появится здесь после «Запустить сейчас».
                            </HistoryEmpty>
                        )}
                    </Card>
                )}
            </div>

            <aside className="rot-side" aria-label="Текущее состояние">
                <StatusPanel
                    scope={scope}
                    body={rotError ? null : body}
                    loading={initialLoading}
                    error={rotError}
                    resolved={resolved}
                    matched={matched}
                    nextAt={nextAt}
                    waveTotal={waveTotal}
                    activeId={activeRunId}
                    detail={runDetail}
                    onOpenRun={setRunFocus}
                    rotationOn={rotationOn}
                    featureSaving={featureSaving}
                    featureError={featureError}
                    onToggleFeature={on => void toggleFeature(on)}
                    busy={activeRunId !== null && acting === activeRunId}
                    refreshing={rotLoading}
                    onAction={askAction}
                    onRefresh={reload}
                    onOpenHistory={openHistory}
                />
            </aside>

            {confirm && (
                <ConfirmRunDialog
                    run={confirm.run}
                    action={confirm.action}
                    onCancel={() => setConfirm(null)}
                    onConfirm={() => {
                        const { run, action } = confirm;
                        setConfirm(null);
                        void act(run, action);
                    }}
                />
            )}

            {relayDialog && (
                <RelayTargetsDialog
                    relays={relays}
                    loading={relaysLoading}
                    error={relaysError}
                    selected={form.relayIds}
                    serverId={serverId}
                    channel={entrySlot}
                    entry={publishedEntry}
                    entryLoading={entryLoading}
                    entryError={entryError}
                    currentRelayId={currentRelayId}
                    onReload={() => { void loadRelays(); void loadEntrypoints(); }}
                    onCancel={() => setRelayDialog(false)}
                    onSave={ids => {
                        setForm(f => ({ ...f, relayIds: ids }));
                        setRelayDialog(false);
                    }}
                />
            )}

            {preview && !runFocus && (
                <StartDialog
                    server={selectedServer}
                    channel={startChannel}
                    mismatchedChannel={mismatchedChannel}
                    preview={preview}
                    starting={starting}
                    error={startError}
                    onCancel={() => { setPreview(null); setStartError(''); }}
                    onConfirm={() => void startRun()}
                />
            )}

            {runFocus !== null && (
                <RunDialog
                    detail={runDetail && runDetail.run?.id === runFocus ? runDetail : null}
                    fallback={focusRun}
                    loading={runLoading}
                    error={runError}
                    at={runAt}
                    onClose={closeRun}
                />
            )}
        </div>
    );
}
