// Copyright (c) 2026 Ivan Vasilev
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.
import { useState } from 'react';
import { IcoKey, IcoClose, IcoChevronDown } from '../../../components/icons';
import { Chip, Dialog } from '../../../components/ui';
import './sen-spec.css';

// Диалог «Спецификация sen://» из раздела «О панели». Текст — выжимка из docs/sen-link.md и
// awg-ui/sen.ts. «Анатомия» — разбор вставленной ссылки по полям и байтам: формат тот же, что
// у decodeSenLink в sen.ts, но парсинг здесь браузерный (CRC32 таблицей, base64url через atob,
// no node-crypto), поэтому sen.ts не импортируется. Разбор локальный: ссылка никуда не уходит.
// Тексты ошибок повторяют sen.ts, чтобы панель и клиент говорили об одной раскладке.
//
// Вёрстка: документ-«бумага» слева и панель «Анатомия» справа (на ≥1024); на телефоне —
// одна колонка, анатомия первой. Шапка диалога стоит, прокручивается только тело.

const SAMPLE = 'sen://AQECBMsAcQeeNEQPdnBuLmV4YW1wbGUubmV0UBXl0rDJofhNbvAN_u0AAAAABwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcLCwsLCwsLCwsLCwsLCwsLCwsLCwsLCwsLCwsLCwsLCwpGb3JnZXR0aW5nKfW-uw';
const SEN_PREFIX = 'sen://';
const FLAG_TLS = 0x01;

// ── CRC32 (IEEE) — та же таблица, что в awg-ui/sen.ts ──────────────────────
const CRC_TABLE = (() => {
    const t = new Uint32Array(256);
    for (let n = 0; n < 256; n++) {
        let c = n;
        for (let k = 0; k < 8; k++) c = c & 1 ? 0xedb88320 ^ (c >>> 1) : c >>> 1;
        t[n] = c >>> 0;
    }
    return t;
})();

function crc32(buf: Uint8Array): number {
    let c = 0xffffffff;
    for (const b of buf) c = CRC_TABLE[(c ^ b) & 0xff] ^ (c >>> 8);
    return (c ^ 0xffffffff) >>> 0;
}

const hexOf = (b: Uint8Array) => [...b].map(x => x.toString(16).padStart(2, '0')).join('');
const hexNum = (n: number) => `0x${n.toString(16).padStart(2, '0')}`;

interface KspField { name: string; from: number; to: number; val: string; raw: string }
interface KspLink { fields: KspField[]; total: number; crcOk: boolean; tls: boolean; payload: string }

// Разбор ссылки по полям: порт decodeSenLink (awg-ui/sen.ts). Ошибки — текстом из него.
function parseLink(link: string): KspLink {
    const t = link.trim();
    if (!t.toLowerCase().startsWith(SEN_PREFIX)) throw new Error('Ссылка должна начинаться с sen://');
    const payload = t.slice(SEN_PREFIX.length).replace(/\s+/g, '');
    if (!/^[A-Za-z0-9_-]+$/.test(payload)) throw new Error('Ссылка повреждена: недопустимые символы');
    let b64 = payload.replace(/-/g, '+').replace(/_/g, '/');
    while (b64.length % 4) b64 += '=';
    let raw: Uint8Array;
    try { raw = Uint8Array.from(atob(b64), c => c.charCodeAt(0)); }
    catch { throw new Error('Ссылка повреждена: не прочиталась как base64url'); }
    const total = raw.length;
    if (total < 3 + 4) throw new Error('Ссылка слишком короткая');

    const body = raw.subarray(0, total - 4);
    const stored = (raw[total - 4] << 24 | raw[total - 3] << 16 | raw[total - 2] << 8 | raw[total - 1]) >>> 0;
    const crcOk = stored === crc32(body);

    const fields: KspField[] = [];
    let off = 0;
    const need = (n: number) => { if (off + n > body.length) throw new Error('Ссылка обрезана'); };
    const take = (n: number) => { need(n); const b = body.subarray(off, off + n), from = off; off += n; return { b, from, to: off - 1 }; };
    const put = (name: string, f: ReturnType<typeof take>, val: string) =>
        fields.push({ name, from: f.from, to: f.to, raw: hexOf(f.b), val });

    const version = take(1);
    if (version.b[0] !== 0x01) throw new Error(`Неизвестная версия ссылки: ${version.b[0]}`);
    put('version', version, '0x01');

    const flags = take(1);
    if (flags.b[0] & ~FLAG_TLS) throw new Error(`Неизвестные флаги ссылки: ${hexNum(flags.b[0])}`);
    const tls = (flags.b[0] & FLAG_TLS) !== 0;
    put('flags', flags, tls ? 'bit0 = TLS' : 'без флагов');

    const cnt = take(1);
    const count = cnt.b[0];
    if (count < 1 || count > 3) throw new Error(`Неверное число адресов: ${count}`);
    put('N', cnt, `${count} ${count === 1 ? 'адрес' : count < 5 ? 'адреса' : 'адресов'}`);

    for (let i = 0; i < count; i++) {
        const start = off;
        const type = take(1).b[0];
        let kind: string, host: string;
        if (type === 0x04) {
            kind = 'IPv4';
            host = [...take(4).b].join('.');
        } else if (type === 0x06) {
            kind = 'IPv6';
            host = [...take(16).b].reduce<string[]>((g, x, j) =>
                j % 2 ? (g[g.length - 1] += x.toString(16).padStart(2, '0'), g)
                      : (g.push(x.toString(16).padStart(2, '0')), g), []).join(':');
        } else if (type === 0x44) {
            kind = 'домен';
            const len = take(1).b[0];
            if (len < 1) throw new Error('Пустой домен');
            host = new TextDecoder().decode(take(len).b);
            if (!/^[A-Za-z0-9.-]+$/.test(host)) throw new Error(`Неверный домен: ${host}`);
        } else throw new Error(`Неизвестный тип адреса: ${hexNum(type)}`);
        const pb = take(2).b;
        const port = pb[0] << 8 | pb[1];
        if (port === 0) throw new Error('Порт 0');
        fields.push({ name: `адрес ${i + 1} · ${kind}`, from: start, to: off - 1,
            raw: hexOf(body.subarray(start, off)), val: `${host}:${port}` });
    }

    put('secret', take(16), 'секрет мастер-ключа (поле sub при регистрации)');
    put('sign pub', take(32), 'Ed25519, чем подписаны ответы сервера');
    if (tls) put('tls pin', take(32), 'SHA-256 от SPKI DER сертификата');

    const nameLen = take(1);
    const len = nameLen.b[0];
    if (len > 64) throw new Error('Имя длиннее 64 байт');
    const name = new TextDecoder().decode(take(len).b);
    fields.push({ name: 'name', from: nameLen.from, to: off - 1,
        raw: hexOf(body.subarray(nameLen.from, off)), val: len ? `«${name}»` : 'пусто' });

    const crcRaw = raw.subarray(total - 4);
    fields.push({ name: 'crc32', from: total - 4, to: total - 1, raw: hexOf(crcRaw),
        val: `0x${stored.toString(16).padStart(8, '0')} · ${crcOk ? 'сошлась ✓' : 'не сошлась ✗'}` });

    if (off !== body.length) throw new Error('Лишние данные в конце ссылки');
    return { fields, total, crcOk, tls, payload };
}

// Сегменты ссылки для подсветки: 3 байта = 4 символа base64. Точная граница полей внутри
// символьной группы в base64 невыразима, поэтому «место в ссылке» точен до группы из трёх
// байтов — на стыках полей допускается 1–2 символа соседнего поля.
function linkChunks(l: KspLink): { o: number; from: number; to: number }[] {
    const owner: number[] = [];
    for (const [i, f] of l.fields.entries()) for (let b = f.from; b <= f.to; b++) owner[b] = i;
    const chunks: { o: number; from: number; to: number }[] = [];
    let cur = -1, start = 0;
    for (let g = 0; g < Math.ceil(l.total / 3); g++) {
        const o = owner[g * 3];
        if (o !== cur) {
            if (cur >= 0) chunks.push({ o: cur, from: start, to: g * 4 - 1 });
            cur = o; start = g * 4;
        }
    }
    chunks.push({ o: cur, from: start, to: l.payload.length - 1 });
    return chunks;
}

// Путь с мягким переносом после каждого «/»: на телефоне длинный адрес ломается по слэшу,
// а не посреди слова. Текст при этом не меняется — <wbr> не символ, а точка переноса.
function PathText({ path }: { path: string }) {
    const parts = path.split('/');
    return (
        <>
            {parts[0]}
            {parts.slice(1).map((part, i) => (
                <span key={i}>/<wbr />{part}</span>
            ))}
        </>
    );
}

export default function SenSpec({ onClose }: { onClose: () => void }) {
    const [link, setLink] = useState('');
    const [hot, setHot] = useState<number | null>(null);   // поле под курсором: строка ↔ сегмент ссылки

    // Ошибка — производная состояния: разбор повторяется на каждый ввод, хранить его нигде не надо
    let parsed: KspLink | null = null;
    let error = '';
    if (link.trim()) {
        try { parsed = parseLink(link); }
        catch (e) { error = e instanceof Error ? e.message : String(e); }
    }

    return (
        <Dialog onClose={onClose} labelledBy="ksp-eyebrow ksp-title" className="ksp-dialog">
            <header className="ksp-head">
                <div className="ksp-head-text">
                    <p className="ksp-eyebrow" id="ksp-eyebrow">Спецификация</p>
                    <h2 className="ksp-title" id="ksp-title">sen://</h2>
                    <p className="ksp-lead">
                        sen:// — ссылка-подписка для SenAWG: <code className="ksp-code">sen://</code> + base64url от байтов,
                        все числа big-endian.
                    </p>
                    <p className="ksp-source">
                        Полная версия — <code className="ksp-code">docs/sen-link.md</code>, кодек и подписи — <code className="ksp-code">awg-ui/sen.ts</code>.
                    </p>
                </div>
                <button type="button" className="btn-icon ksp-close" onClick={onClose} aria-label="Закрыть" title="Закрыть (Esc)">
                    <IcoClose />
                </button>
            </header>

            <div className="ksp-body">
                {/* Правая зона: живой разбор ключа. В разметке идёт первой — на телефоне она
                    открывается сразу под шапкой, а на десктопе уезжает вправо. */}
                <aside className="ksp-anatomy" aria-labelledby="ksp-anatomy-title">
                    <h3 className="ksp-sec-title" id="ksp-anatomy-title">Анатомия ключа</h3>
                    <p className="ksp-note">
                        Вставь реальную ссылку или пример — она разложится по полям и байтам.
                    </p>
                    <textarea className="ksp-input" value={link} spellCheck={false} rows={3}
                        aria-label="Ссылка sen://"
                        placeholder="sen://…" onChange={e => setLink(e.target.value)} />
                    <div className="ksp-actions">
                        <button type="button" className="btn btn--text" disabled={!link} onClick={() => setLink('')}>Очистить</button>
                        <button type="button" className="btn btn--tonal" onClick={() => setLink(SAMPLE)}><IcoKey /> Вставить пример</button>
                    </div>

                    {error && <p className="ksp-error" role="alert">{error}</p>}

                    {parsed && (
                        <div className="ksp-result">
                            <div className="ksp-tags">
                                <Chip tone="neutral">{parsed.total} байт</Chip>
                                <Chip tone={parsed.crcOk ? 'success' : 'error'} dot>
                                    CRC {parsed.crcOk ? 'сошлась ✓' : 'не сошлась ✗'}
                                </Chip>
                                {parsed.tls && <Chip tone="accent">TLS</Chip>}
                            </div>

                            {/* сама ссылка с подсветкой: сегмент по 3 байта ↔ строка таблицы (цветным знаком слева) */}
                            <div className="ksp-link">
                                <span className="ksp-link-prefix">sen://</span>
                                {linkChunks(parsed).map((c, i) => (
                                    <span key={i} className={`ksp-seg ksp-c${c.o % 11}${hot === c.o ? ' ksp-seg--on' : hot !== null ? ' ksp-off' : ''}`}
                                        onMouseEnter={() => setHot(c.o)} onMouseLeave={() => setHot(null)}>
                                        {parsed!.payload.slice(c.from, c.to + 1)}
                                    </span>
                                ))}
                            </div>

                            <table className="ksp-table ksp-table--anatomy">
                                <thead><tr><th>Поле</th><th>Байты</th><th>Значение</th></tr></thead>
                                <tbody>
                                    {parsed.fields.map((f, i) => (
                                        <tr key={f.name + f.from}
                                            className={`ksp-row${hot === i ? ' ksp-row--on' : hot !== null ? ' ksp-off' : ''}`}
                                            onMouseEnter={() => setHot(i)} onMouseLeave={() => setHot(null)}>
                                            <td className="ksp-field">
                                                <span className="ksp-field-name">
                                                    <i className="ksp-key" style={{ background: `var(--ksp-${i % 11})` }} aria-hidden="true" />
                                                    {f.name}
                                                </span>
                                                <span className="ksp-hex">{f.raw}</span>
                                            </td>
                                            <td className="ksp-bytes">{f.from}–{f.to}</td>
                                            <td className="ksp-val">{f.val}</td>
                                        </tr>
                                    ))}
                                </tbody>
                            </table>
                        </div>
                    )}
                </aside>

                {/* Основной документ: разделы на «бумаге», внутри — таблицы и код на вложенных поверхностях */}
                <div className="ksp-doc">
                    <section className="ksp-sec">
                        <h3 className="ksp-sec-title">Раскладка ссылки</h3>
                        <table className="ksp-table ksp-table--layout">
                            <thead><tr><th>Поле</th><th>Байт</th><th>Значение</th></tr></thead>
                            <tbody>
                                <tr><td>version</td><td>1</td><td><code className="ksp-code">0x01</code>, другая версия отвергается</td></tr>
                                <tr><td>flags</td><td>1</td><td>bit0 = TLS; остальные биты — нули, иначе ссылка отвергается</td></tr>
                                <tr><td>N</td><td>1</td><td>число адресов, 1–3</td></tr>
                                <tr><td>адрес × N</td><td>7–27</td><td><code className="ksp-code">0x04</code> + 4 байт (IPv4) · <code className="ksp-code">0x06</code> + 16 байт (IPv6) · <code className="ksp-code">0x44</code> + len(1) + ASCII (домен), затем порт (2)</td></tr>
                                <tr><td>secret</td><td>16</td><td>секрет мастер-ключа: нужен только при регистрации (поле <code className="ksp-code">sub</code>)</td></tr>
                                <tr><td>sign pub</td><td>32</td><td>ключ Ed25519, которым подписаны все ответы сервера</td></tr>
                                <tr><td>tls pin</td><td>32</td><td><b>только при bit0</b>: SHA-256 от SPKI DER сертификата сервера</td></tr>
                                <tr><td>name</td><td>1 + len</td><td>UTF-8, ≤ 64 байт, может быть пустым</td></tr>
                                <tr><td>crc32</td><td>4</td><td>CRC-32 (IEEE) от всех предыдущих байт; неверная CRC — ошибка</td></tr>
                            </tbody>
                        </table>
                    </section>

                    <section className="ksp-sec">
                        <h3 className="ksp-sec-title">Модель доверия</h3>
                        <ul className="ksp-list">
                            <li>Ответы подписаны всегда: JSON <code className="ksp-code">{'{"body", "sig"}'}</code>, <code className="ksp-code">sig</code> — Ed25519 над строкой <code className="ksp-code">body</code>. Разбирать <code className="ksp-code">body</code> можно только после проверки подписи.</li>
                            <li>Запросы устройства подписаны его собственным ключом <code className="ksp-code">auth</code> (Ed25519, отдельный от ключа WireGuard); bearer-токенов нет.</li>
                            <li>TLS необязателен: при bit0 клиент сверяет SHA-256 SPKI сертификата с <code className="ksp-code">tls pin</code>, CA и hostname не проверяются. Без TLS подписи защищают целостность, но содержимое (secret, конфиг) видно на линии.</li>
                            <li>Эхо запроса в ответе (<code className="ksp-code">ts</code>, <code className="ksp-code">device</code>) защищает от подмены чужим подписанным ответом.</li>
                        </ul>
                    </section>

                    <section className="ksp-sec">
                        <h3 className="ksp-sec-title">Подпись запроса</h3>
                        <pre className="ksp-pre">{`METHOD \\n /path \\n ts \\n hex(sha256(тело))`}</pre>
                        <p className="ksp-prose">
                            В заголовках <code className="ksp-code ksp-code--nw">X-Sen-Device</code>, <code className="ksp-code ksp-code--nw">X-Sen-Ts</code> и <code className="ksp-code ksp-code--nw">X-Sen-Sig</code>;
                            окно <code className="ksp-code">ts</code> — ±300 с, уже виденная подпись отклоняется, поэтому <code className="ksp-code">ts</code> слать
                            строго возрастающим: <code className="ksp-code">ts = max(now, last_ts + 1)</code>.
                        </p>
                    </section>

                    <section className="ksp-sec">
                        <h3 className="ksp-sec-title">Эндпоинты /sub/v1</h3>
                        <table className="ksp-table ksp-table--api">
                            <thead><tr><th>Метод</th><th>Путь</th><th>Описание</th></tr></thead>
                            <tbody>
                                <tr><td>POST</td><td>/register</td><td>WireGuard <code className="ksp-code">pub_key</code> и <code className="ksp-code">auth_pub</code>; 403 — лимит устройств</td></tr>
                                <tr><td>POST</td><td>/peek</td><td>сколько мест занято, до регистрации; без подписи</td></tr>
                                <tr><td>GET</td><td>/config</td><td>актуальный конфиг; обновляет last_seen</td></tr>
                                <tr><td>POST</td><td>/rekey</td><td>новый ключ WireGuard; IP и PSK сохраняются</td></tr>
                                <tr><td>GET</td><td>/devices</td><td>устройства того же мастер-ключа; <code className="ksp-code">current</code> — это</td></tr>
                                <tr><td>DELETE</td><td>/device</td><td>устройство отвязывает себя; <code className="ksp-code">410 revoked</code> окончательно</td></tr>
                            </tbody>
                        </table>
                    </section>

                    <section className="ksp-sec">
                        <h3 className="ksp-sec-title">config</h3>
                        <pre className="ksp-pre">{`{
  "rev": "…",
  "rekey": false,
  "endpoints": ["1.2.3.4:40123"],
  "servers": [
    {
      "id": 0,
      "name": "VPN",
      "endpoint": "1.2.3.4:47619",
      "server_pub": "…",
      "psk": "…",
      "address": "10.9.0.5/32",
      "gen": "3.1",
      "awg": { "Jc": "4", … }
    }
  ]
}`}</pre>
                        <p className="ksp-prose">
                            Приватного ключа WireGuard в конфиге нет и быть не может: он живёт только на устройстве.
                            <code className="ksp-code"> rev</code> меняется при любом изменении конфига.
                        </p>
                    </section>

                    <section className="ksp-sec">
                        <h3 className="ksp-sec-title">Как устройство получает AWG-conf</h3>
                        <ol className="ksp-list">
                            <li><b>Регистрация.</b> <code className="ksp-code">POST /sub/v1/register</code> с <code className="ksp-code">sub</code> (секрет из ссылки), публичными ключами WireGuard и auth — устройство получает свой <code className="ksp-code">device</code> и сразу <code className="ksp-code">config</code>. Сервер ставит ключ пиром на серверах из набора ключа, каждому — свой IP и PSK; все они приходят в <code className="ksp-code">servers[]</code>.</li>
                            <li><b>Обновление.</b> Клиент регулярно дергает <code className="ksp-code">GET /sub/v1/config</code> и <b>сразу при провале handshake</b>. Запрос идёт мимо туннеля: при смене параметров или PSK туннель лежит, пока не придёт свежий конфиг.</li>
                            <li><b>Сверка rev.</b> Не изменился — туннель не трогаем. Изменился — применяем: <code className="ksp-code">endpoints</code>, новые/ушедшие серверы <code className="ksp-code">servers[]</code>, параметры обфускации <code className="ksp-code">awg</code>, DNS, MTU, keepalive.</li>
                            <li><b>Переключение серверов.</b> Один и тот же ключ устройства работает на всех серверах ключа; выбор сервера — за клиентом (ручной или авто-переключение при провале handshake).</li>
                            <li><b>Rekey.</b> Если пришло <code className="ksp-code">rekey: true</code>, устройство генерирует новую пару WireGuard и шлёт <code className="ksp-code">POST /sub/v1/rekey</code>; IP и PSK на серверах сохраняются. Ни один сервер ключа не принял ключ — 502, конфиг остаётся прежним.</li>
                            <li><b>Сбои подписки ≠ отозванный доступ.</b> Подпись не сошлась, эхо не совпало — ни в коем случае не действовать по ответу (это может быть подмена); таймаут/5xx — повторять с нарастающей паузой, туннель не трогать; <code className="ksp-code">410 revoked</code> с совпавшим эхом — окончательно: конфиг и ключи устройства удаляются.</li>
                            <li><b>Пустых конфигов не бывает.</b> Если не готов ни один сервер, сервер отвечает <code className="ksp-code">502</code>, и клиент остаётся со старым конфигом, продолжая опрашивать.</li>
                        </ol>
                    </section>
                </div>

                {/* Публичный API — отдельная поверхность для сторонних программ. Свёрнут:
                    контракт длинный, в диалоге он нужен не всегда. */}
                <section className="ksp-api">
                    <details className="ksp-details">
                        <summary className="ksp-summary">
                            <span className="ksp-summary-text">
                                <span className="ksp-sec-title">Публичный API <span className="ksp-mono">/api/v1</span></span>
                                <span className="ksp-note">Ключ доступа, выбор сервера и методы для сторонних программ.</span>
                            </span>
                            <span className="ksp-chev" aria-hidden="true"><IcoChevronDown /></span>
                        </summary>
                        <div className="ksp-details-body">
                            <p className="ksp-prose">
                                Ключ создаётся в «Настройках», на вкладке «API-ключи», и уходит в заголовке <code className="ksp-code ksp-code--nw">X-Api-Key: awgk_…</code>.
                                Открытое значение показывается один раз — на сервере лежат только SHA-256 и префикс.
                                Наружу отдаются только публичные поля: <code className="ksp-code">psk_key</code> и <code className="ksp-code">pub_key</code> не покидают сервер.
                            </p>
                            <p className="ksp-prose">
                                Сервер выбирается заголовком <code className="ksp-code ksp-code--nw">X-Server-Id: &lt;id&gt;</code>: <code className="ksp-code">0</code> — сервер
                                самой панели, остальные — подключённые ноды; сервер вне набора ключа — <code className="ksp-code">404</code>.
                            </p>

                            <table className="ksp-table ksp-table--endpoints">
                                <thead><tr><th>Запрос</th><th>Что делает</th></tr></thead>
                                <tbody>
                                    <tr><td><span className="ksp-verb">POST</span> <PathText path="/api/v1/users" /></td><td>создать пира: <code className="ksp-code">{'{"name"}'}</code> → <code className="ksp-code">{'201 {name, ip, gen, vpn_key}'}</code>; <code className="ksp-code">400</code> — имя не прошло валидацию, <code className="ksp-code">409</code> — уже есть</td></tr>
                                    <tr><td><span className="ksp-verb">GET</span> <PathText path="/api/v1/users" /></td><td>список со счётчиками: <code className="ksp-code">online</code>, <code className="ksp-code">lastHandshake</code>, <code className="ksp-code">rx</code>, <code className="ksp-code">tx</code></td></tr>
                                    <tr><td><span className="ksp-verb">GET</span> <span className="ksp-verb">DELETE</span> <PathText path="/api/v1/users/:name" /></td><td>ключ пира <code className="ksp-code">{'{name, ip, gen, vpn_key}'}</code>; <code className="ksp-code">404</code> — не найден. Удаление освобождает адрес</td></tr>
                                    <tr><td><span className="ksp-verb">POST</span> <PathText path="/api/v1/masterkeys" /></td><td>создать ключ: <code className="ksp-code">{'{label, device_limit?, servers?}'}</code> → <code className="ksp-code">201</code> + <code className="ksp-code">link</code>; <code className="ksp-code">403</code> — сервер вне набора, <code className="ksp-code">503</code> — подписка не настроена</td></tr>
                                    <tr><td><span className="ksp-verb">GET</span> <PathText path="/api/v1/masterkeys" /></td><td>список мастер-ключей; <code className="ksp-code">uuid</code> — постоянный идентификатор, годится вместо <code className="ksp-code">:id</code></td></tr>
                                    <tr><td><span className="ksp-verb">GET</span> <span className="ksp-verb">PATCH</span> <span className="ksp-verb">DELETE</span> <PathText path="/api/v1/masterkeys/:id" /></td><td>ключ, ссылка и устройства одним запросом; правка <code className="ksp-code">{'{label?, device_limit?, servers?}'}</code>; удаление</td></tr>
                                    <tr><td><span className="ksp-verb">POST</span> <PathText path="/api/v1/masterkeys/:id/rotate" /></td><td>новая ссылка; подключённые устройства продолжают работать</td></tr>
                                    <tr><td><span className="ksp-verb">POST</span> <PathText path="/api/v1/masterkeys/:id/rekey" /></td><td>все устройства сменят ключ WireGuard при следующем опросе</td></tr>
                                    <tr><td><span className="ksp-verb">GET</span> <PathText path="/api/v1/masterkeys/:id/devices" /></td><td>устройства ключа: платформа, версия, трафик, состояние серверов</td></tr>
                                    <tr><td><span className="ksp-verb">DELETE</span> <PathText path="/api/v1/masterkeys/:id/devices/:device" /></td><td>отвязать устройство, место освобождается</td></tr>
                                    <tr><td><span className="ksp-verb">POST</span> <PathText path="/api/v1/masterkeys/:id/devices/:device/rekey" /></td><td>устройство сменит ключ при следующем опросе</td></tr>
                                    <tr><td><span className="ksp-verb">POST</span> <PathText path="/api/v1/masterkeys/:id/devices/:device/psk" /></td><td>новый PSK; <code className="ksp-code">pending</code> — серверы, ждущие ноду</td></tr>
                                    <tr><td><span className="ksp-verb">GET</span> <PathText path="/api/v1/monitor" /></td><td>снимок трафика и нагрузки: <code className="ksp-code">range=1h|6h|24h|7d|30d</code>, <code className="ksp-code ksp-code--nw">server=all|&lt;id&gt;</code></td></tr>
                                    <tr><td><span className="ksp-verb">GET</span> <PathText path="/api/v1/health" /></td><td>состояние серверов ключа; отвечает всегда <code className="ksp-code">200</code></td></tr>
                                </tbody>
                            </table>

                            <dl className="ksp-codes">
                                <div className="ksp-code-row"><dt>401</dt><dd>ключа нет или он неверный</dd></div>
                                <div className="ksp-code-row"><dt>403</dt><dd>сервер вне набора ключа (мастер-ключ или тело запроса)</dd></div>
                                <div className="ksp-code-row"><dt>404</dt><dd>не найдено; сервер вне набора в <code className="ksp-code ksp-code--nw">X-Server-Id</code></dd></div>
                                <div className="ksp-code-row"><dt>409</dt><dd>конфликт: имя уже занято</dd></div>
                                <div className="ksp-code-row"><dt>429</dt><dd>больше 60 запросов в минуту с одного ключа (монитор и здоровье)</dd></div>
                                <div className="ksp-code-row"><dt>502</dt><dd>awg-ctrl недоступен</dd></div>
                                <div className="ksp-code-row"><dt>503</dt><dd>подписка не настроена</dd></div>
                            </dl>

                            <p className="ksp-note">
                                Роуты панели <code className="ksp-code">/ui/*</code> и <code className="ksp-code">/login</code> — отдельная поверхность по JWT,
                                не публичный контракт. Полная версия — README, раздел «API».
                            </p>
                        </div>
                    </details>
                </section>
            </div>
        </Dialog>
    );
}
