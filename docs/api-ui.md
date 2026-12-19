# API панели

## Авторизация панели

```bash
TOKEN=$(curl -s -X POST http://HOST:PORT/login \
  -H "Content-Type: application/json" \
  -d '{"user":"admin","pass":"***"}' | jq -r .token)
```

| Метод | Ответ и ошибки |
|---|---|
| `POST /login` | `{ "token": "<JWT>" }`, срок 24 часа. `401` — неверная пара; `429` — больше 5 неудачных попыток с одного IP за 15 минут |
| `POST /logout` | `{ "ok": true }`, токен отзывается немедленно |

Дальше в каждый запрос: `Authorization: Bearer $TOKEN`; сервер — заголовком `X-Server-Id`
(без него — сервер по умолчанию). Ниже — роуты, которые дёргает сама панель; в отличие от
`/api/v1` их форма может меняться.

## Серверы (ноды)

| Метод | Ответ и ошибки |
|---|---|
| `GET /ui/nodes` | `{ hub, local, version, nodes: [{ id, name, local, online, pending, last_seen, connected_at, last_error, version, health, outdated, gen_outdated, can_update }] }`. `can_update` — true у online-ноды, чей агент умеет обновляться по WSS; у локального сервера #0 — когда доступно обновление панели из интерфейса |
| `POST /ui/nodes/:id/update` | Запускает обновление удалённой ноды или релея по WSS (id из `GET /ui/nodes` или `GET /ui/relays`). `202 { "ok": true, "updating": true }` — команда принята агентом (дальше нода перезапускает сервисы и переподключается уже с новой версией). `404` — неизвестный id или локальный сервер; `409` — сервер/релей не в сети или агент не поддерживает обновление; `502`/`504` — не удалось отправить команду или агент не ответил |
| `POST /ui/panel/update` | Запускает обновление самой панели (standalone или core без VPN) в фоне: установщик `install.sh` с `ACTION=update AUTO=y` работает вне cgroup панели и перезапускает сервисы. `202 { "ok": true, "updating": true }`; `409` — обновление из интерфейса недоступно (не Linux/root/контейнер) или уже запущено; `500` — не удалось запустить |
| `GET /ui/hub` | Настройка приёма нод: `{ "enabled": true, "port": 8443, "ready": true }` (`port: null` — выключено; `ready` — хаб слушает и сертификат загружен) |
| `PUT /ui/hub` | Включает/выключает приём нод и меняет порт: тело `{ "enabled": true, "port": 8443 }` или `{ "enabled": false }` / `{ "off": true }`. Пишет `NODE_PORT` в `cli.env` и применяет сразу: поднимает/останавливает WSS-хаб, при первом включении создаёт сертификат. `200` с тем же объектом и `"ok": true`; `400` — порт не 1–65535 или совпадает с `PORT`/`SUB_PORT`; `500` — ошибка сохранения/запуска. При смене порта текущие ноды отключаются и подключатся уже на новой строке подключения |

## Релеи

| Метод | Ответ и ошибки |
|---|---|
| `GET /ui/relays` | `{ hub, relays: [{ id, name, online, pending, last_seen, version, public_host, observed_host, route_error, can_update, binds }] }`. `can_update` — true у online-релея, чей агент умеет обновляться по WSS; обновление запускается тем же `POST /ui/nodes/:id/update` (id релея) |

## Состояние

| Метод | Ответ |
|---|---|
| `GET /ui/brand` | `{ "brand": "Forgetting", "channel": "Beta", "version": "0.6.5", "can_update": true }` — имя и версия панели для вордмарка, `can_update` — можно ли обновить панель из интерфейса (`POST /ui/panel/update`); за авторизацией, чтобы сканер не опознал панель |
| `GET /ui/update-check` | `{ "current": "0.6.5", "latest": "0.6.6", "available": true, "url": "https://github.com/maeneko/forgetting/releases/tag/v0.6.6", "can_update": true }` — есть ли релиз новее установленной панели (последний релиз на GitHub, кэш 30 мин; свой источник — `UPDATE_CHECK_URL` в окружении панели). При недоступности сети/API — `200` с `available: false`, `latest: null` |
| `GET /health` | `{ "status", "server", "ip", "gen", "awg": { "status", "peers", "module", "tools" } }`. `200`, если интерфейс поднят, иначе `503` и `status: "degraded"` |
| `GET /awg/status` | `{ "up": true, "peers": 3, "publicKey": "…" }` |

`gen` — поколение AmneziaWG, на параметрах которого сейчас работает интерфейс: `"2"` или
`"3.1"`. Оно выводится из `awg1.conf`, а не хранится отдельно.

## Пользователи

| Метод | Что делает |
|---|---|
| `POST /api/users` | Создаёт пира. Тело `{ "name": "alice" }`, имя — `a–z A–Z 0–9 _ -`, до 32 символов. `201` с `{ name, ip, pub_key, psk_key, vpn_key, key_gen, vpn_key_prev }`; `400` — имя не прошло валидацию, `409` — уже есть |
| `GET /api/users` | Список: `{ users: [{ name, ip, pub_key, vpn_key, key_gen, online, lastHandshake }] }` |
| `GET /api/users/stats` | То же без ключей, но со счётчиками: `{ users: [{ name, ip, key_gen, online, lastHandshake, rx, tx }] }` |
| `POST /api/users/:name` | Возвращает пользователя целиком, включая `vpn_key`. Метод именно `POST`, чтобы ключ не оседал в логах и истории как параметр `GET`. `404` — не найден |
| `DELETE /api/users/:name` | `{ "success": true, "name": "alice" }` |
| `POST /api/users/reissue` | Пересобирает `vpn://` всем на текущих параметрах: `{ total, reissued, regenerated: [], backup }`. IP и ключевая пара сохраняются, клиентам нужно заново импортировать ключ; `backup` — путь к снимку базы, снятому перед проходом |

```bash
curl -s -X POST http://HOST:PORT/api/users \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"name":"alice"}' | jq -r .vpn_key
```

Имея `vpn_key`, конфиг `.conf` можно получить локально: убрать префикс `vpn://`,
base64url-декодировать, отбросить первые 4 байта (длина), распаковать `zlib inflate` → JSON;
текст конфига лежит в `last_config.config`.

## Журнал подключений

| Метод | Ответ |
|---|---|
| `GET /ui/connlog` | Журнал сервера из `X-Server-Id`: `{ events: [{ id, at, event, name, owner, ip, key?, device?, duration?, rx?, tx? }], peers: [{ name, owner, ip, online, last_seen, key?, device? }], since, keep_days }`. `event` — `connect` или `disconnect` (у него `duration`, `rx`, `tx` — со стороны сервера); `key`/`device` — мастер-ключ и устройство `sen://`. Параметры: `limit` (до 500), `before=<id>` — следующая страница, `q` — поиск по имени, владельцу, IP. `501` — сервер старой версии |

Без имён `sen://` тот же журнал отдаёт awg-ctrl: `GET /api/connlog`.

## Интерфейс AWG

| Метод | Что делает |
|---|---|
| `POST /awg/start` | Поднимает интерфейс, если он лежит; возвращает его статус |
| `POST /awg/restart` | `awg-quick down/up` + ресинк пиров, `{ "success": true }`. Соединения клиентов кратковременно рвутся |
| `POST /awg/upgrade` | Скрытый аварийный путь с 2.0 на 3.1: правит `awg1.conf`, перезапускает интерфейс и перевыпускает все ключи. В интерфейсе кнопки нет. `{ gen, backup, bumpedS: [], reissue: { total, reissued, … } }` |

`POST /awg/upgrade` отвечает `409`, если сервер уже на 3.1, модуль в ядре не 3.x или ядро
старше 5.5, и `500` с текстом причины, если ядро не приняло 3.1-конфиг — в этом случае прежний
конфиг возвращается из копии, а интерфейс поднимается обратно на 2.0.

## Мастер-ключи

Те же операции, что в `/api/v1/masterkeys`, но без ограничения набором серверов.

| Метод | Что делает |
|---|---|
| `GET /ui/masterkeys` | `{ enabled, tls, keys: [{ id, uuid, label, device_limit, devices, servers, created_at, deleting? }], defaults }`; `:id` в путях — id или `uuid`; `defaults` — серверы новых ключей или `null` |
| `POST /ui/masterkeys` | `{ label, device_limit?, servers? }` → `201`; без `servers` — `defaults`, а нет их — сервер по умолчанию |
| `POST /ui/masterkeys/servers` | «Серверы для всех»: `{ add?, remove?, defaults?, dry_run? }` — `add` появляются у всех живых ключей, `remove` снимаются у всех, прочие серверы ключей не трогаются; `defaults` (`null` — сбросить) — набор новых ключей. → `{ changed, total, hidden: [{ id, label, keys }] }`, `hidden` — ключи API, которые перестанут видеть столько мастер-ключей (сервер вне их области). `409`, если у ключа не останется серверов |
| `PATCH /ui/masterkeys/:id` | `{ label?, device_limit?, servers? }` |
| `GET /ui/masterkeys/:id/link` | `{ link, tls }` — ссылка `sen://…` |
| `GET /ui/masterkeys/:id/devices` | Устройства со статусом и трафиком |
| `POST /ui/masterkeys/:id/rotate`, `/rekey` | Новая ссылка / смена ключей у всех устройств |
| `DELETE /ui/masterkeys/:id` | `{ success, id, pending }` |
| `DELETE /ui/devices/:id` | Отвязать устройство |
| `POST /ui/devices/:id/rekey`, `/psk` | Смена ключа / PSK у устройства |

## Метрики

| Метод | Что делает |
|---|---|
| `GET /ui/metrics-token` | `{ exists, prefix?, created_at?, last_used?, per_peer }` — токен для своего Prometheus |
| `POST /ui/metrics-token` | Выпустить или перевыпустить: `201` с `token` (показывается один раз); старый перестаёт работать |
| `DELETE /ui/metrics-token` | Отозвать |
| `GET /metrics` | Экспозиция Prometheus по всем серверам; `Authorization: Bearer awgm_…` |

