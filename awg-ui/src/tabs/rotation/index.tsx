// Copyright (c) 2026 Ivan Vasilev
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.
import { Fragment, useCallback, useEffect, useId, useRef, useState, type Dispatch, type SetStateAction } from 'react';
import axios from 'axios';
import { apiFetch, getServerId, limitDate, type PageProps } from '../../lib/shared';
import { IcoHistory, IcoPulse, IcoRefresh } from '../../components/icons';
import {
    Card, Chip, Dialog, EmptyState, KeyValue, Segmented, Sheet, Skeleton, StatusDot,
    type ChipTone, type SegmentedOption,
} from '../../components/ui';
import './rotation.css';

// Вкладка «Ротация»: политика ротации sen-сети и история запусков.
// API: GET /ui/rotation?server&channel → { resolved, policies, next_at, runs };
//      PUT /ui/rotation/policy; POST /ui/rotation/runs/:id/{pause,resume,skip,abort}.
// policies в ответе — объект по уровням (global/server/channel), а не список:
// каждый ключ — политика этого уровня для запрошенного сервера/канала или null.

type Scope = 'global' | 'server' | 'channel';
type Preset = 'safe' | 'full' | 'custom';
type ComponentId =
    | 'i1' | 'endpoint' | 'psk' | 'device_key'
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

interface RotationData {
    server_id: number | null;
    channel: string;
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

// Терминальные состояния запуска в хранилище: skipped/aborted/done/failed.
// Результат (ok/partial/failed) — отдельное поле Run.result.
const TERMINAL_RUN = new Set(['skipped', 'aborted', 'done', 'failed']);
const RUN_POLL_MS = 3000;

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

// ── Справочники формы ───────────────────────────────────────────────────────

const COMPONENTS: { id: ComponentId; label: string; short: string; hint: string; structural: boolean }[] = [
    { id: 'i1',         label: 'I1',                short: 'I1',          hint: 'Заголовок I1 — меняется на месте',                structural: false },
    { id: 'endpoint',   label: 'Точка входа',       short: 'Вход',        hint: 'Адрес и порт входа клиента',                      structural: false },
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
const SAFE_COMPONENTS: ComponentId[] = ['i1', 'endpoint'];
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
    safe: 'I1 и точка входа: меняются на месте, идентичность сервера не трогают.',
    full: 'Все восемь компонентов, включая ключ сервера, порт и подсеть.',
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
// Действия только для состояний из контракта; терминальные — без кнопок.
const actionsFor = (state: string): RunAction[] =>
    state === 'running' ? ['pause', 'abort']
        : state === 'paused' ? ['resume', 'abort']
        : state === 'queued' ? ['skip', 'abort']
        : [];

const NBSP = '\u00A0';

// ── Форма ───────────────────────────────────────────────────────────────────

interface FormState {
    enabled: boolean;
    preset: Preset;
    components: ComponentId[];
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
    min: '60',
    max: '120',
    days: [],
    hours: [],
    cohort: '3',
};

const presetComponents = (preset: Preset): ComponentId[] =>
    preset === 'full' ? [...COMPONENT_IDS] : preset === 'safe' ? [...SAFE_COMPONENTS] : [];

const formFromPolicy = (p: Policy | null | undefined): FormState => {
    if (!p) return { ...DEFAULT_FORM, components: [...DEFAULT_FORM.components], days: [], hours: [] };
    const preset: Preset = p.preset === 'full' || p.preset === 'custom' ? p.preset : 'safe';
    const components = preset === 'custom'
        ? [...(p.components ?? [])]
        : presetComponents(preset);
    return {
        enabled: p.enabled !== false,
        preset,
        components,
        min: String(p.interval_min_hours || 60),
        max: String(p.interval_max_hours || 120),
        days: (p.days ?? []).filter(d => DAY_IDS.includes(d)),
        hours: [...new Set((p.hours ?? []).filter(h => Number.isInteger(h) && h >= 0 && h <= 23))]
            .sort((a, b) => a - b),
        cohort: String(p.cohort_total || 3),
    };
};

// Подпись формы для сравнения с сохранённой: порядок галочек не должен делать форму «грязной».
const formSignature = (f: FormState): string => JSON.stringify({
    enabled: f.enabled,
    preset: f.preset,
    components: COMPONENT_IDS.filter(id => f.components.includes(id)),
    min: f.min,
    max: f.max,
    days: DAY_IDS.filter(d => f.days.includes(d)),
    hours: [...f.hours].sort((a, b) => a - b),
    cohort: f.cohort,
});

function componentsForPayload(f: FormState): ComponentId[] {
    if (f.preset === 'custom') return COMPONENT_IDS.filter(id => f.components.includes(id));
    return presetComponents(f.preset);
}

interface FormContext {
    scope: Scope;
    serverId: number | null;
    channel: string;
}

function validateForm(f: FormState, ctx: FormContext): FormErrors {
    const errors: FormErrors = {};
    const min = Number(f.min);
    const max = Number(f.max);
    const cohort = Number(f.cohort);

    if (!f.min.trim() || !Number.isFinite(min)) errors.min = 'Укажите минимум';
    else if (min < 60 || min > 120) errors.min = 'От 60 до 120';

    if (!f.max.trim() || !Number.isFinite(max)) errors.max = 'Укажите максимум';
    else if (max < 60 || max > 120) errors.max = 'От 60 до 120';
    else if (Number.isFinite(min) && min > max) errors.max = 'Максимум меньше минимума';

    if (!f.cohort.trim() || !Number.isFinite(cohort)) errors.cohort = 'Укажите размер';
    else if (!Number.isInteger(cohort) || cohort < 1 || cohort > 10) errors.cohort = 'Целое от 1 до 10';

    if (f.preset === 'custom' && componentsForPayload(f).length === 0) {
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

function runTime(r: Run): string {
    if (!r.started_at) return r.state === 'queued' ? 'Ещё не начинался' : 'Время начала неизвестно';
    const dur = runDuration(r);
    return `Начало ${limitDate(r.started_at)}`
        + (r.finished_at ? ` · конец ${limitDate(r.finished_at)}${dur ? ` · ${dur}` : ''}` : '');
}

function plural(n: number, one: string, few: string, many: string): string {
    const m10 = n % 10, m100 = n % 100;
    return m10 === 1 && m100 !== 11 ? one
        : m10 >= 2 && m10 <= 4 && (m100 < 12 || m100 > 14) ? few : many;
}
const runsWord = (n: number) => `${n}${NBSP}${plural(n, 'запуск', 'запуска', 'запусков')}`;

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
    if (p.scope === 'global') return 'глобально';
    if (p.scope === 'server') return `сервер ${serverName(servers, p.server_id)}`;
    return `канал ${p.channel || '—'}`;
}

function sourceTitle(p: Policy, servers: NetServer[]): string {
    if (p.scope === 'channel') return `Канал ${p.channel} · сервер ${serverName(servers, p.server_id)}`;
    if (p.scope === 'server') return `Сервер ${serverName(servers, p.server_id)}`;
    return 'Общая политика панели';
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

function componentLabel(id: string, short = false): string {
    const meta = COMPONENT_BY_ID[id as ComponentId];
    if (!meta) return id || '—';
    return short ? meta.short : meta.label;
}

function componentLabelList(ids: string[]): string {
    return ids.length > 0 ? ids.map(id => componentLabel(id)).join(', ') : 'нет';
}

function runTimeShort(ts: number | null | undefined): string {
    if (!ts || !Number.isFinite(ts)) return '';
    const d = new Date(ts * 1000);
    if (Number.isNaN(d.getTime())) return '';
    return `${pad2(d.getHours())}:${pad2(d.getMinutes())}:${pad2(d.getSeconds())}`;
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

// ── Небольшие примитивы вкладки ─────────────────────────────────────────────

function Switch({ on, disabled, label, onChange }: {
    on: boolean;
    disabled?: boolean;
    label: string;
    onChange: (on: boolean) => void;
}) {
    return (
        <button
            type="button"
            role="switch"
            aria-checked={on}
            aria-label={label}
            className="rot-switch"
            disabled={disabled}
            onClick={() => onChange(!on)}
        >
            <span className="rot-switch-track" aria-hidden="true">
                <span className="rot-switch-thumb" />
            </span>
        </button>
    );
}

function LoadError({ text, onRetry }: { text: string; onRetry: () => void }) {
    return (
        <Card>
            <EmptyState
                icon={<IcoRefresh />}
                title="Не удалось загрузить"
                text={text}
                actions={
                    <button type="button" className="btn btn--tonal" onClick={onRetry}>
                        <IcoRefresh /> Повторить
                    </button>
                }
            />
        </Card>
    );
}

function SkeletonCard({ rows = 4 }: { rows?: number }) {
    return (
        <Card>
            <div className="rot-skel-body" aria-hidden="true">
                <Skeleton height={20} width="38%" />
                {Array.from({ length: rows }, (_, i) => (
                    <Skeleton key={i} height={i % 3 === 0 ? 44 : 16} width={i % 3 === 0 ? '100%' : `${72 - i * 9}%`} />
                ))}
            </div>
        </Card>
    );
}

function RotationSkeleton() {
    return (
        <div className="rot-skel" role="status" aria-live="polite">
            <span className="rot-sr">Загрузка политик ротации…</span>
            <SkeletonCard rows={3} />
            <SkeletonCard rows={4} />
        </div>
    );
}

// ── Область политики ────────────────────────────────────────────────────────

function ContextCard({
    scope, onScope, servers, serverId, onServer, channel, onChannel,
    multiNetwork, loading, onRefresh,
}: {
    scope: Scope;
    onScope: (s: Scope) => void;
    servers: NetServer[];
    serverId: number | null;
    onServer: (id: number | null) => void;
    channel: string;
    onChannel: (name: string) => void;
    multiNetwork: boolean;
    loading: boolean;
    onRefresh: () => void;
}) {
    const hasServers = servers.length > 0;
    const options: SegmentedOption<Scope>[] = [
        { value: 'global', label: 'Глобально' },
        { value: 'server', label: 'Сервер', disabled: !hasServers },
        {
            value: 'channel',
            label: (
                <span title={!multiNetwork ? 'Несколько сетей выключены в этой установке' : undefined}>
                    Канал
                </span>
            ),
            disabled: !hasServers || !multiNetwork,
        },
    ];

    const selected = servers.find(s => s.server_id === serverId) ?? null;
    const slots = selected?.slots ?? [];
    const slot = slots.find(s => s.name === channel) ?? null;
    const channelMeta = slot
        ? [slot.kind, slot.listen_port ? `порт ${slot.listen_port}` : '', slot.subnet]
            .filter(Boolean).join(' · ')
        : '';

    return (
        <Card
            className="rot-context"
            title="Область политики"
            hint="Общая, на сервер или на отдельный канал — действует самая точная включённая."
            actions={
                <button
                    type="button"
                    className="btn btn--tonal rot-refresh"
                    onClick={onRefresh}
                    disabled={loading}
                    aria-label={loading ? 'Обновляем данные ротации' : 'Обновить данные ротации'}
                >
                    <IcoRefresh /> <span className="rot-refresh-label">{loading ? 'Обновляем…' : 'Обновить'}</span>
                </button>
            }
        >
            <Segmented
                value={scope}
                options={options}
                onChange={onScope}
                ariaLabel="Область политики"
                className="rot-scope"
            />

            {scope !== 'global' && hasServers && (
                <div className="rot-context-grid">
                    <label className="rot-field">
                        <span className="rot-label">Сервер</span>
                        <select
                            className="field"
                            value={serverId ?? ''}
                            onChange={e => onServer(e.target.value === '' ? null : Number(e.target.value))}
                        >
                            {servers.map(s => (
                                <option key={s.server_id} value={s.server_id}>
                                    {s.name}{s.online ? '' : ' · нет связи'}
                                </option>
                            ))}
                        </select>
                    </label>

                    {scope === 'channel' && (
                        <label className="rot-field">
                            <span className="rot-label">Канал</span>
                            <select
                                className="field"
                                value={channel}
                                disabled={slots.length === 0}
                                onChange={e => onChannel(e.target.value)}
                            >
                                {slots.length === 0 && <option value="">У сервера нет каналов</option>}
                                {slots.map(s => (
                                    <option key={s.name} value={s.name}>
                                        {s.name}{s.name === selected?.active_slot ? ' · основной' : ''}
                                    </option>
                                ))}
                            </select>
                        </label>
                    )}
                </div>
            )}

            {scope !== 'global' && selected && (
                <>
                    <div className="rot-context-status">
                        <StatusDot
                            status={selected.online ? 'online' : 'offline'}
                            label={selected.online ? 'на связи' : 'нет связи'}
                        />
                        {scope === 'channel' && slot && (
                            <span className="rot-context-meta">
                                {slot.name}{channelMeta ? ` · ${channelMeta}` : ''}
                            </span>
                        )}
                        {scope === 'channel' && slot && slot.name === selected.active_slot && (
                            <Chip tone="accent">основной канал</Chip>
                        )}
                    </div>
                    {!selected.online && (
                        <p className="rot-note">
                            Сервер не на связи: заполнить форму можно, но сохранение может
                            завершиться ошибкой сервера, пока он не ответит.
                        </p>
                    )}
                </>
            )}
        </Card>
    );
}

// ── Форма политики ──────────────────────────────────────────────────────────

function PolicyForm({
    form, setForm, errors, saveError, dirty, saving, loading, hint, cohortNote,
    onSave, onReset,
}: {
    form: FormState;
    setForm: Dispatch<SetStateAction<FormState>>;
    errors: FormErrors;
    saveError: string;
    dirty: boolean;
    saving: boolean;
    loading: boolean;
    hint: string;
    cohortNote: string;
    onSave: () => void;
    onReset: () => void;
}) {
    const toggleComponent = (id: ComponentId) => setForm(f => ({
        ...f,
        components: f.components.includes(id)
            ? f.components.filter(x => x !== id)
            : [...f.components, id],
    }));

    const choosePreset = (preset: Preset) => setForm(f => ({
        ...f,
        preset,
        components: preset === 'custom' && f.components.length === 0
            ? presetComponents(f.preset)
            : f.components,
    }));

    const toggleDay = (id: string) => setForm(f => ({
        ...f,
        days: f.days.includes(id) ? f.days.filter(d => d !== id) : [...f.days, id],
    }));

    const toggleHour = (hour: number) => setForm(f => ({
        ...f,
        hours: f.hours.includes(hour)
            ? f.hours.filter(h => h !== hour)
            : [...f.hours, hour].sort((a, b) => a - b),
    }));

    return (
        <Card
            className="rot-form-card"
            title="Политика"
            hint={hint}
            actions={dirty ? <Chip tone="accent">изменено</Chip> : undefined}
        >
            <div className="rot-form">
                <div className="rot-switch-row">
                    <span className="rot-switch-text">
                        <span className="rot-row-name">Ротация включена</span>
                        <span className="rot-row-hint">Выключенная политика не запускается по расписанию</span>
                    </span>
                    <Switch
                        on={form.enabled}
                        label="Ротация включена"
                        onChange={on => setForm(f => ({ ...f, enabled: on }))}
                    />
                </div>

                <section className="rot-sec">
                    <h3 className="rot-sec-title">Что менять</h3>
                    <Segmented
                        value={form.preset}
                        options={PRESETS}
                        onChange={choosePreset}
                        ariaLabel="Набор компонентов"
                        className="rot-preset"
                    />
                    <p className="rot-sec-hint">{PRESET_HINT[form.preset]}</p>

                    {form.preset === 'custom' && (
                        <div className="rot-comps">
                            <div className="rot-comp-group" role="group" aria-label="Меняются на месте">
                                <span className="rot-group-title">На месте</span>
                                {LOCAL_COMPONENTS.map(c => (
                                    <label className="rot-check" key={c.id} title={c.hint}>
                                        <input
                                            type="checkbox"
                                            checked={form.components.includes(c.id)}
                                            onChange={() => toggleComponent(c.id)}
                                        />
                                        <span>{c.label}</span>
                                    </label>
                                ))}
                            </div>
                            <div className="rot-comp-group" role="group" aria-label="Через резервный канал">
                                <span className="rot-group-title">Через резервный канал</span>
                                {STRUCTURAL_COMPONENTS.map(c => (
                                    <label className="rot-check" key={c.id} title={c.hint}>
                                        <input
                                            type="checkbox"
                                            checked={form.components.includes(c.id)}
                                            onChange={() => toggleComponent(c.id)}
                                        />
                                        <span>{c.label}</span>
                                    </label>
                                ))}
                            </div>
                        </div>
                    )}
                    {errors.components && <p className="rot-err" role="alert">{errors.components}</p>}
                </section>

                <section className="rot-sec">
                    <h3 className="rot-sec-title">Когда запускать</h3>
                    <div className="rot-row">
                        <label className={`rot-field${errors.min ? ' rot-field--bad' : ''}`}>
                            <span className="rot-label">Интервал от, ч</span>
                            <input
                                type="number"
                                className="field"
                                inputMode="numeric"
                                min={60}
                                max={120}
                                step={1}
                                value={form.min}
                                aria-invalid={errors.min ? true : undefined}
                                onChange={e => setForm(f => ({ ...f, min: e.target.value }))}
                            />
                            {errors.min && <span className="rot-err">{errors.min}</span>}
                        </label>
                        <label className={`rot-field${errors.max ? ' rot-field--bad' : ''}`}>
                            <span className="rot-label">Интервал до, ч</span>
                            <input
                                type="number"
                                className="field"
                                inputMode="numeric"
                                min={60}
                                max={120}
                                step={1}
                                value={form.max}
                                aria-invalid={errors.max ? true : undefined}
                                onChange={e => setForm(f => ({ ...f, max: e.target.value }))}
                            />
                            {errors.max && <span className="rot-err">{errors.max}</span>}
                        </label>
                    </div>
                    <p className="rot-sec-hint">От 60 до 120 часов; минимум не больше максимума.</p>

                    <div className="rot-fieldset">
                        <div className="rot-fieldset-head">
                            <span className="rot-label">Дни недели</span>
                            {form.days.length > 0 && (
                                <button
                                    type="button"
                                    className="rot-clear"
                                    onClick={() => setForm(f => ({ ...f, days: [] }))}
                                >
                                    Любой день
                                </button>
                            )}
                        </div>
                        <div className="rot-pills rot-pills--days" role="group" aria-label="Дни недели">
                            {DAYS.map(d => (
                                <button
                                    key={d.id}
                                    type="button"
                                    className="rot-pill"
                                    aria-pressed={form.days.includes(d.id)}
                                    onClick={() => toggleDay(d.id)}
                                >
                                    {d.label}
                                </button>
                            ))}
                        </div>
                        <p className="rot-sec-hint">Ничего не выбрано — любой день.</p>
                    </div>

                    <div className="rot-fieldset">
                        <div className="rot-fieldset-head">
                            <span className="rot-label">Часы запуска</span>
                            {form.hours.length > 0 && (
                                <button
                                    type="button"
                                    className="rot-clear"
                                    onClick={() => setForm(f => ({ ...f, hours: [] }))}
                                >
                                    Любой час
                                </button>
                            )}
                        </div>
                        <div className="rot-pills rot-pills--hours" role="group" aria-label="Часы запуска">
                            {HOURS.map(h => (
                                <button
                                    key={h}
                                    type="button"
                                    className="rot-pill"
                                    aria-pressed={form.hours.includes(h)}
                                    aria-label={`Час ${pad2(h)}`}
                                    onClick={() => toggleHour(h)}
                                >
                                    {pad2(h)}
                                </button>
                            ))}
                        </div>
                        <p className="rot-sec-hint">Ничего не выбрано — любой час.</p>
                    </div>
                </section>

                <section className="rot-sec">
                    <h3 className="rot-sec-title">Когорты</h3>
                    <div className="rot-cohort-row">
                        <label className={`rot-field rot-cohort-field${errors.cohort ? ' rot-field--bad' : ''}`}>
                            <span className="rot-label">Сколько когорт, от 1 до 10</span>
                            <input
                                type="number"
                                className="field"
                                inputMode="numeric"
                                min={1}
                                max={10}
                                step={1}
                                value={form.cohort}
                                aria-invalid={errors.cohort ? true : undefined}
                                onChange={e => setForm(f => ({ ...f, cohort: e.target.value }))}
                            />
                            {errors.cohort && <span className="rot-err">{errors.cohort}</span>}
                        </label>
                        <p className="rot-cohort-hint">{cohortNote}</p>
                    </div>
                </section>

                <footer className="rot-save">
                    {errors.context && <p className="rot-err" role="alert">{errors.context}</p>}
                    {saveError && <p className="rot-err" role="alert">{saveError}</p>}
                    <div className="rot-save-btns">
                        {dirty && (
                            <button type="button" className="btn btn--text" onClick={onReset} disabled={saving}>
                                Отменить изменения
                            </button>
                        )}
                        <button
                            type="button"
                            className="btn btn--primary"
                            onClick={onSave}
                            disabled={saving || loading}
                        >
                            {saving ? 'Сохраняем…' : 'Сохранить'}
                        </button>
                    </div>
                </footer>
            </div>
        </Card>
    );
}

// ── Действующая политика ────────────────────────────────────────────────────

function ResolvedPolicy({ policy, nextAt, servers }: {
    policy: Policy;
    nextAt: number | null;
    servers: NetServer[];
}) {
    const now = Math.floor(Date.now() / 1000);
    const next = policy.next_at || nextAt || null;
    const enabled = policy.enabled !== false;
    const components = policy.components?.length ? policy.components : presetComponents(policy.preset);
    const cohortTotal = policy.cohort_total || 3;

    const nextValue = !enabled
        ? 'Ротация выключена'
        : next === null
            ? 'Время не назначено'
            : next <= now
                ? 'Пора запускать'
                : next - now < 60
                    ? 'меньше минуты'
                    : `через ${untilLabel(next)}`;

    const nextDate = !enabled
        ? 'Запусков по этой политике не будет'
        : next !== null
            ? limitDate(next)
            : '—';

    return (
        <div className="rot-resolved">
            <div className="rot-resolved-head">
                <Chip tone={enabled ? 'success' : 'neutral'} dot>
                    {enabled ? 'включена' : 'выключена'}
                </Chip>
                <Chip tone="accent">{PRESET_LABEL[policy.preset] ?? 'набор'}</Chip>
                <Chip tone="neutral" title={sourceTitle(policy, servers)}>
                    {sourceLabel(policy, servers)}
                </Chip>
            </div>

            <div className={`rot-next${enabled && next !== null ? '' : ' rot-next--idle'}`}>
                <span className="rot-next-label">Следующий запуск</span>
                <span className="rot-next-value">{nextValue}</span>
                <span className="rot-next-date">{nextDate}</span>
            </div>

            <KeyValue
                items={[
                    { label: 'Интервал', value: intervalLabel(policy.interval_min_hours || 60, policy.interval_max_hours || 120) },
                    { label: 'Дни', value: daysLabel(policy.days) },
                    { label: 'Часы', value: hoursLabel(policy.hours) },
                    { label: 'Очередь когорт', value: `${cohortNumber(policy.cohort_index)} из ${cohortTotal}` },
                ]}
                ariaLabel="Параметры действующей политики"
            />

            <div className="rot-comp-block">
                <span className="rot-label">Компоненты</span>
                {components.length > 0 ? (
                    <div className="rot-comp-chips">
                        {components.map(id => (
                            <Chip key={id} title={COMPONENT_BY_ID[id]?.hint}>
                                {COMPONENT_BY_ID[id]?.label ?? id}
                            </Chip>
                        ))}
                    </div>
                ) : (
                    <p className="rot-sec-hint">Компоненты не выбраны.</p>
                )}
            </div>
        </div>
    );
}

// ── Запуск: подготовка, план и прогресс ────────────────────────────────────

function StartCard({
    server, channel, source, channelNote, supported, unsupported, blockers, planBlocked,
    reasonFor, planLoading, planError, startError, startUnsupported,
    starting, dirty, onPreview, onStart, onPickServer,
}: {
    server: NetServer | null;
    channel: string;
    source: string;
    channelNote: string;
    supported: string[];
    unsupported: string[];
    blockers: string[];
    planBlocked: boolean;
    reasonFor: (id: string) => string | null;
    planLoading: boolean;
    planError: string;
    startError: string;
    startUnsupported: string[];
    starting: boolean;
    dirty: boolean;
    onPreview: () => void;
    onStart: () => void;
    onPickServer?: () => void;
}) {
    const blocked = blockers.length > 0;
    const canStart = !blocked && !planBlocked;

    return (
        <Card
            className="rot-start"
            title="Запуск"
            hint="Проверка плана ничего не меняет; сам запуск идёт сразу по сохранённой политике и обрабатывает одну когорту."
            actions={
                <>
                    <button
                        type="button"
                        className="btn btn--tonal"
                        onClick={onPreview}
                        disabled={blocked || planLoading || starting}
                    >
                        {planLoading ? 'Проверяем…' : 'Проверить план'}
                    </button>
                    <button
                        type="button"
                        className="btn btn--primary"
                        onClick={onStart}
                        disabled={!canStart || starting}
                    >
                        {starting ? 'Запускаем…' : 'Запустить ротацию'}
                    </button>
                </>
            }
        >
            <div className="rot-start-body">
                <div className="rot-start-target">
                    <div className="rot-start-target-text">
                        <span className="rot-start-name">
                            {server ? server.name : 'Сервер не выбран'}
                        </span>
                        <span className="rot-start-sub">
                            {channel ? `канал ${channel}` : 'канал не определён'}
                            {source ? ` · ${source}` : ''}
                        </span>
                    </div>
                    {server && (
                        <StatusDot
                            status={server.online ? 'online' : 'offline'}
                            label={server.online ? 'на связи' : 'нет связи'}
                        />
                    )}
                </div>

                {channelNote && <p className="rot-start-channel-note">{channelNote}</p>}

                {(supported.length > 0 || unsupported.length > 0) && (
                    <div className="rot-matrix">
                        <div className="rot-matrix-col">
                            <span className="rot-matrix-title">Меняется на этом канале</span>
                            <div className="rot-comp-chips">
                                {supported.length > 0 ? supported.map(id => (
                                    <Chip key={id} title={COMPONENT_BY_ID[id as ComponentId]?.hint}>
                                        {componentLabel(id)}
                                    </Chip>
                                )) : <span className="rot-muted">ничего</span>}
                            </div>
                        </div>
                        <div className="rot-matrix-col">
                            <span className="rot-matrix-title">В 0.6 недоступно</span>
                            <div className="rot-comp-chips">
                                {unsupported.length > 0 ? unsupported.map(id => {
                                    const reason = reasonFor(id);
                                    return (
                                        <Chip
                                            key={id}
                                            className="rot-chip-off"
                                            title={reason ?? 'Панель не меняет этот компонент в 0.6'}
                                        >
                                            {componentLabel(id)}
                                        </Chip>
                                    );
                                }) : <span className="rot-muted">нет</span>}
                            </div>
                        </div>
                    </div>
                )}

                {blocked && (
                    <div className="rot-start-blocked" role="status">
                        <p className="rot-start-blocked-title">Запуск недоступен</p>
                        <ul className="rot-blocked-list">
                            {blockers.map((text, i) => <li key={i}>{text}</li>)}
                        </ul>
                        {onPickServer && (
                            <div>
                                <button type="button" className="btn btn--text" onClick={onPickServer}>
                                    Выбрать сервер
                                </button>
                            </div>
                        )}
                    </div>
                )}

                {!blocked && planBlocked && (
                    <div className="rot-start-blocked" role="status">
                        <p className="rot-start-blocked-title">Проверка плана: запуск не начнётся</p>
                        <p className="rot-start-blocked-text">
                            Причины — в плане ниже. Когда они исчезнут, проверьте план снова.
                        </p>
                    </div>
                )}

                {dirty && !blocked && (
                    <p className="rot-sec-hint">
                        В форме есть несохранённые изменения — запуск пойдёт по сохранённой политике.
                    </p>
                )}

                {planError && <p className="rot-err" role="alert">Проверка не удалась: {planError}</p>}

                {startError && (
                    <div className="rot-start-blocked" role="alert">
                        <p className="rot-start-blocked-title">Запуск не удался</p>
                        <p className="rot-start-blocked-text">{startError}</p>
                        {startUnsupported.length > 0 && (
                            <p className="rot-start-blocked-text">
                                Не поддерживается на этом канале: {componentLabelList(startUnsupported)}.
                            </p>
                        )}
                    </div>
                )}
            </div>
        </Card>
    );
}

function PlanCard({ preview, at, stale, onHide }: {
    preview: StartPreview;
    at: number;
    stale: boolean;
    onHide: () => void;
}) {
    const plan = preview.plan;
    const ok = preview.would_start;
    const blocked = preview.blocked;
    const unsupported = plan?.unsupported ?? [];
    const devices = plan?.cohort.devices ?? [];

    return (
        <Card
            className="rot-plan"
            title="План запуска"
            hint={`Проверено в ${runTimeShort(at)} · сервер ничего не менял`}
            actions={
                <button type="button" className="btn btn--text" onClick={onHide}>
                    Скрыть
                </button>
            }
        >
            <div className="rot-plan-body">
                <div className="rot-verdict">
                    <Chip tone={ok ? 'success' : 'error'} dot>
                        {ok ? 'Запуск начнётся' : 'Запуск не начнётся'}
                    </Chip>
                    <p className="rot-verdict-text">
                        {ok
                            ? 'Сервер применит компоненты к когорте и начнёт ждать подтверждения от устройств.'
                            : 'Сервер откажет в запуске — причины перечислены ниже.'}
                    </p>
                    {stale && (
                        <p className="rot-verdict-stale">
                            Политика в форме изменена, но не сохранена — запуск пойдёт по сохранённой.
                        </p>
                    )}
                </div>

                {plan ? (
                    <>
                        <KeyValue
                            items={[
                                {
                                    label: 'Набор',
                                    value: PRESET_LABEL[plan.preset as Preset] ?? (plan.preset || '—'),
                                },
                                {
                                    label: 'Когорта',
                                    value: `${cohortNumber(plan.cohort.index)} из ${plan.cohort.total || '—'}`,
                                },
                                {
                                    label: 'Устройства',
                                    value: devices.length > 0
                                        ? `${devices.length} ${plural(devices.length, 'устройство', 'устройства', 'устройств')}: `
                                            + devices.map(id => `#${id}`).join(', ')
                                        : 'в когорте нет устройств',
                                },
                                { label: 'Поддерживается', value: componentLabelList(plan.supported) },
                                { label: 'В 0.6 недоступно', value: componentLabelList(plan.unsupported) },
                            ]}
                            ariaLabel="План запуска"
                        />

                        <div className="rot-comp-block">
                            <span className="rot-label">Компоненты плана</span>
                            {plan.components.length > 0 ? (
                                <div className="rot-comp-chips">
                                    {plan.components.map(id => (
                                        <Chip
                                            key={id}
                                            tone={unsupported.includes(id) ? 'neutral' : 'accent'}
                                            className={unsupported.includes(id) ? 'rot-chip-off' : ''}
                                            title={unsupported.includes(id)
                                                ? 'В 0.6 панель не меняет этот компонент'
                                                : COMPONENT_BY_ID[id as ComponentId]?.hint}
                                        >
                                            {componentLabel(id)}
                                        </Chip>
                                    ))}
                                </div>
                            ) : (
                                <p className="rot-sec-hint">План без компонентов.</p>
                            )}
                        </div>
                    </>
                ) : (
                    <p className="rot-sec-hint">Сервер не вернул состав плана.</p>
                )}

                {blocked.length > 0 && (
                    <div className="rot-blocked">
                        <span className="rot-label">Почему не начнётся</span>
                        <ul className="rot-blocked-list">
                            {blocked.map((b, i) => (
                                <li className="rot-blocked-item" key={i}>
                                    {b.component && (
                                        <span className="rot-blocked-comp">{componentLabel(b.component)}</span>
                                    )}
                                    <span className="rot-blocked-reason">{cleanReason(b.reason)}</span>
                                </li>
                            ))}
                        </ul>
                    </div>
                )}
            </div>
        </Card>
    );
}

function LiveRunCard({
    detail, fallbackRun, loading, error, at, onRefresh, onHide,
}: {
    detail: RunDetail | null;
    fallbackRun: Run | null;
    loading: boolean;
    error: string;
    at: number;
    onRefresh: () => void;
    onHide: (() => void) | null;
}) {
    const run = detail?.run ?? fallbackRun;
    if (!run) return null;

    const meta = stateMeta(run.state);
    const result = resultMeta(run.result);
    const active = !TERMINAL_RUN.has(run.state);
    const progress = detail?.progress ?? null;
    const devices = detail?.devices ?? [];
    const total = progress?.total ?? 0;
    const components = run.components ?? [];

    return (
        <Card
            className="rot-live"
            title={`Запуск #${run.id}`}
            hint={[
                run.slot ? `канал ${run.slot}` : '',
                run.started_at ? `начат ${limitDate(run.started_at)}` : '',
            ].filter(Boolean).join(' · ')}
            actions={
                <>
                    <button
                        type="button"
                        className="btn btn--tonal rot-refresh"
                        onClick={onRefresh}
                        disabled={loading}
                        aria-label={loading ? 'Обновляем прогресс запуска' : 'Обновить прогресс запуска'}
                    >
                        <IcoRefresh />
                        <span className="rot-refresh-label">{loading ? 'Обновляем…' : 'Обновить'}</span>
                    </button>
                    {!active && onHide && (
                        <button type="button" className="btn btn--text" onClick={onHide}>
                            Скрыть
                        </button>
                    )}
                </>
            }
        >
            <div className="rot-live-body">
                <div className="rot-live-head">
                    <Chip tone={meta.tone} dot>{meta.label}</Chip>
                    {result && result.label !== meta.label && <Chip tone={result.tone}>{result.label}</Chip>}
                    <span className="rot-live-count">
                        {total > 0
                            ? `${total} ${plural(total, 'устройство', 'устройства', 'устройств')}`
                            : 'устройства ещё не отмечены'}
                    </span>
                </div>

                {components.length > 0 && (
                    <div className="rot-comp-chips">
                        {components.map(id => (
                            <Chip key={id} title={COMPONENT_BY_ID[id]?.hint}>
                                {COMPONENT_BY_ID[id]?.label ?? id}
                            </Chip>
                        ))}
                    </div>
                )}

                {progress ? (
                    <>
                        <div
                            className="rot-bar"
                            role="img"
                            aria-label={`Подтверждено ${progress.confirmed}, применено ${progress.applied}, `
                                + `без подтверждения ${progress.timeout}, ошибок ${progress.failed}, `
                                + `ждут ${progress.pending} из ${progress.total}`}
                        >
                            {total > 0 && COUNTERS.map(c => {
                                const n = progress[c.key];
                                return n > 0
                                    ? <span key={c.key} className={`rot-bar-seg is-${c.tone}`} style={{ flexGrow: n }} />
                                    : null;
                            })}
                        </div>

                        <ul className="rot-counters">
                            {COUNTERS.map(c => (
                                <li key={c.key} className="rot-counter">
                                    <span className="rot-counter-value">{progress[c.key]}</span>
                                    <span className="rot-counter-label">
                                        <i className={`rot-counter-dot is-${c.tone}`} aria-hidden="true" />
                                        {c.label}
                                    </span>
                                </li>
                            ))}
                        </ul>
                    </>
                ) : (
                    <div className="rot-live-wait" aria-hidden="true">
                        <Skeleton height={10} />
                        <Skeleton height={44} />
                    </div>
                )}

                {devices.length > 0 ? (
                    <ul className="rot-devices">
                        {devices.map(d => {
                            const dm = DEVICE_STATE[d.state] ?? { label: d.state || 'неизвестно', tone: 'neutral' as ChipTone };
                            const times = [
                                d.applied_at ? `применено ${runTimeShort(d.applied_at)}` : '',
                                d.confirmed_at ? `подтверждено ${runTimeShort(d.confirmed_at)}` : '',
                            ].filter(Boolean).join(' · ');
                            return (
                                <li className="rot-device" key={d.device_id}>
                                    <div className="rot-device-head">
                                        <span className="rot-device-id">#{d.device_id}</span>
                                        <Chip tone={dm.tone} dot>{dm.label}</Chip>
                                        {times && <span className="rot-device-time">{times}</span>}
                                    </div>
                                    {d.last_error && <p className="rot-device-error">Ошибка: {d.last_error}</p>}
                                </li>
                            );
                        })}
                    </ul>
                ) : progress ? (
                    <p className="rot-sec-hint">Сервер ещё не отметил устройства запуска.</p>
                ) : null}

                {run.error && <p className="rot-device-error" role="note">Ошибка запуска: {run.error}</p>}
                {error && <p className="rot-err" role="alert">Не удалось обновить: {error}</p>}

                <p className="rot-poll-note">
                    {active ? 'Прогресс обновляется каждые 3 с' : 'Запуск завершён'}
                    {at ? ` · обновлено в ${runTimeShort(at)}` : ''}
                </p>

                <span className="rot-sr" aria-live="polite">
                    {`Запуск ${run.id}: ${meta.label}`
                        + `${result && result.label !== meta.label ? `, ${result.label}` : ''}. `
                        + `Подтверждено ${progress?.confirmed ?? 0} из ${progress?.total ?? 0}.`}
                </span>
            </div>
        </Card>
    );
}

function StartDialog({ server, channel, policy, preview, starting, error, onCancel, onConfirm }: {
    server: NetServer | null;
    channel: string;
    policy: Policy | null;
    preview: StartPreview | null;
    starting: boolean;
    error: string;
    onCancel: () => void;
    onConfirm: () => void;
}) {
    const titleId = useId();
    const textId = useId();
    const plan = preview?.plan ?? null;
    const components = plan?.components
        ?? (policy ? (policy.components?.length ? policy.components : presetComponents(policy.preset)) : []);
    const cohortIndex = plan?.cohort.index ?? policy?.cohort_index ?? 0;
    const cohortTotal = plan?.cohort.total ?? policy?.cohort_total ?? 3;
    const devices = plan ? plan.cohort.devices.length : null;

    return (
        <Dialog onClose={onCancel} labelledBy={titleId} describedBy={textId} role="alertdialog">
            <h2 className="ui-dialog-title" id={titleId}>Запустить ротацию?</h2>
            <p className="ui-dialog-text" id={textId}>
                {server ? `Сервер «${server.name}»` : 'Сервер'}{channel ? `, канал ${channel}` : ''}.
                {' '}Один запуск изменит{' '}
                {devices === null
                    ? 'одну когорту'
                    : devices === 0
                        ? 'пустую когорту — менять будет нечего'
                        : `${devices} ${plural(devices, 'устройство', 'устройства', 'устройств')}`}
                {' '}— когорта {cohortNumber(cohortIndex)} из {cohortTotal}.
            </p>
            {components.length > 0 && (
                <div className="rot-confirm-comps">
                    {components.map(id => (
                        <Chip key={id} title={COMPONENT_BY_ID[id as ComponentId]?.hint}>
                            {componentLabel(id)}
                        </Chip>
                    ))}
                </div>
            )}
            <p className="ui-dialog-hint">
                Изменения начнутся сразу. Прервать запуск можно кнопкой «Прервать» в истории.
            </p>
            {error && <p className="rot-err" role="alert">{error}</p>}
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

// ── История запусков ────────────────────────────────────────────────────────

function RunActionsDialog({ run, action, onCancel, onConfirm }: {
    run: Run;
    action: RunAction;
    onCancel: () => void;
    onConfirm: () => void;
}) {
    const titleId = useId();
    const textId = useId();
    const abort = action === 'abort';
    return (
        <Dialog onClose={onCancel} labelledBy={titleId} describedBy={textId} role="alertdialog">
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

function RunActionsSheet({ run, onClose, onAction }: {
    run: Run;
    onClose: () => void;
    onAction: (action: RunAction) => void;
}) {
    const actions = actionsFor(run.state);
    const meta = stateMeta(run.state);
    return (
        <Sheet onClose={onClose} title={`Запуск #${run.id}`}>
            <p className="rot-sheet-note">
                {meta.label} · когорта {cohortNumber(run.cohort_index)} · {runTime(run)}
            </p>
            <div className="rot-sheet-actions">
                {actions.map(a => (
                    <button
                        key={a}
                        type="button"
                        className={`btn ${a === 'abort' ? 'btn--danger' : 'btn--primary'} btn--full`}
                        onClick={() => onAction(a)}
                    >
                        {ACTION_LABEL[a]}
                    </button>
                ))}
            </div>
        </Sheet>
    );
}

function RunCard({ run, onActions }: { run: Run; onActions: (run: Run) => void }) {
    const meta = stateMeta(run.state);
    const result = resultMeta(run.result);
    const components = run.components ?? [];
    const actions = actionsFor(run.state);

    return (
        <article className="rot-run-card">
            <header className="rot-run-card-head">
                <span className="rot-run-card-id">#{run.id}</span>
                <Chip tone={meta.tone} dot>{meta.label}</Chip>
                {result && result.label !== meta.label && <Chip tone={result.tone}>{result.label}</Chip>}
            </header>
            <p className="rot-run-card-time">{runTime(run)}</p>
            <div className="rot-run-card-meta">
                <span>Когорта {cohortNumber(run.cohort_index)}</span>
                <span>Политика #{run.policy_id}</span>
            </div>
            {components.length > 0 ? (
                <div className="rot-comp-chips">
                    {components.map(id => (
                        <Chip key={id} title={COMPONENT_BY_ID[id]?.hint}>
                            {COMPONENT_BY_ID[id]?.label ?? id}
                        </Chip>
                    ))}
                </div>
            ) : (
                <p className="rot-run-card-empty">Компоненты не указаны</p>
            )}
            {run.error && <p className="rot-run-card-error" role="note">Ошибка: {run.error}</p>}
            {actions.length > 0 && (
                <button
                    type="button"
                    className="btn btn--tonal btn--full"
                    aria-label={`Действия с запуском #${run.id}`}
                    onClick={() => onActions(run)}
                >
                    Действия
                </button>
            )}
        </article>
    );
}

function RunTable({ runs, busyId, onAsk }: {
    runs: Run[];
    busyId: number | null;
    onAsk: (run: Run, action: RunAction) => void;
}) {
    return (
        <div className="table-card rot-table-wrap">
            <table className="rot-table">
                <caption className="rot-sr">История запусков ротации</caption>
                <thead>
                    <tr>
                        <th>Запуск</th>
                        <th>Состояние</th>
                        <th>Результат</th>
                        <th>Когорта</th>
                        <th>Компоненты</th>
                        <th>Начало и конец</th>
                        <th><span className="rot-sr">Действия</span></th>
                    </tr>
                </thead>
                <tbody>
                    {runs.map(run => {
                        const meta = stateMeta(run.state);
                        const result = resultMeta(run.result);
                        const components = run.components ?? [];
                        const actions = actionsFor(run.state);
                        const shown = components.slice(0, 3);
                        const rest = components.length - shown.length;
                        return (
                            <Fragment key={run.id}>
                                <tr>
                                    <td>
                                        <span className="rot-run-id">#{run.id}</span>
                                        <span className="rot-run-policy">политика #{run.policy_id}</span>
                                    </td>
                                    <td><Chip tone={meta.tone} dot>{meta.label}</Chip></td>
                                    <td>{result ? <Chip tone={result.tone}>{result.label}</Chip> : <span className="rot-muted">—</span>}</td>
                                    <td className="rot-run-cohort">{cohortNumber(run.cohort_index)}</td>
                                    <td>
                                        {components.length > 0 ? (
                                            <span className="rot-mini-chips">
                                                {shown.map(id => (
                                                    <Chip key={id} title={COMPONENT_BY_ID[id]?.hint}>
                                                        {COMPONENT_BY_ID[id]?.short ?? id}
                                                    </Chip>
                                                ))}
                                                {rest > 0 && (
                                                    <Chip title={components.map(id => COMPONENT_BY_ID[id]?.label ?? id).join(', ')}>
                                                        +{rest}
                                                    </Chip>
                                                )}
                                            </span>
                                        ) : (
                                            <span className="rot-muted">—</span>
                                        )}
                                    </td>
                                    <td>
                                        <span className="rot-time">{run.started_at ? limitDate(run.started_at) : '—'}</span>
                                        <span className="rot-time rot-time--sub">
                                            {run.finished_at ? limitDate(run.finished_at) : '—'}
                                            {runDuration(run) ? ` · ${runDuration(run)}` : ''}
                                        </span>
                                    </td>
                                    <td>
                                        {actions.length > 0 ? (
                                            <span className="rot-run-actions">
                                                {actions.map(a => (
                                                    <button
                                                        key={a}
                                                        type="button"
                                                        className={`btn btn--text rot-run-btn${a === 'abort' ? ' rot-run-btn--danger' : ''}`}
                                                        disabled={busyId === run.id}
                                                        aria-label={`${ACTION_LABEL[a]} · запуск #${run.id}`}
                                                        onClick={() => onAsk(run, a)}
                                                    >
                                                        {ACTION_LABEL[a]}
                                                    </button>
                                                ))}
                                            </span>
                                        ) : (
                                            <span className="rot-muted">—</span>
                                        )}
                                    </td>
                                </tr>
                                {run.error && (
                                    <tr className="rot-run-error">
                                        <td colSpan={7}>Ошибка: {run.error}</td>
                                    </tr>
                                )}
                            </Fragment>
                        );
                    })}
                </tbody>
            </table>
        </div>
    );
}

// ── Экран ───────────────────────────────────────────────────────────────────

export default function RotationPage({ token, showMsg }: PageProps) {
    const [scope, setScope] = useState<Scope>('global');
    const [servers, setServers] = useState<NetServer[]>([]);
    const [multiNetwork, setMultiNetwork] = useState(true);
    const [baseLoaded, setBaseLoaded] = useState(false);
    const [baseLoading, setBaseLoading] = useState(true);
    const [baseError, setBaseError] = useState('');
    const [serverId, setServerId] = useState<number | null>(null);
    const [channel, setChannel] = useState('');

    const [data, setData] = useState<{ key: string; body: RotationData } | null>(null);
    const [rotLoading, setRotLoading] = useState(false);
    const [rotError, setRotError] = useState('');
    const [reloadSeq, setReloadSeq] = useState(0);

    const [form, setForm] = useState<FormState>(() => formFromPolicy(null));
    const [baseline, setBaseline] = useState(() => formSignature(formFromPolicy(null)));
    const [errors, setErrors] = useState<FormErrors>({});
    const [saveError, setSaveError] = useState('');
    const [saving, setSaving] = useState(false);

    const [acting, setActing] = useState<number | null>(null);
    const [confirm, setConfirm] = useState<{ run: Run; action: RunAction } | null>(null);
    const [sheetRun, setSheetRun] = useState<Run | null>(null);
    const [narrow, setNarrow] = useState(() => window.matchMedia('(max-width: 599px)').matches);
    const [, setClock] = useState(0);

    // Запуск: план, подтверждение, прогресс.
    const [plan, setPlan] = useState<{ key: string; preview: StartPreview; at: number } | null>(null);
    const [planLoading, setPlanLoading] = useState(false);
    const [planError, setPlanError] = useState('');
    const [startError, setStartError] = useState('');
    const [startUnsupported, setStartUnsupported] = useState<string[]>([]);
    const [starting, setStarting] = useState(false);
    const [askStart, setAskStart] = useState(false);
    const [runFocus, setRunFocus] = useState<number | null>(null);
    const [runDetail, setRunDetail] = useState<RunDetail | null>(null);
    const [runError, setRunError] = useState('');
    const [runAt, setRunAt] = useState(0);
    const [runLoading, setRunLoading] = useState(false);
    const [detailSeq, setDetailSeq] = useState(0);
    const [activeData, setActiveData] = useState<{ key: number; body: RotationData } | null>(null);

    const pendingInit = useRef(true);
    const dirty = formSignature(form) !== baseline;

    // «Через 1 д 4 ч» не должно застывать, пока экран открыт.
    useEffect(() => {
        const t = setInterval(() => setClock(v => v + 1), 30_000);
        return () => clearInterval(t);
    }, []);

    // Телефон: история — карточки, действия запуска — нижним листом.
    useEffect(() => {
        const mq = window.matchMedia('(max-width: 599px)');
        const h = () => setNarrow(mq.matches);
        mq.addEventListener('change', h);
        return () => mq.removeEventListener('change', h);
    }, []);

    const loadBase = useCallback(async () => {
        setBaseLoading(true);
        setBaseError('');
        try {
            const [net, caps] = await Promise.all([
                apiFetch('GET', '/ui/networks', token),
                apiFetch('GET', '/ui/capabilities', token).catch(() => null),
            ]);
            const list: NetServer[] = Array.isArray(net?.servers) ? net.servers : [];
            setServers(list);
            if (caps && typeof caps.multi_network === 'boolean') setMultiNetwork(caps.multi_network);
            setBaseLoaded(true);
        } catch (e) {
            setBaseError(apiError(e));
        } finally {
            setBaseLoading(false);
        }
    }, [token]);

    useEffect(() => {
        if (token) void loadBase();
    }, [token, loadBase]);

    // Сервер по умолчанию: выбранный в шапке, иначе первый на связи, иначе первый.
    useEffect(() => {
        if (!baseLoaded) return;
        setServerId(prev => {
            if (prev !== null && servers.some(s => s.server_id === prev)) return prev;
            const fromHeader = getServerId();
            if (fromHeader !== null && servers.some(s => s.server_id === fromHeader)) return fromHeader;
            return servers.find(s => s.online)?.server_id ?? servers[0]?.server_id ?? null;
        });
    }, [baseLoaded, servers]);

    // Канал по умолчанию — активный канал сервера, иначе первый в профиле.
    useEffect(() => {
        if (!servers.length) { setChannel(''); return; }
        const server = servers.find(s => s.server_id === serverId);
        const names = (server?.slots ?? []).map(s => s.name);
        setChannel(prev => {
            if (names.includes(prev)) return prev;
            const active = server?.active_slot;
            if (active && names.includes(active)) return active;
            return names[0] ?? '';
        });
    }, [servers, serverId]);

    const rotationKey = scope === 'global'
        ? 'global'
        : `${scope}:${serverId === null ? 'none' : serverId}:${scope === 'channel' ? channel : ''}`;

    // Данные области: global — без параметров, server — сервер, channel — сервер и канал.
    useEffect(() => {
        if (!token) return;
        if (scope !== 'global' && serverId === null) return;
        if (scope === 'channel' && !channel) {
            setData(null);
            setRotLoading(false);
            setRotError('');
            return;
        }
        const query = scope === 'global'
            ? ''
            : `?server=${serverId}${scope === 'channel' ? `&channel=${encodeURIComponent(channel)}` : ''}`;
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

    // Смена области — новый запуск: старый план и прогресс к ней не относятся.
    useEffect(() => {
        setPlan(null);
        setPlanError('');
        setStartError('');
        setStartUnsupported([]);
        setAskStart(false);
        setRunFocus(null);
        setRunDetail(null);
        setRunError('');
        setRunAt(0);
    }, [rotationKey]);

    const body = data && data.key === rotationKey ? data.body : null;
    const policies = body?.policies;
    const resolved = body?.resolved ?? null;
    const runs = body?.runs ?? [];
    const matched = policies ? policies[scope] ?? null : null;

    // Заполнение формы сохранённой политикой — один раз на контекст (не затирает правки
    // при фоновом обновлении после действий с запусками).
    useEffect(() => {
        if (!pendingInit.current || rotLoading || rotError) return;
        if (!body) return;
        const next = formFromPolicy(matched);
        setForm(next);
        setBaseline(formSignature(next));
        setErrors({});
        setSaveError('');
        pendingInit.current = false;
    }, [body, rotLoading, rotError, matched, rotationKey]);

    // Ошибки полей снимаются, как только оператор снова меняет форму.
    useEffect(() => {
        setErrors(prev => (Object.keys(prev).length ? {} : prev));
        setSaveError(prev => (prev ? '' : prev));
    }, [form]);

    const resetToDefaults = useCallback(() => {
        const next = formFromPolicy(null);
        setForm(next);
        setBaseline(formSignature(next));
        setErrors({});
        setSaveError('');
    }, []);

    const canLeave = () => !dirty || window.confirm('В форме есть несохранённые изменения. Перейти и потерять их?');

    const changeScope = (next: Scope) => {
        if (next === scope || !canLeave()) return;
        pendingInit.current = true;
        setScope(next);
        resetToDefaults();
    };

    const changeServer = (id: number | null) => {
        if (id === serverId || !canLeave()) return;
        pendingInit.current = true;
        setServerId(id);
        resetToDefaults();
    };

    const changeChannel = (name: string) => {
        if (name === channel || !canLeave()) return;
        pendingInit.current = true;
        setChannel(name);
        resetToDefaults();
    };

    const reload = () => setReloadSeq(n => n + 1);

    const resetToSaved = () => {
        const next = formFromPolicy(matched);
        setForm(next);
        setBaseline(formSignature(next));
        setErrors({});
        setSaveError('');
    };

    const save = async () => {
        const found = validateForm(form, { scope, serverId, channel });
        setErrors(found);
        if (Object.keys(found).length) return;

        setSaving(true);
        setSaveError('');
        const payload = {
            scope,
            server_id: scope === 'global' ? 0 : (serverId ?? 0),
            channel: scope === 'channel' ? channel : '',
            enabled: form.enabled,
            preset: form.preset,
            components: componentsForPayload(form),
            interval_min_hours: Number(form.min),
            interval_max_hours: Number(form.max),
            days: DAY_IDS.filter(d => form.days.includes(d)),
            hours: [...form.hours].sort((a, b) => a - b),
            cohort_total: Number(form.cohort),
        };
        try {
            const saved = await apiFetch('PUT', '/ui/rotation/policy', token, payload) as Policy;
            const next = formFromPolicy(saved);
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

    const fromSheet = (run: Run, action: RunAction) => {
        setSheetRun(null);
        askAction(run, action);
    };

    const hasServers = servers.length > 0;
    const selectedServer = servers.find(s => s.server_id === serverId) ?? null;
    const missingContext = (scope !== 'global' && serverId === null)
        || (scope === 'channel' && !channel);
    const initialLoading = !body;
    const refreshing = rotLoading && !!body;
    // next_at в ответе считается для активного канала сервера; для другого канала
    // не подставляем его к действующей политике.
    const activeSlot = selectedServer?.active_slot ?? '';
    const contextNextAt = scope === 'channel' && channel !== activeSlot
        ? null
        : body?.next_at ?? null;
    const resolvedNextAt = resolved ? resolved.next_at ?? contextNextAt : null;

    const scopeBase = scope === 'global'
        ? 'Работает там, где у сервера или канала нет включённой политики.'
        : scope === 'server'
            ? `${selectedServer ? `Сервер «${selectedServer.name}»` : 'Сервер не выбран'} — перекрывает общую политику.`
            : `${selectedServer ? `Сервер «${selectedServer.name}»` : 'Сервер не выбран'} · канал «${channel || '—'}» — перекрывает политику сервера.`;
    const ownMissing = !!body && !matched;
    const scopeHint = ownMissing
        ? `${scopeBase} Политики этого уровня ещё нет — сохранение создаст её.`
        : scopeBase;

    const cohortNote = matched
        ? `Следующая когорта — ${cohortNumber(matched.cohort_index)} из ${matched.cohort_total || 3}. Один запуск меняет одну когорту.`
        : 'Один запуск меняет одну когорту; когорты идут по кругу.';

    // ── Запуск ──────────────────────────────────────────────────────────────
    // POST /ui/rotation/start работает с активным каналом сервера. Если оператор
    // смотрит другой канал, поддержку компонентов и активный запуск берём из ответа
    // без channel — иначе карточка запуска врала бы про чужой канал.
    const needActiveData = scope === 'channel' && serverId !== null && !!activeSlot && channel !== activeSlot;

    useEffect(() => {
        if (!token || !needActiveData || serverId === null) { setActiveData(null); return; }
        let alive = true;
        const key = serverId;
        apiFetch('GET', `/ui/rotation?server=${key}`, token)
            .then(raw => { if (alive) setActiveData({ key, body: normalizeRotation(raw) }); })
            .catch(() => { if (alive) setActiveData(null); });
        return () => { alive = false; };
    }, [token, needActiveData, serverId, reloadSeq]);

    const job = scope === 'global'
        ? null
        : needActiveData
            ? (activeData && activeData.key === serverId ? activeData.body : null)
            : body;
    const jobResolved = job?.resolved ?? null;
    const jobSupported = job?.supported_components ?? [];
    const jobUnsupported = job?.unsupported_components ?? [];
    const jobChannel = job?.channel || activeSlot || '';
    const activeRunId = job?.active_run?.id ?? null;
    // Ручной запуск работает с активным каналом сервера: если оператор смотрит
    // резервный канал, это нужно сказать прямо, иначе карточка врёт про канал.
    const channelNote = needActiveData
        ? `Выбран канал ${channel}, но ручной запуск идёт по активному каналу ${jobChannel || '—'}: план и поддержка компонентов относятся к нему.`
        : '';

    // Активный запуск сервера показываем сразу, даже если его начали не из этой вкладки.
    useEffect(() => {
        if (activeRunId === null || runFocus === activeRunId) return;
        setRunDetail(null);
        setRunError('');
        setRunAt(0);
        setRunFocus(activeRunId);
    }, [activeRunId, runFocus]);

    // Прогресс: опрос каждые 3 с до терминального состояния; ошибка сети не обрывает опрос.
    useEffect(() => {
        if (!token || runFocus === null) return;
        let alive = true;
        let timer = 0;
        setRunLoading(true);
        const tick = async () => {
            try {
                const raw = await apiFetch('GET', `/ui/rotation/runs/${runFocus}`, token);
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
    }, [token, runFocus, detailSeq]);

    // Завершённый запуск меняет active_run и историю — перечитываем обзор один раз.
    const runTerminal = runDetail?.run ? TERMINAL_RUN.has(runDetail.run.state) : false;
    useEffect(() => {
        if (!runTerminal) return;
        setReloadSeq(n => n + 1);
    }, [runTerminal, runFocus]);

    const checkPlan = useCallback(async (background = false): Promise<StartPreview | null> => {
        if (!token || serverId === null) return null;
        if (!background) {
            setPlanLoading(true);
            setPlanError('');
            setStartError('');
            setStartUnsupported([]);
        }
        try {
            const raw = await apiFetch('POST', '/ui/rotation/start', token, {
                server_id: serverId,
                dry_run: true,
            });
            const preview = normalizePreview(raw);
            setPlan({ key: rotationKey, preview, at: Math.floor(Date.now() / 1000) });
            return preview;
        } catch (e) {
            if (!background) {
                setPlanError(conflictInfo(e).message);
                setPlan(null);
            } else {
                // Фоновая перепроверка не удалась: старый план уже может быть неверным.
                setPlan(null);
            }
            return null;
        } finally {
            if (!background) setPlanLoading(false);
        }
    }, [token, serverId, rotationKey]);

    // После сохранения политики или завершения запуска старый план уже неверен.
    useEffect(() => {
        if (reloadSeq === 0) return;
        if (!plan || plan.key !== rotationKey) return;
        void checkPlan(true);
    }, [reloadSeq]);

    const startRun = async () => {
        if (serverId === null) return;
        setStarting(true);
        setStartError('');
        setStartUnsupported([]);
        try {
            const raw = await apiFetch('POST', '/ui/rotation/start', token, {
                server_id: serverId,
                dry_run: false,
            });
            const run = raw?.run && typeof raw.run === 'object' ? raw.run as Run : null;
            setAskStart(false);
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
            setAskStart(false);
            setStartError(info.message);
            setStartUnsupported(info.unsupported);
            if (info.runId !== null) setRunFocus(info.runId);
            showMsg(info.message);
            reload();
        } finally {
            setStarting(false);
        }
    };

    // Причины, при которых ни проверка, ни запуск не имеют смысла. Тексты — из
    // состояния, которое вернул сервер, без домыслов о политике.
    const startBlockers: string[] = [];
    if (scope === 'global') {
        startBlockers.push('Общая политика — шаблон: ручной запуск идёт по политике сервера или канала.');
    } else if (serverId === null) {
        startBlockers.push('Сервер не выбран — запускать не для чего.');
    } else if (!selectedServer) {
        startBlockers.push('Данные сервера ещё загружаются.');
    } else if (!selectedServer.online) {
        startBlockers.push('Сервер не на связи: панель не сможет применить компоненты.');
    } else if (activeRunId !== null) {
        startBlockers.push(`На сервере уже идёт запуск #${activeRunId} — дождитесь его завершения.`);
    } else if (!job) {
        startBlockers.push(initialLoading ? 'Загружаем данные сервера…' : 'Данные сервера недоступны — обновите экран.');
    } else if (!jobResolved) {
        startBlockers.push('Нет включённой политики — запускать нечего. Сохраните политику ниже.');
    } else if (jobResolved.scope === 'global') {
        startBlockers.push('Политика задана глобально и служит шаблоном: задайте политику сервера или канала.');
    } else if (jobSupported.length === 0) {
        startBlockers.push('На этом канале панель не умеет менять компоненты.');
    }

    const shownPlan = plan && plan.key === rotationKey ? plan.preview : null;
    const planBlocked = !!shownPlan && !shownPlan.would_start;
    const planReason = (id: string): string | null => {
        const hit = shownPlan?.blocked.find(b => b.component === id);
        return hit ? cleanReason(hit.reason) : null;
    };
    const runHead = runDetail?.run ?? job?.active_run ?? null;

    const openStart = () => {
        if (startBlockers.length > 0 || planBlocked) return;
        setStartError('');
        setStartUnsupported([]);
        setAskStart(true);
    };

    // Общая оболочка страницы: ошибки загрузки базового списка важнее содержимого.
    if (baseError && !baseLoaded) {
        return (
            <div className="rot-page">
                <LoadError text={baseError} onRetry={() => void loadBase()} />
            </div>
        );
    }

    if (baseLoading && !baseLoaded) {
        return (
            <div className="rot-page">
                <RotationSkeleton />
            </div>
        );
    }

    return (
        <div className="rot-page">
            <p className="rot-lead">
                Ротация меняет ключи и параметры по расписанию. Один запуск обрабатывает
                одну когорту устройств; политика задаёт, что и когда менять.
            </p>

            <ContextCard
                scope={scope}
                onScope={changeScope}
                servers={servers}
                serverId={serverId}
                onServer={changeServer}
                channel={channel}
                onChannel={changeChannel}
                multiNetwork={multiNetwork}
                loading={rotLoading}
                onRefresh={reload}
            />

            {!hasServers && (
                <p className="rot-note">
                    Пока в панели нет серверов, ротация настраивается только глобально.
                </p>
            )}

            {rotError ? (
                <LoadError text={rotError} onRetry={reload} />
            ) : missingContext ? (
                <Card>
                    <EmptyState
                        icon={<IcoPulse />}
                        title={scope === 'channel' ? 'Канала нет' : 'Сервер не выбран'}
                        text={scope === 'channel'
                            ? 'У выбранного сервера нет каналов — политику канала задать не для чего.'
                            : 'Выберите сервер, чтобы задать политику его уровня.'}
                    />
                </Card>
            ) : (
                <>
                    <StartCard
                        server={selectedServer}
                        channel={jobChannel}
                        source={jobResolved ? sourceLabel(jobResolved, servers) : ''}
                        channelNote={channelNote}
                        supported={jobSupported}
                        unsupported={jobUnsupported}
                        blockers={startBlockers}
                        planBlocked={planBlocked}
                        reasonFor={planReason}
                        planLoading={planLoading}
                        planError={planError}
                        startError={startError}
                        startUnsupported={startUnsupported}
                        starting={starting}
                        dirty={dirty}
                        onPreview={() => { void checkPlan(); }}
                        onStart={openStart}
                        onPickServer={scope === 'global' && hasServers ? () => changeScope('server') : undefined}
                    />

                    {runHead && (
                        <LiveRunCard
                            detail={runDetail && runDetail.run?.id === runHead.id ? runDetail : null}
                            fallbackRun={runHead}
                            loading={runLoading}
                            error={runError}
                            at={runAt}
                            onRefresh={() => setDetailSeq(n => n + 1)}
                            onHide={TERMINAL_RUN.has(runHead.state)
                                ? () => { setRunFocus(null); setRunDetail(null); setRunAt(0); }
                                : null}
                        />
                    )}

                    {plan && plan.key === rotationKey && !(runHead && !TERMINAL_RUN.has(runHead.state)) && (
                        <PlanCard
                            preview={plan.preview}
                            at={plan.at}
                            stale={dirty}
                            onHide={() => setPlan(null)}
                        />
                    )}

                    <div className="rot-grid" aria-busy={refreshing || undefined}>
                        {initialLoading ? (
                            <SkeletonCard rows={7} />
                        ) : (
                            <PolicyForm
                                form={form}
                                setForm={setForm}
                                errors={errors}
                                saveError={saveError}
                                dirty={dirty}
                                saving={saving}
                                loading={rotLoading}
                                hint={scopeHint}
                                cohortNote={cohortNote}
                                onSave={() => void save()}
                                onReset={resetToSaved}
                            />
                        )}

                        {initialLoading ? (
                            <SkeletonCard rows={5} />
                        ) : (
                            <div className="rot-side-col">
                                <Card
                                    className="rot-side"
                                    title="Действующая политика"
                                    hint={scope === 'global' ? 'Общая политика панели' : 'С учётом наследования'}
                                >
                                    {resolved ? (
                                        <ResolvedPolicy
                                            policy={resolved}
                                            nextAt={resolvedNextAt}
                                            servers={servers}
                                        />
                                    ) : matched && matched.enabled === false ? (
                                        <EmptyState
                                            icon={<IcoPulse />}
                                            title="Политика выключена"
                                            text={scope === 'global'
                                                ? 'Общая политика выключена: серверы и каналы без своей включённой политики не ротируются.'
                                                : scope === 'server'
                                                    ? 'Политика сервера выключена, и выше нет включённых правил.'
                                                    : 'Политика канала выключена, и выше нет включённых правил.'}
                                        />
                                    ) : (
                                        <EmptyState
                                            icon={<IcoPulse />}
                                            title={scope === 'global' ? 'Политики нет' : 'Нет включённой политики'}
                                            text={scope === 'global'
                                                ? 'Общего правила нет: серверы и каналы без своей политики не ротируются.'
                                                : scope === 'server'
                                                    ? 'У сервера нет своей политики; общая не задана или выключена.'
                                                    : 'У канала нет политики; выше по уровням нет включённых правил.'}
                                        />
                                    )}
                                </Card>
                                <p className="rot-side-note">
                                    Действует самый точный включённый уровень: канал перекрывает сервер,
                                    сервер — общую политику. Выключенный уровень пропускается.
                                </p>
                            </div>
                        )}
                    </div>

                    {initialLoading ? (
                        <SkeletonCard rows={5} />
                    ) : (
                        <Card
                            className="rot-history"
                            title="История запусков"
                            hint={runs.length > 0
                                ? [runsWord(runs.length), scope !== 'global' && selectedServer ? `сервер ${selectedServer.name}` : '']
                                    .filter(Boolean).join(' · ')
                                : undefined}
                        >
                            {runs.length === 0 ? (
                                <EmptyState
                                    icon={<IcoHistory />}
                                    title={scope === 'global' && hasServers ? 'История ведётся по серверам' : 'Запусков ещё не было'}
                                    text={scope === 'global' && hasServers
                                        ? 'Общая политика применяется на конкретных серверах. Выберите «Сервер» или «Канал», чтобы увидеть запуски.'
                                        : 'Здесь появятся запуски по этой политике: состояние, когорта и компоненты.'}
                                />
                            ) : narrow ? (
                                <div className="rot-runs">
                                    {runs.map(run => (
                                        <RunCard key={run.id} run={run} onActions={setSheetRun} />
                                    ))}
                                </div>
                            ) : (
                                <RunTable runs={runs} busyId={acting} onAsk={askAction} />
                            )}
                        </Card>
                    )}
                </>
            )}

            {sheetRun && (
                <RunActionsSheet
                    run={sheetRun}
                    onClose={() => setSheetRun(null)}
                    onAction={action => fromSheet(sheetRun, action)}
                />
            )}

            {confirm && (
                <RunActionsDialog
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

            {askStart && (
                <StartDialog
                    server={selectedServer}
                    channel={jobChannel || channel}
                    policy={jobResolved}
                    preview={shownPlan}
                    starting={starting}
                    error={startError}
                    onCancel={() => setAskStart(false)}
                    onConfirm={() => { void startRun(); }}
                />
            )}
        </div>
    );
}
