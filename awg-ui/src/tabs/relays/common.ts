// Copyright (c) 2026 Ivan Vasilev
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.
// Общие мелочи вкладки «Релеи»: склонения, разбор ошибок API и точки входа,
// проверки хоста/порта. Вынесены из index.tsx, чтобы ими пользовались и
// редактор привязок, и секция «Amnezia Cascade».
import type { ChipTone } from '../../components/ui';
import type { RelayBindInput } from '../../lib/shared';

// Числа и единицы не разрываются переносом: «3 привязки» остаётся одной фразой.
export const NBSP = '\u00A0';
export const plural = (n: number, one: string, few: string, many: string): string => {
    const m10 = n % 10, m100 = n % 100;
    return m10 === 1 && m100 !== 11 ? one
        : m10 >= 2 && m10 <= 4 && (m100 < 12 || m100 > 14) ? few : many;
};
export const relaysWord = (n: number): string => `${n}${NBSP}${plural(n, 'релей', 'релея', 'релеев')}`;
export const bindsWord  = (n: number): string => `${n}${NBSP}${plural(n, 'привязка', 'привязки', 'привязок')}`;
export const cascadesWord = (n: number): string => `${n}${NBSP}${plural(n, 'подключение', 'подключения', 'подключений')}`;

// ── Ошибки API ────────────────────────────────────────────────────────────────
// 409 с confirm_required у релея — есть активные точки входа, которые нужно
// перевести в retired (entrypoints[]); у точки входа — замена опубликованной
// (old_entrypoint). Различаем по форме тела, а не только по статусу.
export interface EntrypointBrief {
    id?:        number;
    server_id?: number;
    slot?:      string;
    kind?:      string;
    host:       string;
    port:       number;
    relay_id?:  number | null;
    label?:     string;
    provider?:  string;
    state?:     string;
    note?:      string | null;
}

export const errText = (e: unknown, fallback: string): string => {
    const msg = (e as any)?.response?.data?.error;
    return typeof msg === 'string' && msg ? msg : fallback;
};

// Список активных точек входа из 409 (релей: смена привязок, публичного адреса, удаление).
export const retireConflict = (e: unknown): EntrypointBrief[] | null => {
    const r = e as any;
    const d = r?.response?.data;
    if (r?.response?.status !== 409 || !d?.confirm_required) return null;
    if (!Array.isArray(d.entrypoints)) return null;
    return d.entrypoints as EntrypointBrief[];
};

// Прежняя опубликованная точка входа из 409 (замена адреса канала).
export const replaceConflict = (e: unknown): EntrypointBrief | null => {
    const r = e as any;
    const d = r?.response?.data;
    if (r?.response?.status !== 409 || !d?.confirm_required) return null;
    return (d.old_entrypoint as EntrypointBrief) ?? null;
};

// ── Проверки ввода (те же рамки, что у бэкенда: reHost, порт 1–65535) ────────
export const hostOk = (s: string): boolean => /^[A-Za-z0-9.:_-]{1,253}$/.test(s.trim());

export const portOk = (s: string): boolean => {
    const t = s.trim();
    if (!t) return false;
    const n = Number(t);
    return Number.isInteger(n) && n >= 1 && n <= 65535;
};

export const portNum = (s: string): number => Number(s.trim());

// Хост без квадратных скобок IPv6 и регистра — для сравнения «тот же адрес».
export const hostKey = (s: string): string =>
    s.trim().replace(/^\[/, '').replace(/\]$/, '').toLowerCase();

export const sameHost = (a: string, b: string): boolean => {
    const x = hostKey(a);
    return x !== '' && x === hostKey(b);
};

// ── Точки входа: подписи и состояния (как во вкладке «Сети») ─────────────────
export const epKindText = (k: string | undefined): string =>
    k === 'relay' ? 'через релей'
        : k === 'dnat' ? 'напрямую (DNAT)'
            : k === 'direct' ? 'прямой адрес'
                : (k || 'точка входа');

export const epStateChip = (s: string | undefined): { text: string; tone: ChipTone } =>
    s === 'published' ? { text: 'опубликован', tone: 'success' }
        : s === 'draining' ? { text: 'выводится', tone: 'warning' }
            : s === 'retired' ? { text: 'в архиве', tone: 'neutral' }
                : { text: s || 'нет данных', tone: 'neutral' };

// ── Привязки релея: сохранение существующего списка без потерь ───────────────
// GET /ui/relays отдаёт привязки уже с фактическим listen; при пересохранении
// (добавить Cascade к существующим) важно не потерять ни listen, ни slot, ни цель,
// иначе бэкенд переназначит порты и точки входа перестанут совпадать.
export const preserveBind = (b: RelayBindInput): RelayBindInput => {
    const out: RelayBindInput = { kind: b.kind };
    if (b.listen != null) out.listen = b.listen;
    if (b.kind === 'vpn') {
        if (b.server_id != null) {
            out.server_id = b.server_id;
            out.slot = b.slot || 'awg1';
        }
        if (b.target_host && b.target_port != null) {
            out.target_host = b.target_host;
            out.target_port = b.target_port;
        }
    }
    return out;
};
