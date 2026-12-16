// Copyright (c) 2026 Ivan Vasilev
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.
// Секция «Amnezia Cascade» вкладки «Релеи»: сохранённые Cascade-подключения и
// форма «Добавить». Отдельной таблицы у Cascade нет — подключение это точка
// входа сервера с provider = 'Amnezia Cascade' (GET /ui/networks/:server).
// Напрямую — kind='dnat' с адресом Cascade; через наш релей — vpn-привязка
// релея к адресу Cascade + клиентский адрес (POST /ui/relays/:id/client-address).
import { useCallback, useEffect, useRef, useState } from 'react';
import {
    apiFetch, copyText, type RelayBindInput, type RelayInfo, type RelayJoinResult,
} from '../../lib/shared';
import { IcoCopy, IcoPlus, IcoRefresh, IcoRelay, IcoTrash } from '../../components/icons';
import { Chip, Segmented } from '../../components/ui';
import { RelayModal, RetireConfirm } from './modal';
import {
    NBSP, bindsWord, cascadesWord, epKindText, epStateChip, errText, hostOk, portNum, portOk,
    preserveBind, replaceConflict, retireConflict, sameHost, type EntrypointBrief,
} from './common';

export const CASCADE_PROVIDER = 'Amnezia Cascade';

interface NetSlot {
    name:       string;
    kind:       string;
    state:      string;
    listen_port: number;
    subnet:     string;
    published:  boolean;
}
export interface NetServer {
    server_id:         number;
    name:              string;
    online:            boolean;
    active_slot:       string;
    slots:             NetSlot[];
    entrypoints_count: number;
    pending_moves:     number;
    last_seen:         number | null;
}
export interface Entrypoint {
    id:                number;
    server_id?:        number;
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
interface ServerDetail {
    server_id:   number;
    name:        string;
    active_slot: string;
    slots:       NetSlot[];
    entrypoints: Entrypoint[];
}
interface CascadeItem { server: NetServer; ep: Entrypoint }

interface ClientAddressResult {
    entrypoint:        Entrypoint;
    assigned:          number;
    old_entrypoint_id: number | null;
    old_state:         string | null;
    bind_listen:       number;
    relay_public_host: string;
}

// Слоты сервера: из профиля, а если панель их ещё не знает — типовые имена каналов.
const slotsOf = (s: NetServer | undefined): string[] => {
    const names = (s?.slots ?? []).map(x => x.name).filter(Boolean);
    return names.length ? names : ['awg1', 'sen0', 'sen1'];
};
const defaultSlot = (s: NetServer | undefined, opts: string[]): string => {
    const want = s?.active_slot || 'awg1';
    return opts.includes(want) ? want : opts.includes('awg1') ? 'awg1' : opts[0];
};

const isCascadeEp = (ep: Entrypoint): boolean =>
    ep.provider === CASCADE_PROVIDER
    || (ep.provider === '' && /amnezia\s+cascade/i.test(ep.note ?? ''));

const sameTargetBind = (b: RelayBindInput, serverId: number, slot: string, host: string, port: number): boolean =>
    b.kind === 'vpn' && b.server_id === serverId && (b.slot || 'awg1') === slot
    && !!b.target_host && sameHost(b.target_host, host) && Number(b.target_port) === port;

const sshNoteOf = (host: string, port: string): string | null =>
    host.trim() ? `SSH: ${host.trim()}:${port.trim()}` : null;

const serverTitle = (s: NetServer): string => s.name || `сервер #${s.server_id}`;

// ── Готовый результат: «Что вставить» ────────────────────────────────────────
interface CascadeResult {
    address:       string;
    host:          string;
    port:          number;
    slot:          string;
    serverName:    string;
    viaRelay:      boolean;
    relayName?:    string;
    entryState:    string;
    assigned?:     number;
    oldState?:     string | null;
    oldId?:        number | null;
    join?:         string;
    sshNote?:      string | null;
    sshNoteFailed?: boolean;
}

function ResultView({ result, showMsg }: { result: CascadeResult; showMsg: (t: string) => void }) {
    const st = epStateChip(result.entryState);
    const copy = (text: string, msg: string) => void copyText(text).then(() => showMsg(msg));
    return (
        <>
            <div className="relay-result">
                <p className="relay-result-label">Что вставить в клиента</p>
                <div className="relay-cmd-row">
                    <code className="relay-cmd">{result.address}</code>
                    <button className="btn btn--tonal relay-cmd-copy"
                        onClick={() => copy(result.address, 'Адрес скопирован')}>
                        <IcoCopy /> Скопировать
                    </button>
                </div>
                <p className="relay-result-line">
                    <Chip tone={st.tone} dot>{st.text}</Chip>
                    <span>
                        {result.viaRelay ? `через релей «${result.relayName ?? ''}»` : 'напрямую через Cascade'}
                        {NBSP}· канал {result.slot}{NBSP}· {result.serverName}
                    </span>
                </p>
            </div>

            {result.oldState && (
                <p className="node-modal-hint">
                    Прежний адрес{result.oldId != null ? ` #${result.oldId}` : ''} переведён в режим вывода
                    {result.oldState === 'draining' ? ' (draining)' : ''}: новые клиенты его больше не получат.
                </p>
            )}
            {typeof result.assigned === 'number' && (
                result.assigned > 0 ? (
                    <p className="node-modal-hint">
                        Устройств переведено на новый адрес: {result.assigned}.
                    </p>
                ) : result.viaRelay ? (
                    <p className="node-modal-hint">
                        Существующие устройства не переводились: новые подхватят адрес автоматически,
                        а существующие можно перевести повторно, добавив этот же Cascade в релей
                        с галочкой «Перевести существующие устройства».
                    </p>
                ) : null
            )}

            {result.join && (
                <div className="relay-result">
                    <p className="relay-result-label">Релей ещё не подключался — строка подключения обновлена</p>
                    <div className="relay-cmd-row">
                        <code className="relay-cmd">{`awg-ctrl join '${result.join}'`}</code>
                        <button className="btn btn--tonal relay-cmd-copy"
                            onClick={() => copy(`awg-ctrl join '${result.join}'`, 'Команда скопирована')}>
                            <IcoCopy /> Скопировать
                        </button>
                    </div>
                    <p className="relay-field-hint">Выполните её на машине релея от root: строка одноразовая и действует час.</p>
                </div>
            )}

            {result.sshNoteFailed && (
                <p className="relay-form-error" role="alert">
                    SSH-адрес не сохранился в заметке точки входа — сам адрес Cascade уже записан, при желании допишите заметку во вкладке «Сети».
                </p>
            )}

            <ul className="relay-what-list">
                <li>
                    <b>AmneziaVPN</b> — укажите адрес и порт выше в подключении
                    {' '}«Cascade connection» (или в поле адреса Cascade).
                </li>
                <li>
                    <b>SenAWG</b> — тот же адрес станет endpoint в <code>sen://</code> для канала
                    {' '}{result.slot}; клиенты подхватят его при обновлении конфигурации.
                </li>
                <li>
                    <b>Ключи vpn:// не меняются</b> — если адрес сервера сменился, перевыпустите ключи
                    {' '}во вкладке «Пользователи» или поправьте endpoint вручную.
                </li>
            </ul>

            <div className="relay-warn relay-warn--soft">
                <p>Cascade настраивается вручную в my.amnezia.host: панель его не создаёт и статус «Активен» не проверяет.</p>
                <p>Только UDP/AmneziaWG: SSH (TCP) идёт напрямую и через релей не проходит.</p>
                <p>Поддерживаются только серверы Amnezia Cloud Hosting.</p>
            </div>
        </>
    );
}

// ── Форма «Добавить Amnezia Cascade» ─────────────────────────────────────────
type CascadeMode = 'direct' | 'relay';
type ConflictKind = 'dnat' | 'bind' | 'replace';

function CascadeAddModal({ token, servers, relays, onClose, onChanged, showMsg }: {
    token:      string;
    servers:    NetServer[];
    relays:     RelayInfo[];
    onClose:    () => void;
    onChanged:  () => void;
    showMsg:    (t: string) => void;
}) {
    const relayOptions = relays.filter(r => (r.public_host ?? '').trim() !== '');

    const [serverId, setServerId] = useState<number | null>(servers[0]?.server_id ?? null);
    const curServer = servers.find(s => s.server_id === serverId);
    const slotOpts = slotsOf(curServer);
    const [slot, setSlot] = useState<string>(() => defaultSlot(servers[0], slotsOf(servers[0])));
    const [cloudOk, setCloudOk] = useState(false);
    const [vpnHost, setVpnHost] = useState('');
    const [vpnPort, setVpnPort] = useState('');
    const [sshHost, setSshHost] = useState('');
    const [sshPort, setSshPort] = useState('');
    const [label, setLabel] = useState('');
    const [mode, setMode] = useState<CascadeMode>('direct');
    const [relayId, setRelayId] = useState<number | null>(relayOptions[0]?.id ?? null);
    const [assign, setAssign] = useState(true);
    const [busy, setBusy] = useState(false);
    const [error, setError] = useState('');
    const [conflict, setConflict] = useState<{ type: ConflictKind; entrypoints: EntrypointBrief[] } | null>(null);
    const [result, setResult] = useState<CascadeResult | null>(null);
    const [joinCmd, setJoinCmd] = useState<string | undefined>(undefined);
    // Что уже сделано до client-address: чтобы подтверждение 409 повторило только нужный шаг.
    const staged = useRef<{ relayId: number; bindIndex: number } | null>(null);
    const joinRef = useRef<string | undefined>(undefined);

    const shownSlotOpts = slotOpts.includes(slot) ? slotOpts : [slot, ...slotOpts];
    const selectedRelay = relays.find(r => r.id === relayId) ?? null;

    const onServerChange = (id: number | null) => {
        setServerId(id);
        const s = servers.find(x => x.server_id === id);
        setSlot(defaultSlot(s, slotsOf(s)));
    };

    const validate = (): string => {
        if (serverId == null) return 'Выберите сервер';
        if (!cloudOk) return 'Подтвердите, что сервер размещён в Amnezia Cloud Hosting';
        if (!vpnHost.trim()) return 'Укажите VPN-адрес Cascade (из my.amnezia.host)';
        if (!hostOk(vpnHost)) return 'VPN-адрес Cascade: домен или IP, без пробелов';
        if (!portOk(vpnPort)) return 'UDP-порт Cascade: целое число от 1 до 65535';
        if (sshHost.trim() || sshPort.trim()) {
            if (!sshHost.trim()) return 'Укажите SSH-адрес или очистите SSH-порт';
            if (!hostOk(sshHost)) return 'SSH-адрес: домен или IP, без пробелов';
            if (!portOk(sshPort)) return 'SSH-порт: целое число от 1 до 65535';
        }
        if (label.trim().length > 80) return 'Подпись: до 80 символов';
        if (mode === 'relay') {
            if (relayId == null) return 'Выберите релей с публичным адресом';
            if (!selectedRelay) return 'Релей не найден';
            if (!(selectedRelay.public_host ?? '').trim()) return 'У релея не задан публичный адрес';
            const existing = (selectedRelay.binds ?? []).map(preserveBind);
            const dup = existing.some(b => sameTargetBind(b, serverId, slot, vpnHost.trim(), portNum(vpnPort)));
            if (!dup && existing.length >= 8) return 'У релея уже 8 привязок — новую Cascade-привязку добавить некуда';
        }
        return '';
    };

    const finish = (res: CascadeResult) => {
        setResult(res);
        setConflict(null);
        onChanged();   // список в панели перечитывается сразу, модалка остаётся с «Что вставить»
    };

    // Напрямую через Cascade: DNAT-точка входа на адрес Cascade.
    const saveDnat = async (confirmReplace: boolean) => {
        if (serverId == null) return;
        const sName = curServer ? serverTitle(curServer) : '';
        setBusy(true); setError('');
        const body: Record<string, unknown> = {
            slot, kind: 'dnat', host: vpnHost.trim(), port: portNum(vpnPort),
            relay_id: null, label: label.trim(), provider: CASCADE_PROVIDER, note: sshNoteOf(sshHost, sshPort),
        };
        if (confirmReplace) body.confirm_replace = true;
        try {
            const ep: Entrypoint = await apiFetch('POST', `/ui/networks/${serverId}/entrypoints`, token, body);
            finish({
                address: `${ep.host}:${ep.port}`, host: ep.host, port: ep.port,
                slot, serverName: sName,
                viaRelay: false, entryState: ep.state, sshNote: body.note as string | null,
            });
        } catch (e) {
            const old = replaceConflict(e);
            if (!confirmReplace && old) {
                setConflict({ type: 'dnat', entrypoints: [old] });
                return;
            }
            setError(errText(e, 'Не удалось сохранить Cascade-подключение'));
            setConflict(null);
        } finally { setBusy(false); }
    };

    // Клиентский адрес на релее: публикует entrypoint kind='relay' с host = public_host и
    // port = фактический listen привязки. 409 → замена прежнего опубликованного адреса.
    const publishClient = async (rid: number, bindIndex: number, confirmReplace: boolean) => {
        if (serverId == null) return;
        const sName = curServer ? serverTitle(curServer) : '';
        setBusy(true); setError('');
        const note = sshNoteOf(sshHost, sshPort);
        try {
            const res: ClientAddressResult = await apiFetch('POST', `/ui/relays/${rid}/client-address`, token, {
                server_id: serverId, slot, bind_index: bindIndex, assign_devices: assign,
                label: label.trim(), provider: CASCADE_PROVIDER,
                ...(confirmReplace ? { confirm_replace: true } : {}),
            });
            setConflict(null);
            // SSH-адрес в client-address не передаётся — дописываем его в заметку точки входа.
            let sshNoteFailed = false;
            if (note) {
                try {
                    await apiFetch('PUT', `/ui/networks/${serverId}/entrypoints/${res.entrypoint.id}`, token, {
                        slot, kind: 'relay', host: res.entrypoint.host, port: res.entrypoint.port,
                        relay_id: rid, label: res.entrypoint.label ?? '', provider: res.entrypoint.provider ?? CASCADE_PROVIDER,
                        note,
                    });
                } catch { sshNoteFailed = true; }
            }
            const relay = relays.find(r => r.id === rid);
            finish({
                address: `${res.relay_public_host}:${res.bind_listen}`,
                host: res.relay_public_host, port: res.bind_listen,
                slot, serverName: sName,
                viaRelay: true, relayName: relay?.name,
                entryState: res.entrypoint.state,
                assigned: res.assigned, oldState: res.old_state, oldId: res.old_entrypoint_id,
                join: joinRef.current, sshNoteFailed,
            });
        } catch (e) {
            const old = replaceConflict(e);
            if (!confirmReplace && old) {
                setConflict({ type: 'replace', entrypoints: [old] });
                return;
            }
            setError(errText(e, 'Не удалось сделать адрес клиентским'));
            setConflict(null);
        } finally { setBusy(false); }
    };

    // Через наш релей: сохраняем ВСЕ текущие привязки релея и добавляем vpn-привязку
    // к адресу Cascade (пустой listen — бэкенд возьмёт UDP-порт Cascade или следующий свободный),
    // затем находим её индекс в ответе (по фактическим полям) и публикуем клиентский адрес.
    const saveRelay = async (confirmBind: boolean) => {
        const rid = relayId;
        if (rid == null || serverId == null) return;
        const relay = relays.find(r => r.id === rid);
        if (!relay) { setError('Релей не найден'); return; }
        const vpnH = vpnHost.trim();
        const vpnP = portNum(vpnPort);
        const existing = (relay.binds ?? []).map(preserveBind);
        const next: RelayBindInput[] = [...existing, {
            kind: 'vpn', server_id: serverId, slot, target_host: vpnH, target_port: vpnP,
        }];
        setBusy(true); setError(''); setConflict(null);
        try {
            const r: RelayJoinResult = await apiFetch('POST', `/ui/relays/${rid}/bind`, token, {
                binds: next, host: window.location.hostname,
                ...(confirmBind ? { confirm_retire: true } : {}),
            });
            const rb = Array.isArray(r.binds) && r.binds.length ? r.binds : next;
            let idx = -1;
            for (let i = rb.length - 1; i >= 0; i--) {
                if (sameTargetBind(rb[i], serverId, slot, vpnH, vpnP)) { idx = i; break; }
            }
            if (idx < 0) idx = rb.length - 1;
            if (idx < 0 || !rb[idx]?.listen) {
                setError('Панель не вернула порт добавленной привязки — проверьте настройки релея');
                return;
            }
            if (r.join) { joinRef.current = r.join; setJoinCmd(r.join); }
            staged.current = { relayId: rid, bindIndex: idx };
            // Привязка уже сохранена: перечитываем список релеев, чтобы повтор не добавил дубль.
            onChanged();
            await publishClient(rid, idx, false);
        } catch (e) {
            const eps = retireConflict(e);
            if (!confirmBind && eps) {
                setConflict({ type: 'bind', entrypoints: eps });
                return;
            }
            setError(errText(e, 'Не удалось добавить привязку релея'));
        } finally { setBusy(false); }
    };

    const submit = () => {
        const msg = validate();
        if (msg) { setError(msg); return; }
        setError(''); setConflict(null); setJoinCmd(undefined); joinRef.current = undefined; staged.current = null;
        if (serverId == null) return;
        if (mode === 'direct') { void saveDnat(false); return; }
        const rid = relayId;
        const relay = relays.find(r => r.id === rid);
        if (rid == null || !relay) { setError('Выберите релей с публичным адресом'); return; }
        const existing = (relay.binds ?? []).map(preserveBind);
        const sameIdx = existing.findIndex(b =>
            sameTargetBind(b, serverId, slot, vpnHost.trim(), portNum(vpnPort)));
        if (sameIdx >= 0) {
            // Такая привязка уже есть (например, прошлая попытка оборвалась на адресе) —
            // не плодим дубль, сразу публикуем клиентский адрес.
            staged.current = { relayId: rid, bindIndex: sameIdx };
            void publishClient(rid, sameIdx, false);
        } else {
            void saveRelay(false);
        }
    };

    const confirmConflict = () => {
        if (!conflict) return;
        if (conflict.type === 'dnat') { void saveDnat(true); return; }
        if (conflict.type === 'bind') { void saveRelay(true); return; }
        const st = staged.current;
        if (st) void publishClient(st.relayId, st.bindIndex, true);
    };

    const serverName = curServer ? serverTitle(curServer) : '';
    const title = result ? 'Cascade подключён' : conflict ? 'Нужно подтверждение' : 'Добавить Amnezia Cascade';

    return (
        <RelayModal
            title={title}
            onClose={onClose}
            closeDisabled={busy}
            footer={result ? (
                <button className="btn btn--primary" onClick={onClose}>Готово</button>
            ) : conflict ? (
                <>
                    <button className="btn btn--text" disabled={busy}
                        onClick={() => { setConflict(null); staged.current = null; }}>Назад</button>
                    <button className="btn btn--danger" disabled={busy} onClick={confirmConflict}>
                        {busy ? 'Сохраняем…' : 'Всё равно сохранить'}
                    </button>
                </>
            ) : (
                <>
                    <button className="btn btn--text" disabled={busy} onClick={onClose}>Отмена</button>
                    <button className="btn btn--primary" disabled={busy} onClick={submit}>
                        {busy ? 'Сохраняем…' : 'Добавить'}
                    </button>
                </>
            )}
        >
            {result ? (
                <ResultView result={result} showMsg={showMsg} />
            ) : conflict ? (
                <>
                    {joinCmd && (
                        <div className="relay-result">
                            <p className="relay-result-label">Строка подключения релея обновлена</p>
                            <div className="relay-cmd-row">
                                <code className="relay-cmd">{`awg-ctrl join '${joinCmd}'`}</code>
                                <button className="btn btn--tonal relay-cmd-copy"
                                    onClick={() => void copyText(`awg-ctrl join '${joinCmd}'`).then(() => showMsg('Команда скопирована'))}>
                                    <IcoCopy /> Скопировать
                                </button>
                            </div>
                        </div>
                    )}
                    {conflict.type === 'dnat' ? (
                        <RetireConfirm
                            text={`На канале ${slot} сервера «${serverName}» уже есть опубликованный адрес. Заменить его адресом Cascade?`}
                            entrypoints={conflict.entrypoints}
                            note="Прежний адрес уйдёт в режим вывода (draining): новые клиенты перестанут его получать."
                        />
                    ) : conflict.type === 'bind' ? (
                        <RetireConfirm
                            text="На привязки релея ссылаются активные точки входа. Всё равно добавить привязку к Cascade?"
                            entrypoints={conflict.entrypoints}
                        />
                    ) : (
                        <RetireConfirm
                            text={`На канале ${slot} сервера «${serverName}» уже опубликован другой адрес. Заменить его клиентским адресом релея?`}
                            entrypoints={conflict.entrypoints}
                            note="Прежний адрес уйдёт в режим вывода (draining): новые клиенты перестанут его получать."
                        />
                    )}
                    {error && <p className="relay-form-error" role="alert">{error}</p>}
                </>
            ) : (
                <>
                    <p className="relay-note">
                        Cascade настраивается вручную в my.amnezia.host: панель его не создаёт и статус «Активен»
                        не проверяет. Поддерживаются только серверы Amnezia Cloud Hosting и только UDP/AmneziaWG;
                        SSH (TCP) через релей не идёт.
                    </p>

                    <label className="relay-field">
                        <span className="relay-field-label">Сервер</span>
                        <select className="field" value={serverId ?? ''} disabled={servers.length === 0}
                            onChange={e => onServerChange(e.target.value === '' ? null : Number(e.target.value))}>
                            {servers.length === 0 && <option value="">Серверов нет</option>}
                            {servers.map(s => (
                                <option key={s.server_id} value={s.server_id}>
                                    {serverTitle(s)} · {s.online ? 'на связи' : 'не на связи'}
                                    {s.active_slot ? ` · ${s.active_slot}` : ''}
                                </option>
                            ))}
                        </select>
                    </label>

                    <label className="relay-check">
                        <input type="checkbox" checked={cloudOk} onChange={e => setCloudOk(e.target.checked)} />
                        <span className="relay-check-text">
                            <b>Сервер размещён в Amnezia Cloud Hosting</b>
                            <span className="relay-check-hint">
                                Cascade работает только с серверами Amnezia Cloud Hosting (my.amnezia.host).
                                Подтвердите, что этот сервер создан там.
                            </span>
                        </span>
                    </label>

                    <label className="relay-field">
                        <span className="relay-field-label">Канал (slot)</span>
                        <select className="field" value={slot} onChange={e => setSlot(e.target.value)}>
                            {shownSlotOpts.map(n => <option key={n} value={n}>{n}</option>)}
                        </select>
                        <span className="relay-field-hint">
                            Канал сервера, для которого публикуется адрес. По умолчанию — активный ({curServer?.active_slot || 'awg1'}).
                        </span>
                    </label>

                    <div className="relay-form-grid">
                        <div className="relay-field">
                            <span className="relay-field-label">VPN-адрес и UDP-порт Cascade</span>
                            <div className="relay-form-row">
                                <input
                                    className="field relay-addr-input"
                                    placeholder="185.10.20.30"
                                    aria-label="VPN-адрес Cascade"
                                    value={vpnHost}
                                    autoComplete="off"
                                    spellCheck={false}
                                    onChange={e => setVpnHost(e.target.value)}
                                />
                                <input
                                    className="field relay-port-input"
                                    inputMode="numeric"
                                    placeholder="51820"
                                    aria-label="UDP-порт Cascade"
                                    value={vpnPort}
                                    onChange={e => setVpnPort(e.target.value.replace(/[^0-9]/g, ''))}
                                />
                            </div>
                            <p className="relay-field-hint">
                                Адрес и порт подключения AmneziaWG из my.amnezia.host (карточка Cascade).
                            </p>
                        </div>
                        <div className="relay-field">
                            <span className="relay-field-label">SSH-адрес и TCP-порт <span className="relay-opt">необязательно</span></span>
                            <div className="relay-form-row">
                                <input
                                    className="field relay-addr-input"
                                    placeholder="185.10.20.30"
                                    aria-label="SSH-адрес"
                                    value={sshHost}
                                    autoComplete="off"
                                    spellCheck={false}
                                    onChange={e => setSshHost(e.target.value)}
                                />
                                <input
                                    className="field relay-port-input"
                                    inputMode="numeric"
                                    placeholder="22"
                                    aria-label="SSH-порт"
                                    value={sshPort}
                                    onChange={e => setSshPort(e.target.value.replace(/[^0-9]/g, ''))}
                                />
                            </div>
                            <p className="relay-field-hint">
                                Только для справки и AmneziaVPN: через релей SSH (TCP) не идёт.
                            </p>
                        </div>
                    </div>

                    <label className="relay-field">
                        <span className="relay-field-label">Подпись <span className="relay-opt">необязательно</span></span>
                        <input
                            className="field"
                            maxLength={80}
                            placeholder="Например, Cascade · Франкфурт"
                            value={label}
                            onChange={e => setLabel(e.target.value)}
                        />
                    </label>

                    <div className="relay-field">
                        <span className="relay-field-label">Режим</span>
                        <Segmented<CascadeMode>
                            value={mode}
                            options={[
                                { value: 'direct', label: 'Напрямую через Cascade' },
                                { value: 'relay', label: 'Через наш релей' },
                            ]}
                            onChange={setMode}
                            ariaLabel="Режим подключения Cascade"
                            className="relay-mode-seg"
                        />
                        <span className="relay-field-hint">
                            {mode === 'direct'
                                ? 'Адрес Cascade станет точкой входа сервера (DNAT): для sen:// он попадёт в endpoint автоматически, ключи vpn:// нужно перевыпустить или поправить вручную.'
                                : 'Трафик на Cascade пойдёт через выбранный релей: его публичный адрес и порт привязки станут клиентским адресом сервера.'}
                        </span>
                    </div>

                    {mode === 'relay' && (
                        <>
                            <label className="relay-field">
                                <span className="relay-field-label">Релей</span>
                                <select
                                    className="field"
                                    value={relayId ?? ''}
                                    onChange={e => setRelayId(e.target.value === '' ? null : Number(e.target.value))}
                                >
                                    <option value="">Релей…</option>
                                    {relayOptions.map(r => (
                                        <option key={r.id} value={r.id}>
                                            {r.name} · {r.public_host}
                                        </option>
                                    ))}
                                </select>
                                {relayOptions.length === 0 ? (
                                    <span className="relay-field-hint">
                                        Нет релеев с публичным адресом. Укажите публичный адрес в настройках релея —
                                        без него режим «через наш релей» недоступен.
                                    </span>
                                ) : (
                                    <span className="relay-field-hint">
                                        Показаны только релеи с публичным адресом.
                                        {selectedRelay?.public_host ? ` Клиентский адрес будет ${selectedRelay.public_host}:порт привязки.` : ''}
                                        {selectedRelay?.binds?.length
                                            ? ` Текущие привязки релея (${bindsWord(selectedRelay.binds.length)}) сохранятся.`
                                            : ''}
                                    </span>
                                )}
                            </label>
                            <label className="relay-check">
                                <input type="checkbox" checked={assign} onChange={e => setAssign(e.target.checked)} />
                                <span className="relay-check-text">
                                    <b>Перевести существующие устройства</b>
                                    <span className="relay-check-hint">
                                        Активные устройства сервера на этом канале переключатся на новый клиентский адрес.
                                        Без галочки новые устройства подхватят адрес сами, а существующие останутся на прежнем.
                                    </span>
                                </span>
                            </label>
                        </>
                    )}

                    {error && <p className="relay-form-error" role="alert">{error}</p>}
                </>
            )}
        </RelayModal>
    );
}

// ── Секция «Amnezia Cascade» ─────────────────────────────────────────────────
export default function CascadePanel({ token, showMsg }: {
    token:   string;
    showMsg: (t: string) => void;
}) {
    const [servers, setServers] = useState<NetServer[] | null>(null);
    const [relays, setRelays] = useState<RelayInfo[]>([]);
    const [items, setItems] = useState<CascadeItem[]>([]);
    const [failed, setFailed] = useState(false);
    const [adding, setAdding] = useState(false);
    const [deleting, setDeleting] = useState<{ item: CascadeItem; busy: boolean } | null>(null);

    const load = useCallback(async (tok: string) => {
        try {
            const [net, rel] = await Promise.all([
                apiFetch('GET', '/ui/networks', tok),
                apiFetch('GET', '/ui/relays', tok),
            ]);
            const srv: NetServer[] = Array.isArray(net?.servers) ? net.servers : [];
            const details = await Promise.all(srv.map(s =>
                s.entrypoints_count > 0
                    ? apiFetch('GET', `/ui/networks/${s.server_id}`, tok).catch(() => null as ServerDetail | null)
                    : Promise.resolve(null as ServerDetail | null)));
            const next: CascadeItem[] = [];
            srv.forEach((s, i) => {
                const eps: Entrypoint[] = details[i]?.entrypoints ?? [];
                for (const ep of eps) {
                    if (isCascadeEp(ep)) next.push({ server: s, ep });
                }
            });
            setServers(srv);
            setRelays(Array.isArray(rel?.relays) ? rel.relays : []);
            setItems(next);
            setFailed(false);
        } catch {
            setFailed(true);
        }
    }, []);

    useEffect(() => {
        if (!token) return;
        void load(token);
        const t = setInterval(() => void load(token), 20_000);
        return () => clearInterval(t);
    }, [token, load]);

    const relayName = (id: number | null | undefined): string => {
        if (id == null) return '';
        const r = relays.find(x => x.id === id);
        return r ? r.name : `релей #${id}`;
    };

    const copyAddr = (ep: Entrypoint) =>
        void copyText(`${ep.host}:${ep.port}`).then(() => showMsg('Адрес скопирован'));

    const confirmDelete = async () => {
        if (!deleting) return;
        setDeleting({ ...deleting, busy: true });
        try {
            await apiFetch('DELETE', `/ui/networks/${deleting.item.server.server_id}/entrypoints/${deleting.item.ep.id}`, token);
            showMsg('Cascade-подключение удалено');
            setDeleting(null);
            await load(token);
        } catch (e) {
            showMsg(errText(e, 'Не удалось удалить подключение'));
            setDeleting(d => (d ? { ...d, busy: false } : d));
        }
    };

    if (servers === null) {
        return failed ? (
            <div className="relay-state-card" role="alert">
                <span className="relay-state-icon relay-state-icon--error" aria-hidden="true"><IcoRelay /></span>
                <p className="relay-state-title">Ошибка загрузки</p>
                <p className="relay-state-hint">Панель не ответила. Проверьте связь с сервером и попробуйте ещё раз.</p>
                <button className="btn btn--tonal" onClick={() => void load(token)}><IcoRefresh /> Повторить</button>
            </div>
        ) : (
            <div className="relay-state-card" role="status" aria-live="polite">
                <p className="relay-state-hint">Загрузка Cascade-подключений…</p>
            </div>
        );
    }

    return (
        <>
            <p className="relay-note">
                Amnezia Cascade — внешний AmneziaWG-сервер в Amnezia Cloud Hosting. Панель его не создаёт
                и статус «Активен» не проверяет: здесь только адрес, по которому клиенты ходят на Cascade, —
                напрямую или через ваш релей. Только UDP/AmneziaWG; SSH через релей не идёт.
            </p>

            <div className="toolbar relay-toolbar">
                {items.length > 0 && (
                    <p className="relay-summary">{`${cascadesWord(items.length)}${NBSP}· сохранены в точках входа`}</p>
                )}
                <div className="toolbar-btns">
                    <button className="btn btn--primary" onClick={() => setAdding(true)}>
                        <IcoPlus /> Добавить подключение
                    </button>
                    <button className="btn btn--tonal" onClick={() => void load(token)}>
                        <IcoRefresh /> Обновить
                    </button>
                </div>
            </div>

            {failed && items.length === 0 ? (
                <div className="relay-state-card" role="alert">
                    <span className="relay-state-icon relay-state-icon--error" aria-hidden="true"><IcoRelay /></span>
                    <p className="relay-state-title">Ошибка загрузки</p>
                    <p className="relay-state-hint">Панель не ответила. Проверьте связь с сервером и попробуйте ещё раз.</p>
                    <button className="btn btn--tonal" onClick={() => void load(token)}><IcoRefresh /> Повторить</button>
                </div>
            ) : items.length === 0 ? (
                <div className="relay-state-card">
                    <span className="relay-state-icon" aria-hidden="true"><IcoRelay /></span>
                    <p className="relay-state-title">Cascade-подключений нет</p>
                    <p className="relay-state-hint">
                        Добавьте адрес Cascade из my.amnezia.host: панель запишет его как точку входа
                        сервера — напрямую (DNAT) или через ваш релей с публичным адресом.
                    </p>
                    <button className="btn btn--primary" onClick={() => setAdding(true)}>
                        <IcoPlus /> Добавить подключение
                    </button>
                </div>
            ) : (
                <div className="relay-list">
                    {items.map(({ server, ep }) => {
                        const chip = epStateChip(ep.state);
                        const viaRelay = ep.kind === 'relay' || ep.relay_id != null;
                        const title = ep.label.trim() || `${serverTitle(server)}${NBSP}· ${ep.slot}`;
                        const titleId = `cascade-${server.server_id}-${ep.id}`;
                        const note = (ep.note ?? '').trim();
                        const sshPrefix = /^ssh:/i.test(note);
                        return (
                            <article className="relay-card" key={`${server.server_id}-${ep.id}`} aria-labelledby={titleId}>
                                <header className="relay-card-head">
                                    <span className="relay-glyph" aria-hidden="true"><IcoRelay /></span>
                                    <h3 className="relay-name" id={titleId}>{title}</h3>
                                    <div className="relay-state">
                                        <Chip tone={chip.tone} dot>{chip.text}</Chip>
                                    </div>
                                    <p className="relay-sub">
                                        {serverTitle(server)}{NBSP}· канал {ep.slot}{NBSP}· {epKindText(ep.kind)}
                                    </p>
                                </header>

                                <dl className="relay-ep-kv">
                                    <div className="relay-ep-row">
                                        <dt>Клиентский адрес</dt>
                                        <dd>
                                            <code className="relay-ep-addr">{ep.host}:{ep.port}</code>
                                            <button className="btn-icon btn-icon--neutral relay-ep-copy"
                                                title="Скопировать адрес" aria-label={`Скопировать адрес ${ep.host}:${ep.port}`}
                                                onClick={() => copyAddr(ep)}><IcoCopy /></button>
                                        </dd>
                                    </div>
                                    {viaRelay && (
                                        <div className="relay-ep-row">
                                            <dt>Релей</dt>
                                            <dd>{relayName(ep.relay_id) || '—'}</dd>
                                        </div>
                                    )}
                                    {note && (
                                        <div className="relay-ep-row">
                                            <dt>{sshPrefix ? 'SSH' : 'Заметка'}</dt>
                                            <dd>
                                                {sshPrefix ? note.replace(/^ssh:\s*/i, '') : note}
                                                <span className="relay-ep-note">
                                                    {' '}— только для справки{viaRelay ? ', через релей не идёт' : ''}
                                                </span>
                                            </dd>
                                        </div>
                                    )}
                                </dl>

                                <footer className="relay-card-foot">
                                    <button className="btn btn--outline" onClick={() => copyAddr(ep)}>
                                        <IcoCopy /> Скопировать адрес
                                    </button>
                                    <button className="btn-icon btn-icon--danger relay-card-del"
                                        title="Удалить подключение"
                                        aria-label={`Удалить Cascade-подключение ${title}`}
                                        onClick={() => setDeleting({ item: { server, ep }, busy: false })}>
                                        <IcoTrash />
                                    </button>
                                </footer>
                            </article>
                        );
                    })}
                </div>
            )}

            {adding && (
                <CascadeAddModal
                    token={token}
                    servers={servers}
                    relays={relays}
                    showMsg={showMsg}
                    onClose={() => setAdding(false)}
                    onChanged={() => void load(token)}
                />
            )}

            {deleting && (
                <RelayModal
                    title="Удалить Cascade-подключение?"
                    onClose={() => { if (!deleting.busy) setDeleting(null); }}
                    closeDisabled={deleting.busy}
                    footer={(
                        <>
                            <button className="btn btn--text" disabled={deleting.busy}
                                onClick={() => setDeleting(null)}>Отмена</button>
                            <button className="btn btn--danger" disabled={deleting.busy}
                                onClick={() => void confirmDelete()}>
                                {deleting.busy ? 'Удаляем…' : 'Удалить'}
                            </button>
                        </>
                    )}
                >
                    <p className="node-modal-hint">
                        Точка входа <code className="relay-inline-code">{deleting.item.ep.host}:{deleting.item.ep.port}</code>
                        {' '}канала {deleting.item.ep.slot} сервера «{serverTitle(deleting.item.server)}» удалится из профиля.
                    </p>
                    <p className="node-modal-hint">
                        Сам Cascade в Amnezia Cloud Hosting и ключи клиентов не меняются. Привязка релея,
                        если она была, останется — её можно убрать в настройках релея.
                    </p>
                </RelayModal>
            )}
        </>
    );
}
