// Copyright (c) 2026 Ivan Vasilev
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.
import { useState, useEffect, useRef, useCallback } from 'react';
import {
    apiFetch, vpnKeyToConf, downloadFile, copyText, bytes, timeAgo, genLabel,
    limitBytes, limitDate, limitDay, timeLeft, inputDate, parseInputDate, blockText,
    LIMIT_UNITS, limitAmount, limitUnit, parseLimitAmount, TB, classifyApiError,
    type LimitUnit, type BlockReason, type User, type PageProps, type AwgGen, type ApiFailure,
} from '../../lib/shared';
import { qrDataUrl } from '../../lib/qr';
import { IcoPlus, IcoRefresh, IcoQR, IcoTrash, IcoGlobe, IcoSettings, IcoPower, IcoUsers, IcoKey } from '../../components/icons';
import PriorityChip from '../../components/PriorityChip';
import TorrentChip from '../../components/TorrentChip';
import { Dialog, LoadState, Segmented, Toolbar, type SegmentedOption } from '../../components/ui';
import MasterKeysPage from '../masterkeys';
import DateField from '../../components/DateField';
import './users.css';
import './accounts.css';
import './fab.css';

interface LimErrors { date?: string; amount?: string; general?: string }
// orig — значения, которые были в строке на момент открытия диалога. «Сохранить» без
// правок не должен ничего отправлять: раньше он затирал лимиты, которых не было в
// списке из-за merge-бага.
interface LimEdit {
    name: string; date: string; amount: string; unit: LimitUnit;
    orig: { expiresAt: number | null; trafficLimitBytes: number | null };
}

// Проверки до запроса: пусто — «без ограничения», остальное должно быть числом в разумных пределах.
const checkLimits = (e: Pick<LimEdit, 'date' | 'amount' | 'unit'>): LimErrors => {
    const errs: LimErrors = {};
    if (e.date) {
        const ts = parseInputDate(e.date);
        if (ts === null || Number.isNaN(ts)) errs.date = 'Некорректная дата';
    }
    const b = parseLimitAmount(e.amount, e.unit);
    if (b !== null) {
        if (Number.isNaN(b)) errs.amount = 'Нужно число, например 250';
        else if (b < 1024 ** 2) errs.amount = 'Минимум 1 МБ';
        else if (b > 1024 * TB) errs.amount = 'Больше 1024 ТБ не бывает';
    }
    return errs;
};

// Подсказка под полем даты: «до 12.03.2027 14:30 · осталось 12 дней» или предупреждение о прошлом.
const dateHint = (v: string): { text: string; warm?: boolean } => {
    if (!v) return { text: 'Без ограничения по сроку' };
    const ts = parseInputDate(v);
    if (ts === null || Number.isNaN(ts)) return { text: 'Дата не распознана', warm: true };
    return { text: `${limitDate(ts)} · ${timeLeft(ts)}`, warm: ts * 1000 <= Date.now() };
};
const trafficHint = (v: string, unit: LimitUnit): { text: string } => {
    const b = parseLimitAmount(v, unit);
    if (b === null) return { text: 'Без ограничения по трафику' };
    if (Number.isNaN(b) || b <= 0) return { text: 'Нужно положительное число' };
    if (b < 1024 ** 2) return { text: 'Минимум 1 МБ' };
    return { text: `= ${limitBytes(b)}` };
};

// Поля, которые приходят из /api/users/stats: лимиты, приоритет, счётчики. undefined в ответе
// значит «неизвестно», а не «снято», поэтому такие поля не затираем — ни при слиянии списка,
// ни при обновлении статистики.
const STAT_FIELDS = [
    'priority', 'torrent', 'expiresAt', 'trafficLimitBytes', 'usedBytes',
    'remainingBytes', 'blockReason', 'expired', 'blocked',
] as const;

// Свежий список из /api/users поверх прежнего: известные значения статистики доживают до
// следующего удачного /stats. Иначе перезагрузка при сбое статистики стирала бы лимиты.
function keepStats(fresh: User[], prev: User[]): User[] {
    const old = new Map(prev.map(u => [u.name, u]));
    return fresh.map(u => {
        const p = old.get(u.name);
        if (!p) return u;
        const out: User = { ...u };
        for (const k of STAT_FIELDS) {
            if (u[k] === undefined && p[k] !== undefined) (out as any)[k] = p[k];
        }
        return out;
    });
}

// Доступ закрыт: непустая причина, флаг blocked или истёкший срок. expired проверяем
// отдельно — бэкенд может не выставить blocked и оставить blockReason пустым, а ключ
// уже не работает; «онлайн» у такого читается как «подключается».
const accessReason = (x: { blocked?: boolean; blockReason?: BlockReason | null; expired?: boolean }): BlockReason | null =>
    x.blockReason ?? (x.expired ? 'expired' : x.blocked ? 'manual' : null);

// Статус в таблице и карточке: у закрытого доступа — причина блокировки, а не сетевая
// активность (одна формулировка на обе вкладки — blockText из shared).
function StatusChip({ u }: { u: User }) {
    const reason = accessReason(u);
    if (reason) return (
        <span className="chip chip--error">
            <span className="chip-dot" />{blockText(reason)}
        </span>
    );
    return (
        <span className={`chip chip--${u.online ? 'online' : 'offline'}`}>
            <span className="chip-dot" />
            {u.online
                ? 'онлайн'
                : u.lastHandshake
                    ? timeAgo(u.lastHandshake) + ' назад'
                    : 'никогда'}
        </span>
    );
}

// Лимиты пользователя: израсходовано и срок. Про блокировку говорит чип статуса —
// здесь только лимиты, чтобы не дублировать красный чип в строке.
// Капсула срока живёт в строке имени (справа от него), а не под шкалой: дата видна
// рядом с именем, как у мастер-ключей. Полная дата с временем — в подсказке.
// Всё читается защитно — старый awg-ctrl этих полей не отдаёт вовсе.
function LimitsCell({ u }: { u: User }) {
    const limit = u.trafficLimitBytes ?? null;
    const used  = u.usedBytes ?? 0;
    const hasTraffic = limit != null && limit > 0;
    const hasDate = u.expiresAt != null && u.expiresAt > 0;
    // Шкала и цвет — про трафик, а не про блокировку: красной она становится, только когда
    // лимит действительно исчерпан. Закрытый вручную при 12 из 200 ГБ — обычная полоска.
    const exhausted = hasTraffic && used >= (limit as number);
    const pct = hasTraffic ? Math.min(100, Math.round((used / (limit as number)) * 100)) : 0;
    const tone = exhausted ? ' lim-bar-fill--over' : pct >= 85 ? ' lim-bar-fill--warn' : '';
    const tip = [
        hasTraffic ? `Израсходовано ${limitBytes(used)} из ${limitBytes(limit)}` : '',
        hasDate ? `до ${limitDate(u.expiresAt)}${timeLeft(u.expiresAt) ? ` · ${timeLeft(u.expiresAt)}` : ''}` : '',
    ].filter(Boolean).join(' · ');
    if (!hasTraffic) {
        // срок без трафика показывает капсула у имени — под шкалой дублировать нечего
        return hasDate ? null : <div className="lim-cell"><span className="lim-none">без лимитов</span></div>;
    }
    return (
        <div className="lim-cell" title={tip || undefined}>
            <div className="lim-usage">
                <span className="lim-usage-text">
                    <span className={exhausted ? 'lim-used lim-used--over' : 'lim-used'}>{limitBytes(used)}</span>
                    <span className="lim-of"> из {limitBytes(limit)}</span>
                </span>
                <span className="lim-bar" role="progressbar" aria-label="Израсходовано трафика"
                    aria-valuemin={0} aria-valuemax={limit as number} aria-valuenow={Math.min(used, limit as number)}>
                    <span className={`lim-bar-fill${tone}`} style={{ width: `${pct}%` }} />
                </span>
            </div>
        </div>
    );
}

// Капсула срока: «до 29.10», справа от имени. Полная дата — в подсказке.
function WhenChip({ u }: { u: User }) {
    if (u.expiresAt == null || u.expiresAt <= 0) return null;
    const tip = `до ${limitDate(u.expiresAt)}${timeLeft(u.expiresAt) ? ` · ${timeLeft(u.expiresAt)}` : ''}`;
    return <span className="lim-when" title={tip}>до {limitDay(u.expiresAt)}</span>;
}

// Раздел «VPN-ключи» (вкладка «Пользователи»): таблица (десктоп) / карточки (мобильный)
// + модалка QR + диалог создания. Сервер-бар сверху рендерит App. Свой стейт и поллинг — здесь.
// refreshSignal — счётчик нажатий «Обновить» у переключателя разделов: реагирует только
// смонтированный раздел, поэтому скрытый список не перезагружается.
type SectionProps = PageProps & { refreshSignal: number };

function VpnKeysPage({ token, showMsg, refreshSignal }: SectionProps) {
    const [users, setUsers]     = useState<User[]>([]);
    // Почему списка нет: 'no-core' — здесь нет VPN, 'offline' — сервер не на связи,
    // 'error' — настоящая ошибка. null — всё в порядке. Без этого «пусто» от «нет VPN»
    // не отличить и вкладка врёт «Нет пользователей».
    const [fail, setFail]             = useState<ApiFailure | null>(null);
    const [loadedOnce, setLoadedOnce] = useState(false);
    const [loadedAt, setLoadedAt]     = useState(0);
    const [statsDown, setStatsDown]   = useState(false);
    const [newName, setNewName] = useState('');
    const [creating, setCreating] = useState(false);
    // Диалог создания: FAB только открывает его, поэтому случайный клик больше не заводит
    // пользователя. Срок и лимит трафика задаются сразу — те же поля и проверки, что
    // в «Лимитах»; пустое поле значит «без ограничения».
    const [newOpen, setNewOpen] = useState(false);
    const [newDate, setNewDate]   = useState('');
    const [newAmount, setNewAmount] = useState('');
    const [newUnit, setNewUnit]   = useState<LimitUnit>('ГБ');
    const [newErr, setNewErr]     = useState<string | null>(null);   // имя и ответ сервера
    const [newLimErr, setNewLimErr] = useState<LimErrors>({});       // срок и трафик по полям
    // Открыт календарь срока: Esc в нём закрывает только поповер, а не весь диалог.
    const [newDateOpen, setNewDateOpen] = useState(false);
    const [qrModal, setQrModal] = useState<{ name: string; dataUrl: string; vpnKey: string } | null>(null);
    // Диалог «Лимиты…»: поля хранятся строками (пусто — без ограничения), состояние
    // блокировки и счётчик читаются из самого пользователя — после reload они свежие.
    const [lim, setLim]       = useState<LimEdit | null>(null);
    const [limErr, setLimErr] = useState<LimErrors>({});
    const [limBusy, setLimBusy] = useState(false);
    // Открыт календарь срока: Esc в нём закрывает только поповер, а не весь диалог.
    const [dateOpen, setDateOpen] = useState(false);
    // Поколение, на котором сейчас работает интерфейс. Ключи, выданные на другом
    // поколении, уже не подключатся — их надо перевыпустить. null — сервер не сообщил
    // поколение: тогда ничего не помечаем, чтобы не объявить рабочие ключи чужими.
    const [serverGen, setServerGen] = useState<AwgGen | null>(null);
    const statsRef              = useRef<ReturnType<typeof setInterval> | null>(null);
    const nameRef               = useRef<HTMLInputElement | null>(null);
    // Куда вернуть фокус после закрытия диалога: сам FAB (у поля autoFocus, поэтому
    // «предыдущий активный элемент» внутри модалки — это уже поле, а не кнопка).
    const fabRef                = useRef<HTMLButtonElement | null>(null);
    // Последний обработанный сигнал обновления: монтирование раздела не считается нажатием.
    const lastRefresh           = useRef(refreshSignal);
    const stale                 = serverGen ? users.filter(u => u.key_gen !== serverGen) : [];
    const noCore                = fail === 'no-core';
    // Список показываем, только когда он действительно загружен: при «сервер не на связи»
    // остаётся последний удачный, при «здесь нет VPN» — ничего.
    const showList              = !noCore && (loadedOnce || fail === null);

    // Слияние /api/users/stats с уже загруженным списком. Вынесено отдельно, чтобы
    // stats можно было тянуть параллельно с /api/users, а не третьим запросом подряд.
    const applyStats = useCallback((data: any) => {
        setStatsDown(false);
        setUsers(prev => prev.map(u => {
            const s = (data.users as User[] ?? []).find(x => x.name === u.name);
            if (!s) return u;
            // Лимиты живут только в /stats (старый /api/users их не отдаёт вовсе), поэтому
            // переносим их целиком — но лишь те, что пришли: undefined не должен стереть
            // известное значение, иначе строка навсегда «без лимитов».
            const out: User = {
                ...u,
                online: s.online, lastHandshake: s.lastHandshake, rx: s.rx, tx: s.tx,
            };
            for (const k of STAT_FIELDS) {
                if (s[k] !== undefined) (out as any)[k] = s[k];
            }
            return out;
        }));
    }, []);

    const loadStats = useCallback(async (tok: string) => {
        try {
            applyStats(await apiFetch('GET', '/api/users/stats', tok));
        } catch { setStatsDown(true); }
    }, [applyStats]);

    const loadUsers = useCallback(async (tok: string) => {
        // Один /ui/overview вместо трёх запросов: панель собирает /health, /api/users и
        // /api/users/stats, а к ноде уходит один WSS-пакет req_batch. Раньше экран ждал
        // три последовательных round-trip'а; теперь — один.
        let ov: any;
        try {
            ov = await apiFetch('GET', '/ui/overview', tok);
        } catch (e: any) {
            const why = classifyApiError(e);
            setFail(why);
            if (why === 'no-core') setUsers([]);
            if (why === 'error') showMsg('Ошибка загрузки');
            return;
        }
        const part = (p: any) => p && typeof p.status === 'number'
            ? p : { status: 502, data: { error: 'Сервер недоступен' } };
        const u = part(ov?.users);
        const h = part(ov?.health);
        const s = part(ov?.stats);
        if (u.status >= 400) {
            const why = classifyApiError({ response: { status: u.status, data: u.data } } as any);
            setFail(why);
            if (why === 'no-core') setUsers([]);
            if (why === 'error') showMsg('Ошибка загрузки');
            return;
        }
        setUsers(prev => keepStats(u.data?.users ?? [], prev));
        setFail(null);
        setLoadedOnce(true);
        setLoadedAt(Date.now());
        if (h.status < 400) setServerGen(h.data?.gen ?? null);
        if (s.status < 400) applyStats(s.data);
        else setStatsDown(true);
    }, [applyStats, showMsg]);

    // Пересобирает vpn:// ключи всех пользователей на текущих параметрах интерфейса.
    // IP и ключевая пара сохраняются, но клиентам нужно заново импортировать ключ.
    const reissueKeys = useCallback(async () => {
        if (!serverGen) return;
        if (!confirm(
            `Перевыпустить ключи (${stale.length} шт.) на поколении ${genLabel(serverGen)}?\n\n` +
            'Старые ключи перестанут работать — всем придётся импортировать ключ заново.',
        )) return;
        try {
            const r = await apiFetch('POST', '/api/users/reissue', token);
            showMsg(`Перевыпущено: ${r.reissued} из ${r.total}`);
            await loadUsers(token);
        } catch {
            showMsg('Не удалось перевыпустить ключи');
        }
    }, [stale.length, serverGen, token, loadUsers, showMsg]);

    // Создание живёт в диалоге: FAB только открывает его. Каждое открытие — с чистого листа,
    // чтобы прошлое имя, срок и ошибки не всплывали снова.
    const resetCreate = useCallback(() => {
        setNewName(''); setNewDate(''); setNewAmount(''); setNewUnit('ГБ');
        setNewErr(null); setNewLimErr({}); setNewDateOpen(false);
    }, []);

    const openCreate = useCallback(() => {
        if (noCore) return;
        resetCreate();
        setNewOpen(true);
    }, [noCore, resetCreate]);

    // Пока запрос в пути, диалог не закрываем: иначе ошибка останется невидимой, а
    // пользователь всё равно создастся. Esc и клик по подложке в это время тоже не закрывают.
    const closeCreate = useCallback(() => {
        if (creating) return;
        setNewOpen(false);
        setNewErr(null);
        setNewLimErr({});
        setNewDateOpen(false);
    }, [creating]);

    const createUser = useCallback(async () => {
        if (creating) return;                       // повторный клик/Enter, пока запрос в пути, ничего не создаёт
        // Сначала проверяем всё, что уйдёт на сервер: имя, потом срок и лимит. Пустое имя —
        // не ошибка сервера, поэтому говорим об этом на месте и ведём к полю.
        const name = newName.trim();
        const errs = checkLimits({ date: newDate, amount: newAmount, unit: newUnit });
        const bad = !name || !!errs.date || !!errs.amount;
        setNewLimErr(errs);
        setNewErr(name ? null : 'Введите имя пользователя');
        if (bad) { if (!name) nameRef.current?.focus(); return; }

        const expiresAt = parseInputDate(newDate);
        const trafficLimitBytes = parseLimitAmount(newAmount, newUnit);
        const hasLimits = expiresAt !== null || trafficLimitBytes !== null;

        setCreating(true);
        try {
            const u = await apiFetch('POST', '/api/users', token, { name });
            if (u?.error) { setNewErr(u.error); return; }

            if (hasLimits) {
                try {
                    await apiFetch('PUT', `/api/users/${encodeURIComponent(name)}/limits`, token, {
                        expires_at: expiresAt,
                        traffic_limit_bytes: trafficLimitBytes,
                    });
                } catch {
                    // Пользователь уже заведён: повторный POST дал бы 409, поэтому закрываем
                    // окно, обновляем список и честно говорим, где добрать лимиты.
                    setNewOpen(false);
                    resetCreate();
                    showMsg('Пользователь создан, лимиты не сохранены — откройте «Лимиты»');
                    await loadUsers(token);
                    return;
                }
            }

            setNewOpen(false);
            resetCreate();
            showMsg('Создан: ' + name);
            await loadUsers(token);
        } catch (e: any) {
            // Ошибку показываем в диалоге: имя остаётся на месте, можно поправить и повторить
            setNewErr(e?.response?.data?.error ?? 'Не удалось создать пользователя');
        } finally {
            setCreating(false);
        }
    }, [newName, newDate, newAmount, newUnit, creating, token, loadUsers, showMsg, resetCreate]);

    // «Обновить» у переключателя разделов: сигнал приходит из UsersPage. Начальное значение
    // берём в ref, поэтому первое монтирование (оно и так грузит список) не считается нажатием.
    useEffect(() => {
        if (refreshSignal <= lastRefresh.current) return;
        lastRefresh.current = refreshSignal;
        loadUsers(token);
    }, [refreshSignal, token, loadUsers]);

    const deleteUser = useCallback(async (name: string) => {
        if (!confirm('Удалить ' + name + '?')) return;
        await apiFetch('DELETE', '/api/users/' + name, token);
        showMsg('Удалён: ' + name);
        await loadUsers(token);
    }, [token, loadUsers, showMsg]);

    const showQR = useCallback(async (name: string) => {
        try {
            const u       = await apiFetch('POST', '/api/users/' + name, token);
            const vpnKey  = u.vpn_key ?? '';
            // errorCorrectionLevel 'L' (а не 'H'): ключ vpn:// длинный (~1.3 КБ),
            // при 'H' ёмкость QR падает до ~1273 байт и кодирование падает.
            setQrModal({ name, dataUrl: qrDataUrl(vpnKey, 'L'), vpnKey });
        } catch {
            showMsg('Не удалось сгенерировать QR-код');
        }
    }, [token, showMsg]);

    // ── Лимиты: диалог, быстрые действия ──
    const openLimits = useCallback((u: User) => {
        const date = inputDate(u.expiresAt), amount = limitAmount(u.trafficLimitBytes), unit = limitUnit(u.trafficLimitBytes);
        setLim({
            name: u.name, date, amount, unit,
            // Снимок того, что уйдёт на сервер при нетронутых полях: сравниваем «до/после»
            // по одним и тем же преобразованиям, поэтому «Сохранить» без правок — no-op.
            orig: { expiresAt: parseInputDate(date), trafficLimitBytes: parseLimitAmount(amount, unit) },
        });
        setLimErr({});
        setDateOpen(false);
    }, []);
    const closeLimits = useCallback(() => { setLim(null); setLimErr({}); }, []);

    const saveLimits = useCallback(async () => {
        if (!lim) return;
        const errs = checkLimits(lim);
        if (errs.date || errs.amount) { setLimErr(errs); return; }
        // Шлём только изменившиеся поля: PUT трактует null как «снять ограничение», и
        // лишний ключ стёр бы то, чего оператор не касался (в т.ч. лимит, не доехавший
        // до списка). Ничего не изменилось — закрываем без запроса и без тоста.
        const expiresAt = parseInputDate(lim.date);
        const trafficLimitBytes = parseLimitAmount(lim.amount, lim.unit);
        const body: Record<string, number | null> = {};
        if (expiresAt !== lim.orig.expiresAt) body.expires_at = expiresAt;
        if (trafficLimitBytes !== lim.orig.trafficLimitBytes) body.traffic_limit_bytes = trafficLimitBytes;
        if (!('expires_at' in body) && !('traffic_limit_bytes' in body)) { closeLimits(); return; }
        setLimBusy(true); setLimErr({});
        try {
            await apiFetch('PUT', `/api/users/${encodeURIComponent(lim.name)}/limits`, token, body);
            showMsg('Лимиты сохранены');
            closeLimits();
            await loadUsers(token);
        } catch (e: any) {
            const d = e?.response?.data ?? {};
            setLimErr({
                general: d.error ?? 'Не удалось сохранить лимиты',
                date: d.errors?.expires_at, amount: d.errors?.traffic_limit_bytes,
            });
        } finally { setLimBusy(false); }
    }, [lim, token, showMsg, closeLimits, loadUsers]);

    // Блокировка и сброс счётчика применяются сразу, без «Сохранить».
    const limAct = useCallback(async (path: string, ok: string) => {
        if (!lim) return;
        setLimBusy(true); setLimErr({});
        try {
            await apiFetch('POST', `/api/users/${encodeURIComponent(lim.name)}/${path}`, token);
            showMsg(ok);
            await loadUsers(token);
        } catch (e: any) {
            setLimErr({ general: e?.response?.data?.error ?? 'Ошибка запроса' });
        } finally { setLimBusy(false); }
    }, [lim, token, showMsg, loadUsers]);

    // Данные для диалога берём из списка: после сброса счётчика они обновятся сами.
    const limUser = lim ? users.find(u => u.name === lim.name) ?? null : null;
    const limReason = limUser
        ? limUser.blockReason ?? (limUser.expired ? 'expired' : limUser.blocked ? 'manual' : null)
        : null;
    const limBusyNow = !!limUser?.blocked || !!limUser?.expired;

    // Загрузить пользователей и запустить поллинг статистики, пока вкладка открыта.
    useEffect(() => {
        if (!token) return;
        loadUsers(token);
        statsRef.current = setInterval(() => loadStats(token), 60_000);
        return () => { if (statsRef.current) clearInterval(statsRef.current); };
    }, [token, loadUsers, loadStats]);

    return (
        <>
            {/* Поле имени и «Обновить» ушли из тулбара: создание — в диалоге FAB, обновление —
                кнопкой у переключателя разделов. Здесь остаётся только перевыпуск ключей,
                поэтому тулбар появляется, лишь когда есть что перевыпустить. */}
            {!noCore && stale.length > 0 && (
                <Toolbar ariaLabel="Действия со всеми ключами">
                    <div className="toolbar-btns">
                        <button className="btn btn--danger" onClick={reissueKeys}>
                            <IcoRefresh /> Перевыпустить ключи ({stale.length})
                        </button>
                    </div>
                </Toolbar>
            )}

            {/* Состояние вместо списка: «здесь нет VPN», «сервер не на связи», сбой загрузки.
                «Нет пользователей» говорим, только когда сервер правда ответил пустым списком. */}
            {fail === 'no-core' && (
                <LoadState
                    title="На этом сервере нет VPN (панель без awg-ctrl)."
                    text="Выберите сервер в шапке — пользователи живут на нодах. Ничего не сломано: локальный awg-ctrl на этой панели просто не запущен."
                />
            )}
            {fail === 'offline' && (
                <LoadState
                    tone="warm"
                    title="Сервер не на связи"
                    text={users.length
                        ? `Показан последний загруженный список${loadedAt && Date.now() - loadedAt >= 60_000 ? ` — ${timeAgo(Math.floor(loadedAt / 1000))} назад` : ''}.`
                        : 'Список пользователей сейчас недоступен — сервер не отвечает.'}
                    actions={
                        <button className="btn btn--tonal" onClick={() => loadUsers(token)}>
                            <IcoRefresh /> Повторить
                        </button>
                    }
                />
            )}
            {fail === 'error' && !loadedOnce && (
                <LoadState
                    title="Не удалось загрузить список"
                    text="Сервер ответил ошибкой — можно попробовать ещё раз."
                    actions={
                        <button className="btn btn--tonal" onClick={() => loadUsers(token)}>
                            <IcoRefresh /> Повторить
                        </button>
                    }
                />
            )}
            {fail === 'error' && loadedOnce && (
                <p className="load-note" role="status">Список не обновился — показан последний загруженный.</p>
            )}
            {/* Статистика не пришла, а список рабочий: тихая пометка, без тоста и без потери строк. */}
            {statsDown && users.length > 0 && (
                <p className="load-note" role="status">Счётчики трафика недоступны</p>
            )}

            {showList && (<>
            <div className="table-card">
                <table className="users-table">
                    <thead>
                        <tr>
                            <th>#</th>
                            <th>Статус</th>
                            <th>Приоритет</th>
                            <th>Имя</th>
                            <th>IP</th>
                            <th>↓ rx</th>
                            <th>↑ tx</th>
                            <th></th>
                        </tr>
                    </thead>
                    <tbody>
                        {users.length === 0 ? (
                            <tr><td colSpan={8} className="empty">Нет пользователей</td></tr>
                        ) : users.map((u, i) => (
                            <tr key={u.name}>
                                <td className="td-num">{i + 1}</td>
                                <td><StatusChip u={u} /></td>
                                <td><span className="user-chips"><PriorityChip priority={u.priority} torrent={u.torrent} /><TorrentChip torrent={u.torrent} /></span></td>
                                <td>
                                    <span className="user-name-cell">
                                        <span className="user-name-line">
                                            <span className="user-name-text">{u.name}</span>
                                            {serverGen && u.key_gen !== serverGen && (
                                                <span
                                                    className="tip-wrap user-gen"
                                                    data-tip={`Ключ выдан на ${genLabel(u.key_gen)}, сервер работает на ${genLabel(serverGen)}`}
                                                >
                                                    <span className="chip chip--error">
                                                        <span className="chip-dot" />
                                                        {genLabel(u.key_gen)}
                                                    </span>
                                                </span>
                                            )}
                                            <WhenChip u={u} />
                                        </span>
                                        <LimitsCell u={u} />
                                    </span>
                                </td>
                                <td className="td-mono">{u.ip}</td>
                                <td>{bytes(u.rx)}</td>
                                <td>{bytes(u.tx)}</td>
                                <td className="td-actions">
                                    <div className="actions">
                                        <button
                                            className="btn-icon"
                                            title="Лимиты…"
                                            aria-label="Лимиты"
                                            onClick={() => openLimits(u)}
                                        ><IcoSettings /></button>
                                        <button
                                            className="btn-icon"
                                            title="QR-код vpn://"
                                            onClick={() => showQR(u.name)}
                                        ><IcoQR /></button>
                                        <button
                                            className="btn-icon btn-icon--danger"
                                            title="Удалить"
                                            onClick={() => deleteUser(u.name)}
                                        ><IcoTrash /></button>
                                    </div>
                                </td>
                            </tr>
                        ))}
                    </tbody>
                </table>
            </div>

            <div className="user-cards-list">
                <p className="users-count">{users.length} пользователей</p>
                {users.length === 0 ? (
                    <p className="empty-cards">Нет пользователей</p>
                ) : users.map((u, i) => (
                    <div className="user-card" key={u.name}>
                        <div className="user-card-header">
                            <div className="user-card-title">
                                <span className="user-card-num">#{i + 1}</span>
                                <span className="user-card-name">{u.name}</span>
                                {serverGen && u.key_gen !== serverGen && (
                                    <span className="chip chip--error">
                                        <span className="chip-dot" />
                                        {genLabel(u.key_gen)}
                                    </span>
                                )}
                                <WhenChip u={u} />
                            </div>
                            <StatusChip u={u} />
                        </div>
                        <div className="user-card-ip">
                            <IcoGlobe />
                            <span className="user-card-ip-text">{u.ip}</span>
                            <PriorityChip priority={u.priority} torrent={u.torrent} />
                            <TorrentChip torrent={u.torrent} />
                        </div>
                        <LimitsCell u={u} />
                        <div className="user-card-metrics">
                            <div className="metric-block">
                                <span className="metric-label">↓ rx</span>
                                <span className="metric-value">{bytes(u.rx)}</span>
                            </div>
                            <div className="metric-block">
                                <span className="metric-label">↑ tx</span>
                                <span className="metric-value">{bytes(u.tx)}</span>
                            </div>
                        </div>
                        <div className="user-card-actions">
                            <button
                                className="btn btn--outline"
                                aria-label="QR-код"
                                onClick={() => showQR(u.name)}
                            ><IcoQR /> QR</button>
                            <button
                                className="btn btn--outline"
                                onClick={() => openLimits(u)}
                            ><IcoSettings /> Лимиты</button>
                            <button
                                className="btn btn--danger btn--sq"
                                aria-label="Удалить"
                                onClick={() => deleteUser(u.name)}
                            ><IcoTrash /></button>
                        </div>
                    </div>
                ))}
            </div>
            </>)}

            {qrModal && (
                <Dialog
                    onClose={() => setQrModal(null)}
                    bare
                    className="qr-card"
                    scrimClassName="qr-backdrop"
                    label={`QR-код ${qrModal.name}`}
                >
                    <p className="qr-name">{qrModal.name}</p>
                    <img
                        className="qr-img"
                        src={qrModal.dataUrl}
                        alt="QR"
                        title="Нажми чтобы скопировать vpn:// ключ"
                        onClick={async () => { await copyText(qrModal.vpnKey); showMsg('Ключ скопирован'); }}
                    />
                    <p className="qr-hint">Отсканируй в AmneziaVPN · нажми на QR чтобы скопировать</p>
                    <div className="qr-actions">
                        <button className="btn btn--text" onClick={() => setQrModal(null)}>Закрыть</button>
                        <button className="btn btn--tonal" onClick={async () => {
                            try {
                                const conf = await vpnKeyToConf(qrModal.vpnKey);
                                const safe = qrModal.name.replace(/[\/\\:*?"<>|]+/g, '_').trim() || 'awg';
                                downloadFile(safe + '.conf', conf);
                                showMsg('Конфиг скачан');
                            } catch { showMsg('Не удалось декодировать ключ'); }
                        }}>Скачать .conf</button>
                    </div>
                </Dialog>
            )}

            {lim && (() => {
                const dh = dateHint(lim.date), th = trafficHint(lim.amount, lim.unit);
                const used = limUser?.usedBytes ?? 0;
                const limit = limUser?.trafficLimitBytes ?? null;
                return (
                    <Dialog
                        onClose={closeLimits}
                        closeOnEscape={!dateOpen}
                        labelledBy="lim-title"
                        className="lim-dialog"
                    >
                            <h3 className="ui-dialog-title" id="lim-title">Лимиты · {lim.name}</h3>
                            <p className="ui-dialog-hint">Пустое поле — без ограничения. Блокировка и сброс счётчика применяются сразу.</p>

                            <div className="lim-field">
                                <label className="lim-label" htmlFor="lim-date">Действует до</label>
                                <DateField
                                    id="lim-date"
                                    value={lim.date}
                                    invalid={!!limErr.date}
                                    describedBy="lim-date-hint"
                                    onOpenChange={setDateOpen}
                                    onChange={date => {
                                        setLim(v => v && { ...v, date });
                                        setLimErr(v => ({ ...v, date: undefined }));
                                    }}
                                />
                                {limErr.date
                                    ? <span className="lim-err" id="lim-date-hint">{limErr.date}</span>
                                    : <span className={`lim-hint${dh.warm ? ' lim-hint--warm' : ''}`} id="lim-date-hint">{dh.text}</span>}
                            </div>

                            <div className="lim-field">
                                <label className="lim-label" htmlFor="lim-amount">Лимит трафика</label>
                                <div className="lim-traffic">
                                    <input id="lim-amount" className="field lim-amount" type="number" min={0} step="any" inputMode="decimal"
                                        placeholder="без ограничения" value={lim.amount}
                                        onChange={e => {
                                            const amount = e.target.value;
                                            setLim(v => v && { ...v, amount });
                                            setLimErr(v => ({ ...v, amount: undefined }));
                                        }} />
                                    <select className="field lim-unit" value={lim.unit} aria-label="Единица лимита"
                                        onChange={e => setLim(v => v && { ...v, unit: e.target.value as LimitUnit })}>
                                        {LIMIT_UNITS.map(x => <option key={x} value={x}>{x}</option>)}
                                    </select>
                                </div>
                                {limErr.amount
                                    ? <span className="lim-err">{limErr.amount}</span>
                                    : <span className="lim-hint">{th.text}</span>}
                            </div>

                            <div className="lim-now">
                                <span className="lim-now-title">
                                    Израсходовано {limitBytes(used)}{limit != null ? ` из ${limitBytes(limit)}` : ''}
                                </span>
                                <span className="lim-now-sub">
                                    {limBusyNow ? blockText(limReason) : 'Доступ открыт'}
                                    {limUser?.remainingBytes != null ? ` · осталось ${limitBytes(limUser.remainingBytes)}` : ''}
                                </span>
                            </div>

                            <div className="lim-quick">
                                <button className="btn btn--outline" onClick={() => limAct('usage/reset', 'Счётчик сброшен')} disabled={limBusy}>
                                    <IcoRefresh /> Сбросить счётчик
                                </button>
                                {/* Кнопка есть при любой причине: разблокировка снимает и api-блокировку,
                                    а подпись причины уже стоит строкой выше (blockText). */}
                                {limBusyNow ? (
                                    <button className="btn btn--tonal" onClick={() => limAct('unblock', 'Доступ открыт')} disabled={limBusy}>
                                        <IcoPower /> Разблокировать
                                    </button>
                                ) : (
                                    <button className="btn btn--danger" onClick={() => limAct('block', 'Пользователь заблокирован')} disabled={limBusy}>
                                        <IcoPower /> Заблокировать
                                    </button>
                                )}
                            </div>

                            {limErr.general && !limErr.date && !limErr.amount && (
                                <p className="lim-err lim-err--general" role="alert">{limErr.general}</p>
                            )}

                            <div className="ui-dialog-actions">
                                <button className="btn btn--text" onClick={closeLimits}>Отмена</button>
                                <button className="btn btn--primary" onClick={saveLimits} disabled={limBusy}>Сохранить</button>
                            </div>
                    </Dialog>
                );
            })()}

            {/* Создание — диалогом из FAB: сам FAB только открывает окно, поэтому случайный
                клик больше не заводит пользователя с именем из поля. На телефоне Dialog
                сам становится нижним листом. Пока идёт запрос, окно не закрывается. */}
            {newOpen && (() => {
                const dh = dateHint(newDate), th = trafficHint(newAmount, newUnit);
                return (
                    <Dialog
                        onClose={closeCreate}
                        labelledBy="user-new-title"
                        describedBy="user-new-hint"
                        closeOnEscape={!creating && !newDateOpen}
                        closeOnScrim={!creating}
                        className="user-new-dialog"
                        returnFocusTo={fabRef.current}
                    >
                        <h3 className="ui-dialog-title" id="user-new-title">Новый пользователь</h3>
                        <p className="ui-dialog-hint" id="user-new-hint">
                            Ключ выдаётся сразу. Срок и трафик можно не задавать — тогда ограничений нет.
                        </p>

                        <div className="lim-field">
                            <label className="lim-label" htmlFor="user-new-name">Имя пользователя</label>
                            <input
                                id="user-new-name"
                                ref={nameRef}
                                className="field"
                                placeholder="например anna"
                                autoFocus
                                value={newName}
                                disabled={creating}
                                aria-invalid={newErr ? true : undefined}
                                aria-describedby={newErr ? 'user-new-err' : undefined}
                                onChange={e => { setNewName(e.target.value); setNewErr(null); }}
                                onKeyDown={e => {
                                    if (e.key !== 'Enter') return;
                                    e.preventDefault();
                                    createUser();
                                }}
                            />
                            {newErr && <span className="lim-err" id="user-new-err" role="alert">{newErr}</span>}
                        </div>

                        <div className="lim-field">
                            <label className="lim-label" htmlFor="user-new-date">Действует до</label>
                            <DateField
                                id="user-new-date"
                                value={newDate}
                                invalid={!!newLimErr.date}
                                describedBy="user-new-date-hint"
                                onOpenChange={setNewDateOpen}
                                onChange={date => {
                                    setNewDate(date);
                                    setNewLimErr(v => ({ ...v, date: undefined }));
                                }}
                            />
                            {newLimErr.date
                                ? <span className="lim-err" id="user-new-date-hint">{newLimErr.date}</span>
                                : <span className={`lim-hint${dh.warm ? ' lim-hint--warm' : ''}`} id="user-new-date-hint">{dh.text}</span>}
                        </div>

                        <div className="lim-field">
                            <label className="lim-label" htmlFor="user-new-amount">Лимит трафика</label>
                            <div className="lim-traffic">
                                <input
                                    id="user-new-amount"
                                    className="field lim-amount"
                                    type="number" min={0} step="any" inputMode="decimal"
                                    placeholder="без ограничения"
                                    value={newAmount}
                                    disabled={creating}
                                    onChange={e => {
                                        setNewAmount(e.target.value);
                                        setNewLimErr(v => ({ ...v, amount: undefined }));
                                    }}
                                    onKeyDown={e => {
                                        if (e.key !== 'Enter') return;
                                        e.preventDefault();
                                        createUser();
                                    }}
                                />
                                <select className="field lim-unit" value={newUnit} aria-label="Единица лимита"
                                    disabled={creating}
                                    onChange={e => setNewUnit(e.target.value as LimitUnit)}>
                                    {LIMIT_UNITS.map(x => <option key={x} value={x}>{x}</option>)}
                                </select>
                            </div>
                            {newLimErr.amount
                                ? <span className="lim-err">{newLimErr.amount}</span>
                                : <span className="lim-hint">{th.text}</span>}
                        </div>

                        <div className="ui-dialog-actions">
                            <button className="btn btn--text" onClick={closeCreate} disabled={creating}>Отмена</button>
                            <button className="btn btn--primary" onClick={createUser} disabled={creating} aria-busy={creating || undefined}>
                                {creating && <span className="spin" aria-hidden="true" />}
                                {creating ? 'Создаём…' : 'Создать'}
                            </button>
                        </div>
                    </Dialog>
                );
            })()}

            {/* Отступ под FAB: последняя строка списка и её кнопки не прячутся за кнопкой.
                Пустой блок, потому что список — это фрагмент из таблицы/карточек. */}
            <div className="fab-pad" aria-hidden="true" />

            {/* Плавающая кнопка всегда под рукой, в том числе когда список длинный и шапка
                уехала вверх. Открывает диалог создания; disabled при «здесь нет VPN» —
                пользователей там не завести. */}
            <button
                type="button"
                className="fab"
                ref={fabRef}
                onClick={openCreate}
                disabled={noCore}
                aria-haspopup="dialog"
                aria-label="Создать пользователя"
                title={noCore ? 'Здесь нет VPN — пользователей не создать' : 'Создать пользователя'}
            >
                <IcoPlus />
                <span className="fab-text">Создать</span>
            </button>
        </>
    );
}

// Вкладка «Пользователи» — одна кнопка меню на два раздела: VPN-ключи (бывшая вкладка
// users) и мастер-ключи (бывшая отдельная вкладка masterkeys). Оба раздела — прежние
// страницы целиком со своими тулбарами; здесь только переключатель над ними.
// Маршрут masterkeys по-прежнему открывает мастер-ключи напрямую, без сегментов.
type AccountsView = 'vpn' | 'master';

const ACCOUNTS_VIEWS: SegmentedOption<AccountsView>[] = [
    { value: 'vpn', label: 'VPN-ключи', icon: <IcoUsers /> },
    { value: 'master', label: 'Мастер-ключи', icon: <IcoKey /> },
];

export default function UsersPage({ token, showMsg }: PageProps) {
    // view — что выбрано (по нему едет пилюля), shown — что уже стоит в DOM.
    // Разделы размонтируются и монтируются заново: у каждого свой поллинг и свой стейт,
    // а «уход» старого успевает доиграть до подмены.
    const [view, setView]   = useState<AccountsView>('vpn');
    const [shown, setShown] = useState<AccountsView>('vpn');
    const [leaving, setLeaving] = useState(false);
    const swapTimer = useRef<number | null>(null);
    // «Обновить» у переключателя: одна кнопка на два раздела. Счётчик — сигнал активному
    // разделу; в DOM живёт только показанный, поэтому скрытый список не перезагружается.
    const [refreshSignal, setRefreshSignal] = useState(0);
    const refreshActive = useCallback(() => setRefreshSignal(n => n + 1), []);
    // «Серверы для всех» — действие мастер-ключей, но живёт рядом с «Обновить» в шапке.
    // Раздел сам сообщает, есть ли что менять (ключи и серверы загружены), и владеет окном.
    const [bulkOpen, setBulkOpen] = useState(false);
    const [bulkAvailable, setBulkAvailable] = useState(false);

    useEffect(() => () => { if (swapTimer.current) window.clearTimeout(swapTimer.current); }, []);

    const select = (next: AccountsView) => {
        if (next === view) return;
        if (next !== 'master') { setBulkOpen(false); setBulkAvailable(false); }
        setView(next);
        if (swapTimer.current) { window.clearTimeout(swapTimer.current); swapTimer.current = null; }
        // Вернулись к тому, что на экране, — не мигаем пустотой, просто отменяем уход
        if (next === shown) { setLeaving(false); return; }
        // Без анимации (reduce motion) подменяем сразу: ждать 120 мс пустого места незачем
        if (window.matchMedia?.('(prefers-reduced-motion: reduce)').matches) {
            setLeaving(false);
            setShown(next);
            return;
        }
        setLeaving(true);
        swapTimer.current = window.setTimeout(() => {
            swapTimer.current = null;
            setShown(next);
            setLeaving(false);
        }, 120);
    };

    return (
        <div className="accounts">
            <div className="accounts-head">
                <Segmented<AccountsView>
                    className="accounts-seg-ctl"
                    value={view}
                    options={ACCOUNTS_VIEWS}
                    onChange={select}
                    ariaLabel="Раздел: VPN-ключи или мастер-ключи"
                />
                <div className="accounts-actions">
                    {/* Действие мастер-ключей — в одном ряду с «Обновить», пока раздел открыт
                        и есть ключи с серверами. На узком экране остаётся одна иконка. */}
                    {view === 'master' && bulkAvailable && (
                        <button
                            type="button"
                            className="btn btn--tonal accounts-bulk"
                            onClick={() => setBulkOpen(true)}
                            aria-label="Серверы для всех"
                            title="Добавить или убрать серверы у всех мастер-ключей сразу"
                        >
                            <IcoSettings />
                            <span className="accounts-bulk-text">Серверы для всех</span>
                        </button>
                    )}
                    {/* Одна кнопка на оба раздела: обновляет тот, что открыт. Ширина не зависит
                        от содержимого сегментов, поэтому при переключении она не прыгает. */}
                    <button
                        type="button"
                        className="btn btn--tonal accounts-refresh"
                        onClick={refreshActive}
                        aria-label="Обновить"
                    >
                        <IcoRefresh />
                        <span className="accounts-refresh-text">Обновить</span>
                    </button>
                </div>
            </div>
            <div className="accounts-body" aria-busy={leaving || undefined}>
                <div
                    className={`accounts-panel${leaving ? ' accounts-panel--out' : ''}`}
                    key={shown}
                >
                    {shown === 'vpn'
                        ? <VpnKeysPage token={token} showMsg={showMsg} refreshSignal={refreshSignal} />
                        : <MasterKeysPage
                            token={token}
                            showMsg={showMsg}
                            refreshSignal={refreshSignal}
                            bulkOpen={bulkOpen}
                            onBulkClose={() => setBulkOpen(false)}
                            onBulkAvailable={setBulkAvailable}
                        />}
                </div>
            </div>
        </div>
    );
}
