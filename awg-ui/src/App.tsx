// Copyright (c) 2026 Ivan Vasilev
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.
import { Suspense, useState, useEffect, useRef, useCallback } from 'react';
import axios from 'axios';
import './tokens.css';
import './App.css';
import {
    TOKEN_KEY, SERVER_KEY, TAB_KEY, BRAND_FALLBACK, apiFetch, setServerId, getServerId, openTab,
    fetchEnabledTabs, isOptionalTabId, resetTabsCache, OPTIONAL_TAB_IDS, copyText,
    updateTargetVersion,
    type NodeInfo, type Brand, type UpdateCheck, type OptionalTabId,
} from './lib/shared';
import { IcoMenu, IcoLogout, IcoSun, IcoMoon, IcoRefresh, IcoMoreHoriz } from './components/icons';
import DrumTitle from './components/DrumTitle';
import ServerSwitcher from './components/ServerSwitcher';
import { useTheme, setThemeMode } from './lib/theme';
import { usePanelUpdate } from './lib/panelUpdate';
import { getUpdateNoConfirm, requestUpdate, updateErrorText } from './lib/update';
import AddServerModal from './components/AddServerModal';
import UpdateNodeModal from './components/UpdateNodeModal';
import ServerCompat from './components/ServerCompat';
import { Chip, EmptyState, Sheet, Skeleton } from './components/ui';
import { TABS, TABS_BY_GROUP } from './tabs';

// Бренд продукта: название, капсула канала (βeta) и версия. Один и тот же блок стоит
// в шапке сайдбара и в мобильном листе «Ещё», поэтому разметка живёт здесь, а не
// копируется: иначе капсула и версия разойдутся между двумя местами.
// Если есть новый релиз (GET /ui/update-check) — рядом с версией компактная кнопка
// «Обновить»: когда панель умеет обновляться сама, она открывает подтверждение; иначе
// ведёт на страницу релиза (обновить вручную).
function BrandMark({ brand, className, update, updating, onUpdate }: {
    brand:     Brand;
    className: string;
    update?:   UpdateCheck | null;
    updating?: boolean;
    onUpdate?: () => void;
}) {
    const latest = update?.available && update.latest ? update.latest : '';
    const canUpdate = !!update?.can_update || !!brand.can_update;
    const btn = latest ? (
        canUpdate ? (
            <button
                type="button"
                className={`btn btn--tonal brand-update${updating ? ' is-busy' : ''}`}
                title={updating
                    ? 'Обновление панели запущено — страница перезагрузится после перезапуска'
                    : `Доступно обновление v${latest} — обновить панель`}
                aria-label={updating
                    ? 'Обновление панели запущено — идёт перезапуск'
                    : `Обновить панель до версии v${latest}`}
                disabled={updating}
                onClick={() => { if (!updating) onUpdate?.(); }}
            >
                <IcoRefresh />
                <span>{updating ? 'Обновление…' : 'Обновить'}</span>
            </button>
        ) : update?.url ? (
            <a
                className="btn btn--tonal brand-update"
                href={update.url}
                target="_blank"
                rel="noreferrer"
                title={`Доступно обновление v${latest} — обновите вручную`}
                aria-label={`Доступно обновление v${latest} — обновите вручную, откроется страница релиза`}
            >
                <IcoRefresh />
                <span>Обновить</span>
            </a>
        ) : null
    ) : null;
    return (
        <div className={className}>
            <div className="logo-row">
                <span className="logo-name" title={brand.brand}>{brand.brand}</span>
                {brand.channel && (
                    <span
                        className="brand-channel"
                        title={`Канал сборки: ${brand.channel}`}
                        aria-label={`Канал сборки: ${brand.channel}`}
                    >
                        {/* «Beta» с греческой бетой вместо латинской B: βeta */}
                        <span className="brand-channel-word" aria-hidden="true">
                            <span className="brand-channel-beta">β</span>
                            {brand.channel.replace(/^[Bb]/, '')}
                        </span>
                    </span>
                )}
            </div>
            {(brand.version || btn) && (
                <div className="sidebar-version-row">
                    {brand.version && <span className="sidebar-version">{brand.version}</span>}
                    {btn}
                </div>
            )}
        </div>
    );
}

// Уведомление о действии. Новое встаёт в конец списка (визуально — снизу),
// старые поднимаются вверх и каждая живёт по своему таймеру.
type Toast = { id: number; text: string; leaving?: boolean };

const TOAST_LIMIT   = 4;    // больше на экране не держим: старейшие уступают место новым
const TOAST_MS      = 3000; // сколько тост висит до начала ухода
const TOAST_EXIT_MS = 140;  // анимация ухода; совпадает с --motion-exit в tokens.css

function prefersReducedMotion(): boolean {
    return window.matchMedia('(prefers-reduced-motion: reduce)').matches;
}

// Оболочка приложения: логин, тема, drawer/сайдбар, общая сессия (token,
// список серверов и выбранный сервер, уведомления) и переключение вкладок. Контент каждой вкладки приходит
// из реестра TABS — App про конкретные вкладки ничего не знает.
export default function App() {
    const [token, setToken]           = useState(() => localStorage.getItem(TOKEN_KEY) ?? '');
    const [loginUser, setLoginUser]   = useState('');
    const [loginPass, setLoginPass]   = useState('');
    const [statusText, setStatusText] = useState('');
    const [nodes, setNodes]           = useState<NodeInfo[]>([]);
    const [hubEnabled, setHubEnabled] = useState(false);
    const [panelVersion, setPanelVersion] = useState<string | null>(null);
    const [serverId, setServerIdState] = useState<number | null>(null);
    const [modal, setModal]           = useState<{ node?: NodeInfo } | null>(null);
    // Нода, для которой открыт диалог подтверждения обновления, и запущенные обновления:
    // id → версия до запуска (ждём, пока нода переподключится с другой версией или истечёт таймаут).
    const [updateNodeTarget, setUpdateNodeTarget] = useState<NodeInfo | null>(null);
    const [updatingNodes, setUpdatingNodes] = useState<Record<number, { fromVersion: string | null; startedAt: number }>>({});
    // Панель при самообновлении пропадает с сети; запоминаем это, чтобы понять, что
    // перезапуск состоялся, даже если версия не изменилась (обновлялись на ту же).
    const localUpdateSawDown = useRef(false);
    const [toasts, setToasts]         = useState<Toast[]>([]);
    const [drawerOpen, setDrawerOpen] = useState(false);
    const [moreOpen, setMoreOpen]     = useState(false);       // нижний лист «Ещё» на телефоне
    // Последняя открытая вкладка переживает перезагрузку. Сохранённый id проверяем по реестру:
    // вкладку могли убрать из сборки. Недоступную сейчас (выключена/нет Prometheus) ниже
    // заменит первая видимая — как и раньше.
    const [activeTab, setActiveTab]   = useState(() => {
        try {
            const saved = localStorage.getItem(TAB_KEY);
            if (saved && TABS.some(t => t.id === saved)) return saved;
        } catch { /* приватный режим — начнём с первой */ }
        return TABS[0].id;
    });
    // Возможности установки (GET /ui/capabilities). Пока не знаем или старый ctrl не ответил —
    // false: вкладки, которым нужна мультисеть, не показываем, панель при этом не ломается.
    const [caps, setCaps]             = useState<{ multi_network: boolean }>({ multi_network: false });
    // Ответ про возможности уже пришёл (или точно не придёт). Без этого сохранённую вкладку
    // «Сети»/«Ротацию» нельзя считать недоступной: на первом кадре caps ещё false.
    const [capsReady, setCapsReady]   = useState(false);
    // Дополнительные вкладки (Релеи / Монитор / Прокси): какие из них показывать, решает оператор в
    // «Настройки → Вкладки». null — ещё не знаем: показываем всё, чтобы меню не мигало.
    const [enabledTabs, setEnabledTabs] = useState<OptionalTabId[] | null>(null);
    // Встроенный Prometheus: null — ещё не знаем; fresh — только что поставили (пункт «Монитор» въезжает в меню);
    // leaving — только что удалили (пункт ещё в меню, пока доигрывает уход)
    const [prom, setProm]             = useState<{ ready: boolean; fresh: boolean; leaving: boolean } | null>(null);
    const [restarting, setRestarting] = useState(false);
    const [brand, setBrand]           = useState<Brand>({ brand: BRAND_FALLBACK, channel: '', version: '' });
    // Есть ли релиз новее панели (GET /ui/update-check). Ошибка/сеть недоступны — молча null:
    // кнопки обновления просто нет.
    const [updateCheck, setUpdateCheck] = useState<UpdateCheck | null>(null);
    // Целевая версия обновления для нод и релеев: максимум из версии панели и последнего
    // релиза. Кнопка обновления показывается только у тех, кто старше цели.
    const updateTarget = updateTargetVersion(panelVersion, updateCheck);
    const { theme }                   = useTheme();
    const touchStartX                 = useRef(0);
    const touchCurrentX               = useRef(0);
    const toastsRef                   = useRef<Toast[]>([]);
    const toastSeq                    = useRef(0);
    const toastTimers                 = useRef<Map<number, number>>(new Map());

    // Список тостов меняем только здесь: ref хранит актуальный состав сразу, чтобы
    // несколько showMsg подряд в одном тике видели друг друга, а не устаревший state.
    const commitToasts = useCallback((next: Toast[]) => {
        toastsRef.current = next;
        setToasts(next);
    }, []);

    const clearToastTimer = useCallback((id: number) => {
        const timer = toastTimers.current.get(id);
        if (timer !== undefined) {
            window.clearTimeout(timer);
            toastTimers.current.delete(id);
        }
    }, []);

    // Снять тост: помечаем уходящим (CSS доигрывает сворачивание), затем убираем из списка.
    const dismissToast = useCallback((id: number) => {
        clearToastTimer(id);
        const list = toastsRef.current;
        if (!list.some(t => t.id === id)) return;
        if (list.some(t => t.id === id && !t.leaving)) {
            commitToasts(list.map(t => (t.id === id ? { ...t, leaving: true } : t)));
        }
        const timer = window.setTimeout(() => {
            toastTimers.current.delete(id);
            commitToasts(toastsRef.current.filter(t => t.id !== id));
        }, prefersReducedMotion() ? 0 : TOAST_EXIT_MS);
        toastTimers.current.set(id, timer);
    }, [clearToastTimer, commitToasts]);

    // Свой таймер у каждого тоста: новый не продлевает и не гасит старые.
    const armToast = useCallback((id: number) => {
        clearToastTimer(id);
        toastTimers.current.set(id, window.setTimeout(() => dismissToast(id), TOAST_MS));
    }, [clearToastTimer, dismissToast]);

    const showMsg = useCallback((text: string) => {
        const list = toastsRef.current;
        // Тот же текст уже на экране — не копим дубли, а продлеваем показ
        // (и возвращаем тост, если он уже начинал уходить).
        const same = list.find(t => t.text === text);
        if (same) {
            if (same.leaving) commitToasts(list.map(t => (t.id === same.id ? { ...t, leaving: false } : t)));
            armToast(same.id);
            return;
        }
        const id = ++toastSeq.current;
        const active = list.filter(t => !t.leaving);
        // Переполнение: старейшие уходят с анимацией, освобождая место новому.
        const overflow = active.slice(0, Math.max(0, active.length + 1 - TOAST_LIMIT));
        commitToasts([...list, { id, text }]);
        armToast(id);
        for (const old of overflow) dismissToast(old.id);
    }, [armToast, commitToasts, dismissToast]);

    // Выход из сессии: снимаем все уведомления вместе с их таймерами.
    const clearToasts = useCallback(() => {
        for (const timer of toastTimers.current.values()) window.clearTimeout(timer);
        toastTimers.current.clear();
        commitToasts([]);
    }, [commitToasts]);

    // Размонтирование: гасим все таймеры тостов, чтобы они не сработали в пустоту.
    useEffect(() => {
        const timers = toastTimers.current;
        return () => {
            for (const timer of timers.values()) window.clearTimeout(timer);
            timers.clear();
        };
    }, []);

    // Обновление самой панели из кнопки в блоке бренда (и «Настройки → О панели» — тот же хук
    // во вкладке «Настройки»). Отдельно от updatingNodes: в core (LOCAL_NODE=off) локального #0 в
    // /ui/nodes нет, поэтому панель ждёт перезапуска по /ui/brand, а не по списку серверов.
    const {
        confirm: panelConfirm,
        open: openPanelConfirm,
        close: closePanelConfirm,
        updating: panelUpdating,
        start: startPanelUpdate,
    } = usePanelUpdate({ token, version: brand.version, onBrand: setBrand, showMsg });
    // Синтетический локальный сервер #0 для UpdateNodeModal: имя и версия — из /ui/brand.
    const panelNode: NodeInfo = {
        id: 0, name: brand.brand || BRAND_FALLBACK, local: true, online: true, pending: false,
        last_seen: null, version: brand.version || null, can_update: true, health: null,
    };

    // Копирование IP сервера из шапки или меню: в буфер уходит только адрес,
    // подтверждение — тот же общий снэкбар, что и у остальных действий.
    const copyIp = useCallback(async (ip: string) => {
        try {
            await copyText(ip);
            showMsg(`IP скопирован: ${ip}`);
        } catch {
            showMsg('Не удалось скопировать IP');
        }
    }, [showMsg]);

    // Выбрать сервер: id уходит заголовком X-Server-Id во все запросы вкладок
    // (setServerId — до смены state, чтобы вкладка с новым key читала уже с ним).
    const pickServer = useCallback((id: number | null) => {
        setServerId(id);
        setServerIdState(id);
        try { if (id !== null) localStorage.setItem(SERVER_KEY, String(id)); } catch { /* не критично */ }
    }, []);

    // Список серверов (core + ноды) с их состоянием. Если выбранного больше нет —
    // берём сохранённый, иначе первый.
    const loadNodes = useCallback(async (tok: string) => {
        const { data } = await axios.get('/ui/nodes', { headers: { Authorization: `Bearer ${tok}` } });
        const list: NodeInfo[] = data.nodes ?? [];
        setNodes(list);
        setHubEnabled(!!data.hub);
        setPanelVersion(data.version ?? null);
        const cur = getServerId();
        if (cur !== null && list.some(n => n.id === cur)) return;
        let saved: number | null = null;
        try { const raw = localStorage.getItem(SERVER_KEY); saved = raw === null ? null : Number(raw); } catch { /* не критично */ }
        pickServer(list.find(n => n.id === saved)?.id ?? list[0]?.id ?? null);
    }, [pickServer]);

    // Проверяет токен и подтягивает список серверов. Данные конкретных вкладок
    // (юзеры, ключи) грузят сами вкладки.
    const startSession = useCallback(async (tok: string) => {
        await loadNodes(tok);
    }, [loadNodes]);

    const login = useCallback(async () => {
        try {
            const { data: auth } = await axios.post('/login', { user: loginUser, pass: loginPass });
            const tok = auth.token as string;
            await startSession(tok);
            localStorage.setItem(TOKEN_KEY, tok);
            setToken(tok);
        } catch (e) {
            if (axios.isAxiosError(e) && e.response?.status === 401) {
                showMsg('Неверный логин или пароль');
            } else if (axios.isAxiosError(e) && e.response?.status === 429) {
                showMsg(e.response.data?.error ?? 'Слишком много попыток');
            } else {
                setStatusText('offline:Недоступен');
            }
        }
    }, [loginUser, loginPass, startSession, showMsg]);

    const logout = useCallback(async () => {
        try {
            await axios.post('/logout', null, { headers: { Authorization: `Bearer ${token}` } });
        } catch { /* токен уже мог истечь */ }
        localStorage.removeItem(TOKEN_KEY);
        setToken('');
        setStatusText('');
        setNodes([]);
        setServerId(null);
        setServerIdState(null);
        setEnabledTabs(null);
        setCaps({ multi_network: false });
        setCapsReady(false);
        resetTabsCache();
        setDrawerOpen(false);
        setMoreOpen(false);
        clearToasts();
    }, [token, clearToasts]);

    const deleteNode = useCallback(async (n: NodeInfo) => {
        if (!confirm(`Удалить сервер «${n.name}»? Нода отключится от панели.`)) return;
        try {
            try {
                await apiFetch('DELETE', `/ui/nodes/${n.id}`, token);
            } catch (e) {
                // Сервер не подтвердил, что снял пиров удалённых мастер-ключей (не в сети) —
                // панель объясняет, что останется, и удаляет только с согласия.
                const data = axios.isAxiosError(e) ? e.response?.data : undefined;
                if (!data?.can_force || !confirm(`${data.error}\n\nВсё равно удалить «${n.name}»?`)) throw e;
                await apiFetch('DELETE', `/ui/nodes/${n.id}?force=1`, token);
            }
            showMsg('Сервер удалён');
            await loadNodes(token);
        } catch (e) {
            showMsg(axios.isAxiosError(e) ? e.response?.data?.error ?? 'Не удалось удалить' : 'Не удалось удалить');
        }
    }, [token, showMsg, loadNodes]);

    // Команда обновления сервера принята (202): нода сейчас перезапустит сервисы и
    // переподключится уже с новой версией, а у локального #0 перезапустится сама панель.
    // Кнопка остаётся заблокированной, пока не увидим новую версию в /ui/nodes (или не истечёт таймаут).
    const startNodeUpdate = useCallback((n: NodeInfo) => {
        setUpdateNodeTarget(null);
        if (n.local) localUpdateSawDown.current = false;
        setUpdatingNodes(prev => ({ ...prev, [n.id]: { fromVersion: n.version, startedAt: Date.now() } }));
        showMsg(n.local
            ? 'Обновление панели запущено — страница перезагрузится после перезапуска'
            : 'Обновление ноды запущено');
    }, [showMsg]);

    // Кнопка обновления у сервера в меню: «Больше не спрашивать» — сразу шлём запрос
    // (локальный #0 — обновление самой панели, удалённая нода — по WSS), иначе открываем
    // диалог подтверждения. При ошибке показываем тост и состояние обновления не трогаем.
    const onUpdateNode = useCallback(async (n: NodeInfo) => {
        if (!getUpdateNoConfirm()) { setUpdateNodeTarget(n); return; }
        try {
            await requestUpdate(token, n.local ? { kind: 'panel' } : { kind: 'node', id: n.id });
            startNodeUpdate(n);
        } catch (e) {
            showMsg(updateErrorText(e));
        }
    }, [token, startNodeUpdate, showMsg]);

    // Пока есть запущенные обновления, опрашиваем список нод чаще обычного (раз в 3 с),
    // чтобы сразу заметить переподключение с новой версией.
    const updatingKey = Object.keys(updatingNodes).join(',');
    const hasLocalUpdate = updatingNodes[0] !== undefined;
    useEffect(() => {
        if (!token || !updatingKey) return;
        const t = setInterval(() => {
            loadNodes(token).catch(() => {
                if (hasLocalUpdate) localUpdateSawDown.current = true; // панель перезапускается
            });
        }, 3000);
        return () => clearInterval(t);
    }, [token, updatingKey, hasLocalUpdate, loadNodes]);

    // Снимаем блокировку с сервера, когда он переподключился с новой версией (или пропал из
    // списка). Локальный #0 перезапускает саму панель — он мог ещё не успеть отметиться online,
    // поэтому ему достаточно смены версии в /ui/nodes; страницу перезагружаем, чтобы открыть
    // уже обновлённый интерфейс. Долгий таймаут — страховка, если обновление не удалось: иначе
    // кнопка осталась бы заблокированной навсегда.
    useEffect(() => {
        const ids = Object.keys(updatingNodes).map(Number);
        if (!ids.length) return;
        const finished: { id: number; local: boolean; name: string; version: string | null; outcome: 'done' | 'timeout' | 'gone' }[] = [];
        for (const id of ids) {
            const u = updatingNodes[id];
            const n = nodes.find(x => x.id === id);
            if (!n) { finished.push({ id, local: false, name: `#${id}`, version: null, outcome: 'gone' }); continue; }
            const name = n.health?.server || n.name;
            if (n.local) {
                if (n.version !== u.fromVersion || (localUpdateSawDown.current && n.online)) finished.push({ id, local: true, name, version: n.version, outcome: 'done' });
                else if (Date.now() - u.startedAt > 300_000) finished.push({ id, local: true, name, version: null, outcome: 'timeout' });
            } else if (n.online && n.version !== u.fromVersion) finished.push({ id, local: false, name, version: n.version, outcome: 'done' });
            else if (Date.now() - u.startedAt > 300_000) finished.push({ id, local: false, name, version: null, outcome: 'timeout' });
        }
        if (!finished.length) return;
        setUpdatingNodes(prev => {
            const next = { ...prev };
            for (const f of finished) delete next[f.id];
            return next;
        });
        const done = finished.find(f => f.outcome === 'done');
        if (done) {
            if (done.local) {
                localUpdateSawDown.current = false;
                showMsg(`Панель обновлена${done.version ? ` до v${done.version}` : ''} — перезагружаю страницу`);
                window.setTimeout(() => location.reload(), 1500);
            } else {
                showMsg(`Нода «${done.name}» обновлена${done.version ? ` до v${done.version}` : ''}`);
            }
        }
    }, [nodes, updatingNodes, showMsg]);

    // Перезапуск AWG-интерфейса (awg-quick down/up + ресинк пиров в awg-ctrl).
    // Соединения клиентов кратковременно прерываются — поэтому подтверждение.
    const restartAwg = useCallback(async () => {
        if (restarting) return;
        if (!confirm('Перезапустить AWG? Соединения клиентов кратковременно прервутся.')) return;
        setRestarting(true);
        try {
            await apiFetch('POST', '/awg/restart', token);
            showMsg('AWG перезапущен');
        } catch {
            showMsg('Не удалось перезапустить AWG');
        } finally {
            setRestarting(false);
        }
    }, [restarting, token, showMsg]);

    const handleTouchStart = useCallback((e: React.TouchEvent) => {
        touchStartX.current   = e.touches[0].clientX;
        touchCurrentX.current = e.touches[0].clientX;
    }, []);
    const handleTouchMove = useCallback((e: React.TouchEvent) => {
        touchCurrentX.current = e.touches[0].clientX;
    }, []);
    const handleTouchEnd = useCallback(() => {
        if (touchStartX.current - touchCurrentX.current > 40) setDrawerOpen(false);
    }, []);

    // Токен протух (24 ч) или отозван, пока панель открыта: запросы вкладок падали с 401, а экран
    // оставался прежним. Выходим только по 401 самой панели («Unauthorized» — её JWT не принят):
    // 401 от awg-ctrl ноды (внутренняя авторизация) пересылается как есть и сессию не рвёт.
    useEffect(() => {
        const id = axios.interceptors.response.use(undefined, e => {
            if (axios.isAxiosError(e) && e.response?.status === 401 && e.response.data?.error === 'Unauthorized') {
                localStorage.removeItem(TOKEN_KEY);
                setToken('');
                setNodes([]);
                setServerId(null);
                setServerIdState(null);
                showMsg('Сессия истекла — войдите снова');
            }
            return Promise.reject(e);
        });
        return () => axios.interceptors.response.eject(id);
    }, [showMsg]);

    // Восстановить сессию из сохранённого токена
    useEffect(() => {
        // Сбрасываем сессию только на 401: сетевой сбой или 502, пока панель перезапускается,
        // раньше тоже выкидывали на экран входа. В остальных случаях пробуем снова через 5 с.
        const saved = localStorage.getItem(TOKEN_KEY);
        if (!saved) return;
        let timer: ReturnType<typeof setTimeout> | undefined;
        let alive = true;
        const attempt = () => {
            startSession(saved).catch(e => {
                if (!alive) return;
                if (axios.isAxiosError(e) && e.response?.status === 401) {
                    localStorage.removeItem(TOKEN_KEY);
                    setToken('');
                } else {
                    timer = setTimeout(attempt, 5000);
                }
            });
        };
        attempt();
        return () => { alive = false; clearTimeout(timer); };
    }, [startSession]);

    // Состояние серверов (онлайн, пиры) обновляем раз в 15 с, пока открыта панель.
    useEffect(() => {
        if (!token) return;
        const t = setInterval(() => { loadNodes(token).catch(() => { /* следующий тик */ }); }, 15_000);
        return () => clearInterval(t);
    }, [token, loadNodes]);

    // Имя продукта и версия — с сервера, только после логина: роут за авторизацией, чтобы
    // панель не опознавалась сканером. Если не ответил, остаётся фолбэк из констант.
    useEffect(() => {
        if (!token) return;
        axios.get('/ui/brand', { headers: { Authorization: `Bearer ${token}` } })
            .then(({ data }) => setBrand({
                brand:      data.brand || BRAND_FALLBACK,
                channel:    data.channel || '',
                version:    data.version || '',
                can_update: data.can_update === true,
            }))
            .catch(() => { /* остаётся фолбэк */ });
    }, [token]);

    // Проверка нового релиза — один раз при входе/восстановлении сессии (бэкенд сам кэширует
    // ответ, поэтому лишних запросов нет). Сеть недоступна или старый бэкенд без роута — молча
    // ничего не показываем; после обновления списка серверов перезапрашивать незачем.
    useEffect(() => {
        if (!token) { setUpdateCheck(null); return; }
        let alive = true;
        apiFetch('GET', '/ui/update-check', token)
            .then(d => {
                if (!alive) return;
                setUpdateCheck({
                    current:    typeof d?.current === 'string' ? d.current : '',
                    latest:     typeof d?.latest === 'string' && d.latest ? d.latest : null,
                    available:  d?.available === true,
                    url:        typeof d?.url === 'string' && d.url ? d.url : null,
                    can_update: d?.can_update === true,
                });
            })
            .catch(() => { if (alive) setUpdateCheck(null); });
        return () => { alive = false; };
    }, [token]);

    useEffect(() => { document.title = token ? brand.brand : 'Вход'; }, [token, brand.brand]);

    // Что умеет эта установка. Роут за авторизацией; старый awg-ctrl без него отвечает 404 —
    // это не ошибка: возможностей нет, панель работает как раньше.
    useEffect(() => {
        if (!token) { setCaps({ multi_network: false }); setCapsReady(false); return; }
        let alive = true;
        setCapsReady(false);
        axios.get('/ui/capabilities', { headers: { Authorization: `Bearer ${token}` } })
            .then(({ data }) => { if (alive) { setCaps({ multi_network: data?.multi_network === true }); setCapsReady(true); } })
            .catch(() => { if (alive) { setCaps({ multi_network: false }); setCapsReady(true); } });
        return () => { alive = false; };
    }, [token]);

    // Нижний лист «Ещё» живёт только на телефоне; на широком окне его закрываем.
    useEffect(() => {
        const mq = window.matchMedia('(min-width: 600px)');
        const h = () => { if (mq.matches) setMoreOpen(false); };
        mq.addEventListener('change', h);
        return () => mq.removeEventListener('change', h);
    }, []);

    // Блокировать прокрутку фона когда drawer открыт
    useEffect(() => {
        document.body.style.overflow = drawerOpen ? 'hidden' : '';
        return () => { document.body.style.overflow = ''; };
    }, [drawerOpen]);

    // На широком окне (≥1200px) меню постоянное — модальный drawer там не нужен.
    // На телефоне drawer заменён нижней навигацией: если окно сузили при открытом drawer,
    // закрываем его, иначе останется блокировка прокрутки без видимого меню.
    useEffect(() => {
        const wide = window.matchMedia('(min-width: 1200px)');
        const phone = window.matchMedia('(max-width: 599px)');
        const h = () => { if (wide.matches || phone.matches) setDrawerOpen(false); };
        wide.addEventListener('change', h);
        phone.addEventListener('change', h);
        return () => {
            wide.removeEventListener('change', h);
            phone.removeEventListener('change', h);
        };
    }, []);

    // Есть ли встроенный Prometheus — от него зависит пункт «Монитор» (requires: 'prometheus').
    // Узнаём при входе, раз в минуту (могли поставить из CLI) и сразу от вкладок (announcePrometheus).
    // Анимации — только при переходах «не было → есть» и «было → нет», не при каждой загрузке страницы.
    const notePrometheus = useCallback((ready: boolean) => {
        setProm(p => (p?.ready === ready ? p : { ready, fresh: p !== null && ready, leaving: !!p?.ready && !ready }));
    }, []);
    // Уход длится --duration-medium2 (300 мс); потом пункт убираем из меню совсем
    useEffect(() => {
        if (!prom?.leaving) return;
        const t = setTimeout(() => setProm(p => (p?.leaving ? { ...p, leaving: false } : p)), 300);
        return () => clearTimeout(t);
    }, [prom?.leaving]);
    useEffect(() => {
        if (!token) { setProm(null); return; }
        const load = () => apiFetch('GET', `/ui/monitor?server=${getServerId() ?? 0}`, token)
            .then(r => notePrometheus(!!r.ready))
            // Не ответил — считаем, что Prometheus не установлен, но уже известное состояние
            // не сбрасываем: пункт не должен исчезнуть из-за одного неудачного запроса.
            .catch(() => setProm(p => p ?? { ready: false, fresh: false, leaving: false }));
        void load();
        const t = setInterval(load, 60000);
        const h = (e: Event) => notePrometheus((e as CustomEvent<boolean>).detail);
        window.addEventListener('awg:prometheus', h);
        return () => { clearInterval(t); window.removeEventListener('awg:prometheus', h); };
    }, [token, notePrometheus]);
    // Список дополнительных вкладок: спрашиваем при входе и при возврате в окно (за это время его мог
    // поменять другой оператор). Раздел «Настройки → Вкладки» сообщает об изменении событием awg:tabs.
    // Сервер не ответил — показываем всё: меню не должно ломаться из-за настройки.
    useEffect(() => {
        if (!token) { setEnabledTabs(null); return; }
        const load = (fresh = false) => {
            fetchEnabledTabs(token, fresh)
                .then(setEnabledTabs)
                .catch(() => setEnabledTabs([...OPTIONAL_TAB_IDS]));
        };
        load();
        const h = (e: Event) => setEnabledTabs((e as CustomEvent<OptionalTabId[]>).detail);
        const focus = () => load(true);
        window.addEventListener('awg:tabs', h);
        window.addEventListener('focus', focus);
        return () => { window.removeEventListener('awg:tabs', h); window.removeEventListener('focus', focus); };
    }, [token]);

    // tabEnabled — вкладку включил оператор (базовые включены всегда); tabVisible — она ещё и доступна
    // (Монитору нужен Prometheus). Настройка важнее условия requires: выключенная вкладка спрятана,
    // даже если Prometheus стоит. tabLeaving — пункт доигрывает уход из меню после удаления Prometheus.
    const tabEnabled = (t: { id: string }) => !isOptionalTabId(t.id) || !enabledTabs || enabledTabs.includes(t.id);
    // Мультисеть — отдельная возможность установки; вкладки без неё просто не попадают в меню.
    const capsOk = (t: { requiresMultiNetwork?: boolean }) => !t.requiresMultiNetwork || caps.multi_network;
    const tabVisible = (t: { id: string; requires?: 'prometheus'; requiresMultiNetwork?: boolean }) =>
        tabEnabled(t) && capsOk(t) && (t.requires !== 'prometheus' || !!prom?.ready);
    const tabLeaving = (t: { id: string; requires?: 'prometheus'; requiresMultiNetwork?: boolean }) =>
        tabEnabled(t) && capsOk(t) && t.requires === 'prometheus' && !!prom?.leaving;
    const navGroups = TABS_BY_GROUP
        .map(g => ({ ...g, tabs: g.tabs.filter(t => tabVisible(t) || tabLeaving(t)) }))
        .filter(g => g.tabs.length > 0);
    // Первая доступная вкладка — куда уходим, если открытая пропала из меню
    const navTabs = navGroups.flatMap(g => g.tabs);
    const firstTab = navTabs.find(t => tabVisible(t)) ?? TABS[0];
    // Телефон: три фиксированных пункта — «Люди», «Монитор», «Настройки»; остальное —
    // листом «Ещё». Монитор без Prometheus в navGroups отсутствует, тогда пунктов меньше.
    const navFlat = navGroups.flatMap(g => g.tabs);
    const bottomTabs = ['users', 'monitor', 'settings'].flatMap(id => {
        const t = navFlat.find(x => x.id === id);
        return t ? [t] : [];
    });
    const bottomIds = new Set(bottomTabs.map(t => t.id));
    const moreGroups = navGroups
        .map(g => ({ ...g, tabs: g.tabs.filter(t => !bottomIds.has(t.id)) }))
        .filter(g => g.tabs.length > 0);

    // Запоминаем вкладку: после перезагрузки панель откроется на ней, а не на «Пользователях».
    useEffect(() => {
        try { localStorage.setItem(TAB_KEY, activeTab); } catch { /* приватный режим — просто не запоминаем */ }
    }, [activeTab]);

    // Открытая вкладка исчезла (её выключили в настройках или удалили Prometheus) — на первую доступную,
    // чтобы не осталось пустой страницы. tabVisible уже учитывает и настройку, и requires.
    // Ждём ответы про возможности и Prometheus: иначе сохранённый «Монитор»/«Сети» на первом
    // кадре выглядят недоступными и сбрасываются раньше, чем станет известно, что они есть.
    useEffect(() => {
        if (!capsReady || prom === null) return;
        if (!navTabs.some(t => t.id === activeTab && tabVisible(t))) setActiveTab(firstTab.id);
    });

    // Переход на другую вкладку из самой вкладки (openTab в lib/shared)
    useEffect(() => {
        const h = (e: Event) => {
            const id = (e as CustomEvent<string>).detail;
            if (TABS.some(t => t.id === id)) setActiveTab(id);
        };
        window.addEventListener('awg:open-tab', h);
        return () => window.removeEventListener('awg:open-tab', h);
    }, []);

    // Закрывать drawer по Escape
    useEffect(() => {
        if (!drawerOpen) return;
        const h = (e: KeyboardEvent) => { if (e.key === 'Escape') setDrawerOpen(false); };
        document.addEventListener('keydown', h);
        return () => document.removeEventListener('keydown', h);
    }, [drawerOpen]);

    // Приём нод включили из «Релеев»: «Добавить сервер» в меню серверов доступно сразу,
    // без ожидания следующего опроса /ui/nodes.
    useEffect(() => {
        const h = (e: Event) => setHubEnabled(!!(e as CustomEvent<boolean>).detail);
        window.addEventListener('awg:hub', h);
        return () => window.removeEventListener('awg:hub', h);
    }, []);

        const statusLabel = statusText.replace(/^(online|offline):/, '');
    // Открытая вкладка могла только что исчезнуть из меню — до эффекта выше показываем первую доступную,
    // а не пустую страницу.
    const tab = navTabs.find(t => t.id === activeTab && tabVisible(t)) ?? firstTab;
    // Открытая вкладка не в нижней панели — подсвечиваем «Ещё».
    const moreActive = !bottomTabs.some(t => t.id === tab.id);
    // Выбранный сервер остался на AmneziaWG 2.0, а панель умеет только 3.1: содержимое
    // вкладки не рендерим — его место занимает экран совместимости. Поколение неизвестно
    // (gen: null) — флага нет, вкладка работает как обычно. Флаг переживает потерю связи:
    // сервер, отклонённый хабом, всё равно остаётся 2.0 и не становится управляемым.
    const currentNode = nodes.find(n => n.id === serverId) ?? null;
    const genOutdated = !!currentNode?.gen_outdated;
    // Хром вкладки (сервер-бар + перезапуск). Любой флаг по умолчанию включён.
    const chrome = tab.chrome ?? {};
    // Экран совместимости всегда оставляет выбор сервера в шапке — даже на вкладках,
    // которые его обычно прячут («Монитор», «Перенос»): иначе с 2.0-сервера не уйти.
    const showServerBar = chrome.serverBar !== false || genOutdated;
    const showRestart   = chrome.restart   !== false;
    // Позиция вкладки в меню (по группам) — направление прокрутки заголовка-барабана
    const tabOrder = navTabs.findIndex(t => t.id === tab.id);
    const updatingNodeIds = Object.keys(updatingNodes).map(Number);

    const themeToggle = (
        <button
            className="theme-toggle"
            aria-label={theme === 'dark' ? 'Светлая тема' : 'Тёмная тема'}
            onClick={() => setThemeMode(theme === 'dark' ? 'light' : 'dark')}
        >
            {theme === 'dark' ? <IcoSun /> : <IcoMoon />}
        </button>
    );

    return (
        <div className="app">
            {!token ? (
                <div className="login-screen">
                    <span className="theme-toggle--fixed">{themeToggle}</span>
                    <div className="login-card">
                        <span className="logo-name">Вход</span>
                        <p className="login-sub">Войдите, чтобы продолжить</p>
                        <input
                            className="field"
                            placeholder="Логин"
                            value={loginUser}
                            onChange={e => setLoginUser(e.target.value)}
                            autoFocus
                        />
                        <input
                            className="field"
                            type="password"
                            placeholder="Пароль"
                            value={loginPass}
                            onChange={e => setLoginPass(e.target.value)}
                            onKeyDown={e => e.key === 'Enter' && login()}
                        />
                        <button className="btn btn--primary btn--full" onClick={login}>
                            Войти
                        </button>
                        {statusText.startsWith('offline:') && (
                            <p className="login-error">{statusLabel}</p>
                        )}
                    </div>
                </div>
            ) : (
                <>
                    {/* Верхний бар телефона: заголовок вкладки, тема и выбор сервера.
                        Drawer на телефоне не нужен — навигация внизу. */}
                    <header className="top-bar">
                        <div className="top-bar-row">
                            <span className="top-bar-title"><DrumTitle text={tab.label} order={tabOrder} /></span>
                            <span className="top-bar-end">{themeToggle}</span>
                        </div>
                        {showServerBar && (
                            <ServerSwitcher
                                className="top-bar-server"
                                nodes={nodes}
                                serverId={serverId}
                                hubEnabled={hubEnabled}
                                panelVersion={panelVersion}
                                updateTarget={updateTarget}
                                onSelect={pickServer}
                                onAdd={() => setModal({})}
                                onJoin={n => setModal({ node: n })}
                                onDelete={deleteNode}
                                onSettings={n => { pickServer(n.id); openTab('settings', 'server'); }}
                                onRestartAwg={restartAwg}
                                onCopyIp={copyIp}
                                restarting={restarting}
                                showRestart={showRestart}
                                onUpdateNode={onUpdateNode}
                                updatingNodeIds={updatingNodeIds}
                            />
                        )}
                    </header>

                    {/* Затемнение под drawer */}
                    <div
                        className={`drawer-scrim${drawerOpen ? ' drawer-scrim--visible' : ''}`}
                        onClick={() => setDrawerOpen(false)}
                    />

                    <div className="layout">
                        <aside
                            className={`sidebar${drawerOpen ? ' sidebar--open' : ''}`}
                            onTouchStart={handleTouchStart}
                            onTouchMove={handleTouchMove}
                            onTouchEnd={handleTouchEnd}
                        >
                            {/* Кнопка меню rail (600–1199px): раскрывает его в модальный drawer */}
                            <button
                                className="rail-menu"
                                aria-label={drawerOpen ? 'Свернуть меню' : 'Развернуть меню'}
                                aria-expanded={drawerOpen}
                                onClick={() => setDrawerOpen(o => !o)}
                            >
                                <IcoMenu />
                            </button>
                            <BrandMark
                                brand={brand}
                                className="sidebar-logo"
                                update={updateCheck}
                                updating={panelUpdating}
                                onUpdate={openPanelConfirm}
                            />
                            <hr className="drawer-divider" />
                            {/* Прокручиваемая часть: при длинном меню едет только список
                                разделов, логотип и «Выйти» остаются на месте. */}
                            <div className="sidebar-nav">
                                {navGroups.map(g => (
                                    <nav key={g.id} className="nav-group" aria-label={g.label}>
                                        <span className="nav-group-title">{g.label}</span>
                                        {g.tabs.map(t => (
                                            <button
                                                key={t.id}
                                                type="button"
                                                className={`nav-item${t.id === activeTab ? ' nav-item--active' : ''}${tabLeaving(t) ? ' nav-item--leave' : t.requires === 'prometheus' && prom?.fresh ? ' nav-item--enter' : ''}`}
                                                aria-current={t.id === activeTab ? 'page' : undefined}
                                                aria-hidden={tabLeaving(t) || undefined}
                                                tabIndex={tabLeaving(t) ? -1 : undefined}
                                                onClick={() => { setActiveTab(t.id); setDrawerOpen(false); }}
                                            >
                                                <span className="nav-icon"><t.Icon /></span>
                                                <span className="nav-label">{t.label}</span>
                                            </button>
                                        ))}
                                    </nav>
                                ))}

                                <div className="sidebar-spacer" />
                            </div>

                            <button className="btn btn--danger sidebar-logout" aria-label="Выйти" onClick={logout}>
                                <IcoLogout /> <span className="nav-label">Выйти</span>
                            </button>
                        </aside>

                        <main className="main">
                            {/* Шапка страницы: заголовок слева; справа — выбор сервера, перезапуск AWG и тема.
                                На телефоне заголовок и тема — в верхнем баре, выбор сервера — во всю ширину. */}
                            <div className="page-head">
                                <div className="page-title-wrap">
                                    <h2 className="page-title"><DrumTitle text={tab.label} order={tabOrder} /></h2>
                                    {tab.badge && <Chip tone="warning" className="page-badge" title={tab.badgeTitle}>{tab.badge}</Chip>}
                                </div>
                                <div className="page-actions">
                                    {/* Общий хром над вкладкой — App владеет им сам, вкладки про него не знают.
                                        Текущий сервер — кнопкой, остальные — выпадающим списком под ней. */}
                                    {showServerBar && (
                                        <ServerSwitcher
                                            nodes={nodes}
                                            serverId={serverId}
                                            hubEnabled={hubEnabled}
                                            panelVersion={panelVersion}
                                            updateTarget={updateTarget}
                                            onSelect={pickServer}
                                            onAdd={() => setModal({})}
                                            onJoin={n => setModal({ node: n })}
                                            onDelete={deleteNode}
                                            // Сначала выбираем сервер: запросы модалки идут с X-Server-Id выбранного
                                            onSettings={n => { pickServer(n.id); openTab('settings', 'server'); }}
                                            onRestartAwg={restartAwg}
                                            onCopyIp={copyIp}
                                            restarting={restarting}
                                            showRestart={showRestart}
                                            onUpdateNode={onUpdateNode}
                                            updatingNodeIds={updatingNodeIds}
                                        />
                                    )}
                                    {showRestart && serverId !== null && (
                                        <button
                                            className={`awg-restart${restarting ? ' spinning' : ''}`}
                                            aria-label="Перезапустить AWG"
                                            title="Перезапустить AWG-интерфейс"
                                            onClick={restartAwg}
                                            disabled={restarting}
                                        >
                                            <IcoRefresh /> {restarting ? 'Перезапуск…' : 'Перезапустить AWG'}
                                        </button>
                                    )}
                                    <span className="page-theme">{themeToggle}</span>
                                </div>
                            </div>
                            {serverId === null && showServerBar ? (
                                <EmptyState
                                    title="Серверов пока нет"
                                    text="Добавьте ноду: она сама подключится к этой панели."
                                    actions={
                                        hubEnabled
                                            ? <button className="btn btn--primary" onClick={() => setModal({})}>Добавить сервер</button>
                                            : undefined
                                    }
                                />
                            ) : genOutdated ? (
                                // Сервер на 2.0: ни одна вкладка не может с ним работать. Шапка,
                                // меню и выбор сервера остаются — вернуться к совместимому можно сразу.
                                <ServerCompat serverName={currentNode?.health?.server || currentNode?.name} />
                            ) : (
                                // key: при смене сервера вкладка монтируется заново и читает данные уже с ним.
                                // Suspense нужен для lazy-вкладок: чанк грузится при первом открытии.
                                <Suspense fallback={<div className="tab-loading" aria-busy="true"><Skeleton height={18} /><Skeleton height={140} /></div>}>
                                    <tab.Page key={`${tab.id}:${serverId}`} token={token} showMsg={showMsg} updateTarget={updateTarget} />
                                </Suspense>
                            )}
                        </main>
                    </div>

                    {/* Нижняя навигация телефона: до четырёх разделов «Основного» + «Ещё» листом.
                        Пункты приходят из реестра вкладок, поэтому новые разделы не нужно вписывать. */}
                    <nav className="bottom-nav" aria-label="Разделы">
                        {bottomTabs.map(t => (
                            <button
                                key={t.id}
                                type="button"
                                className={`bottom-nav-item${t.id === tab.id ? ' is-active' : ''}`}
                                aria-label={t.label}
                                aria-current={t.id === tab.id ? 'page' : undefined}
                                onClick={() => { setActiveTab(t.id); window.scrollTo({ top: 0 }); }}
                            >
                                <span className="bottom-nav-icon"><t.Icon /></span>
                                <span className="bottom-nav-label">{t.short ?? t.label}</span>
                            </button>
                        ))}
                        <button
                            type="button"
                            className={`bottom-nav-item${moreActive ? ' is-active' : ''}`}
                            aria-label="Ещё"
                            aria-haspopup="dialog"
                            aria-expanded={moreOpen}
                            onClick={() => setMoreOpen(true)}
                        >
                            <span className="bottom-nav-icon"><IcoMoreHoriz /></span>
                            <span className="bottom-nav-label">Ещё</span>
                        </button>
                    </nav>

                    {moreOpen && (
                        // Заголовка в шапке нет: лист начинается с бренда. Имя для
                        // скринридера и focus trap — label; закрывают подложкой,
                        // Escape, свайпом вниз, выбором пункта или «Выйти».
                        <Sheet
                            onClose={() => setMoreOpen(false)}
                            label="Ещё"
                            footer={
                                <button className="btn btn--danger btn--full" onClick={logout}>
                                    <IcoLogout /> Выйти
                                </button>
                            }
                        >
                            <BrandMark
                                brand={brand}
                                className="more-brand"
                                update={updateCheck}
                                updating={panelUpdating}
                                onUpdate={() => { setMoreOpen(false); openPanelConfirm(); }}
                            />
                            {moreGroups.map(g => (
                                <section className="more-group" key={g.id} aria-label={g.label}>
                                    <h3 className="more-group-title">{g.label}</h3>
                                    {g.tabs.map(t => (
                                        <button
                                            key={t.id}
                                            type="button"
                                            className={`more-item${t.id === tab.id ? ' is-active' : ''}`}
                                            aria-current={t.id === tab.id ? 'page' : undefined}
                                            onClick={() => { setActiveTab(t.id); setMoreOpen(false); window.scrollTo({ top: 0 }); }}
                                        >
                                            <span className="more-item-icon"><t.Icon /></span>
                                            <span className="more-item-label">{t.label}</span>
                                            {t.id === tab.id && <Chip tone="accent">Открыто</Chip>}
                                        </button>
                                    ))}
                                </section>
                            ))}
                            {moreGroups.length === 0 && (
                                <p className="more-empty">Все разделы уже в нижней панели.</p>
                            )}
                        </Sheet>
                    )}
                </>
            )}

            {modal && (
                <AddServerModal
                    token={token}
                    node={modal.node}
                    onClose={() => setModal(null)}
                    onChanged={() => { loadNodes(token).catch(() => { /* следующий тик */ }); }}
                    showMsg={showMsg}
                />
            )}

            {updateNodeTarget && (
                <UpdateNodeModal
                    token={token}
                    node={updateNodeTarget}
                    onClose={() => setUpdateNodeTarget(null)}
                    onStarted={() => startNodeUpdate(updateNodeTarget)}
                />
            )}

            {panelConfirm && (
                <UpdateNodeModal
                    token={token}
                    node={panelNode}
                    onClose={closePanelConfirm}
                    onStarted={startPanelUpdate}
                />
            )}

            {/* Живой регион есть всегда (пустой), чтобы скринридер объявлял и первый тост.
                Новые тосты — в конец списка: в стопке, прижатой к низу, это снизу. */}
            <div className="snack-stack" role="status" aria-live="polite" aria-atomic="false">
                {toasts.map(t => (
                    <div key={t.id} className={`snack-slot${t.leaving ? ' snack-slot--leaving' : ''}`}>
                        <div className="snack-clip">
                            <div className="snack">{t.text}</div>
                        </div>
                    </div>
                ))}
            </div>
        </div>
    );
}