// Copyright (c) 2026 Ivan Vasilev
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.
//
// Локальный мок для разработки фронтенда: эмулирует awg-ui + awg-ctrl целиком в
// памяти, AWG не нужен. Логин admin / admin. Запуск: npm run dev:mock.
import express from "express";
import crypto from "crypto";
import { encodeSenLink } from "./sen";

const app = express();
app.use(express.json());

const now = () => Math.floor(Date.now() / 1000);
const rnd = (n: number) => Math.floor(Math.random() * n);
const b64 = (n: number) => crypto.randomBytes(n).toString("base64");
const GEN = "3.1";
const MOCK_VERSION = "0.6.5";
// Целевая версия обновления: её отдаёт /ui/update-check (latest) и с ней возвращаются
// ноды и релеи после имитации обновления — тогда кнопка «Обновить» пропадает.
const MOCK_LATEST = "0.6.6";
const GB = 1024 ** 3, TB = 1024 ** 4;

// ── лимиты времени и трафика: одно состояние на пользователя и на мастер-ключ ──
// В хранилище — «сырые» поля, наружу отдаётся вычисленный вид (expiresAt/blocked/…),
// как у awg-ctrl: blocked и blockReason зависят и от срока, и от трафика, и от ручной блокировки.
type BlockReason = "expired" | "traffic" | "manual" | "api";
interface RawLimits {
    expires_at?: number | null;
    traffic_limit_bytes?: number | null;
    used_bytes?: number;
    manual_block?: boolean;
    api_block?: boolean;
    // Старый awg-ctrl: срок уже считает (expired), а blocked/blockReason ещё не отдаёт.
    // Панель обязана показывать блокировку и в этом случае — фикстура для проверки.
    expired_only?: boolean;
}
const limitView = (s: RawLimits) => {
    const expires = s.expires_at ?? null, traffic = s.traffic_limit_bytes ?? null;
    const used = s.used_bytes ?? 0, manual = !!s.manual_block, apiBlock = !!s.api_block;
    const expired = expires !== null && expires <= now();
    const over = traffic !== null && used >= traffic;
    const blockReason: BlockReason | null = apiBlock ? "api" : manual ? "manual" : over ? "traffic" : expired ? "expired" : null;
    return {
        expiresAt: expires, trafficLimitBytes: traffic, usedBytes: used,
        remainingBytes: traffic !== null ? Math.max(0, traffic - used) : null,
        blocked: s.expired_only ? false : !!blockReason,
        blockReason: s.expired_only ? null : blockReason,
        expired,
    };
};
// Проверка тела PUT /api/users/:name/limits и PATCH /ui/masterkeys/:id: поля необязательные,
// null/undefined — «без ограничения». Ошибки — по полям, как ждёт панель.
const parseLimits = (b: Record<string, unknown>) => {
    const errors: Record<string, string> = {};
    let expires = null as number | null, traffic = null as number | null;
    if (b.expires_at !== undefined && b.expires_at !== null) {
        const v = Number(b.expires_at);
        if (!Number.isInteger(v) || v <= 0 || v > 4102444800) errors.expires_at = "Срок: unix-время в секундах или пусто";
        else expires = v;
    }
    if (b.traffic_limit_bytes !== undefined && b.traffic_limit_bytes !== null) {
        const v = Number(b.traffic_limit_bytes);
        if (!Number.isInteger(v) || v < 1024 ** 2 || v > 1024 * TB) errors.traffic_limit_bytes = "Лимит: от 1 МБ до 1024 ТБ или пусто";
        else traffic = v;
    }
    return { errors, expires, traffic };
};

// ── пользователи (vpn://) ──
interface U extends RawLimits {
    name: string; ip: string; pub_key: string; vpn_key: string; key_gen: string; online: boolean; lastHandshake: number; rx: number; tx: number;
}
const mUser = (name: string, i: number, extra: Partial<U> = {}): U => ({
    name, ip: `10.9.0.${i + 2}`, pub_key: b64(32), vpn_key: "vpn://" + crypto.randomBytes(48).toString("base64url"),
    key_gen: GEN, online: i !== 1, lastHandshake: now() - rnd(600), rx: rnd(5e8), tx: rnd(2e8),
    expires_at: null, traffic_limit_bytes: null, used_bytes: 0, manual_block: false, api_block: false, ...extra,
});
// По состоянию на каждый чип: без лимитов · почти исчерпан · срок истёк · заблокирован вручную · трафик исчерпан · только срок
const users: U[] = [
    mUser("alice", 0),
    mUser("bob", 1, { traffic_limit_bytes: 500 * GB, used_bytes: 470 * GB }),
    mUser("laptop-ivan", 2, { expires_at: now() - 3 * 86400 }),
    mUser("anna", 3, { manual_block: true, traffic_limit_bytes: 200 * GB, used_bytes: 12 * GB }),
    mUser("sergey", 4, { traffic_limit_bytes: 100 * GB, used_bytes: 104 * GB, online: false }),
    mUser("pavel", 5, { expires_at: now() + 12 * 86400 + 3600 }),
    mUser("olga", 6, { expires_at: now() - 2 * 86400, expired_only: true }),
    mUser("tyler", 7, { api_block: true, traffic_limit_bytes: 100 * GB, used_bytes: 5 * GB }),   // заблокирован по API: чип «заблокирован: по API»
];

// ── серверы: core (id 0), нода в сети и нода, ещё не подключавшаяся ──
// Пользователи хранятся по серверам; X-Server-Id выбирает набор, как в настоящей панели.
const usersOf: Record<number, U[]> = {
    0: users,
    1: [mUser("dave", 0, { key_gen: "2" }), mUser("erin", 1, { key_gen: "2", traffic_limit_bytes: 50 * GB, used_bytes: 50 * GB })],
};
const userOut = (u: U) => {
    const { expires_at, traffic_limit_bytes, used_bytes, manual_block, ...rest } = u;
    return { ...rest, ...limitView(u) };
};

const srv = (q: express.Request) => { const n = Number(q.headers["x-server-id"]); return Number.isInteger(n) && usersOf[n] ? n : 0; };
const U_ = (q: express.Request) => usersOf[srv(q)];
interface MNode { id: number; name: string; ip: string; gen: string; online: boolean; pending: boolean; version: string | null }
const mnodes: MNode[] = [
    { id: 1, name: "Frankfurt", ip: "198.51.100.4", gen: "2", online: true, pending: false, version: "0.5.0" },
    { id: 2, name: "Tokyo", ip: "", gen: "2", online: false, pending: true, version: null },
    { id: 3, name: "Amsterdam", ip: "192.0.2.10", gen: "3.1", online: false, pending: false, version: "0.4.5" },  // старше 0.5.0: хаб не подключает
    { id: 4, name: "Helsinki", ip: "192.0.2.44", gen: "3.1", online: true, pending: false, version: "0.7.0" },   // новее панели — жёлтый чип
];
let nodeId = 3;
const joinStr = (id: number) => "awgjoin://" + Buffer.from(JSON.stringify({ v: 1, h: "localhost", p: 8443, pin: crypto.randomBytes(32).toString("base64url"), n: id, s: crypto.randomBytes(16).toString("base64url") })).toString("base64url");

// ── релеи (awgrelay://) ──
// Как в internal/ui/relays.go: vpn-привязка идёт либо к серверу (server_id + slot), либо к
// внешней UDP-цели (target_host:target_port, server_id необязателен); listen — фактический
// порт прослушивания. public_host — адрес, по которому клиенты видят релей (клиентский
// адрес и режим «через наш релей»), observed_host — последний IP агента, route_error —
// почему последний пуш маршрутов не прошёл проверку.
interface MRelayBind {
    kind: string;
    listen: number;
    server_id?: number;
    slot?: string;
    target_host?: string | null;
    target_port?: number | null;
}
interface MRelay {
    id: number; name: string; online: boolean; pending: boolean; last_seen: number | null; version: string | null;
    public_host: string | null; observed_host: string | null; route_error: string | null;
    binds: MRelayBind[];
}
const SLOT_DEFAULT = "awg1";
const CASCADE_PROVIDER = "Amnezia Cascade";
const reMockHost = /^[A-Za-z0-9.:_-]{1,253}$/;
const reMockSlot = /^[a-z][a-z0-9_-]{0,15}$/;
const normHost = (s: string) => {
    let v = s.trim();
    if (v.length >= 2 && v[0] === "[" && v[v.length - 1] === "]") v = v.slice(1, -1);
    return v;
};
const hostPort = (host: string, port: number) => (host.includes(":") ? `[${host}]:${port}` : `${host}:${port}`);
const hostsEqual = (a: string | null | undefined, b: string | null | undefined) =>
    normHost(a ?? "").toLowerCase() === normHost(b ?? "").toLowerCase();
const sameHost = (a: string | null | undefined, b: string | null | undefined) =>
    normHost(a ?? "") !== "" && hostsEqual(a, b);
// public_host из тела: undefined/null — не передан (для PUT — «не менять»), пустая строка —
// сбросить, иначе проверка формата как reHost у бэкенда.
const parsePublicHost = (v: unknown): { ok: true; value: string | null } | { ok: false; error: string } => {
    if (v === undefined || v === null) return { ok: true, value: null };
    if (typeof v !== "string") return { ok: false, error: "публичный адрес: строка" };
    const h = normHost(v);
    if (h === "") return { ok: true, value: null };
    if (!reMockHost.test(h)) return { ok: false, error: "публичный адрес: недопустимый хост" };
    return { ok: true, value: h };
};
// Порт цели по умолчанию для привязки: у vpn — порт внешней цели или порт канала сервера,
// у поверхностей панели — их обычные порты.
const slotPort = (slot: string) => NET_SLOTS.find(s => s.name === slot)?.listen_port ?? 27944;
const bindDefaultPort = (kind: string, slot: string, targetPort: number | null) => {
    if (kind === "vpn") return targetPort ?? slotPort(slot);
    return kind === "hub" ? 8443 : kind === "sub" ? 443 : 8080;
};
const bindSlot = (b: MRelayBind) => b.slot || SLOT_DEFAULT;

const mrelays: MRelay[] = [
    // Версия уже равна цели обновления (MOCK_LATEST): кнопки «Обновить релей» нет.
    { id: 1, name: "RU relay", online: true, pending: false, last_seen: now() - 15, version: MOCK_LATEST,
      public_host: "198.51.100.10", observed_host: "203.0.113.10", route_error: null,
      binds: [
          // сервер core (0), канал awg1 — на него ссылается published-точка входа «Москва»
          { kind: "vpn", listen: 51820, server_id: 0, slot: "awg1", target_host: null, target_port: null },
          // сервер core (0), канал sen0 — второй кандидат для ротации relay на sen0
          { kind: "vpn", listen: 51826, server_id: 0, slot: "sen0", target_host: null, target_port: null },
          // внешний UDP-форвардер: сервер Frankfurt (1), канал awg1 → Amnezia Cascade (entrypoint #6)
          { kind: "vpn", listen: 51824, server_id: 1, slot: "awg1", target_host: "185.10.20.40", target_port: 51820 },
          { kind: "sub", listen: 443 },
      ] },
    // Версия старше цели обновления (ниже MOCK_LATEST): кнопка «Обновить релей» есть,
    // после обновления версия станет MOCK_LATEST — и кнопка исчезнет.
    { id: 2, name: "SPb edge", online: true, pending: false, last_seen: now() - 30, version: "0.6.2",
      public_host: "198.51.100.11", observed_host: "203.0.113.44", route_error: null,
      binds: [
          { kind: "vpn", listen: 51821, server_id: 0, slot: "awg1", target_host: null, target_port: null },
          // второй канал того же сервера — альтернативный online-релей для ротации relay на sen0
          { kind: "vpn", listen: 51825, server_id: 0, slot: "sen0", target_host: null, target_port: null },
      ] },
];
let relayId = 2;
// Релеи, у которых сейчас имитируется обновление (повторный POST — 409, без дублей таймеров).
const mrelayUpdating = new Set<number>();
// Строка подключения БЕЗ маршрутов: релей подключается, затем панель пришлёт привязки
// агенту (в моке они просто живут с записью релея).
const relayStr = (id: number) => "awgrelay://" + Buffer.from(JSON.stringify({
    v: 1, h: "localhost", p: 8443, pin: crypto.randomBytes(32).toString("base64url"), n: id, s: crypto.randomBytes(16).toString("base64url"),
})).toString("base64url");

// Разбор binds из запроса (как parseBinds в internal/ui/relays.go): vpn — server_id+slot или
// внешняя пара target_host/target_port (только vpn; server_id у внешней цели необязателен),
// listen пустой — порт цели, занятый — следующий свободный. Возвращает готовые привязки с
// фактическим listen или текст ошибки.
const relayBindsOk = (binds: unknown): MRelayBind[] | string => {
    if (binds === undefined || binds === null) return [];
    if (!Array.isArray(binds)) return "binds: нужен массив";
    if (binds.length > 8) return "binds: до 8 пересылок";
    const out: MRelayBind[] = [];
    const used = new Set<number>();
    for (const raw of binds) {
        if (!raw || typeof raw !== "object") return "binds: неверный элемент";
        const b = raw as Record<string, unknown>;
        const kind = String(b.kind ?? "");
        if (!(["vpn", "hub", "sub", "ui"] as const).includes(kind as "vpn")) return "binds: kind должен быть vpn, hub, sub или ui";
        const hasTargetRaw = (b.target_host !== undefined && b.target_host !== null) || (b.target_port !== undefined && b.target_port !== null);
        let serverId: number | null = null;
        let slot = SLOT_DEFAULT;
        let targetHost: string | null = null;
        let targetPort: number | null = null;
        if (kind === "vpn") {
            if (b.server_id !== undefined && b.server_id !== null) {
                const sid = Number(b.server_id);
                if (!Number.isInteger(sid) || sid < 0 || (sid !== 0 && !mnodes.some(n => n.id === sid))) return `binds: сервер #${String(b.server_id)} не найден`;
                serverId = sid;
            }
            if (typeof b.slot === "string" && b.slot !== "") {
                if (!reMockSlot.test(b.slot)) return "binds: канал — 1–16 символов [a-z0-9_-], начиная с буквы";
                slot = b.slot;
            }
            const th = typeof b.target_host === "string" ? normHost(b.target_host) : "";
            const hasTP = b.target_port !== undefined && b.target_port !== null;
            if (th !== "" || hasTP) {
                if (th === "" || !hasTP) return "binds: target_host и target_port задаются парой";
                if (!reMockHost.test(th)) return "binds: недопустимый target_host";
                const tp = Number(b.target_port);
                if (!Number.isInteger(tp) || tp < 1 || tp > 65535) return "binds: target_port: 1–65535";
                targetHost = th; targetPort = tp;
            }
            if (serverId === null && targetHost === null) return "binds: для vpn нужен server_id или внешняя цель target_host/target_port";
            if (serverId === null && slot !== SLOT_DEFAULT) return "binds: slot задаётся только вместе с server_id";
        } else {
            if (b.server_id !== undefined && b.server_id !== null) return "binds: server_id задаётся только для kind vpn";
            if (hasTargetRaw) return "binds: внешняя цель (target_host/target_port) допустима только для kind vpn";
        }
        // listen: явный свободный порт — берём его; иначе порт цели или следующий свободный.
        let want = 0;
        if ((typeof b.listen === "number" || typeof b.listen === "string") && b.listen !== "") {
            const p = Number(b.listen);
            if (Number.isInteger(p) && p > 0 && p <= 65535) want = p;
        }
        let listen = want > 0 && !used.has(want) ? want : 0;
        if (!listen) {
            let p = bindDefaultPort(kind, slot, targetPort);
            while (used.has(p)) p++;
            if (p > 65535) return "binds: нет свободных портов";
            listen = p;
        }
        used.add(listen);
        const o: MRelayBind = { kind, listen };
        if (kind === "vpn") {
            if (serverId !== null) o.server_id = serverId;
            o.slot = slot;
            o.target_host = targetHost;
            o.target_port = targetPort;
        }
        out.push(o);
    }
    return out;
};

// Одна и та же привязка (как sameBind в internal/ui/relays.go): вид, listen, канал, сервер и
// внешняя цель. По ней видно, сохранилась ли привязка, на которую ссылается точка входа.
const sameBind = (a: MRelayBind, b: MRelayBind) => {
    if (a.kind !== b.kind || a.listen !== b.listen || bindSlot(a) !== bindSlot(b)) return false;
    if ((a.server_id ?? null) !== (b.server_id ?? null)) return false;
    const ah = a.target_host ?? null, bh = b.target_host ?? null;
    const ap = a.target_port ?? null, bp = b.target_port ?? null;
    if ((ah === null) !== (bh === null) || (ap === null) !== (bp === null)) return false;
    if (ah !== null && !sameHost(ah, bh)) return false;
    return ap === null || ap === bp;
};
// Активные (published|draining) точки входа, ссылающиеся на релей, и те из них, что
// потеряли свою vpn-привязку после изменения списка binds.
const activeRelayEntrypoints = (relayId: number) =>
    NET_ENDPOINTS.filter(e => e.kind === "relay" && e.relay_id === relayId && (e.state === "published" || e.state === "draining"));
const epBindMatches = (b: MRelayBind, ep: MEntrypoint) =>
    b.kind === "vpn" && b.server_id != null && b.server_id === ep.server_id && bindSlot(b) === ep.slot && b.listen === ep.port;
const affectedByBindChange = (relayId: number, oldBinds: MRelayBind[], newBinds: MRelayBind[]) => {
    const out: MEntrypoint[] = [];
    for (const ep of activeRelayEntrypoints(relayId)) {
        const old = oldBinds.find(b => epBindMatches(b, ep));
        if (!old) continue;
        if (!newBinds.some(nb => sameBind(old, nb))) out.push(ep);
    }
    return out;
};

// ── API-ключи ──
const apiKeys = [{ id: 1, label: "ci-bot", prefix: "awgk_Xk2mQ9aB…", server_id: 0, servers: [0], created_at: now() - 86400 * 5, last_used: now() - 3600 as number | null }];
let apiId = 1;

// ── мастер-ключи sen:// ──
interface Dev { id: number; device_id: string; device_name: string; platform: string; version: string; created_at: number; last_seen: number | null; rekey_requested: boolean; online: boolean; lastHandshake: number; rx: number; tx: number }
interface MK extends RawLimits { id: number; uuid: string; label: string; device_limit: number; created_at: number; secret: Buffer; devs: Dev[]; servers: number[]; deleting?: number[] }
let mkId = 1, devId = 1;
const dev = (name: string, platform: string, online: boolean, version = "0.6.5"): Dev => ({ id: devId++, device_id: crypto.randomUUID(), device_name: name, platform, version, created_at: now() - 86400, last_seen: now() - rnd(900), rekey_requested: false, online, lastHandshake: now() - rnd(300), rx: rnd(9e8), tx: rnd(3e8) });
const allMasters: MK[] = [{ id: mkId++, uuid: crypto.randomUUID(), label: "Семья", device_limit: 2, created_at: now() - 86400 * 2, secret: crypto.randomBytes(16), devs: [dev("MacBook Ивана", "macOS", true), dev("Windows-ПК", "Windows", false, "0.6.2")], servers: [0, 1, 2], traffic_limit_bytes: 1 * TB, used_bytes: 940 * GB },   // все места заняты; трафик почти исчерпан; Tokyo (2) ещё не получил устройства
    { id: mkId++, uuid: crypto.randomUUID(), label: "Офис", device_limit: 5, created_at: now() - 86400, secret: crypto.randomBytes(16), devs: [dev("Роутер дачи", "Linux", true)], servers: [0, 1], expires_at: now() - 2 * 86400 },   // срок истёк: устройства не подключаются
    { id: mkId++, uuid: crypto.randomUUID(), label: "Друзья", device_limit: 3, created_at: now() - 3600, secret: crypto.randomBytes(16), devs: [dev("Телефон Оли", "Android", true), dev("Ноутбук Оли", "Windows", false)], servers: [1], manual_block: true },   // заблокирован вручную; устройства под ним
    { id: mkId++, uuid: crypto.randomUUID(), label: "Родители", device_limit: 3, created_at: now() - 600, secret: crypto.randomBytes(16), devs: [], servers: [0] },   // без лимитов
    { id: mkId++, uuid: crypto.randomUUID(), label: "Подрядчики", device_limit: 2, created_at: now() - 300, secret: crypto.randomBytes(16), devs: [], servers: [0, 1], expires_at: now() + 30 * 86400, traffic_limit_bytes: 500 * GB, used_bytes: 120 * GB },   // в пределах лимита, срок действует
    { id: mkId++, uuid: crypto.randomUUID(), label: "Партнёры", device_limit: 2, created_at: now() - 900, secret: crypto.randomBytes(16), devs: [], servers: [0, 1], api_block: true },   // заблокирован по API
    { id: mkId++, uuid: crypto.randomUUID(), label: "Склад", device_limit: 4, created_at: now() - 120, secret: crypto.randomBytes(16), devs: [], servers: [0], traffic_limit_bytes: 250 * GB, used_bytes: 250 * GB }];   // трафик исчерпан: чип «закрыт по трафику», пока не сбросить счётчик
// В основном моке один сервер специально без мастер-ключей: на нём видно пустое состояние.
const emptyMasterkeysServer = 0;
const masters = allMasters;
const signPub = crypto.randomBytes(32);
const mkOut = (m: MK) => ({ id: m.id, uuid: m.uuid, label: m.label, device_limit: m.device_limit, devices: m.devs.length, servers: m.servers, created_at: m.created_at, ...limitView(m), ...(m.deleting ? { deleting: m.deleting } : {}) });
// Мок: устройство «догнано» на всех серверах ключа, кроме Tokyo (id 2 — ещё не подключалась).
const devTorrent = (d: Dev) => !!torrentOf[0]?.enabled && d.id === masters[0]?.devs[1]?.id;
const devOut = (m: MK, d: Dev) => ({ ...d,
    priority: shapingOf[0]?.enabled && (d.id === masters[0]?.devs[0]?.id || devTorrent(d)) ? "background" : "normal",
    torrent: devTorrent(d), servers_total: m.servers.length, servers_ok: m.servers.filter(s => s !== 2).length,
    ips: m.servers.filter(s => s !== 2).map(s => ({ server_id: s, ip: `10.9.0.${50 + d.id + s * 10}` })) });
const find = (id: string) => masters.find(m => m.id === Number(id) && !m.deleting);

// ── бренд панели и её самообновление (как internal/ui/panel_update.go) ──
// POST /ui/panel/update за авторизацией запускает «перезапуск»: с этого момента и 1.5–3.5 с
// GET /ui/brand отвечает 503 (UI видит, что панель пропадала), потом снова 200 с той же
// версией — опрос в «Настройки → О панели» завершится и перезагрузит страницу. Занятость
// (409 на повторный POST) снимается через ~6 с, чтобы обновление можно было показать ещё раз.
let panelDownUntil = 0;
let panelBusyUntil = 0;
// Как на сервере: за авторизацией, без токена — 401 «Unauthorized» (на него панель выходит из сессии).
app.get("/ui/brand", (q, r) => {
    if (!q.headers.authorization) { r.status(401).json({ error: "Unauthorized" }); return; }
    if (Date.now() < panelDownUntil) { r.status(503).json({ error: "Панель перезапускается" }); return; }
    r.json({ brand: "Forgetting", channel: "Beta", version: MOCK_VERSION, can_update: true });
});
// Как internal/ui/update_check.go: новая версия есть — кнопка «Обновить» видна в блоке бренда,
// а цель обновления нод и релеев — MOCK_LATEST (версии ниже неё получают кнопку обновления).
// В моке панель всегда «умеет» обновляться сама (can_update как в /ui/brand).
app.get("/ui/update-check", (q, r) => {
    if (!q.headers.authorization) { r.status(401).json({ error: "Unauthorized" }); return; }
    r.json({
        current: MOCK_VERSION,
        latest: MOCK_LATEST,
        available: true,
        url: `https://github.com/maeneko/forgetting/releases/tag/v${MOCK_LATEST}`,
        can_update: true,
    });
});
app.post("/ui/panel/update", (q, r) => {
    if (!q.headers.authorization) { r.status(401).json({ error: "Unauthorized" }); return; }
    if (Date.now() < panelBusyUntil) { r.status(409).json({ error: "Обновление панели уже запущено" }); return; }
    const t = Date.now();
    panelDownUntil = t + 1500 + rnd(2000);
    panelBusyUntil = t + 6000;
    r.status(202).json({ ok: true, updating: true });
});

// ── сети: каналы vpn/sen, точки входа и переносы ─────────────────────────────
// Вкладка «Сети» скрыта, пока нет /ui/capabilities (requiresMultiNetwork).
const NET_SLOTS = [
    { name: "awg1", kind: "vpn", state: "up",   listen_port: 51820, subnet: "10.9",  endpoint: "vpn.example.com:51820", server_pub: b64(32), gen: GEN, dns: "1.1.1.1", keepalive: 25, mtu: 1320, published: true },
    { name: "sen0", kind: "sen", state: "up",   listen_port: 51821, subnet: "10.10", endpoint: "sen.example.com:51821", server_pub: b64(32), gen: GEN, dns: "1.1.1.1", keepalive: 25, mtu: 1320, published: true },
    { name: "sen1", kind: "sen", state: "down", listen_port: 51822, subnet: "10.11", endpoint: "sen.example.com:51822", server_pub: b64(32), gen: GEN, dns: "1.1.1.1", keepalive: 25, mtu: 1320, published: false },
];
const NET_PEERS: Record<string, { device_id: number; ip: string; peer_pub: string; state: string; drain_until: number | null; entrypoint_id?: number | null }[]> = {
    awg1: [
        { device_id: 1, ip: "10.9.0.2", peer_pub: b64(32), state: "active", drain_until: null, entrypoint_id: 1 },
        { device_id: 2, ip: "10.9.0.3", peer_pub: b64(32), state: "active", drain_until: null, entrypoint_id: 1 },
    ],
    sen0: [
        { device_id: 3, ip: "10.10.0.2", peer_pub: b64(32), state: "active", drain_until: null, entrypoint_id: 2 },
        { device_id: 4, ip: "10.10.0.3", peer_pub: b64(32), state: "draining", drain_until: now() + 3600, entrypoint_id: 2 },
        // Устройство 2 переезжает с awg1 на sen0: пир есть в обеих сетях — для подсказки при наведении.
        { device_id: 2, ip: "10.10.0.4", peer_pub: b64(32), state: "draining", drain_until: now() + 3600, entrypoint_id: 2 },
    ],
    sen1: [],
};
// Пиры SEN-каналов добавляются к счётчику health.peers (как в панели через /api/slots).
const mockSenPeers = (NET_PEERS.sen0?.length ?? 0) + (NET_PEERS.sen1?.length ?? 0);
// Все сети устройства на сервере — как поле networks в ответе networksSlot.
const netPeerNetworks = (deviceId: number) =>
    Object.entries(NET_PEERS).flatMap(([slot, list]) => list
        .filter(p => p.device_id === deviceId)
        .map(p => ({ slot, ip: p.ip, state: p.state, drain_until: p.drain_until })));
// Точки входа (как entrypoints в internal/ui/networks.go): одна таблица на все серверы,
// у каждой строки server_id; один published на server_id+slot. Поля — как в netEntrypointJSON.
type MEntrypoint = {
    id: number; server_id: number; slot: string; kind: string; host: string; port: number;
    relay_id: number | null; label: string; provider: string; state: string;
    published_at: number | null; drain_until: number | null; last_ok_at: number | null;
    last_handshake_at: number | null; note: string | null;
};
const NET_ENDPOINTS: MEntrypoint[] = [
    // core (server 0)
    { id: 1, server_id: 0, slot: "awg1", kind: "relay", host: "198.51.100.10", port: 51820, relay_id: 1, label: "Москва", provider: "reg.ru", state: "published", published_at: now() - 86400, drain_until: null, last_ok_at: now() - 60, last_handshake_at: now() - 30, note: "резервный вход" },
    { id: 2, server_id: 0, slot: "sen0", kind: "direct", host: "vpn.example.com", port: 51821, relay_id: null, label: "Франкфурт", provider: "hetzner", state: "published", published_at: now() - 3600, drain_until: null, last_ok_at: now() - 120, last_handshake_at: now() - 45, note: null },
    { id: 3, server_id: 0, slot: "sen0", kind: "direct", host: "old.example.com", port: 51821, relay_id: null, label: "старый вход", provider: "hetzner", state: "draining", published_at: now() - 172800, drain_until: now() + 3600, last_ok_at: now() - 900, last_handshake_at: now() - 800, note: "выводим" },
    { id: 4, server_id: 0, slot: "sen1", kind: "direct", host: "vpn.example.com", port: 51822, relay_id: null, label: "резерв", provider: "hetzner", state: "retired", published_at: now() - 259200, drain_until: null, last_ok_at: now() - 86400, last_handshake_at: null, note: null },
    // Amnezia Cascade, напрямую (DNAT): sen1, адрес и порт Cascade из my.amnezia.host
    { id: 5, server_id: 0, slot: "sen1", kind: "dnat", host: "185.10.20.30", port: 51820, relay_id: null, label: "Cascade · core", provider: CASCADE_PROVIDER, state: "published", published_at: now() - 600, drain_until: null, last_ok_at: null, last_handshake_at: null, note: "SSH: 185.10.20.30:22" },
    // Amnezia Cascade через релей: Frankfurt (server 1), awg1 → vpn-привязка RU relay (listen 51824)
    { id: 6, server_id: 1, slot: "awg1", kind: "relay", host: "198.51.100.10", port: 51824, relay_id: 1, label: "Cascade через релей", provider: CASCADE_PROVIDER, state: "published", published_at: now() - 300, drain_until: null, last_ok_at: null, last_handshake_at: null, note: "SSH: 185.10.20.40:2222" },
];
let netEpId = NET_ENDPOINTS.reduce((m, e) => Math.max(m, e.id), 0);
const NET_MOVES = [
    { id: 1, device_id: 2, from_slot: "awg1", to_slot: "sen0", state: "pending", updated_at: now() - 120 },
];
const NET_SERVER_IDS = [0, 1];
// Активный канал сервера: core остаётся на SEN (sen0), Frankfurt — на vpn-канале awg1,
// чтобы в моке были видны оба режима (релей доступен только на SEN).
const NET_ACTIVE_SLOT: Record<number, string> = { 0: "sen0", 1: "awg1" };
const netActiveSlot = (id: number) => NET_ACTIVE_SLOT[id] ?? "sen0";
const netServerName = (id: number) => id === 0 ? "core" : "Frankfurt";
const netSlotsFor = (_id: number) => NET_SLOTS;
const netEndpointsFor = (id: number) => NET_ENDPOINTS.filter(e => e.server_id === id);
const epView = (e: MEntrypoint) => ({ ...e });
// Опубликован ли канал сервера (published-точка входа) — как netPublished в networks_api.go.
const netPublished = (id: number, slot: string) =>
    NET_ENDPOINTS.some(e => e.server_id === id && e.slot === slot && e.state === "published");
// Перевод активных устройств канала на новый адрес (assign_devices у client-address).
const netAssignPeers = (slot: string, epId: number) => {
    let n = 0;
    for (const p of NET_PEERS[slot] ?? []) {
        if (p.state === "active") { p.entrypoint_id = epId; n++; }
    }
    return n;
};
const netDetail = (id: number) => ({
    server_id: id,
    name: netServerName(id),
    online: id === 0 || !!mnodes.find(n => n.id === id)?.online,
    active_slot: netActiveSlot(id),
    last_seen: id === 0 ? null : now() - 45,
    slots: netSlotsFor(id).map(s => ({ ...s, published: netPublished(id, s.name), peers: { active: NET_PEERS[s.name]?.filter(p => p.state === "active").length ?? 0, draining: NET_PEERS[s.name]?.filter(p => p.state === "draining").length ?? 0 } })),
    entrypoints: netEndpointsFor(id).map(epView),
    moves: NET_MOVES,
    capabilities: { multi_network: true },
});
const netSummary = (id: number) => {
    const d = netDetail(id);
    return {
        server_id: d.server_id, name: d.name, online: d.online, active_slot: d.active_slot,
        slots: d.slots.map(s => ({ name: s.name, kind: s.kind, state: s.state, listen_port: s.listen_port, subnet: s.subnet, published: s.published })),
        entrypoints_count: d.entrypoints.length, pending_moves: d.moves.filter(m => m.state === "pending" || m.state === "running").length,
        last_seen: d.last_seen,
    };
};

// ── запись точек входа: POST/PUT/DELETE /ui/networks/:server/entrypoints* ────
// Как internal/ui/networks_write.go: непереданные поля остаются как были, одна published
// на server_id+slot (без confirm_replace — 409 old_entrypoint, с ним — прежняя в draining).
// Для kind relay нужна vpn-привязка релея с тем же каналом и портом listen, а host должен
// совпадать с public_host релея. state принимается из тела (по умолчанию published).
const EP_KINDS = ["direct", "relay", "dnat"];
const EP_STATES = ["published", "draining", "retired"];
type EntrypointBody = Record<string, unknown>;
const netCheckServer = (raw: string | undefined): { id: number } | { status: number; error: string } => {
    const id = Number(raw);
    if (raw === undefined || raw === "" || !Number.isInteger(id) || id < 0) return { status: 400, error: "Неверный id сервера" };
    if (!NET_SERVER_IDS.includes(id)) return { status: 404, error: "Сервер не найден" };
    return { id };
};
const netEntrypointApply = (body: EntrypointBody, base: MEntrypoint): { ep: MEntrypoint } | { status: number; error: string } => {
    const e: MEntrypoint = { ...base };
    if (typeof body.slot === "string") {
        const slot = body.slot.trim();
        if (slot !== "" && !reMockSlot.test(slot)) return { status: 400, error: `канал ${JSON.stringify(slot)}: допустимо 1–16 символов [a-z0-9_-], начиная с буквы` };
        e.slot = slot || SLOT_DEFAULT;
    }
    if (e.slot === "") e.slot = SLOT_DEFAULT;
    if (typeof body.kind === "string") e.kind = body.kind.trim();
    if (!EP_KINDS.includes(e.kind)) return { status: 400, error: "вид точки входа: direct, relay или dnat" };
    if (typeof body.state === "string" && EP_STATES.includes(body.state)) e.state = body.state;
    if (typeof body.host === "string") e.host = normHost(body.host);
    if (e.host === "") return { status: 400, error: "адрес точки входа не задан" };
    if (e.host.length > 255) return { status: 400, error: "адрес точки входа: до 255 символов" };
    if ("port" in body) {
        const p = Number(body.port);
        if (!Number.isInteger(p) || p < 1 || p > 65535) return { status: 400, error: "порт точки входа: 1–65535" };
        e.port = p;
    }
    if (e.port < 1 || e.port > 65535) return { status: 400, error: "порт точки входа: 1–65535" };
    if ("relay_id" in body) {
        if (body.relay_id === null) e.relay_id = null;
        else {
            const rid = Number(body.relay_id);
            if (!Number.isInteger(rid) || rid <= 0) return { status: 400, error: "relay_id: целое число релея" };
            e.relay_id = rid;
        }
    }
    if (typeof body.label === "string") e.label = body.label;
    if (e.label.length > 80) return { status: 400, error: "подпись: до 80 символов" };
    if (typeof body.provider === "string") e.provider = body.provider;
    if (e.provider.length > 64) return { status: 400, error: "провайдер: до 64 символов" };
    if ("note" in body) {
        if (typeof body.note === "string") e.note = body.note === "" ? null : body.note;
        else if (body.note === null) e.note = null;
    }
    // relay_id имеет смысл только у relay: у direct/dnat он очищается.
    if (e.kind !== "relay") { e.relay_id = null; return { ep: e }; }
    if (e.relay_id === null) return { status: 400, error: "для relay нужен relay_id" };
    const relay = mrelays.find(x => x.id === e.relay_id);
    if (!relay) return { status: 400, error: "релей не найден" };
    const publicHost = normHost(relay.public_host ?? "");
    if (publicHost === "") return { status: 400, error: `у релея «${relay.name}» не задан публичный адрес (public_host)` };
    if (!sameHost(e.host, publicHost)) return { status: 400, error: `адрес точки входа должен совпадать с публичным адресом релея ${publicHost}` };
    // vpn-привязка этого релея к серверу и каналу должна существовать, а порт — совпадать с listen.
    const match: MRelayBind[] = [];
    let otherSlot = "";
    for (const b of relay.binds) {
        if (b.kind !== "vpn" || b.server_id == null || b.server_id !== e.server_id) continue;
        if (bindSlot(b) !== e.slot) { otherSlot = bindSlot(b); continue; }
        match.push(b);
    }
    if (match.length === 0) {
        if (otherSlot !== "") return { status: 409, error: `релей привязан к каналу ${otherSlot} сервера #${e.server_id}` };
        return { status: 400, error: `у релея нет vpn-привязки к серверу #${e.server_id} (канал ${e.slot})` };
    }
    if (!match.some(b => b.listen === e.port)) {
        return { status: 400, error: `порт точки входа должен совпадать с портом прослушивания привязки (${match[0].listen})` };
    }
    return { ep: e };
};
// Инвариант «один published на server_id+slot». Без confirm возвращает конфликтную строку
// (ничего не меняя), с confirm переводит остальные published в draining.
const netEpConflict = (serverId: number, ep: MEntrypoint, confirm: boolean): { conflict: MEntrypoint } | { old: MEntrypoint } | null => {
    if (ep.state !== "published") return null;
    const others = NET_ENDPOINTS.filter(x => x.server_id === serverId && x.slot === ep.slot && x.state === "published" && x.id !== ep.id);
    if (others.length === 0) return null;
    if (!confirm) return { conflict: others[0] };
    for (const o of others) { o.state = "draining"; o.drain_until = o.drain_until ?? now() + 3600; }
    return { old: others[0] };
};

// ── ротация ──────────────────────────────────────────────────────────────────
// Мок повторяет контракт internal/ui/rotation_api.go: политики трёх уровней,
// resolved, история запусков и матрица компонентов. Один запуск уже в истории,
// чтобы вкладка не выглядела пустой; новый создаётся кнопкой «Запустить».
const ROT_LOCAL = ["i1", "endpoint", "relay", "psk", "device_key"];
const ROT_STRUCTURAL = ["server_key", "listen_port", "subnet", "identity"];
const ROT_ALL = [...ROT_LOCAL, ...ROT_STRUCTURAL];
// В ротации доступны только I1 и релей: на awg1 — только I1 (ключи vpn:// не трогаем),
// на SEN-каналах (sen0/sen1) — I1 и релей. Остальные известные компоненты (ROT_ALL)
// остаются в unsupported_components и блокируют запуск, если попали в политику.
const rotSupportedFor = (slot: string) =>
    slot === SLOT_DEFAULT ? ["i1"] : ["i1", "relay"];
const rotUnsupportedFor = (slot: string) => ROT_ALL.filter(x => !rotSupportedFor(slot).includes(x));
const rotUnsupportedReason = (component: string) =>
    `${component}: в разработке: в ротации доступны только I1 и релей`;
const rotPolicy = (scope: string, server_id: number, channel: string, over: Record<string, unknown> = {}) => ({
    id: scope === "global" ? 1 : scope === "server" ? 2 : 3,
    scope, server_id, channel,
    enabled: true,
    preset: "safe",
    components: ["i1"],
    relay_ids: [] as number[],
    interval_min_hours: 60,
    interval_max_hours: 120,
    days: [] as string[],
    hours: [] as number[],
    cohort_total: 1,
    cohort_index: 0,
    next_at: now() + 3600,
    ...over,
});
let rotPolicies: { global: any; server: any; channel: any } = {
    global: rotPolicy("global", 0, ""),
    server: rotPolicy("server", 0, ""),
    channel: null,
};
let rotRuns: any[] = [{
    id: 1, policy_id: 1, server_id: 0, slot: "sen0", target_slot: "", state: "done", result: "ok",
    components: ["i1"], cohort_index: 0,
    started_at: now() - 86400, finished_at: now() - 86000, error: "", notes: [],
}];
let rotRunId = 1;
// Глобальный выключатель функции: выключенная ротация не принимает запуски
// (409, как в internal/ui/rotation_apply.go), но политики остаются как есть.
let rotationEnabled = true;
const rotResolved = () => rotPolicies.channel ?? rotPolicies.server ?? rotPolicies.global;
const rotPlan = (policy = rotResolved(), serverID = 0, slot = netActiveSlot(serverID)) => {
    const preset = policy?.preset ?? "safe";
    const raw: string[] = preset === "safe" ? ["i1"]
        : preset === "full" ? [...ROT_LOCAL, ...ROT_STRUCTURAL]
        : (Array.isArray(policy?.components) ? [...policy.components] : []);
    const components = raw.filter((x: string) => typeof x === "string");
    const supported = rotSupportedFor(slot);
    return {
        preset,
        components,
        cohort: {
            index: policy?.cohort_index ?? 0,
            total: preset === "safe" ? 1 : Math.max(1, Number(policy?.cohort_total ?? 1)),
            devices: [1, 2],
        },
        supported,
        unsupported: components.filter(x => !supported.includes(x)),
    };
};
// vpn-привязка релея к серверу и каналу.
const relayChannelBind = (relay: MRelay, serverID: number, slot: string) =>
    relay.binds.find(b => b.kind === "vpn" && b.server_id != null
        && b.server_id === serverID && bindSlot(b) === slot && b.listen >= 1 && b.listen <= 65535);
// Порт наследуемой привязки: тот же, если свободен у цели, иначе следующий свободный.
const inheritedListen = (target: MRelay, listen: number): number | null => {
    const used = new Set(target.binds.map(b => b.listen));
    let p = listen;
    while (used.has(p)) p++;
    return p <= 65535 ? p : null;
};
type RotRelayCandidate = { relay: MRelay; bind: MRelayBind; inherit: boolean; fromRelayId?: number };
// Кандидаты relay (как rotationRelayCandidates в internal/ui/rotation_relay.go):
// online-релей без ошибки маршрута, с public_host; своя vpn-привязка к серверу+каналу
// или (если текущая published-точка — relay) наследование одной привязки у неё.
const rotRelayCandidates = (serverID: number, slot: string, targets: unknown = []): RotRelayCandidate[] => {
    const want = new Set(Array.isArray(targets)
        ? targets.filter(x => typeof x === "number" && Number.isInteger(x) && x > 0) as number[]
        : []);
    const currentEp = NET_ENDPOINTS.find(e => e.server_id === serverID && e.slot === slot
        && e.kind === "relay" && e.state === "published" && e.relay_id != null);
    const current = currentEp?.relay_id ?? 0;
    const currentRelay = current > 0 ? mrelays.find(r => r.id === current) : undefined;
    const sourceBind = currentRelay ? relayChannelBind(currentRelay, serverID, slot) : undefined;
    const all: RotRelayCandidate[] = [];
    for (const relay of [...mrelays].sort((a, b) => a.id - b.id)) {
        if (relay.id === current || !relay.online || relay.pending || relay.route_error) continue;
        if (want.size > 0 && !want.has(relay.id)) continue;
        if (normHost(relay.public_host ?? "") === "") continue;
        const own = relayChannelBind(relay, serverID, slot);
        if (own) { all.push({ relay, bind: own, inherit: false }); continue; }
        if (!currentRelay || !sourceBind) continue;
        const listen = inheritedListen(relay, sourceBind.listen);
        if (listen === null) continue;
        // Наследуется одна привязка канала: listen старого (или следующий свободный),
        // target_host/target_port сохраняются. У старого релея привязка остаётся.
        all.push({
            relay,
            bind: {
                kind: "vpn", listen, server_id: serverID, slot,
                target_host: sourceBind.target_host ?? null, target_port: sourceBind.target_port ?? null,
            },
            inherit: true,
            fromRelayId: currentRelay.id,
        });
    }
    if (all.length <= 1 || current === 0) return all;
    // По кругу, начиная со следующего после текущего опубликованного релея.
    const idx = all.findIndex(c => c.relay.id > current);
    const start = idx >= 0 ? idx : 0;
    return [...all.slice(start), ...all.slice(0, start)];
};
// Переключение опубликованной точки входа канала на другой релей: наследующая привязка
// добавляется цели (у старого остаётся), прежние published уходят в draining (источник —
// на 24 ч как резервный маршрут, прочие — без срока), точка входа релея публикуется
// (kind=relay), активные пиры канала переводятся на неё.
const rotSwitchRelay = (serverID: number, slot: string, targets: unknown = []) => {
    const cand = rotRelayCandidates(serverID, slot, targets)[0];
    if (!cand) return null;
    const { relay, bind, inherit } = cand;
    if (inherit) relay.binds.push({ ...bind });
    const host = normHost(relay.public_host ?? "");
    const cur = NET_ENDPOINTS.find(e => e.server_id === serverID && e.slot === slot
        && e.kind === "relay" && e.relay_id === relay.id);
    const prev = NET_ENDPOINTS.filter(e => e.server_id === serverID && e.slot === slot
        && e.state === "published" && e !== cur);
    // Источник старой точки входа (обычно одна published на канал) — резерв на 24 ч.
    const sourceId = prev.length > 0 ? prev[0].id : null;
    for (const ep of prev) {
        ep.state = "draining";
        ep.drain_until = ep.id === sourceId ? now() + 24 * 3600 : null;
    }
    let ep = cur;
    if (!ep) {
        ep = {
            id: ++netEpId, server_id: serverID, slot, kind: "relay", host, port: bind.listen,
            relay_id: relay.id, label: relay.name, provider: "", state: "published",
            published_at: now(), drain_until: null, last_ok_at: null, last_handshake_at: null, note: null,
        };
        NET_ENDPOINTS.push(ep);
    } else {
        ep.kind = "relay"; ep.host = host; ep.port = bind.listen; ep.relay_id = relay.id;
        ep.label = relay.name; ep.state = "published";
        ep.published_at = ep.published_at ?? now(); ep.drain_until = null;
    }
    netAssignPeers(slot, ep.id);
    return ep;
};
// Запуск в моке «доигрывает» сам: через две секунды после старта он готов.
const rotAdvance = () => {
    for (const run of rotRuns) {
        if (run.state === "running" && now() - (run.started_at ?? 0) > 2) {
            run.state = "done"; run.result = "ok"; run.finished_at = now();
        }
    }
};
const rotRunOut = (run: any) => {
    const { devices: _devices, ...rest } = run;
    return rest;
};
const rotRunDetail = (run: any) => ({
    run: rotRunOut(run),
    devices: [1, 2, 3].map(id => ({ device_id: id, state: run.state === "done" ? "confirmed" : "pending", applied_at: null, confirmed_at: null, last_error: "" })),
    progress: run.state === "done"
        ? { total: 3, pending: 0, applied: 0, confirmed: 3, timeout: 0, failed: 0 }
        : { total: 3, pending: 3, applied: 0, confirmed: 0, timeout: 0, failed: 0 },
});

app.get("/ui/capabilities", (_q, r) => r.json({ multi_network: true }));
app.get("/ui/networks", (q, r) => {
    const raw = q.query.server;
    if (raw !== undefined) {
        const id = Number(raw);
        if (!Number.isInteger(id) || !NET_SERVER_IDS.includes(id)) { r.status(404).json({ error: "Сервер не найден" }); return; }
        r.json({ servers: [netSummary(id)] }); return;
    }
    r.json({ servers: NET_SERVER_IDS.map(netSummary) });
});
app.get("/ui/networks/:server", (q, r) => {
    const id = Number(q.params.server);
    if (!Number.isInteger(id) || !NET_SERVER_IDS.includes(id)) { r.status(404).json({ error: "Сервер не найден" }); return; }
    r.json(netDetail(id));
});
app.get("/ui/networks/:server/slots/:slot", (q, r) => {
    const id = Number(q.params.server);
    if (!Number.isInteger(id) || !NET_SERVER_IDS.includes(id)) { r.status(404).json({ error: "Сервер не найден" }); return; }
    const slot = netSlotsFor(id).find(s => s.name === q.params.slot);
    if (!slot) { r.status(404).json({ error: "Канал не найден" }); return; }
    const peers = (NET_PEERS[slot.name] ?? []).map(p => ({ ...p, networks: netPeerNetworks(p.device_id) }));
    r.json({ server_id: id, slot, peers, entrypoints: netEndpointsFor(id).filter(e => e.slot === slot.name).map(epView) });
});

// Запись точек входа (как internal/ui/networks_write.go). Ответ — всегда epView (без секретов).
app.post("/ui/networks/:server/entrypoints", (q, r) => {
    const srv = netCheckServer(q.params.server);
    if ("error" in srv) return r.status(srv.status).json({ error: srv.error });
    const body = (q.body ?? {}) as EntrypointBody;
    const base: MEntrypoint = {
        id: 0, server_id: srv.id, slot: SLOT_DEFAULT, kind: "", host: "", port: 0, relay_id: null, label: "",
        provider: "", state: "published", published_at: now(), drain_until: null, last_ok_at: null, last_handshake_at: null, note: null,
    };
    const applied = netEntrypointApply(body, base);
    if ("error" in applied) return r.status(applied.status).json({ error: applied.error });
    const ep = applied.ep;
    const res = netEpConflict(srv.id, ep, body.confirm_replace === true);
    if (res && "conflict" in res) {
        return r.status(409).json({ error: "на канале уже есть опубликованная точка входа — подтвердите замену", old_entrypoint: epView(res.conflict), confirm_required: true });
    }
    ep.id = ++netEpId;
    NET_ENDPOINTS.push(ep);
    r.status(201).json(epView(ep));
});
app.put("/ui/networks/:server/entrypoints/:id", (q, r) => {
    const srv = netCheckServer(q.params.server);
    if ("error" in srv) return r.status(srv.status).json({ error: srv.error });
    const id = Number(q.params.id);
    if (!Number.isInteger(id) || id <= 0) return r.status(400).json({ error: "Неверный id точки входа" });
    const ep = NET_ENDPOINTS.find(e => e.id === id && e.server_id === srv.id);
    if (!ep) return r.status(404).json({ error: "Точка входа не найдена" });
    const body = (q.body ?? {}) as EntrypointBody;
    const applied = netEntrypointApply(body, ep);
    if ("error" in applied) return r.status(applied.status).json({ error: applied.error });
    const next = applied.ep;
    const res = netEpConflict(srv.id, next, body.confirm_replace === true);
    if (res && "conflict" in res) {
        return r.status(409).json({ error: "на канале уже есть опубликованная точка входа — подтвердите замену", old_entrypoint: epView(res.conflict), confirm_required: true });
    }
    Object.assign(ep, next);
    r.json(epView(ep));
});
// Удаление идемпотентно: отсутствие строки — не ошибка; чужой сервер — 404.
app.delete("/ui/networks/:server/entrypoints/:id", (q, r) => {
    const srv = netCheckServer(q.params.server);
    if ("error" in srv) return r.status(srv.status).json({ error: srv.error });
    const id = Number(q.params.id);
    if (!Number.isInteger(id) || id <= 0) return r.status(400).json({ error: "Неверный id точки входа" });
    const i = NET_ENDPOINTS.findIndex(e => e.id === id);
    if (i >= 0 && NET_ENDPOINTS[i].server_id !== srv.id) return r.status(404).json({ error: "Точка входа не найдена" });
    if (i >= 0) NET_ENDPOINTS.splice(i, 1);
    r.json({ success: true, id });
});
// Смена состояния кнопками вкладки «Сети» (как networksEntrypointAction): publish проверяет
// «один published на канал» и без confirm_replace отвечает 409 old_entrypoint.
for (const act of ["publish", "drain", "retire"] as const) {
    app.post(`/ui/networks/:server/entrypoints/:id/${act}`, (q, r) => {
        const srv = netCheckServer(q.params.server);
        if ("error" in srv) return r.status(srv.status).json({ error: srv.error });
        const id = Number(q.params.id);
        if (!Number.isInteger(id) || id <= 0) return r.status(400).json({ error: "Неверный id точки входа" });
        const ep = NET_ENDPOINTS.find(e => e.id === id && e.server_id === srv.id);
        if (!ep) return r.status(404).json({ error: "Точка входа не найдена" });
        if (act === "publish") {
            const res = netEpConflict(srv.id, { ...ep, state: "published" }, q.body?.confirm_replace === true);
            if (res && "conflict" in res) {
                return r.status(409).json({ error: "на канале уже есть опубликованная точка входа — подтвердите замену", old_entrypoint: epView(res.conflict), confirm_required: true });
            }
            ep.state = "published";
            ep.published_at = ep.published_at ?? now();
            ep.drain_until = null;
        } else if (act === "drain") {
            ep.state = "draining";
            ep.drain_until = ep.drain_until ?? now() + 3600;
        } else {
            ep.state = "retired";
            ep.drain_until = null;
        }
        r.json(epView(ep));
    });
}

app.get("/ui/rotation", (q, r) => {
    rotAdvance();
    const raw = q.query.server;
    const serverID = raw === undefined ? 0 : Number(raw);
    if (!Number.isInteger(serverID) || serverID < 0) { r.status(400).json({ error: "Неверный id сервера" }); return; }
    const channel = String(q.query.channel || netActiveSlot(serverID));
    const resolved = rotPolicies.channel ?? rotPolicies.server ?? rotPolicies.global;
    r.json({
        server_id: serverID, channel,
        enabled: rotationEnabled,
        resolved,
        policies: rotPolicies,
        next_at: resolved?.next_at ?? null,
        supported_components: rotSupportedFor(channel),
        unsupported_components: rotUnsupportedFor(channel),
        active_run: rotRuns.find(x => ["queued", "running", "paused"].includes(x.state)) ?? null,
        runs: rotRuns.slice(0, 20).map(rotRunOut),
    });
});
app.put("/ui/rotation/enabled", (q, r) => {
    const value = q.body?.enabled;
    if (typeof value !== "boolean") { r.status(400).json({ error: "enabled: true или false" }); return; }
    rotationEnabled = value;
    r.json({ enabled: rotationEnabled });
});
const rotRelayIdsOk = (v: unknown): number[] | string => {
    if (v === undefined || v === null) return [];
    if (!Array.isArray(v)) return "relay_ids: нужен массив id релеев";
    const out: number[] = [];
    const seen = new Set<number>();
    for (const item of v) {
        if (typeof item !== "number" || !Number.isInteger(item) || item <= 0) return "relay_ids: нужны целые id релеев";
        if (seen.has(item)) return `relay_ids: id ${item} указан дважды`;
        seen.add(item);
        out.push(item);
    }
    return out;
};
app.put("/ui/rotation/policy", (q, r) => {
    const b = q.body ?? {};
    const scope = String(b.scope ?? "global");
    if (!["global", "server", "channel"].includes(scope)) { r.status(400).json({ error: "scope: global, server или channel" }); return; }
    if (scope === "channel" && !String(b.channel ?? "")) { r.status(400).json({ error: "channel обязателен" }); return; }
    const relayIDs = rotRelayIdsOk(b.relay_ids);
    if (typeof relayIDs === "string") { r.status(400).json({ error: relayIDs }); return; }
    const prev = rotPolicies[scope as "global" | "server" | "channel"];
    const p = rotPolicy(scope, Number(b.server_id ?? 0), String(b.channel ?? ""), {
        ...b,
        relay_ids: relayIDs,
        id: prev?.id ?? (scope === "global" ? 1 : scope === "server" ? 2 : 3),
        cohort_index: prev?.cohort_index ?? 0,
        next_at: now() + 3600,
    });
    rotPolicies[scope as "global" | "server" | "channel"] = p;
    r.json(p);
});
app.post("/ui/rotation/start", (q, r) => {
    rotAdvance();
    if (!rotationEnabled) { r.status(409).json({ error: "Ротация полностью отключена" }); return; }
    const body = q.body ?? {};
    const serverID = body.server_id === undefined || body.server_id === null ? 0 : Number(body.server_id);
    if (!Number.isInteger(serverID) || serverID < 0) { r.status(400).json({ error: "server_id: целое число сервера" }); return; }
    const channel = String(body.channel ?? netActiveSlot(serverID)).trim() || netActiveSlot(serverID);
    const policy = rotResolved();
    const plan = rotPlan(policy, serverID, channel);
    const relayIDs = Array.isArray(policy?.relay_ids) ? policy.relay_ids : [];
    const supported = rotSupportedFor(channel);
    const relayUnsupported = plan.components.includes("relay") && !supported.includes("relay");
    const relayMissing = plan.components.includes("relay") && !relayUnsupported
        && rotRelayCandidates(serverID, channel, relayIDs).length === 0;
    // Неподдерживаемые компоненты политики блокируют запуск по каждому компоненту;
    // релей на awg1 получает отдельную причину про SEN-каналы.
    const blocked: { component: string; reason: string }[] = [];
    for (const c of plan.components) {
        if (supported.includes(c)) continue;
        blocked.push({
            component: c,
            reason: c === "relay"
                ? "relay: ротация релея доступна только на SEN-каналах (sen0/sen1) — ключи vpn:// не затрагиваются"
                : rotUnsupportedReason(c),
        });
    }
    if (relayMissing) {
        blocked.push({
            component: "relay",
            reason: `relay: нет другого доступного релея для сервера #${serverID} (канал ${channel})`,
        });
    }
    if (body.dry_run) {
        r.json({ plan, would_start: blocked.length === 0, blocked });
        return;
    }
    if (blocked.length > 0) {
        r.status(409).json({ error: blocked[0].reason, unsupported_components: plan.unsupported });
        return;
    }
    const notes: string[] = [];
    if (plan.components.includes("relay")) {
        const ep = rotSwitchRelay(serverID, channel, relayIDs);
        if (ep) {
            const relay = mrelays.find(x => x.id === ep.relay_id);
            const name = relay?.name ?? ep.label ?? "";
            notes.push(`relay — опубликованная точка входа переключена на релей ${name} (${hostPort(ep.host, ep.port)})`);
        }
    }
    const run = {
        id: ++rotRunId, policy_id: policy?.id ?? 1, server_id: serverID, slot: channel, target_slot: "",
        state: "running", result: "", components: plan.components, cohort_index: policy?.cohort_index ?? 0,
        started_at: now(), finished_at: null, error: "", notes,
    };
    rotRuns.unshift(run);
    r.status(202).json({ ok: true, run: rotRunOut(run), plan });
});
app.get("/ui/rotation/runs/:id", (q, r) => {
    rotAdvance();
    const run = rotRuns.find(x => x.id === Number(q.params.id));
    if (!run) { r.status(404).json({ error: "Запуск не найден" }); return; }
    r.json(rotRunDetail(run));
});
app.post("/ui/rotation/runs/:id/:action", (q, r) => {
    rotAdvance();
    const run = rotRuns.find(x => x.id === Number(q.params.id));
    if (!run) { r.status(404).json({ error: "Запуск не найден" }); return; }
    const action = String(q.params.action);
    if (!["pause", "resume", "skip", "abort"].includes(action)) { r.status(400).json({ error: "Неизвестное действие" }); return; }
    const next: Record<string, string> = { pause: "paused", resume: "running", skip: "skipped", abort: "aborted" };
    run.state = next[action];
    if (["skipped", "aborted"].includes(run.state)) run.finished_at = now();
    r.json({ ok: true });
});

app.post("/login", (q, r) => q.body.user === "admin" && q.body.pass === "admin" ? r.json({ token: "mock." + crypto.randomBytes(8).toString("hex") + ".sig" }) : r.status(401).json({ error: "Неверный логин или пароль" }));
app.post("/logout", (_q, r) => r.json({ ok: true }));
app.get("/health", (q, r) => {
    const id = srv(q), n = mnodes.find(x => x.id === id);
    r.json({ status: "ok", server: n?.name ?? "VPN (mock)", ip: n?.ip ?? "203.0.113.7", gen: n?.gen ?? GEN, awg: { status: "ok", peers: usersOf[id].length + mockSenPeers, module: "3.0.1", tools: "1.0.0" } });
});

// ── серверы ──
// Как MinNodeVersion в хабе: ноду старше хаб не подключает (в моке она просто offline + outdated)
const MIN_NODE = "0.5.0";
const cmpVer = (a: string, b: string) => {
    const pa = a.split("-")[0].split(".").map(Number), pb = b.split("-")[0].split(".").map(Number);
    for (let i = 0; i < Math.max(pa.length, pb.length); i++) { const d = (pa[i] || 0) - (pb[i] || 0); if (d) return d; }
    return 0;
};
const nodeView = () => [
    // Локальный сервер #0 обновляется не по WSS, а самообновлением панели (POST /ui/panel/update):
    // can_update как в /ui/brand — true, как будто установка под root на Linux вне контейнера.
    { id: 0, name: "VPN (mock)", local: true, online: true, pending: false, last_seen: null, version: MOCK_VERSION, can_update: true, health: { server: "VPN (mock)", ip: "203.0.113.7", gen: GEN, peers: users.length + mockSenPeers, awg_up: true, module: "3.0.1", tools: "1.0.0" } },
    // Удалённая нода: обновить по WSS можно только online-ноду с агентом, умеющим "update"
    // (в моке это все online-ноды); offline/pending — false, как в internal/ui/nodes.go.
    ...mnodes.map(n => ({ id: n.id, name: n.name, local: false, online: n.online, pending: n.pending, last_seen: n.online ? now() - 5 : null, version: n.version,
        outdated: !n.pending && (!n.version || cmpVer(n.version, MIN_NODE) < 0),
        can_update: n.online && !n.pending,
        health: n.online ? { server: n.name, ip: n.ip, gen: n.gen, peers: (usersOf[n.id] ?? []).length + mockSenPeers, awg_up: true, module: "3.0.1", tools: "1.0.0" } : null })),
];
// ── приём нод (хаб): настройка из панели (GET/PUT /ui/hub) ───────────────────
// По умолчанию выключен, чтобы в моке были видны баннер «Приём нод выключен» и кнопка
// «Настроить»; после включения /ui/nodes и /ui/relays отдают hub:true, а добавление
// серверов и релеев работает снова (как бэкенд: без хаба POST отвечает 503).
let hub = { enabled: false, port: null as number | null };
const hubReady = () => hub.enabled && hub.port != null;
const hubView = () => ({ enabled: hub.enabled, port: hub.port, ready: hubReady() });
app.get("/ui/hub", (q, r) => {
    if (!q.headers.authorization) { r.status(401).json({ error: "Unauthorized" }); return; }
    r.json(hubView());
});
app.put("/ui/hub", (q, r) => {
    if (!q.headers.authorization) { r.status(401).json({ error: "Unauthorized" }); return; }
    const b = q.body ?? {};
    let enabled = true;
    if (typeof b.enabled === "boolean") enabled = b.enabled;
    if (b.off === true) enabled = false;
    if (enabled) {
        const raw = b.port;
        const port = typeof raw === "number" ? raw
            : typeof raw === "string" && raw.trim() !== "" ? Number(raw.trim()) : NaN;
        if (!Number.isInteger(port) || port < 1 || port > 65535) {
            r.status(400).json({ error: "Порт приёма нод — целое число от 1 до 65535" });
            return;
        }
        hub = { enabled: true, port };
    } else {
        hub = { enabled: false, port: null };
    }
    r.json({ ...hubView(), ok: true });
});
app.get("/ui/nodes", (_q, r) => {
    if (Date.now() < panelDownUntil) { r.status(503).json({ error: "Панель перезапускается" }); return; }
    r.json({ hub: hubReady(), local: true, version: MOCK_VERSION, nodes: nodeView() });
});

// ── вкладки панели ──
// База (Пользователи, Мастер-ключи, Настройки) не отключается; остальные — дополнительный
// функционал, его можно выключить в «Настройки → Вкладки». Как на сервере: по умолчанию включены все,
// неизвестный id — 400 с тем же текстом, порядок ответа — всегда один и тот же.
const OPTIONAL_TABS = ["relays", "networks", "rotation", "migrate", "monitor", "proxy"] as const;
let enabledTabs: string[] = [...OPTIONAL_TABS];
app.get("/ui/tabs", (_q, r) => r.json({ enabled: enabledTabs }));
app.put("/ui/tabs", (q, r) => {
    const list = q.body?.enabled;
    if (!Array.isArray(list) || list.some(x => !OPTIONAL_TABS.includes(x)))
        return r.status(400).json({ error: "enabled: relays, networks, rotation, migrate, monitor, proxy" });
    enabledTabs = OPTIONAL_TABS.filter(x => list.includes(x));
    r.json({ enabled: enabledTabs });
});

// ── релеи: роуты /ui/relays (как internal/ui/relays.go) ──────────────────────
const relayView = (n: MRelay) => ({
    id: n.id, name: n.name, online: n.online, pending: n.pending, last_seen: n.last_seen, version: n.version,
    can_update: n.online && !n.pending,
    public_host: n.public_host, observed_host: n.observed_host, route_error: n.route_error,
    binds: n.binds,
});
const relayNameOk = (name: string) => !!name && name.length <= 40 && !/[\r\n<>]/.test(name);
const relayRetire = (r: any, msg: string, eps: MEntrypoint[]) =>
    r.status(409).json({ error: msg, confirm_required: true, entrypoints: eps.map(epView) });

app.get("/ui/relays", (_q, r) => r.json({ hub: hubReady(), relays: mrelays.map(relayView) }));
app.post("/ui/relays", (q, r) => {
    if (!hubReady()) return r.status(503).json({ error: "Приём нод не настроен (NODE_PORT / сертификат) — релею нужен агент со связью с панелью" });
    const name = String(q.body?.name ?? "");
    if (!relayNameOk(name)) return r.status(400).json({ error: "Имя: до 40 символов, без переводов строк и <>" });
    const ph = parsePublicHost(q.body?.public_host);
    if (!ph.ok) return r.status(400).json({ error: ph.error });
    const binds = relayBindsOk(q.body?.binds);
    if (typeof binds === "string") return r.status(400).json({ error: binds });
    const id = ++relayId;
    mrelays.push({ id, name, online: false, pending: true, last_seen: null, version: null,
        public_host: ph.value, observed_host: null, route_error: null, binds });
    setTimeout(() => { const n = mrelays.find(x => x.id === id); if (n) { n.pending = false; n.online = true; n.version = MOCK_VERSION; } }, 60_000);
    r.status(201).json({ id, name, public_host: ph.value, join: relayStr(id), expires_in: 3600 });
});
// PUT /:id — имя и/или публичный адрес. Смена public_host, когда на релей ссылаются активные
// (published|draining) точки входа, без confirm_retire отвечает 409; с ним — переводит их в retired.
app.put("/ui/relays/:id", (q, r) => {
    const n = mrelays.find(x => x.id === Number(q.params.id));
    if (!n) return r.status(404).json({ error: "Не найден" });
    const body = q.body ?? {};
    let name = n.name;
    if ("name" in body) {
        const s = body.name;
        if (typeof s !== "string" || !relayNameOk(s)) return r.status(400).json({ error: "Имя: до 40 символов, без переводов строк и <>" });
        name = s;
    }
    let ph = n.public_host;
    let phChanged = false;
    if ("public_host" in body) {
        const parsed = parsePublicHost(body.public_host);
        if (!parsed.ok) return r.status(400).json({ error: parsed.error });
        phChanged = !hostsEqual(n.public_host, parsed.value);
        ph = parsed.value;
    }
    if (phChanged) {
        const active = activeRelayEntrypoints(n.id);
        if (active.length && body.confirm_retire !== true) {
            return relayRetire(r, "на публичный адрес релея ссылаются активные точки входа — подтвердите перевод их в retired", active);
        }
        for (const ep of active) ep.state = "retired";
        n.route_error = null;
    }
    n.name = name; n.public_host = ph;
    r.json({ id: n.id, name: n.name, public_host: n.public_host, observed_host: n.observed_host });
});
// POST /:id/bind — заменить привязки целиком. Привязка, на которую ссылается активная точка
// входа, не должна исчезнуть/измениться без confirm_retire (иначе 409 с entrypoints). В ответе
// binds — фактические привязки с listen.
app.post("/ui/relays/:id/bind", (q, r) => {
    const n = mrelays.find(x => x.id === Number(q.params.id));
    if (!n) return r.status(404).json({ error: "Не найден" });
    const body = q.body ?? {};
    const binds = relayBindsOk(body.binds);
    if (typeof binds === "string") return r.status(400).json({ error: binds });
    const affected = affectedByBindChange(n.id, n.binds, binds);
    if (affected.length && body.confirm_retire !== true) {
        return relayRetire(r, "на изменяемую/удаляемую привязку ссылаются активные точки входа — подтвердите перевод их в retired", affected);
    }
    for (const ep of affected) ep.state = "retired";
    n.binds = binds;
    n.route_error = null;
    if (!n.pending) return r.json({ id: n.id, name: n.name, binds: n.binds, pushed: true, note: "" });
    r.json({ id: n.id, name: n.name, binds: n.binds, join: relayStr(n.id), expires_in: 3600 });
});
// POST /:id/client-address — сделать адрес vpn-привязки клиентским: entrypoint kind='relay'
// с host = public_host релея и port = фактический listen привязки, state='published'.
// Другой published на server_id+slot без confirm_replace — 409 old_entrypoint (с ним — в draining).
app.post("/ui/relays/:id/client-address", (q, r) => {
    const n = mrelays.find(x => x.id === Number(q.params.id));
    if (!n) return r.status(404).json({ error: "Не найден" });
    const body = q.body ?? {};
    const sid = Number(body.server_id);
    if (body.server_id === undefined || body.server_id === null || !Number.isInteger(sid) || sid < 0 || (sid !== 0 && !mnodes.some(x => x.id === sid))) {
        return r.status(400).json({ error: "server_id: целое число сервера" });
    }
    let bindIndex = -1;
    const hasBI = body.bind_index !== undefined && body.bind_index !== null;
    if (hasBI) {
        const bi = Number(body.bind_index);
        if (!Number.isInteger(bi) || bi < 0) return r.status(400).json({ error: "bind_index: целое число привязки" });
        if (bi >= n.binds.length) return r.status(400).json({ error: `привязка #${bi} не найдена` });
        bindIndex = bi;
    }
    let slot = "";
    if (typeof body.slot === "string" && body.slot !== "") {
        if (!reMockSlot.test(body.slot)) return r.status(400).json({ error: `канал ${JSON.stringify(body.slot)}: допустимо 1–16 символов [a-z0-9_-], начиная с буквы` });
        slot = body.slot;
    }
    let bind: MRelayBind | undefined;
    if (hasBI) {
        bind = n.binds[bindIndex];
        if (slot === "") slot = bindSlot(bind);
    } else {
        if (slot === "") slot = SLOT_DEFAULT;
        const matches = n.binds.map((b, i) => ({ b, i }))
            .filter(({ b }) => b.kind === "vpn" && b.server_id != null && b.server_id === sid && bindSlot(b) === slot);
        if (matches.length === 0) return r.status(400).json({ error: `у релея нет vpn-привязки к серверу #${sid} (канал ${slot}) — укажите bind_index` });
        if (matches.length > 1) return r.status(400).json({ error: `у релея несколько vpn-привязок к серверу #${sid} (канал ${slot}) — укажите bind_index` });
        bind = matches[0].b; bindIndex = matches[0].i;
    }
    if (!bind || bind.kind !== "vpn") return r.status(400).json({ error: "привязка должна быть kind=vpn" });
    if (bind.server_id == null || bind.server_id !== sid) return r.status(400).json({ error: `привязка не относится к серверу #${sid}` });
    if (bindSlot(bind) !== slot) return r.status(400).json({ error: `привязка относится к каналу ${bindSlot(bind)}, а не ${slot}` });
    if (bind.listen < 1 || bind.listen > 65535) return r.status(400).json({ error: `у привязки нет корректного порта прослушивания: ${bind.listen}` });
    const updateVpn = body.update_vpn === true;
    if (updateVpn && slot !== SLOT_DEFAULT) return r.status(400).json({ error: "VPN-ключи (vpn://) работают только на канале awg1" });
    const publicHost = normHost(n.public_host ?? "");
    if (publicHost === "") return r.status(400).json({ error: "у релея не задан публичный адрес (public_host) — сначала укажите его в настройках релея" });
    let label = "", labelSet = false;
    if (body.label !== undefined && body.label !== null) {
        if (typeof body.label !== "string") return r.status(400).json({ error: "label: строка" });
        if (body.label.length > 80) return r.status(400).json({ error: "подпись: до 80 символов" });
        label = body.label; labelSet = true;
    }
    let provider = "", provSet = false;
    if (body.provider !== undefined && body.provider !== null) {
        if (typeof body.provider !== "string") return r.status(400).json({ error: "provider: строка" });
        if (body.provider.length > 64) return r.status(400).json({ error: "провайдер: до 64 символов" });
        provider = body.provider; provSet = true;
    }
    const assignDevices = body.assign_devices === true;
    const confirmReplace = body.confirm_replace === true;
    const inSlot = NET_ENDPOINTS.filter(e => e.server_id === sid && e.slot === slot);
    const cur = inSlot.find(e => e.kind === "relay" && e.relay_id === n.id);
    const others = inSlot.filter(e => e.state === "published" && (!cur || e.id !== cur.id));
    if (others.length && !confirmReplace) {
        return r.status(409).json({
            error: "на канале уже есть опубликованная точка входа — подтвердите замену",
            old_entrypoint: epView(others[0]), confirm_required: true,
        });
    }
    let oldId: number | null = null, oldState: string | null = null;
    if (others.length) {
        oldId = others[0].id; oldState = others[0].state;
        for (const o of others) { o.state = "draining"; o.drain_until = o.drain_until ?? now() + 3600; }
    }
    const wasPublished = !!cur && cur.state === "published";
    let ep: MEntrypoint;
    if (cur) ep = cur;
    else {
        ep = { id: ++netEpId, server_id: sid, slot, kind: "relay", host: publicHost, port: bind.listen, relay_id: n.id,
            label: "", provider: "", state: "published", published_at: now(), drain_until: null, last_ok_at: null,
            last_handshake_at: null, note: null };
        NET_ENDPOINTS.push(ep);
    }
    ep.server_id = sid; ep.slot = slot; ep.kind = "relay"; ep.relay_id = n.id;
    ep.host = publicHost; ep.port = bind.listen; ep.state = "published";
    if (!wasPublished || ep.published_at == null) ep.published_at = now();
    ep.drain_until = null;
    if (labelSet) ep.label = label; else if (!cur) ep.label = "";
    if (provSet) ep.provider = provider; else if (!cur) ep.provider = "";
    const assigned = assignDevices ? netAssignPeers(slot, ep.id) : 0;
    const resp: Record<string, any> = {
        entrypoint: epView(ep), assigned, old_entrypoint_id: oldId, old_state: oldState,
        bind_listen: bind.listen, relay_public_host: publicHost,
    };
    if (updateVpn) {
        const srvOnline = sid === 0 || !!mnodes.find(x => x.id === sid)?.online;
        if (!srvOnline) {
            resp.vpn_endpoint_error = "сервер не на связи — адрес vpn:// не обновлён";
        } else {
            const endpoint = hostPort(publicHost, bind.listen);
            const srvUsers = usersOf[sid] ?? [];
            const ownHost = sid === 0 ? "203.0.113.7" : (mnodes.find(x => x.id === sid)?.ip || "203.0.113.7");
            const ownPort = NET_SLOTS.find(s => s.name === SLOT_DEFAULT)?.listen_port ?? 51820;
            resp.vpn_endpoint = {
                endpoint, own_endpoint: hostPort(ownHost, ownPort), active: true,
                reissue: { total: srvUsers.length, reissued: srvUsers.length, regenerated: [], backup: "" },
            };
        }
    }
    r.json(resp);
});
app.post("/ui/relays/:id/join", (q, r) => {
    const n = mrelays.find(x => x.id === Number(q.params.id));
    if (!n) return r.status(404).json({ error: "Не найден" });
    if (!n.pending) return r.status(409).json({ error: "Релей уже подключён — строка не нужна" });
    if (!hubReady()) return r.status(503).json({ error: "Приём нод не настроен (NODE_PORT / сертификат)" });
    r.json({ id: n.id, name: n.name, join: relayStr(n.id), expires_in: 3600 });
});
// DELETE /:id — без confirm (query confirm/confirm_retire или тело) при активных точках входа 409,
// с подтверждением они уходят в retired и релей удаляется.
app.delete("/ui/relays/:id", (q, r) => {
    const i = mrelays.findIndex(x => x.id === Number(q.params.id));
    if (i < 0) return r.status(404).json({ error: "Не найден" });
    const n = mrelays[i];
    const confirm = q.query.confirm === "1" || q.query.confirm_retire === "1" || q.body?.confirm_retire === true;
    const active = activeRelayEntrypoints(n.id);
    if (active.length && !confirm) {
        return relayRetire(r, "на релей ссылаются активные точки входа — подтвердите перевод их в retired и удаление", active);
    }
    for (const ep of active) ep.state = "retired";
    mrelays.splice(i, 1);
    r.json({ success: true, id: n.id });
});
app.post("/ui/nodes", (q, r) => {
    if (!hubReady()) return r.status(503).json({ error: "Приём нод не настроен (NODE_PORT / сертификат)" });
    const name = String(q.body.name ?? "");
    if (!name || name.length > 40) return r.status(400).json({ error: "Имя: до 40 символов, без переводов строк и <>" });
    const id = ++nodeId; mnodes.push({ id, name, ip: "", gen: "2", online: false, pending: true, version: null });
    r.status(201).json({ id, name, join: joinStr(id), expires_in: 3600 });
});
// POST /:id/update — запуск обновления ноды по WSS (как internal/ui/nodes.go): локальный id (0)
// и неизвестный — 404, нода не в сети или без capability "update" — 409. Агент сразу отвечает
// 202 и перезапускает сервисы; здесь через 3–5 с нода «переподключается» уже с версией
// MOCK_LATEST (цель обновления) — кнопка «Обновить ноду» после этого не показывается.
// Тот же роут обновляет релей: его ищем, если id не найден среди нод, или если в теле
// передан {kind:"relay"} (у нод и релеев в моке отдельные id и они пересекаются: 1, 2).
// Релей через 1.5–2.5 с пропадает с сети, ещё через 2–4 с возвращается с версией MOCK_LATEST.
app.post("/ui/nodes/:id/update", (q, r) => {
    const id = Number(q.params.id);
    const n = q.body?.kind === "relay" ? undefined : mnodes.find(x => x.id === id);
    if (n) {
        if (!n.online || n.pending) return r.status(409).json({ error: "Сервер не в сети" });
        setTimeout(() => {
            const cur = mnodes.find(x => x.id === id);
            if (cur) cur.version = MOCK_LATEST;
        }, 3500 + rnd(1500));
        return r.status(202).json({ ok: true, updating: true });
    }
    const relay = mrelays.find(x => x.id === id);
    if (!relay) return r.status(404).json({ error: "Не найден" });
    if (!relay.online || relay.pending) return r.status(409).json({ error: "Релей не в сети" });
    if (mrelayUpdating.has(id)) return r.status(409).json({ error: "Обновление релея уже запущено" });
    mrelayUpdating.add(id);
    const downAfter = 1500 + rnd(1000);
    const upAfter = downAfter + 2000 + rnd(2000);
    setTimeout(() => {
        const cur = mrelays.find(x => x.id === id);
        if (cur) cur.online = false;
    }, downAfter);
    setTimeout(() => {
        const cur = mrelays.find(x => x.id === id);
        if (cur) { cur.online = true; cur.version = MOCK_LATEST; }
        mrelayUpdating.delete(id);
    }, upAfter);
    r.status(202).json({ ok: true, updating: true });
});
app.post("/ui/nodes/:id/join", (q, r) => {
    if (!hubReady()) return r.status(503).json({ error: "Приём нод не настроен (NODE_PORT / сертификат)" });
    const n = mnodes.find(x => x.id === Number(q.params.id));
    n ? r.json({ id: n.id, name: n.name, join: joinStr(n.id), expires_in: 3600 }) : r.status(404).json({ error: "Не найден" });
});
app.delete("/ui/nodes/:id", (q, r) => {
    const id = Number(q.params.id), i = mnodes.findIndex(x => x.id === id); if (i < 0) return r.status(404).json({ error: "Не найден" });
    if (masters.some(m => !m.deleting && m.servers.includes(id))) return r.status(409).json({ error: "Сервер в мастер-ключах — сначала уберите его оттуда", can_force: false });
    const waiting = masters.filter(m => m.deleting?.includes(id));
    if (waiting.length && q.query.force !== "1")
        return r.status(409).json({ error: `Сервер не подтвердил, что снял пиров удалённых мастер-ключей (${waiting.map(m => m.label).join(", ")})`, can_force: true });
    for (const m of waiting) m.deleting = m.deleting!.filter(x => x !== id);
    for (const m of waiting) if (!m.deleting!.length) masters.splice(masters.indexOf(m), 1);
    mnodes.splice(i, 1); r.json({ success: true });
});
app.post("/awg/restart", (_q, r) => r.json({ up: true }));
app.get("/awg/status", (_q, r) => r.json({ up: true, peers: users.length }));

// Монитор: «установка» и «удаление» Prometheus с ходом процесса (как лог CLI на реальном сервере).
const MON_LOGS = {
    install: ["1/4  установка пакета prometheus", "Reading package lists…", "Setting up prometheus (2.45.0)…", "2/4  токен и конфиг", "3/4  слушаем только 127.0.0.1:9090, хранение 31d", "4/4  запуск", "✓ Prometheus работает на 127.0.0.1:9090, метрики панели скрейпятся каждые 15 с."],
    remove:  ["1/3  остановка сервиса", "2/3  токен", "3/3  удаление пакета и накопленных данных", "Removing prometheus (2.45.0)…", "Purging configuration files…", "✓ Prometheus удалён вместе с накопленными графиками."],
};
// Как internal/ui/monitor.go: Prometheus у панели один. target — чей awg-ctrl ставит и удаляет его:
// где он уже стоит; если нигде — свой (панель + VPN) или ?server= (панель без VPN, MOCK_ROLE=core).
// Ход операции у каждого сервера свой (его awg-ctrl). Ставить можно, только если awg-ctrl сервера
// на связи и новый: Tokyo без связи, у Amsterdam старый агент (/api/monitor/job → 404) — у них
// can_install: false и команда вручную; у Frankfurt осталась неудачная прошлая установка.
type MonJob = { action: "install" | "remove"; start: number; lines?: string[]; exit?: number };
const monJobs: Record<number, MonJob> = {
    1: { action: "install", start: now() * 1000 - 86400e3, exit: 100, lines: ["1/4  установка пакета prometheus", "Reading package lists…",
        "E: Could not get lock /var/lib/dpkg/lock-frontend. It is held by process 1873 (unattended-upgr)", "E: Unable to acquire the dpkg frontend lock, is another process using it?"] },
};
// Prometheus «стоит» по умолчанию: иначе вкладки «Монитор» нет в меню (requires: prometheus) и
// проверить её выключение в «Настройки → Вкладки» не на чем. MOCK_PROM=0 — чистый сервер без него,
// со сценариями установки и сломанной установки на Frankfurt.
let monReady = process.env.MOCK_PROM !== "0";
let monHost = 0;   // где стоит (для панели без VPN — нода; у панели с VPN всегда 0, «этот сервер»)
const monHostOf = (id: number) => ({ id, name: nodeView().find(n => n.id === id)?.name ?? `#${id}` });
const MON_MS = 6000;
const monRunning = (j?: MonJob) => !!j && j.exit === undefined && Date.now() - j.start < MON_MS;
const monTarget = (q: express.Request) => monReady || !MOCK_CORE ? monHost : Number(q.query.server ?? 0);
const monCan = (id: number) => { const n = mnodes.find(x => x.id === id); return !n || (n.online && n.version !== null); };
app.get("/ui/monitor", (q, r) => {
    const target = monTarget(q), can = monCan(target), mj = monJobs[target];
    if (mj && mj.exit === undefined && !monRunning(mj)) {   // операция дошла до конца
        mj.exit = 0;
        monReady = mj.action === "install";
        if (monReady) monHost = target;
    }
    let job = null;
    if (can && mj) {
        const lines = mj.lines ?? MON_LOGS[mj.action];
        const n = monRunning(mj) ? Math.max(1, Math.floor(((Date.now() - mj.start) / MON_MS) * lines.length)) : lines.length;
        job = { action: mj.action, running: monRunning(mj), exit: monRunning(mj) ? null : mj.exit ?? 0, log: lines.slice(0, n).join("\n") };
    }
    r.json({ ready: monReady, can_install: can, command: "awg-ctrl monitor install", host: MOCK_CORE ? monHostOf(target) : null, job });
});
for (const action of ["install", "remove"] as const) {
    app.post(`/ui/monitor/${action}`, (q, r) => {
        const target = monTarget(q), n = mnodes.find(x => x.id === target);
        if (n && !n.online) return r.status(502).json({ error: "awg-ctrl недоступен" });
        if (n && n.version === null) return r.status(501).json({ error: "awg-ctrl старой версии не умеет этого: обновите сервер или выполните команду вручную" });
        if (!monRunning(monJobs[target])) monJobs[target] = { action, start: Date.now() };
        r.status(202).json({ running: true, action });
    });
}
// Перенос панели (internal/ui/migrate.go). Мок — standalone: переносить можно, принимать нельзя;
// MOCK_ROLE=core — наоборот (код «принимается» через 10 с, ещё через 10 с — «перезапуск»);
// MOCK_ROLE=retire — панель уже приняла перенос: готовность к отключению старого сервера.
const MOCK_CORE = process.env.MOCK_ROLE === "core" || process.env.MOCK_ROLE === "retire";
let mv: { state: string; error: string | null; target: string | null; code: { code: string; at: number } | null; movedAt: number } =
    { state: "", error: null, target: null, code: null, movedAt: process.env.MOCK_ROLE === "retire" ? Date.now() : 0 };
const mvRetire = () => {
    if (!mv.movedAt) return null;
    const t = (Date.now() - mv.movedAt) / 1000;           // клиенты и ноды «узнают» адрес со временем
    return { since: Math.floor(mv.movedAt / 1000), home: "198.51.100.20:40500",
        old: { exists: true, online: true },
        devices: { total: 12, fresh: Math.min(12, 7 + Math.floor(t / 15)) }, unused_links: 1,
        nodes: [{ id: 1, name: "Frankfurt", online: true, ok: true }, { id: 2, name: "Tokyo", online: false, ok: false },
                { id: 4, name: "Amsterdam", online: true, ok: t > 20 }] };
};
const mvView = () => {
    if (mv.code && Date.now() - mv.code.at > 10000) mv = { ...mv, state: "imported", code: null, movedAt: Date.now() };
    if (mv.state === "imported" && Date.now() - mv.movedAt > 10000) mv = { ...mv, state: "" };
    return { state: mv.state, error: mv.error, target: mv.target,
        code: mv.code && { code: mv.code.code, expires_in: 3600 - Math.floor((Date.now() - mv.code.at) / 1000) },
        ...(mv.state === "imported" ? {} : {
            export: MOCK_CORE ? "У этой панели нет своего VPN: переносить её как сервер-ноду нечего" : null,
            accept: !MOCK_CORE ? "У этой панели свой VPN. Принять перенос может только панель без VPN: install.sh, роль «только панель»"
                : mv.movedAt ? "На панели уже есть серверы, мастер-ключи или ключи API — принять перенос можно только на чистую" : null,
            retire: mvRetire() }) };
};
app.get("/ui/migrate", (_q, r) => r.json(mvView()));
app.post("/ui/migrate/code", (q, r) => {
    if (!MOCK_CORE) return r.status(409).json({ error: "У этой панели свой VPN" });
    mv.code = { code: "awgmove://" + Buffer.from(JSON.stringify({ v: 1, h: q.body?.host ?? "127.0.0.1", p: 8080, k: "mock" })).toString("base64url"), at: Date.now() };
    r.json(mvView());
});
app.delete("/ui/migrate/code", (_q, r) => { mv.code = null; r.json(mvView()); });
app.post("/ui/migrate/export", (q, r) => {
    const code = String(q.body?.code ?? "");
    setTimeout(() => {
        if (!code.startsWith("awgmove://ey")) return r.status(400).json({ error: "код переноса неверного формата — скопируйте его целиком со вкладки «Перенос» новой панели" });
        mv = { ...mv, state: "moved", target: "http://198.51.100.20:31337" };
        r.json({ ok: true, target: mv.target });
    }, 1500);
});
app.post("/ui/migrate/cancel", (_q, r) => { mv = { ...mv, state: "", error: null }; r.json(mvView()); });
app.delete("/ui/migrate/retire", (_q, r) => { mv.movedAt = 0; r.json(mvView()); });

app.get("/ui/monitor/overview", (q, r) => {
    const R: Record<string, [number, number]> = { "1h": [3600, 15], "6h": [21600, 60], "24h": [86400, 300], "7d": [604800, 1800], "30d": [2592000, 7200] };
    const [sec, step] = R[String(q.query.range ?? "1h")] ?? R["1h"];
    const to = Math.floor(Date.now() / step) * step, from = to - sec;
    const pts = (f: (i: number, t: number) => number): [number, number][] => Array.from({ length: Math.floor(sec / step) + 1 }, (_, i) => [from + i * step, Math.max(0, f(i, from + i * step))]);
    const wave = (t: number, per: number, ph = 0) => Math.sin((t / per) * 2 * Math.PI + ph);
    const per = sec / 3;
    const down = pts((_, t) => 110e6 + 70e6 * wave(t, per) + 25e6 * wave(t, per / 7) + rnd(12e6));
    const up   = pts((_, t) => 14e6 + 7e6 * wave(t, per, 1) + rnd(3e6));
    const online = pts((_, t) => Math.round(9 + 3 * wave(t, per * 1.6) + (rnd(100) > 90 ? 1 : 0)));
    const heavy  = pts((_, t) => (wave(t, per) > 0.55 ? 1 : 0));
    const drops  = pts((_, t) => (wave(t, per) > 0.55 ? 3 + rnd(6) : rnd(10) > 8 ? 0.4 : 0));
    const cpu = pts((_, t) => 38 + 22 * wave(t, per * 0.8, 2) + 12 * wave(t, per / 5) + rnd(6));
    const mem = pts((_, t) => 54 + 6 * wave(t, per * 3) + rnd(2));
    const scale = (a: [number, number][], k: number) => a.map(([t, v]) => [t, v * k] as [number, number]);
    const used = (a: [number, number][]) => a.reduce((n, [, v]) => n + v, 0) * step / 8;   // бит/с × с → байты
    // Ряды одного сервера: ядро (0) — основная нагрузка, нода Frankfurt (1) — поменьше
    const one = (id: number) => {
        const k = id === 0 ? 0.7 : 0.3;
        const d = scale(down, k), u = scale(up, k);
        return {
            row: { id, name: id === 0 ? "VPN (mock)" : "Frankfurt", ok: true, down: d.at(-1)![1], up: u.at(-1)![1], online: id === 0 ? 7 : 3,
                heavy: id === 0 ? heavy.at(-1)![1] : 0, congested: id === 0 && heavy.at(-1)![1] > 0,
                // деление канала включено на этом сервере (у Frankfurt его нет — false, как в monitor.go)
                shaping_enabled: !!shapingOf[id]?.enabled,
                cpu: id === 0 ? cpu.at(-1)![1] : cpu.at(-1)![1] * 0.5, mem: id === 0 ? mem.at(-1)![1] : 31, cores: id === 0 ? 4 : 2, mem_total: (id === 0 ? 4 : 2) * 2 ** 30,
                used_down: used(d), used_up: used(u) },
            series: { down: d, up: u, online: scale(online, k), heavy: id === 0 ? heavy : scale(heavy, 0), drops: id === 0 ? drops : scale(drops, 0),
                cpu: id === 0 ? cpu : scale(cpu, 0.5), mem: id === 0 ? mem : scale(mem, 0.55) },
        };
    };
    const empty = { down: [], up: [], online: [], heavy: [], drops: [], cpu: [], mem: [] };
    // Без ?server= — все серверы (как monitor.go): ряды трафика, устройств и потерь суммируются, процессор
    // и память — среднее. Метрики отдают ядро и Frankfurt; у Amsterdam (3) старый агент — его нет.
    if (q.query.server === undefined) {
        const all = [one(0), one(1)];
        const zip = (key: keyof typeof empty, avg: boolean) => all[0].series[key].map(([t], n) => {
            const sum = all.reduce((acc, x) => acc + x.series[key][n][1], 0);
            return [t, avg ? sum / all.length : sum] as [number, number];
        });
        return r.json({ range: q.query.range ?? "1h", step, from, to,
            shaping: all.some(x => !!x.row.shaping_enabled),
            servers: all.map(x => x.row),
            total: { down: zip("down", false), up: zip("up", false), online: zip("online", false), heavy: zip("heavy", false),
                drops: zip("drops", false), cpu: zip("cpu", true), mem: zip("mem", true) } });
    }
    // Один сервер (?server=<id>)
    const id = Number(q.query.server);
    if (id !== 0 && id !== 1) return r.json({ range: q.query.range ?? "1h", step, from, to, shaping: false, servers: [], total: empty });
    const x = one(id);
    r.json({ range: q.query.range ?? "1h", step, from, to, shaping: !!x.row.shaping_enabled, servers: [x.row], total: x.series });
});

// Prometheus: токен метрик и сам /metrics (без проверки токена — мок).
let promTok: { prefix: string; created_at: number; last_used: number | null } | null = null;
const promView = () => promTok ? { exists: true, ...promTok, per_peer: false } : { exists: false, per_peer: false };
app.get("/ui/metrics-token", (_q, r) => r.json(promView()));
app.post("/ui/metrics-token", (_q, r) => {
    const token = "awgm_" + crypto.randomBytes(24).toString("base64url");
    promTok = { prefix: token.slice(0, 13) + "…", created_at: now(), last_used: null };
    r.status(201).json({ ...promView(), token });
});
app.delete("/ui/metrics-token", (_q, r) => { promTok = null; r.json(promView()); });
app.get("/metrics", (_q, r) => r.type("text/plain").send('awg_panel_info{version="mock"} 1\nawg_servers 4\n'));

// Деление канала: состояние по серверам; usersOf[1] играет «старую ноду» без маршрута (404 → «обнови сервер»).
// На сервере 0 деление канала включено сразу — чтобы был пример «фонового» приоритета: пользователь
// 10.9.0.2 и «MacBook Ивана» в мастер-ключе «Семья».
const shapingOf: Record<number, { enabled: boolean; downMbit: number; upMbit: number; auto: boolean }> = { 0: { enabled: true, downMbit: 100, upMbit: 50, auto: true } };
const shapingView = (id: number) => {
    const settings = shapingOf[id] ?? { enabled: false, downMbit: 0, upMbit: 0, auto: true };
    const on = settings.enabled;
    return {
        settings, active: on, congested: on && id === 0,
        heavy: on && id === 0 ? ["10.9.0.2", ...(torrentOf[0]?.enabled ? [TORRENT_IP, "10.9.0.12"] : [])] : [],
        devices: on ? 7 : 0, rateDown: on ? Math.round(settings.downMbit * 0.9 * 10) / 10 : 0, rateUp: on ? 12.4 : 0,
    };
};
app.get("/api/shaping", (q, r) => srv(q) === 1 ? r.status(404).json({ error: "Not found" }) : r.json(shapingView(srv(q))));
app.put("/api/shaping", (q, r) => {
    const id = srv(q), b = q.body ?? {};
    if (id === 1) return r.status(404).json({ error: "Not found" });
    if (b.enabled && !(b.downMbit >= 1 && b.upMbit >= 1)) return r.status(400).json({ error: "Для включения укажите ширину канала в обе стороны" });
    shapingOf[id] = { enabled: !!b.enabled, downMbit: Number(b.downMbit) || 0, upMbit: Number(b.upMbit) || 0, auto: !!b.auto };
    r.json(shapingView(id));
});

// Блокировка торрентов: на сервере 0 качает пользователь 10.9.0.3 и второе устройство первого мастер-ключа;
// Amsterdam (3) изображает старый nftables без TCP-проверки; Frankfurt (1) — старая нода без маршрута (404).
// Сервер берём прямо из X-Server-Id: srv() подменяет сервер без своих пользователей на 0.
const torrentOf: Record<number, { enabled: boolean; since: number }> = {};
const tsid = (q: express.Request) => Number(q.headers["x-server-id"] ?? 0) || 0;
const TORRENT_IP = "10.9.0.3";
const torrentSeenIp = (id: number, ip: string) => id === 0 && !!torrentOf[0]?.enabled && ip === TORRENT_IP;
const torrentView = (id: number) => {
    const t = torrentOf[id] ?? { enabled: false, since: 0 };
    const seen = id === 0 && t.enabled
        ? [{ ip: TORRENT_IP, name: users.find(u => u.ip === TORRENT_IP)?.name ?? "" }, { ip: "10.9.0.12", name: "" }]
        : [];
    return { settings: { enabled: t.enabled }, active: t.enabled, tcp: t.enabled && id !== 3,
        hits: t.enabled && id === 0 ? 1840 + Math.floor((now() - t.since) * 3.7) : 0, seen };
};
app.get("/api/torrent", (q, r) => tsid(q) === 1 ? r.status(404).json({ error: "Not found" }) : r.json(torrentView(tsid(q))));
app.put("/api/torrent", (q, r) => {
    const id = tsid(q), b = q.body ?? {};
    if (id === 1) return r.status(404).json({ error: "Not found" });
    if (typeof b.enabled !== "boolean") return r.status(400).json({ error: "enabled должен быть true/false" });
    torrentOf[id] = { enabled: b.enabled, since: b.enabled && !torrentOf[id]?.enabled ? now() : (torrentOf[id]?.since ?? now()) };
    r.json(torrentView(id));
});

// Telegram-прокси (MTProto): состояние по серверам. Сервер 0 — рабочий: живая ссылка и открытый
// порт. Frankfurt (1) — старая нода без маршрута (404 → «сервер без awg-ctrl»). Tokyo (2) — сервис
// упал при старте с пустым FakeTLS-хостом (error как journal tail, port > 0, running false).
// Amsterdam (3) — без бинарника mtg. Helsinki (4) — чисто остановлен + закрытый фаервол.
// Порты 22 и 80 изображают занятые (409), как ss -tln на реальной машине.
//
// Второй сценарий падения на дефолтном сервере: MOCK_PROXY_DOWN=1 npm run dev:mock — сервер 0
// отвечает running:false + error, включение уходит в честный error-тост, а не в «Прокси поднят».
interface MProxy {
    port: number; secret: string; running: boolean; host: string; error?: string;
    firewall?: { backend: "ufw" | "firewalld" | "iptables" | "none"; port_open: boolean; error?: string };
}
const DEFAULT_HOST = "storage.googleapis.com";
// Секрет mtg v2: "ee" + 16 случайных байт hex + hex(домен FakeTLS) — ровно то, что генерит mtg.
const mtgSecret = (host: string) =>
    "ee" + crypto.randomBytes(16).toString("hex") + Buffer.from(host, "utf8").toString("hex");
const mtprotoOf: Record<number, MProxy> = {
    0: { port: 443, secret: mtgSecret(DEFAULT_HOST), running: true, host: DEFAULT_HOST,
         firewall: { backend: "ufw", port_open: true } },
    2: { port: 443, secret: mtgSecret(DEFAULT_HOST), running: false, host: "",
         error: "proxying: hostname cannot be empty",
         firewall: { backend: "ufw", port_open: true } },
    3: { port: 0, secret: "", running: false, host: "",
         firewall: { backend: "none", port_open: false, error: "ufw не найден" } },
    4: { port: 8443, secret: mtgSecret("cdn.jsdelivr.net"), running: false, host: "cdn.jsdelivr.net",
         firewall: { backend: "firewalld", port_open: false, error: "firewall-cmd: команда не найдена" } },
};
const mtprotoBinary: Record<number, string> = {
    0: "/usr/local/bin/mtg", 2: "/usr/local/bin/mtg", 4: "/usr/local/bin/mtg",
};
const mtprotoIP: Record<number, string> = { 0: "203.0.113.7", 1: "198.51.100.4", 4: "192.0.2.44" };
// Та же проверка, что у бэкенда: ASCII-хост с минимум одной точкой; пустой — допустим (дефолт).
const MOCK_HOST_RE = /^[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?(?:\.[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?)+$/;
const mockHostErr = (h: unknown): string => {
    if (h === undefined || h === null) return "";
    const s = String(h).trim();
    if (!s) return "";
    if (s.length > 253 || !MOCK_HOST_RE.test(s)) return "host: нужен ASCII-домен, например storage.googleapis.com";
    return "";
};
const mtprotoView = (id: number) => {
    let t = mtprotoOf[id] ?? { port: 0, secret: "", running: false, host: "" };
    if (id === 0 && process.env.MOCK_PROXY_DOWN === "1")
        t = { ...t, running: false, error: "proxying: hostname cannot be empty" };
    const ip = mtprotoIP[id] ?? "203.0.113.7";
    const bin = mtprotoBinary[id] ?? "";
    const link = t.port > 0 && t.secret && t.running
        ? `https://t.me/proxy?server=${ip}&port=${t.port}&secret=${t.secret}`
        : "";
    return {
        port: t.port, secret: t.secret, host: t.host, running: t.running, binary: bin,
        managed: bin === "/usr/local/bin/mtg",
        // Сервис «установлен», если есть бинарник и сохранённый порт, — не по одному port > 0.
        installed: !!bin && t.port > 0,
        link,
        link_reason: link ? undefined : (bin ? "прокси остановлен" : "нужен бинарник mtg"),
        firewall: t.firewall,
        // error — это journal tail: у чисто остановленного сервиса (4) его нет, у упавшего (2) — есть.
        error: t.error ?? (t.port > 0 && !t.running && !t.host ? "proxying: hostname cannot be empty" : undefined),
    };
};
app.get("/api/mtproto", (q, r) => tsid(q) === 1 ? r.status(404).json({ error: "Not found" }) : r.json(mtprotoView(tsid(q))));
app.post("/api/mtproto", (q, r) => {
    const id = tsid(q), b = q.body ?? {};
    if (id === 1) return r.status(404).json({ error: "Not found" });
    if (!mtprotoBinary[id]) return r.status(503).json({ error: "Компонент прокси не установлен. Установите его в панели и повторите." });
    const port = Number(b.port ?? 443);
    if (!Number.isInteger(port) || port < 1 || port > 65535) return r.status(400).json({ error: "Порт: целое число от 1 до 65535" });
    if (port === 22 || port === 80) return r.status(409).json({ error: `Порт ${port} уже занят другой программой` });
    const hErr = mockHostErr(b.host);
    if (hErr) return r.status(400).json({ error: hErr });
    const prev = mtprotoOf[id];
    const host = String(b.host ?? "").trim() || prev?.host || DEFAULT_HOST;
    // Домен зашит в секрет mtg: при смене хоста секрет пересобирается, иначе FakeTLS развалится.
    const secret = prev && prev.host === host && prev.secret ? prev.secret : mtgSecret(host);
    mtprotoOf[id] = { port, secret, running: true, host, firewall: prev?.firewall };
    r.json(mtprotoView(id));
});
app.post("/api/mtproto/rotate", (q, r) => {
    const id = tsid(q), b = q.body ?? {};
    if (id === 1) return r.status(404).json({ error: "Not found" });
    const t = mtprotoOf[id];
    if (!t?.port) return r.status(409).json({ error: "Прокси не поднят — менять секрет нечего" });
    const hErr = mockHostErr(b.host);
    if (hErr) return r.status(400).json({ error: hErr });
    const host = String(b.host ?? "").trim() || t.host || DEFAULT_HOST;
    t.host = host;
    t.secret = mtgSecret(host);
    r.json(mtprotoView(id));
});
app.post("/api/mtproto/mtg", (q, r) => {
    const id = tsid(q);
    if (id === 1) return r.status(404).json({ error: "Not found" });
    if (mtprotoBinary[id]) return r.status(409).json({ error: `Компонент прокси уже установлен: ${mtprotoBinary[id]}` });
    mtprotoBinary[id] = "/usr/local/bin/mtg";
    r.json(mtprotoView(id));
});
app.delete("/api/mtproto/mtg", (q, r) => {
    const id = tsid(q);
    if (id === 1) return r.status(404).json({ error: "Not found" });
    if (!mtprotoBinary[id]) return r.status(404).json({ error: "Компонент прокси не установлен" });
    delete mtprotoBinary[id];
    if (mtprotoOf[id]) mtprotoOf[id].running = false;
    r.json(mtprotoView(id));
});
app.delete("/api/mtproto/service", (q, r) => {
    const id = tsid(q);
    if (id === 1) return r.status(404).json({ error: "Not found" });
    delete mtprotoOf[id];
    r.json(mtprotoView(id));
});
app.delete("/api/mtproto", (q, r) => {
    const id = tsid(q);
    if (id === 1) return r.status(404).json({ error: "Not found" });
    if (mtprotoOf[id]) mtprotoOf[id].running = false;
    r.json(mtprotoView(id));
});

// Маскировка первого пакета (I1): у каждого сервера своя; Frankfurt (1) — старая нода без маршрута (404).// «Сменить» берёт случайный шаблон из примеров — как GenI1 в awg-ctrl, только без случайных полей.
const I1_SAMPLES = [
    { kind: "dns",  label: "DNS-запрос к ya.ru",            i1: "<r 2><b 0x01000001000000000001027961027275000001000100002904d0000000000000>" },
    { kind: "quic", label: "QUIC Initial, 1250 байт",       i1: "<b 0xc30000000108><r 8><b 0x00><b 0x0044e2><r 1232>" },
    { kind: "stun", label: "STUN binding request",          i1: "<b 0x000100002112a442><r 12>" },
    { kind: "dns",  label: "DNS-запрос к www.google.com",   i1: "<r 2><b 0x010000010000000000000377777706676f6f676c6503636f6d0000410001>" },
    { kind: "quic", label: "QUIC Initial, 1200 байт",       i1: "<b 0xc90000000108><r 8><b 0x08><r 8><b 0x0044a6><r 1190>" },
];
const maskingOf: Record<number, number> = { 0: 0, 2: 1, 3: 2 };
app.get("/api/masking", (q, r) => tsid(q) === 1 ? r.status(404).json({ error: "Not found" }) : r.json(I1_SAMPLES[maskingOf[tsid(q)] ?? 3]));
app.post("/api/masking", (q, r) => {
    const id = tsid(q);
    if (id === 1) return r.status(404).json({ error: "Not found" });
    const cur = maskingOf[id] ?? 3;
    maskingOf[id] = (cur + 1 + Math.floor(Math.random() * (I1_SAMPLES.length - 1))) % I1_SAMPLES.length;
    r.json(I1_SAMPLES[maskingOf[id]]);
});

// Журнал подключений (вкладка «Подключения»): несколько событий за двое суток.
app.get("/ui/connlog", (q, r) => {
  if (q.query.before) return r.json({ events: [], peers: [], since: null, keep_days: 30 });
  const now = Math.floor(Date.now() / 1000);
  const who = [
    { pub_key: "aB3dE5fG7hI9jK1lM3nO5pQ7rS9tU1vW3xY5zA7bC9d=", name: "alice", owner: "", ip: "10.9.0.2" },
    { pub_key: "Zx8Cv6Bn4Mq2We0Rt8Yu6Io4Pa2Sd0Fg8Hj6Kl4Zx2C=", name: "", owner: "mk1", ip: "10.9.0.7", key: "Семья", device: "Pixel 7 Pro" },
    { pub_key: "Qw1Er3Ty5Ui7Op9As1Df3Gh5Jk7Lz9Xc1Vb3Nm5Qw7E=", name: "bob", owner: "", ip: "10.9.0.3" },
  ];
  const events = [
    { ...who[0], id: 6, at: now - 300, event: "connect" },
    { ...who[1], id: 5, at: now - 3900, event: "disconnect", duration: 5400, rx: 812e6, tx: 64e6 },
    { ...who[2], id: 4, at: now - 9000, event: "disconnect", duration: 640, rx: 12e6, tx: 2e6 },
    { ...who[2], id: 3, at: now - 9640, event: "connect" },
    { ...who[1], id: 2, at: now - 9300, event: "connect" },
    { ...who[0], id: 1, at: now - 90000, event: "disconnect", duration: 7200, rx: 2.1e9, tx: 190e6 },
  ];
  const peers = [
    { ...who[0], online: true, last_seen: now - 20 },
    { ...who[1], online: false, last_seen: now - 3900 },
    { ...who[2], online: false, last_seen: now - 9000 },
  ];
  r.json({ events, peers, since: now - 3 * 86400, keep_days: 30 });
});
app.get("/api/users", (q, r) => r.json({ users: U_(q).map(userOut) }));
// Приоритет в моке: пока на сервере 0 включено деление канала, первый пользователь «фоновый».
// С меткой «торренты» — тоже фоновый (пока включено деление канала).
const prioOf = (q: express.Request, ip: string) =>
    (srv(q) === 0 && shapingOf[0]?.enabled && (ip === "10.9.0.2" || torrentSeenIp(tsid(q), ip)) ? "background" : "normal");
app.get("/api/users/stats", (q, r) => r.json({ users: U_(q).map(u => {
    const { vpn_key, pub_key, ...rest } = userOut(u);
    return { ...rest, priority: prioOf(q, u.ip), torrent: torrentSeenIp(tsid(q), u.ip) };
}) }));
app.get("/ui/overview", (q, r) => {
    const id = srv(q), n = mnodes.find(x => x.id === id);
    const health = { status: "ok", server: n?.name ?? "VPN (mock)", ip: n?.ip ?? "203.0.113.7", gen: n?.gen ?? GEN, awg: { status: "ok", peers: usersOf[id].length + mockSenPeers, module: "3.0.1", tools: "1.0.0" } };
    const stats = U_(q).map(u => {
        const { vpn_key, pub_key, ...rest } = userOut(u);
        return { ...rest, priority: prioOf(q, u.ip), torrent: torrentSeenIp(tsid(q), u.ip) };
    });
    r.json({
        server_id: id,
        health: { status: 200, data: health },
        users: { status: 200, data: { users: U_(q).map(userOut) } },
        stats: { status: 200, data: { users: stats } },
    });
});
app.post("/api/users/reissue", (q, r) => r.json({ total: U_(q).length, reissued: U_(q).length, regenerated: [], backup: "" }));
app.post("/api/users", (q, r) => {
    const users = U_(q);
    const name = String(q.body.name ?? "");
    if (!/^[a-zA-Z0-9_-]{1,32}$/.test(name)) return r.status(400).json({ error: "Имя: буквы, цифры, _ и -, до 32 символов" });
    if (users.some(u => u.name === name)) return r.status(409).json({ error: "Пользователь уже существует" });
    const u: U = mUser(name, users.length, { online: false, lastHandshake: 0, rx: 0, tx: 0 });
    users.push(u); r.status(201).json(userOut(u));
});
app.post("/api/users/:name", (q, r) => { const u = U_(q).find(x => x.name === q.params.name); u ? r.json(userOut(u)) : r.status(404).json({ error: "Пользователь не найден" }); });
app.delete("/api/users/:name", (q, r) => { const users = U_(q); const i = users.findIndex(x => x.name === q.params.name); if (i >= 0) users.splice(i, 1); r.json({ success: true }); });
// Лимиты пользователя: срок и трафик; блокировка и сброс счётчика — отдельными действиями,
// как в контракте (PUT /api/users/:name/limits, POST …/block|unblock|usage/reset).
const userOf = (q: express.Request) => U_(q).find(x => x.name === q.params.name);
app.put("/api/users/:name/limits", (q, r) => {
    const u = userOf(q);
    if (!u) return r.status(404).json({ error: "Пользователь не найден" });
    // Как bodyLimitInt в awg-ctrl: отсутствующее поле не трогаем (панель после
    // «Сохранить» шлёт только изменённые), null снимает ограничение.
    const body = q.body ?? {};
    const { errors } = parseLimits(body);
    if (Object.keys(errors).length) return r.status(400).json({ error: "Проверьте поля лимитов", errors });
    const merged = parseLimits({ expires_at: u.expires_at ?? null, traffic_limit_bytes: u.traffic_limit_bytes ?? null, ...body });
    u.expires_at = merged.expires; u.traffic_limit_bytes = merged.traffic;
    r.json(userOut(u));
});
app.post("/api/users/:name/block", (q, r) => {
    const u = userOf(q);
    if (!u) return r.status(404).json({ error: "Пользователь не найден" });
    u.manual_block = true; r.json(userOut(u));
});
app.post("/api/users/:name/unblock", (q, r) => {
    const u = userOf(q);
    if (!u) return r.status(404).json({ error: "Пользователь не найден" });
    u.manual_block = false; r.json(userOut(u));
});
app.post("/api/users/:name/usage/reset", (q, r) => {
    const u = userOf(q);
    if (!u) return r.status(404).json({ error: "Пользователь не найден" });
    u.used_bytes = 0; r.json(userOut(u));
});

app.get("/ui/apikeys", (_q, r) => r.json({ keys: apiKeys }));
app.post("/ui/apikeys", (q, r) => { const sid = Number(q.body.server_id ?? 0); const k = { id: ++apiId, label: q.body.label, prefix: "awgk_" + crypto.randomBytes(4).toString("hex") + "…", server_id: sid, servers: q.body.servers ?? [sid], created_at: now(), last_used: null }; apiKeys.push(k); r.status(201).json({ ...k, key: "awgk_" + crypto.randomBytes(24).toString("base64url") }); });
app.patch("/ui/apikeys/:id", (q, r) => {
    const k = apiKeys.find(x => x.id === Number(q.params.id)); if (!k) return r.status(404).json({ error: "Не найден" });
    if (!Array.isArray(q.body.servers) || !q.body.servers.length) return r.status(400).json({ error: "Нужен хотя бы один сервер" });
    k.servers = [...q.body.servers].sort(); if (!k.servers.includes(k.server_id)) k.server_id = k.servers[0];
    r.json({ id: k.id, server_id: k.server_id, servers: k.servers });
});
app.delete("/ui/apikeys/:id", (q, r) => { const i = apiKeys.findIndex(k => k.id === Number(q.params.id)); if (i >= 0) apiKeys.splice(i, 1); r.json({ success: true }); });

let mockAuditSettings = { clean: false, every_h: 1, max: 10 };
let mockCleaned: unknown[] = [];
let mockGhost = true;
const mockAudit = () => ({ enabled: true, settings: mockAuditSettings, cleaned: mockCleaned, report: { at: Math.floor(Date.now() / 1000) - 600, servers: [
    { server_id: 0, status: "ok", ghosts_checked: true, foreign: 0, orphans: [], ghosts: mockGhost ? [
        { pub_key: "Zm9yZ2V0dGluZy16b21iaWUta2V5LTAwMDAwMDAwMDA=", online: true, lastHandshake: Math.floor(Date.now() / 1000) - 30, seen_before: true } ] : [] } ] } });
app.get("/ui/masterkeys/audit", (_q, r) => r.json(mockAudit()));
app.post("/ui/masterkeys/audit", (_q, r) => r.json(mockAudit()));
app.post("/ui/masterkeys/audit/clean", (_q, r) => {
    if (mockGhost) mockCleaned = [{ at: Math.floor(Date.now() / 1000), server_id: 0, pub_key: "Zm9yZ2V0dGluZy16b21iaWUta2V5LTAwMDAwMDAwMDA=", kind: "ghost", auto: false }, ...mockCleaned];
    mockGhost = false; r.json(mockAudit());
});
app.put("/ui/masterkeys/audit/settings", (q, r) => { mockAuditSettings = { ...mockAuditSettings, ...q.body }; r.json(mockAudit()); });
let mkDefaults: number[] | null = null;
app.get("/ui/masterkeys", (q, r) => {
  // Пустой список — только для одного выбранного сервера: на остальных ключи остаются.
  const empty = srv(q) === emptyMasterkeysServer;
  r.json({ enabled: true, tls: false, keys: (empty ? [] : allMasters).map(mkOut), defaults: mkDefaults });
});
// «Серверы для всех» (sub_admin.go bulkServers): add — у всех, remove — ни у кого.
app.post("/ui/masterkeys/servers", (q, r) => {
    const add: number[] = q.body.add ?? [], remove: number[] = q.body.remove ?? [];
    if (add.some(x => remove.includes(x))) return r.status(400).json({ error: "Сервер не может быть и у всех, и ни у кого" });
    const next = masters.map(m => ({ m, s: [...new Set([...m.servers.filter(x => !remove.includes(x)), ...add])].sort() }));
    const empty = next.filter(x => !x.s.length).length;
    if (empty) return r.status(409).json({ error: `У ${empty} ключей не останется ни одного сервера — оставьте им хотя бы один` });
    const changed = next.filter(x => x.s.join() !== [...x.m.servers].sort().join());
    const within = (l: number[], sc: number[]) => l.every(x => sc.includes(x));
    const hidden = apiKeys.map(k => ({ id: k.id, label: k.label, keys: changed.filter(x => within(x.m.servers, k.servers) && !within(x.s, k.servers)).length })).filter(h => h.keys);
    if (!q.body.dry_run) { changed.forEach(x => { x.m.servers = x.s; }); if ("defaults" in q.body) mkDefaults = q.body.defaults; }
    r.json({ changed: changed.length, total: masters.length, hidden });
});
app.post("/ui/masterkeys", (q, r) => {
    const limit = q.body.device_limit ?? 3;
    if (!q.body.label || !Number.isInteger(limit) || limit < 1 || limit > 100) return r.status(400).json({ error: "Неверные параметры" });
    const m: MK = { id: mkId++, uuid: crypto.randomUUID(), label: q.body.label, device_limit: limit, created_at: now(), secret: crypto.randomBytes(16), devs: [], servers: q.body.servers ?? mkDefaults ?? [0] };
    masters.push(m); r.status(201).json(mkOut(m));
});
app.patch("/ui/masterkeys/:id", (q, r) => {
    const m = find(q.params.id); if (!m) return r.status(404).json({ error: "Не найден" });
    if (q.body.servers !== undefined) { if (!Array.isArray(q.body.servers) || !q.body.servers.length) return r.status(400).json({ error: "Нужен хотя бы один сервер" }); m.servers = [...q.body.servers].sort(); }
    if (q.body.label) m.label = q.body.label; if (q.body.device_limit) m.device_limit = q.body.device_limit;
    // Срок и лимит трафика — те же поля, что у пользователя; применяются только присланные.
    if (q.body.expires_at !== undefined || q.body.traffic_limit_bytes !== undefined) {
        const { errors, expires, traffic } = parseLimits(q.body);
        if (Object.keys(errors).length) return r.status(400).json({ error: "Проверьте поля лимитов", errors });
        if (q.body.expires_at !== undefined) m.expires_at = expires;
        if (q.body.traffic_limit_bytes !== undefined) m.traffic_limit_bytes = traffic;
    }
    // Как sub.ts: лишние устройства сверх лимита — отвязать, начиная с подключившихся последними.
    const unbound = [...m.devs].sort((a, b) => b.created_at - a.created_at || b.id - a.id).slice(0, Math.max(0, m.devs.length - m.device_limit)).map(d => d.id);
    m.devs = m.devs.filter(d => !unbound.includes(d.id));
    r.json({ ...mkOut(m), unbound });
});
app.post("/ui/masterkeys/:id/rotate", (q, r) => { const m = find(q.params.id); if (!m) return r.status(404).json({ error: "Не найден" }); m.secret = crypto.randomBytes(16); r.json({ id: m.id }); });
// Лимиты мастер-ключа: ручная блокировка и сброс счётчика — сразу, без сохранения формы.
app.post("/ui/masterkeys/:id/block", (q, r) => {
    const m = find(q.params.id); if (!m) return r.status(404).json({ error: "Не найден" });
    m.manual_block = true; r.json(mkOut(m));
});
app.post("/ui/masterkeys/:id/unblock", (q, r) => {
    const m = find(q.params.id); if (!m) return r.status(404).json({ error: "Не найден" });
    m.manual_block = false; r.json(mkOut(m));
});
app.post("/ui/masterkeys/:id/usage/reset", (q, r) => {
    const m = find(q.params.id); if (!m) return r.status(404).json({ error: "Не найден" });
    // Как бэкенд: обнуляем только счётчик. blockReason не хранится — он вычисляется в limitView,
    // поэтому причина «traffic» снимается сама, а manual_block и истёкший срок остаются.
    m.used_bytes = 0; r.json(mkOut(m));
});
app.post("/ui/masterkeys/:id/rekey", (q, r) => { const m = find(q.params.id); if (!m) return r.status(404).json({ error: "Не найден" }); m.devs.forEach(d => d.rekey_requested = true); r.json({ id: m.id }); });
app.delete("/ui/masterkeys/:id", (q, r) => {
    const m = find(q.params.id); if (!m) return r.status(404).json({ error: "Не найден" });
    const pending = m.servers.filter(id => id !== 0 && !mnodes.find(n => n.id === id)?.online);
    if (pending.length) { m.deleting = pending; m.devs = []; } else masters.splice(masters.indexOf(m), 1);
    r.json({ success: true, id: m.id, pending });
});
app.get("/ui/masterkeys/:id/link", (q, r) => {
    const m = find(q.params.id); if (!m) return r.status(404).json({ error: "Не найден" });
    r.json({ link: encodeSenLink({ tls: false, addrs: [{ host: "203.0.113.7", port: 41234 }], secret: m.secret, signPub, name: m.label }), tls: false });
});
// MOCK_MK_FAIL=<id ключа> — /devices этого ключа отвечает 502; MOCK_MK_DOWN=<id сервера> — этот сервер «не ответил».
app.get("/ui/masterkeys/:id/devices", (q, r) => {
    const m = find(q.params.id);
    if (!m) return r.status(404).json({ error: "Не найден" });
    if (process.env.MOCK_MK_FAIL === String(m.id)) return r.status(502).json({ error: "awg-ctrl недоступен" });
    const down = Number(process.env.MOCK_MK_DOWN);
    r.json({ devices: m.devs.map(d => devOut(m, d)), unreachable: m.servers.filter(s => s === down) });
});
app.delete("/ui/devices/:id", (q, r) => { for (const m of masters) m.devs = m.devs.filter(d => d.id !== Number(q.params.id)); r.json({ success: true }); });
app.post("/ui/devices/:id/rekey", (q, r) => { masters.forEach(m => m.devs.forEach(d => { if (d.id === Number(q.params.id)) d.rekey_requested = true; })); r.json({}); });
app.post("/ui/devices/:id/psk", (_q, r) => r.json({ pending: 0 }));

const MOCK_PORT = Number(process.env.MOCK_PORT) || 8080;
app.listen(MOCK_PORT, () => console.log(`mock: http://localhost:${MOCK_PORT} (login admin / admin)`));
