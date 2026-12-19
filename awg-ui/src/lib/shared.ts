// Copyright (c) 2026 Ivan Vasilev
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.
// Общие типы, константы и утилиты для всех вкладок панели.
import axios from 'axios';
// Поколение протокола AmneziaWG, на параметрах которого выдан vpn:// ключ.
export type AwgGen = '2' | '3.1';
// Текущая приоритетность ключа/устройства: «background» — канал занят, а он давно качает больше своей доли.
export type Priority = 'normal' | 'background';

export interface User extends Limits {
    name:          string;
    ip:            string;
    pub_key:       string;
    vpn_key:       string;
    key_gen:       AwgGen;
    online:        boolean;
    lastHandshake: number;
    rx?:           number;
    tx?:           number;
    priority?:     Priority;     // нет у awg-ctrl старше деления канала
    torrent?:      boolean;      // пытался качать торренты за последние 10 минут (при включённой блокировке)
}

// ── Лимиты времени и трафика: общие для vpn:// пользователей и sen:// мастер-ключей ──
// Всё, кроме usedBytes, может отсутствовать: панель работает и со старым awg-ctrl,
// который про лимиты ничего не знает.
export type BlockReason = 'expired' | 'traffic' | 'manual' | 'api';
export interface Limits {
    expiresAt?:         number | null;   // unix-секунды; null — срок не ограничен
    trafficLimitBytes?: number | null;   // null — трафик не ограничен
    usedBytes?:         number;          // израсходовано с последнего сброса счётчика
    remainingBytes?:    number | null;   // null — лимита нет
    blocked?:           boolean;
    blockReason?:       BlockReason | null;
    expired?:           boolean;         // отдельный флаг: срок вышел, даже если доступ ещё не закрыт
}
export interface ServerInfo {
    name:  string;
    ip:    string;
    peers: number;
    gen:   AwgGen;
    mod:   string;   // версия загруженного модуля amneziawg, из /health awg.module
    tools: string;   // версия awg-tools, из /health awg.tools
}
// На проводе (users.key_gen, /health gen) поколение — '2', человеку показываем '2.0'.
export const genLabel = (g: AwgGen): string => (g === '3.1' ? 'AWG 3.1' : 'AWG 2.0');
// Поколение, на котором работает эта версия панели: сервер ниже него (gen_outdated)
// содержимое вкладок не показывает — только экран совместимости.
export const MIN_AWG_GEN: AwgGen = '3.1';
// Ключ внешнего API в списке вкладки: открытого значения тут нет — только
// префикс, сервер хранит лишь хэш.
export interface ApiKey {
    id:         number;
    label:      string;
    prefix:     string;
    server_id:  number;        // сервер по умолчанию для /api/v1/users
    servers:    number[];      // какие серверы видит ключ
    created_at: number;
    last_used:  number | null;
}

export interface PageProps {
    token:   string;
    showMsg: (text: string) => void;
    // Целевая версия обновления для нод и релеев (см. updateTargetVersion). Не задана —
    // не знаем, есть ли куда обновляться, и кнопки обновления не показываем.
    updateTarget?: string | null;
}
// Имя панели, канал и версия приходят с сервера (GET /ui/brand; значения — из
// .env в корне проекта) — переименование и бамп версии живут в одном файле.
// Эта константа — фолбэк на время загрузки и при недоступности роута.
export const BRAND_FALLBACK = 'Forgetting';
// can_update — панель можно обновить из интерфейса (установка под root на Linux вне контейнера:
// standalone и core без VPN). Старый бэкенд поле не шлёт — считаем, что нельзя.
export interface Brand { brand: string; channel: string; version: string; can_update?: boolean }
// Ответ GET /ui/update-check (за авторизацией): есть ли релиз новее панели. latest/url — null,
// если сеть недоступна или релиз не распознан (тогда и available:false, ошибок в UI нет).
// can_update — то же, что в /ui/brand: панель можно обновить из интерфейса.
export interface UpdateCheck {
    current:    string;
    latest:     string | null;
    available:  boolean;
    url:        string | null;
    can_update: boolean;
}

export const TOKEN_KEY  = 'awg_token';
export const THEME_KEY  = 'awg_theme';
export const SERVER_KEY = 'awg_server';
export const TAB_KEY    = 'awg_tab';                          // последняя открытая вкладка
export const SETTINGS_SECTION_KEY = 'awg_settings_section';   // открытый раздел «Настроек»

// Встроенный Prometheus установлен или удалён: вкладка «Монитор» в меню есть только при нём.
// Кто узнал состояние (раздел установки, сам «Монитор») — сообщает App, тот прячет или показывает пункт.
export const announcePrometheus = (ready: boolean) =>
    window.dispatchEvent(new CustomEvent('awg:prometheus', { detail: ready }));

// Приём нод (хаб) включили/выключили из вкладки «Релеи» — App сразу обновляет
// доступность «Добавить сервер» в меню серверов, не дожидаясь опроса /ui/nodes.
export const announceHub = (ready: boolean) =>
    window.dispatchEvent(new CustomEvent('awg:hub', { detail: ready }));

// Открыть другую вкладку панели (App слушает событие). section — раздел «Настроек»: его вкладка
// читает из SETTINGS_SECTION_KEY при монтировании, поэтому пишем до перехода.
export function openTab(id: string, section?: string) {
    if (section) try { localStorage.setItem(SETTINGS_SECTION_KEY, section); } catch { /* не критично */ }
    window.dispatchEvent(new CustomEvent('awg:open-tab', { detail: id }));
}

// ── Какие вкладки показывать (Настройки → Вкладки) ──
// База — «Пользователи», «Мастер-ключи» и «Настройки» — есть всегда. Релеи, Сети,
// Ротация, Перенос, Монитор и Прокси — дополнительный функционал: оператор выключает его в
// настройках, и вкладка исчезает из меню (сайдбар и мобильный drawer). Список хранит сервер:
// GET/PUT /ui/tabs.
export const OPTIONAL_TAB_IDS = ['relays', 'networks', 'rotation', 'migrate', 'monitor', 'proxy'] as const;
export type OptionalTabId = typeof OPTIONAL_TAB_IDS[number];
export const isOptionalTabId = (id: string): id is OptionalTabId =>
    (OPTIONAL_TAB_IDS as readonly string[]).includes(id);

// Ответ сервера → список в порядке OPTIONAL_TAB_IDS. Поля enabled нет (сервер старше этой
// настройки) — считаем, что включено всё: непонятый ответ не должен прятать вкладки.
const tabList = (raw: unknown): OptionalTabId[] => {
    if (!Array.isArray(raw)) return [...OPTIONAL_TAB_IDS];
    const ids = raw.filter((x): x is string => typeof x === 'string');
    return OPTIONAL_TAB_IDS.filter(id => ids.includes(id));
};

// Кэш на одну загрузку панели: App спрашивает список при входе, раздел «Вкладки» — при открытии.
// Запрос общий; ошибка кэш сбрасывает, чтобы «Повторить» действительно сходил на сервер.
let tabsRequest: Promise<OptionalTabId[]> | null = null;
export function resetTabsCache() { tabsRequest = null; }

// fresh — перечитать с сервера (возврат в окно: список мог поменять другой оператор).
export function fetchEnabledTabs(token: string, fresh = false): Promise<OptionalTabId[]> {
    if (fresh) tabsRequest = null;
    if (!tabsRequest) {
        tabsRequest = apiFetch('GET', '/ui/tabs', token)
            .then(d => tabList(d?.enabled))
            .catch(e => { tabsRequest = null; throw e; });
    }
    return tabsRequest;
}

export async function saveEnabledTabs(token: string, enabled: OptionalTabId[]): Promise<OptionalTabId[]> {
    const d = await apiFetch('PUT', '/ui/tabs', token, { enabled });
    const saved = tabList(d?.enabled);
    tabsRequest = Promise.resolve(saved);   // следующий читатель получит уже применённое
    return saved;
}

// Список изменился (раздел «Вкладки»): App сразу перестраивает меню, не дожидаясь ответа сервера.
export const announceTabs = (enabled: OptionalTabId[]) =>
    window.dispatchEvent(new CustomEvent('awg:tabs', { detail: enabled }));

// Сервер (core или нода) в списке ServerBar: то, что отдаёт GET /ui/nodes.
export interface NodeInfo {
    id:        number;
    name:      string;
    local:     boolean;        // id 0 — локальный awg-ctrl этой же машины
    online:    boolean;
    pending:   boolean;        // нода создана, но ещё ни разу не подключалась
    last_seen: number | null;
    version:   string | null;  // версия Forgetting на сервере; null — нода ещё не подключалась или агент старше 0.3.4
    outdated?: boolean;        // старше MIN_NODE_VERSION: панель её не подключает, пока не обновят
    // Сервер можно обновить из интерфейса: у удалённой ноды — онлайн-агент прислал capability "update"
    // (обновление по WSS), у локального сервера #0 — сама панель (POST /ui/panel/update), если
    // самообновление установки доступно. У offline/pending-нод и старых агентов отсутствует или false.
    can_update?: boolean;
    // Поколение AmneziaWG сервера известно и ниже MIN_AWG_GEN: панель работает только с 3.1,
    // поэтому вкладки подменяются экраном совместимости. unknown (gen: null) сюда не попадает.
    gen_outdated?: boolean;
    health:    { server: string; ip: string; gen: AwgGen | null; peers: number; awg_up: boolean; module: string; tools: string } | null;
}

// Деление канала (GET/PUT /api/shaping на awg-ctrl сервера).
export interface ShapingStatus {
    settings:  { enabled: boolean; downMbit: number; upMbit: number; auto: boolean };
    active:    boolean;     // CAKE реально стоит на интерфейсе
    congested: boolean;
    heavy:     string[];    // IP устройств, переведённых в фоновый класс
    devices:   number;      // активных устройств в окне
    rateDown:  number;      // Мбит/с за последний тик
    rateUp:    number;
}

// Релей (awgrelay://) из списка GET /ui/relays. pending — ещё ни разу не
// подключался: только для такого можно выдать строку. Привязки выходят без
// маршрутов — серверы привязываются после подключения (пуш агенту).
export interface RelayInfo {
    id:        number;
    name:      string;
    online:    boolean;
    pending:   boolean;
    last_seen: number | null;
    version?:  string | null;
    // Онлайн-агент релея умеет обновляться по WSS (capability "update"): панель может
    // запустить обновление через POST /ui/nodes/:id/update. У offline/pending-релеев
    // и старых агентов отсутствует или false.
    can_update?: boolean;
    public_host?:   string | null;   // подтверждённый публичный адрес релея (клиентский адрес, режим «через наш релей»)
    observed_host?: string | null;   // последний IP, с которого подключался агент — подсказка для public_host
    route_error?:   string | null;   // почему последний пуш маршрутов не прошёл проверку петель/целей
    binds?:    RelayBindInput[];
}
// Пересылка релея: куда и что пересылать. listen не задан — порт цели,
// занятый другой привязкой порт панель сдвигает сама (детерминированно).
// Для vpn цель — либо server_id (канал сервера slot), либо внешняя пара
// target_host/target_port (только UDP, например Amnezia Cascade); server_id
// у внешней цели необязателен.
export interface RelayBindInput {
    kind:      'vpn' | 'hub' | 'sub' | 'ui';
    server_id?: number | null;      // только для kind 'vpn'
    listen?:    number;
    slot?:      string;             // канал сервера для vpn; пусто — awg1
    target_host?: string | null;    // внешняя цель vpn (UDP)
    target_port?: number | null;
}
// Ответ POST /ui/relays, POST /ui/relays/:id/bind и POST /ui/relays/:id/join: строка для
// `awg-ctrl join 'awgrelay://…'` на машине релея, действует час. bind у подключённого
// релея вместо join отдаёт pushed — привязки ушли агенту по пушу; binds — фактические
// привязки после сохранения (listen — реально занятый порт слушателя).
export interface RelayJoinResult {
    id:         number;
    name:       string;
    join?:      string;
    expires_in?: number;
    pushed?:    boolean;
    note?:      string;
    binds?:     RelayBindInput[];
    public_host?: string | null;
}

// Блокировка BitTorrent (GET/PUT /api/torrent на awg-ctrl сервера).
export interface TorrentStatus {
    settings: { enabled: boolean };
    active:   boolean;     // nft-таблица реально стоит
    tcp:      boolean;     // проверяется и TCP-рукопожатие (нужен свежий nftables)
    hits:     number;      // заблокированных попыток с последнего применения
    seen:     { ip: string; name: string }[];   // кто пытался за последние 10 минут
    error?:   string;
}

// MTProto-прокси (mtg) на ноде: статус из GET /api/mtproto. port 0 — прокси не поднимали.
export interface MTProtoStatus {
    port:    number;
    secret:  string;
    running: boolean;
    link?:   string;   // https://t.me/proxy?server=…&port=…&secret=…
    binary:  string;   // найденный mtg; «» — не найден (нужна установка)
    managed: boolean;  // бинарник лежит там, куда его ставит панель; только такой можно удалить
    error?:  string;
}

// «1 сервер», «3 сервера», «5 серверов»
export function serversLabel(n: number): string {
    const m10 = n % 10, m100 = n % 100;
    const word = m10 === 1 && m100 !== 11 ? 'сервер'
        : m10 >= 2 && m10 <= 4 && (m100 < 12 || m100 > 14) ? 'сервера' : 'серверов';
    return `${n} ${word}`;
}

// Минимальная версия Forgetting на ноде (в хабе — MinNodeVersion, internal/ui/nodes.go): старше — хаб
// ноду не подключает, чип версии красный; между ней и версией панели — жёлтый (просто стоит обновить).
export const MIN_NODE_VERSION = '0.5.0';

// Сравнение версий вида 0.3.3 (хвост после «-» не учитывается): <0 — a старше b.
export function cmpVersion(a: string, b: string): number {
    const pa = a.split('-')[0].split('.').map(Number), pb = b.split('-')[0].split('.').map(Number);
    for (let i = 0; i < Math.max(pa.length, pb.length); i++) {
        const d = (pa[i] || 0) - (pb[i] || 0);
        if (d) return d;
    }
    return 0;
}

// Целевая версия обновления для нод и релеев: максимум из версии панели и последнего
// релиза из /ui/update-check. Одного нет — берём другой; обоих нет — null (не знаем).
export function updateTargetVersion(
    panelVersion: string | null | undefined,
    check: UpdateCheck | null | undefined,
): string | null {
    const panel = panelVersion || null;
    const latest = check?.latest || null;
    if (!panel) return latest;
    if (!latest) return panel;
    return cmpVersion(latest, panel) > 0 ? latest : panel;
}

// Есть ли куда обновляться: true, только если обе версии известны и version старше target.
// Равно или новее — обновлять нечего, кнопка обновления не показывается.
export function needsUpdate(version: string | null | undefined, target: string | null | undefined): boolean {
    return !!version && !!target && cmpVersion(version, target) < 0;
}

// Выбранный сервер. Вкладки зовут apiFetch без явного id — заголовок X-Server-Id
// подставляется здесь; App ставит значение до смены key у вкладки, поэтому та
// перечитывает данные уже с новым сервером.
let currentServerId: number | null = null;
export const setServerId = (id: number | null) => { currentServerId = id; };
export const getServerId = () => currentServerId;

export async function apiFetch(method: string, path: string, token: string, body?: object): Promise<any> {
    const headers: Record<string, string> = { Authorization: `Bearer ${token}` };
    if (currentServerId !== null) headers['X-Server-Id'] = String(currentServerId);
    const r = await axios({ method, url: path, headers, data: body });
    return r.data;
}

// Почему запрос к серверу не удался — три разных случая, которые нельзя показывать одинаково:
//   no-core  — панель без локального awg-ctrl (404 «Локальный сервер не настроен»): тут просто нет VPN;
//   offline  — 502/504 или «Сервер недоступен»: сервер (нода) не на связи, данные могут вернуться;
//   error    — всё остальное: настоящая ошибка, обычно с тостом.
// Без этого «пусто» от «здесь нет VPN» не отличить, и вкладка врёт «Нет пользователей».
export type ApiFailure = 'no-core' | 'offline' | 'error';

export function classifyApiError(e: unknown): ApiFailure {
    const status = (e as any)?.response?.status;
    const msg = String((e as any)?.response?.data?.error ?? '').toLowerCase();
    if (status === 404 && msg.includes('локальный сервер не настроен')) return 'no-core';
    if (status === 502 || status === 504 || msg.includes('сервер недоступен') || msg.includes('сервер не ответил')) return 'offline';
    return 'error';
}

export async function vpnKeyToConf(vpnKey: string): Promise<string> {
    const b64    = vpnKey.replace('vpn://', '').replace(/-/g, '+').replace(/_/g, '/');
    const raw    = Uint8Array.from(atob(b64), c => c.charCodeAt(0));
    const stream = new Blob([raw.slice(4)]).stream().pipeThrough(new DecompressionStream('deflate'));
    const json   = await new Response(stream).text();
    const data   = JSON.parse(json);
    const awg    = data.containers[0].awg;
    try {
        const lc = JSON.parse(awg.last_config || '{}');
        return (lc.config || '')
            .replace('$PRIMARY_DNS',   data.dns1 || '1.1.1.1')
            .replace('$SECONDARY_DNS', data.dns2 || '1.0.0.1');
    } catch {
        return (awg.last_config || '')
            .replace('$PRIMARY_DNS',   data.dns1 || '1.1.1.1')
            .replace('$SECONDARY_DNS', data.dns2 || '1.0.0.1');
    }
}
export function downloadFile(filename: string, text: string) {
    const url = URL.createObjectURL(new Blob([text], { type: 'text/plain;charset=utf-8' }));
    const a   = document.createElement('a');
    a.href    = url;
    a.download = filename;
    document.body.appendChild(a);
    a.click();
    a.remove();
    URL.revokeObjectURL(url);
}
export async function copyText(text: string) {
    if (navigator.clipboard) {
        await navigator.clipboard.writeText(text);
    } else {
        const ta = document.createElement('textarea');
        ta.value = text;
        ta.style.cssText = 'position:fixed;opacity:0';
        document.body.appendChild(ta);
        ta.select();
        document.execCommand('copy');
        document.body.removeChild(ta);
    }
}
export function bytes(n: number | undefined): string {
    if (!n) return '—';
    if (n < 1024)          return n + ' B';
    if (n < 1_048_576)     return (n / 1024).toFixed(1) + ' KB';
    if (n < 1_073_741_824) return (n / 1_048_576).toFixed(1) + ' MB';
    return (n / 1_073_741_824).toFixed(2) + ' GB';
}
export function timeAgo(ts: number | undefined): string {
    if (!ts) return '—';
    const sec = Math.floor(Date.now() / 1000) - ts;
    if (sec < 60)   return sec + ' сек';
    if (sec < 3600) return Math.floor(sec / 60) + ' мин';
    return Math.floor(sec / 3600) + ' ч';
}

// ── Форматирование лимитов (вкладки «Пользователи» и «Мастер-ключи») ──
// Десятичная приставка — не «1024 ГБ», а «1 ТБ»: счётчик трафика читают глазами.
export const GB = 1024 ** 3;
export const TB = 1024 ** 4;
const pad2 = (n: number) => String(n).padStart(2, '0');
const num = (v: number): string => {
    const r = Math.round(v * 10) / 10;
    return String(r).replace('.', ',');          // русская запятая в «1,5 ТБ»
};

// Байты → «250 ГБ», «1,5 ТБ», «12 МБ»: до одного знака, единица через неразрывный пробел.
export function limitBytes(n: number | null | undefined): string {
    if (n == null || !Number.isFinite(n) || n < 0) return '—';
    if (n >= TB) return `${num(n / TB)}\u00A0ТБ`;
    if (n >= GB) return `${num(n / GB)}\u00A0ГБ`;
    return `${num(n / 1024 ** 2)}\u00A0МБ`;
}

// unix-секунды → «12.03.2027 14:30», локальное время (как в поле datetime-local).
export function limitDate(ts: number | null | undefined): string {
    if (ts == null || !Number.isFinite(ts) || ts <= 0) return '—';
    const d = new Date(ts * 1000);
    if (Number.isNaN(d.getTime())) return '—';
    return `${pad2(d.getDate())}.${pad2(d.getMonth() + 1)}.${d.getFullYear()} ${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
}

// Короткая дата для чипа «до 12.03»; год добавляется, только если он не текущий.
export function limitDay(ts: number | null | undefined): string {
    if (ts == null || !Number.isFinite(ts) || ts <= 0) return '—';
    const d = new Date(ts * 1000);
    if (Number.isNaN(d.getTime())) return '—';
    const md = `${pad2(d.getDate())}.${pad2(d.getMonth() + 1)}`;
    return d.getFullYear() === new Date().getFullYear() ? md : `${md}.${d.getFullYear()}`;
}

// «осталось 12 дней», «осталось 5 ч», «срок истёк».
export function timeLeft(ts: number | null | undefined): string {
    if (ts == null || !Number.isFinite(ts) || ts <= 0) return '';
    const sec = ts - Math.floor(Date.now() / 1000);
    if (sec <= 0) return 'срок истёк';
    if (sec < 3600) return `осталось ${Math.max(1, Math.floor(sec / 60))} мин`;
    if (sec < 86400) return `осталось ${Math.floor(sec / 3600)} ч`;
    const d = Math.floor(sec / 86400), m10 = d % 10, m100 = d % 100;
    const word = m10 === 1 && m100 !== 11 ? 'день' : m10 >= 2 && m10 <= 4 && (m100 < 12 || m100 > 14) ? 'дня' : 'дней';
    return `осталось ${d} ${word}`;
}

// unix-секунды ↔ значение <input type="datetime-local">. Пустая строка — «без ограничения»;
// некорректная дата даёт NaN, вызывающий показывает ошибку.
export function inputDate(ts: number | null | undefined): string {
    if (ts == null || !Number.isFinite(ts) || ts <= 0) return '';
    const d = new Date(ts * 1000);
    if (Number.isNaN(d.getTime())) return '';
    return `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())}T${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
}
export function parseInputDate(v: string): number | null {
    if (!v) return null;
    const t = new Date(v).getTime();
    return Number.isFinite(t) ? Math.floor(t / 1000) : NaN;
}

// Поле лимита трафика: число + единица (ГБ/ТБ). Пустое поле — «без ограничения»,
// мусор — NaN, чтобы вызывающий показал ошибку рядом с полем.
export const LIMIT_UNITS = ['ГБ', 'ТБ'] as const;
export type LimitUnit = typeof LIMIT_UNITS[number];
export const LIMIT_UNIT_BYTES: Record<LimitUnit, number> = { 'ГБ': GB, 'ТБ': TB };
export const limitUnit = (n: number | null | undefined): LimitUnit => (n != null && n >= TB ? 'ТБ' : 'ГБ');
export function limitAmount(n: number | null | undefined): string {
    if (n == null || !Number.isFinite(n) || n <= 0) return '';
    const u = limitUnit(n);
    return String(Math.round((n / LIMIT_UNIT_BYTES[u]) * 100) / 100).replace('.', ',');
}
export function parseLimitAmount(v: string, unit: LimitUnit): number | null {
    const s = v.trim().replace(',', '.');
    if (!s) return null;
    const n = Number(s);
    return Number.isFinite(n) ? Math.round(n * LIMIT_UNIT_BYTES[unit]) : NaN;
}

// «заблокирован: трафик» — одна формулировка для обеих вкладок.
export const blockText = (r?: BlockReason | null): string =>
    r === 'expired' ? 'заблокирован: срок' : r === 'traffic' ? 'заблокирован: трафик'
        : r === 'manual' ? 'заблокирован: вручную'
        : r === 'api' ? 'заблокирован: по API' : 'заблокирован';
