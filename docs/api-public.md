# Публичный API `/api/v1`

Наружу смотрят две независимые поверхности. **Публичный API** `/api/v1` — стабильный контракт
для сторонних программ, авторизация по API-ключу. **Роуты панели** — всё, что умеет
веб-интерфейс, авторизация по JWT.

В примерах `HOST:PORT` — адрес панели **вместе с секретным путём**:
`http://203.0.113.9:39708/k3f9xQ2mTq8vLw0a`. Без пути снаружи любой запрос получает `404`.

> [!WARNING]
> Роуты панели отдают приватные поля пиров (`vpn_key`, `psk_key`) — это не публичный контракт,
> в отличие от `/api/v1`. По голому HTTP они идут открытым текстом: ставьте панель за TLS.

## Публичный API

Ключ создаётся в «Настройках», на вкладке «API-ключи», и уходит в заголовке `X-Api-Key`.
Открытое значение показывается один раз при создании — на сервере лежит только
SHA-256 и префикс для показа в списке. Наружу отдаются только публичные поля:
`psk_key` и `pub_key` не покидают сервер.

```bash
curl -s -X POST http://HOST:PORT/api/v1/users \
  -H "X-Api-Key: awgk_xxx" -H "Content-Type: application/json" \
  -d '{"name":"alice"}' | jq -r .vpn_key
```

| Метод | Что делает |
|---|---|
| `POST /api/v1/users` | Создаёт пира. Тело `{ "name": "alice" }`. `201` с `{ name, ip, gen, vpn_key }`; `400` — имя не прошло валидацию, `409` — уже есть |
| `GET /api/v1/users` | Список со счётчиками: `{ users: [{ name, ip, key_gen, online, lastHandshake, rx, tx }] }` |
| `GET /api/v1/users/:name` | `{ name, ip, gen, vpn_key }`; `404` — не найден |
| `DELETE /api/v1/users/:name` | `{ "success": true, "name": "alice" }` |

`gen` — поколение AmneziaWG, на параметрах которого собран ключ (`"2"` или `"3.1"`). Операции
только CRD: у пира нет изменяемых полей, «перевыпустить» ключ = удалить и создать заново.

У ключа — **набор серверов**, которые он видит (панель → «API-ключи» → шестерёнка; `0` — сервер
самой панели, остальные — подключённые ноды). Пользователи `vpn://` заводятся на сервере ключа
по умолчанию; другой сервер из набора выбирается заголовком `X-Server-Id: <id>`, сервер вне
набора → `404`.

## Мастер-ключи `sen://`

Мастер-ключ — ссылка `sen://…` для приложения SenAWG с лимитом устройств: каждое устройство
само регистрируется по ссылке и получает пира на всех серверах ключа, его приватный ключ сервер
не видит. API-ключ видит и меняет мастер-ключ, только если **все** его серверы входят в набор
API-ключа; остальные для него не существуют (`404`).

```bash
curl -s -X POST http://HOST:PORT/api/v1/masterkeys \
  -H "X-Api-Key: awgk_xxx" -H "Content-Type: application/json" \
  -d '{"label":"Семья","device_limit":3}' | jq -r .link
```

| Метод | Что делает |
|---|---|
| `POST /api/v1/masterkeys` | Создаёт ключ. Тело `{ label, device_limit?, servers? }` (лимит 1–100, по умолчанию 3; без `servers` — весь набор API-ключа). `201` с `{ id, uuid, label, device_limit, devices, servers, created_at, link, tls }`; `403` — сервер вне набора, `503` — подписка не настроена (ключ не создаётся) |
| `GET /api/v1/masterkeys` | Список: `{ keys: [{ id, uuid, label, device_limit, devices, servers, created_at, deleting? }] }`. `uuid` — постоянный идентификатор ключа: не меняется ни при перевыпуске ссылки, ни при правке метки. Везде, где в пути `:id`, можно передать и `uuid` |
| `GET /api/v1/masterkeys/:id` | Ключ, ссылка и устройства одним запросом: те же поля + `link`, `tls`, `device_list` (`devices` — счётчик) |
| `PATCH /api/v1/masterkeys/:id` | `{ label?, device_limit?, servers? }` — смена серверов сразу добавляет/снимает пиров устройств |
| `POST /api/v1/masterkeys/:id/rotate` | Новая ссылка `{ id, link, tls }`; старая не принимает новые устройства, подключённые работают дальше |
| `POST /api/v1/masterkeys/:id/rekey` | Все устройства сменят ключи WireGuard при следующем опросе (IP и PSK сохраняются) |
| `DELETE /api/v1/masterkeys/:id` | `{ success, id, pending }` — ключ и устройства отключаются сразу; `pending` — серверы (ноды не в сети), которые ещё не сняли пиров, до тех пор ключ в списке с `deleting` |
| `GET /api/v1/masterkeys/:id/devices` | `{ devices: [{ id, device_name, platform, version, online, lastHandshake, rx, tx, last_seen, servers_ok, servers_total, … }] }` — статистика по всем серверам ключа |
| `DELETE /api/v1/masterkeys/:id/devices/:device` | Отвязывает устройство, место освобождается |
| `POST /api/v1/masterkeys/:id/devices/:device/rekey` | Устройство сменит ключ при следующем опросе |
| `POST /api/v1/masterkeys/:id/devices/:device/psk` | Новый PSK: `{ id, pending }` — `pending` серверов ждут ноду |

## Монитор `GET /api/v1/monitor`

Снимок для внешнего монитора: трафик, нагрузка и платформы устройств одним запросом.

```bash
curl -s "http://HOST:PORT/api/v1/monitor?range=24h&server=all" -H "X-Api-Key: awgk_xxx"
```

| Параметр | Значение |
|---|---|
| `range` | `1h` (по умолчанию), `6h`, `24h`, `7d`, `30d` — окно графиков; `400` на любое другое |
| `server` | `3`, `1,2`, повтор параметра или `all` (по умолчанию — весь набор ключа). Пересекается с набором серверов ключа: чужой id → `400 server: нет доступа` |

Ответ — агрегаты, без имён устройств, меток, IP и приватных полей: `totals` (мастер-ключи,
устройства, места, пиры, серверы онлайн), `platforms` (устройства по ОС: `android`, `windows`,
`macos`, `linux`, `ios`, `other`, `unknown`), `traffic { window, cumulative }` в байтах,
`servers[]` (онлайн, пиры, скорости `down_bps`/`up_bps` в бит/с, CPU и память в процентах),
`series` (`down_bps`, `up_bps`, `online_peers`, `cpu_percent`, `mem_percent` — пары
`[unix_ts, value]`) и `scope` — фактически отданные серверы.

Без Prometheus ручка всё равно отвечает `200`: `prometheus.installed: false`, `traffic` и
`series` — `null`, остальное на месте. Часть запросов не удалась — `prometheus.degraded: true`
и `partial: true`, пострадавшие поля `null`. Снимок кешируется на 60 секунд по `range` и
набору серверов; больше 60 запросов в минуту с одного ключа — `429` и `Retry-After: 60`.

| Код | Когда |
|---|---|
| `401 {"error":"API key required"}` | заголовка нет или он не начинается с `awgk_` |
| `401 {"error":"Invalid API key"}` | ключ не найден — удалён или неверен |
| `502 {"error":"awg-ctrl недоступен"}` | awg-ui посредничает, а awg-ctrl не отвечает |
| `429 {"error":"Too many requests"}` | больше 60 запросов в минуту с одного API-ключа (только `/api/v1/monitor`) |

## Здоровье `GET /api/v1/health`

Срез состояния серверов для внешнего монитора: отвечает **всегда** `200`, даже если часть серверов
недоступна или Prometheus не установлен — панель не изобретает данные, а показывает что есть.

```bash
curl -s "http://HOST:PORT/api/v1/health" -H "X-Api-Key: awgk_xxx"
```

Набор серверов — тот же, что у ключа (`api_key_servers`); отдельного параметра нет: ключ,
выданный на все серверы, получает все.

Каждый сервер набора — отдельный элемент `servers[]`, отсортированный по `id`:
`{ id, name, online, up, peers, peers_online, rx_bytes, tx_bytes, cores, load, mem_total_bytes,
mem_available_bytes, cpu_percent, gen, compatible, source }`. `online` — awg-ctrl ответил
прямо сейчас, а не последнее известное состояние; `source` — `ctrl` или `none`; `gen` —
поколение AmneziaWG (`"2"`, `"3.1"` или `null`); `compatible` — `false`, если поколение
известно и ниже 3.1. Неизвестное значение — `null`, поле не исчезает. Недоступный сервер
остаётся в списке:

```json
{"id": 2, "name": "Сингапур", "online": false, "up": null, "peers": null,
 "peers_online": null, "rx_bytes": null, "tx_bytes": null, "cores": null,
 "load": null, "mem_total_bytes": null, "mem_available_bytes": null,
 "cpu_percent": null, "gen": "3.1", "compatible": true,
 "source": "none", "error": "ctrl недоступен"}
```

`cpu_percent` считается по дельтам счётчиков `/proc/stat` между двумя запросами: при первом
обращении и после сброса счётчиков — `null`. `summary` — сумма по серверам набора:
`servers_total`, `servers_online`, `servers_up`, `peers`, `peers_online`. В ответе нет ни
устройств, ни ключей, ни IP — только агрегаты. Лимит общий с `/monitor`: 60 запросов в минуту
с одного ключа, дальше `429` и `Retry-After: 60`.

## Управление API-ключами

Ключи лежат в собственной БД панели (`/etc/amnezia/amneziawg/ui.db`), поэтому переустановка их
не трогает. Сама awg-ctrl про внешние ключи ничего не знает: awg-ui ходит к ней своей
внутренней авторизацией. Управлять ключами можно и без панели, по JWT: `GET/POST /ui/apikeys`
(с полем `servers`), `PATCH /ui/apikeys/:id` `{ "servers": [0, 2] }` — сменить набор, не
перевыпуская ключ, и `DELETE /ui/apikeys/:id`.

Роуты панели (JWT, `/ui/*`, `/api/*`, `/awg/*`) описаны в [api-ui.md](api-ui.md).

