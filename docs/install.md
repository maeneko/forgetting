# Установка и обслуживание

Требования, установка, автоустановка, параметры установщика, обновление и удаление, ремонт после обновления ядра.

## Требования
- **ОС**: Ubuntu 24.04+ (тесты проходили на Ubuntu 24.04.4 LTS) или Debian 11–13 (поддержка
  экспериментальная: PPA amnezia подключается вручную, серия подбирается по релизу Debian и
  переопределяется через `AMNEZIA_PPA_SUITE`).
- **Права**: root.
- **Виртуализация**: KVM или железо (не OpenVZ/LXC/Docker/WSL — нужен загружаемый
  kernel-модуль AmneziaWG).
- **Заголовки ядра** под текущее ядро (для сборки DKMS-модуля).
- **Архитектура**: x86_64 или aarch64.

Совместимость установщик проверяет сам перед любыми изменениями.

## Установка

На сервере, от root:

```bash
bash <(curl -Ls https://raw.githubusercontent.com/maeneko/forgetting/main/install.sh)
```

Не от root — через `sudo bash -c`: `sudo bash <(curl …)` падает с
`/dev/fd/63: No such file or directory`, потому что `sudo` закрывает дескриптор с текстом скрипта.

```bash
sudo bash -c "$(curl -Ls https://raw.githubusercontent.com/maeneko/forgetting/main/install.sh)"
```

Установщик спросит роль сервера:

| Роль | Что ставится |
|---|---|
| **Панель + VPN** (`standalone`) | Всё на одной машине; к ней можно подключать ноды |
| **Только панель** (`core`) | Панель без VPN; серверы подключаются к ней нодами |
| **Нода** (`node`) | VPN без панели; подключается к панели по строке `awgjoin://…` («Добавить сервер» в панели) |
| **Релей** (`relay`) | Пересылка VPN-трафика к серверам (клиенты ходят через него); строка `awgrelay://…` от панели — деталь в node-protocol.md |

В конце установщик печатает адрес панели **вместе с секретным путём** —
`http://IP:PORT/<путь>/` — логин и пароль. Без пути панель отвечает `404`, поэтому адрес
сохраните целиком; позже его покажут `awg-ctrl status` и `awg-ctrl credentials`.

Порты на самом сервере установщик открывает сам (UFW, firewalld или iptables — что
активно). **Фаервол хостера** (панель провайдера, security group) отсюда не виден: открой там
порты из итога установки, иначе клиенты не подключатся, а на сервере всё будет выглядеть
исправным.

Сервер ставится только на AmneziaWG 3.1. Если модуль в ядре не 3.x или ядро старше 5.5,
установка остановится с диагностикой: тихого перехода на 2.0 больше нет. Сервер, оставшийся
на 2.0, продолжает обслуживать выданные ключи, но панель им не управляет — обновите его
через `install.sh` (пункт «Обновить»), затем перевыпустите ключи в панели и раздайте новые.
После смены поколения старые `vpn://`-ключи работать перестают: установщик об этом
предупреждает, но сам их не перевыпускает.

### Автоустановка без вопросов

Флаг `--auto` (`-y`) отключает вопросы: необязательные параметры берутся по умолчанию,
обязательные задаются явно. На чистой машине нужна роль (`--role`), для `node` и `relay` —
ещё строка подключения (`--join`), которую заранее выдаёт панель («Добавить сервер» /
«Добавить релей» или API; у строки ограниченный срок действия). Без роли на чистой машине
установщик остановится с ошибкой; при переустановке роль берётся из прежней установки.

```bash
# новая нода без вопросов
bash <(curl -Ls https://raw.githubusercontent.com/maeneko/forgetting/main/install.sh) \
  --role node --join 'awgjoin://…' --server-name de-2 --auto

# панель + VPN с фиксированными портами и без mtg
bash <(curl -Ls https://raw.githubusercontent.com/maeneko/forgetting/main/install.sh) \
  --role standalone --ui-port 8443 --awg-port 51820 --mtg 0 --auto

# обновить существующую установку: без меню и вопросов
bash <(curl -Ls https://raw.githubusercontent.com/maeneko/forgetting/main/install.sh) \
  --action update --auto
```

Если на сервере уже стоит актуальная версия, `--auto` без `--action` выбирает пункт меню по
умолчанию — обновление. Устаревшую версию (старше 0.5.0) в авторежиме обновить или
переустановить нельзя: установщик остановится с ошибкой, чтобы не стереть ключи молча; её
переустанавливают вручную из меню или удаляют (`--action uninstall --auto`). При переустановке
данные сохраняются по умолчанию, как при ответе Enter на вопрос «Сохранить?».

Через `sudo` без process substitution (см. выше) флаги передаются после `--`:
`curl -Ls …/install.sh | sudo bash -s -- --role node --join 'awgjoin://…' --auto`.
Полный список флагов и переменных — `bash install.sh --help`; флаги — псевдонимы
переменных окружения (`--flag value` или `--flag=value`):

| Флаг | Переменная |
|---|---|
| `--auto` (`-y`), `--role`, `--join`, `--action`, `--uninstall` | `AUTO`, `ROLE`, `JOIN`, `ACTION`, `UNINSTALL` |
| `--server-name`, `--awg-port`, `--awg-mtu` | `SERVER_NAME`, `AWG_PORT`, `AWG_MTU` |
| `--sen-network`, `--sen-port`, `--sen-subnet` | `SEN_NETWORK`, `SEN_PORT`, `SEN_SUBNET` |
| `--ui-port`, `--ui-user`, `--ui-pass`, `--ui-prefix` | `UI_PORT`, `UI_USER`, `UI_PASS`, `UI_PREFIX` |
| `--sub-port`, `--sub-tls`, `--node-port` | `SUB_PORT`, `SUB_TLS`, `NODE_PORT` |
| `--mtg`, `--mtg-version` | `MTG`, `MTG_VERSION` |

### Параметры установщика

Задаются переменными окружения перед запуском (например,
`ROLE=node JOIN='awgjoin://…' bash <(curl -Ls …/install.sh)`) или флагами командной
строки (см. выше). Без `--auto` всё необязательно — недостающее установщик спросит.

| Переменная | Что делает |
|---|---|
| `ROLE` | `standalone`, `core`, `node` или `relay` — без вопроса |
| `JOIN` | строка `awgjoin://…` для ноды или `awgrelay://…` для релея |
| `AWG_GEN` | только `3.1` (по умолчанию); `auto` и `2.0` отклоняются — AmneziaWG 2.0 больше не поддерживается |
| `AWG_PIN` | `y` (по умолчанию) — закрепить версию пакетов AmneziaWG (`apt-mark hold`) |
| `AWG_PORT` | UDP-порт VPN вместо случайного |
| `AWG_MTU` | MTU туннеля вместо случайного (1280–1500) |
| `SEN_NETWORK` | `y` — открыть UDP-порт и маршрут для канала `sen0` (по умолчанию `y` на VPN-серверах); `n` — не готовить SEN |
| `SEN_PORT` | UDP-порт `sen0`, по умолчанию `51821`; не должен совпадать с `AWG_PORT` |
| `SEN_SUBNET` | октет подсети `sen0`: `10` → `10.10.0.0/16`; по умолчанию `10`, не должен совпадать с подсетью `awg1` |
| `UI_PORT`, `UI_USER`, `UI_PASS` | порт, логин и пароль панели — без вопросов |
| `UI_PREFIX` | свой секретный путь панели (8–64 символа `A–Z a–z 0–9 _ -`); `off` — без пути |
| `SERVER_NAME` | имя VPN-сервера — без вопроса |
| `SUB_PORT`, `SUB_TLS`, `NODE_PORT` | порт подписки, `SUB_TLS=on` (HTTPS) или `off` (HTTP), порт хаба нод — без вопросов |
| `ACTION` | `update`, `reinstall` или `uninstall` — действие без меню |
| `UNINSTALL` | `y` — удалить без меню и без подтверждения |
| `AUTO` | `1`/`y` — без вопросов (то же, что `--auto`): необязательные значения по умолчанию; на чистой машине без `ROLE` (для `node`/`relay` ещё без `JOIN`) — ошибка |
| `AMNEZIA_PPA_SUITE` | серия PPA для Debian (`focal`/`jammy`/`noble`) |
| `REPO_BASE`, `REPO_FALLBACK`, `ARCHIVE_URL`, `AWG_LOCAL_TARBALL` | откуда брать архив релиза (своё зеркало, локальный файл) |
| `MTG`, `MTG_VERSION` | `1`/`0` — ставить ли mtg (MTProto-прокси для Telegram из панели) без вопроса; версия mtg |
| `BRAND`, `CHANNEL` | имя продукта в баннерах и панели |

### Обновление и удаление

Повторный запуск установщика на сервере с установкой — или пункты **7–9** меню `awg-ctrl`, или
команды `awg-ctrl update | reinstall | uninstall` — предлагает:

1. **Обновить** — новая версия, настройки, пользователи и роль сохраняются. Установке без
   секретного пути панели он выдаётся, и установщик печатает новый адрес: закладки и адрес
   внешнего API нужно обновить. Оставить без пути — `UI_PREFIX=off` перед запуском или пустое
   `UI_PREFIX=` в `cli.env`. Ту же операцию можно запустить из панели: **Настройки → О панели →
   «Обновить панель»** (или кнопка на карточке локального сервера в standalone). Панель на пару
   минут станет недоступна и перезагрузит страницу, когда обновление закончится; для core без VPN
   и standalone установка должна быть под root на Linux вне контейнера.
2. **Переустановить** — с нуля; пользователей и ключ сервера можно сохранить. Тогда по умолчанию
   остаются и порты (VPN, панели, подписки, хаба), параметры обфускации, MTU, секретный путь,
   логин и пароль панели — они зашиты в выданные ключи, ссылки и закладки. Прежняя установка
   убирается только после ответа «да» на «Продолжить?».
3. **Удалить** — полностью (без меню: `UNINSTALL=y`, подтверждение «удалить» тогда не
   спрашивается).

Удаление снимает сервисы и юнит systemd, интерфейс `awg1`, nft-таблицы шейпинга и блокировки
торрентов, открытые установщиком порты, Prometheus из `awg-ctrl monitor install`,
`/opt/awg-control`, `/etc/amnezia` (пользователи, ключи, базы), команду `awg-ctrl`, sysctl-файл
и логи установки (в них пароль панели). Перед этим установщик предлагает сохранить копию данных
в `/root/forgetting-backup-<время>.tar.gz`. AmneziaWG (пакеты, модуль, PPA) — по отдельному
вопросу; общие зависимости (dkms, build-essential, iptables, заголовки ядра) остаются. Ноду
после удаления уберите и из списка серверов панели.

#### Ядро обновилось, VPN не поднялся

`unattended-upgrades` приносит новое ядро, DKMS собирает под него модуль — и на Ubuntu
с `7.0.0-38` и новее сборка падает: ядро забэкпортировало смену сигнатуры
`setup_udp_tunnel_sock()` (`struct socket *` → `struct sock *`), а amneziawg 1.0.0
подставляет старый тип. Итог — `ip link add awg1 type amneziawg` отвечает
`Unknown device type`, `awg-control` не стартует. Установщик 0.6.0 сам применяет
ABI-гейт в дерево DKMS и пересобирает модуль, но сервер, сломанный раньше, чинится руками:

```bash
# что сломано
uname -r; dkms status; modinfo amneziawg | head -3
grep UTS_UBUNTU_RELEASE_ABI /usr/src/linux-headers-$(uname -r)/include/generated/utsrelease.h

# применение того же патча + пересборка (бэкап compat.h рядом)
SRC=$(ls -d /usr/src/amneziawg-*/src/compat/compat.h | head -1)
cp -a "$SRC" "$SRC.bak"
python3 - "$SRC" <<'PY'
import sys
p = sys.argv[1]; s = open(p).read()
if 'UTS_UBUNTU_RELEASE_ABI' in s: sys.exit(0)
old = '#define setup_udp_tunnel_sock(net, sk, sock_cfg) setup_udp_tunnel_sock(net, sk->sk_socket, sock_cfg)\n'
guard = ('#if !(defined(UTS_UBUNTU_RELEASE_ABI) && LINUX_VERSION_CODE >= KERNEL_VERSION(7, 0, 0) && UTS_UBUNTU_RELEASE_ABI >= 38)\n' + old + '#endif\n')
open(p, 'w').write(s.replace(old, guard, 1))
PY
dkms install --force amneziawg/1.0.0 -k "$(uname -r)"
modprobe amneziawg && awg-quick up awg1 && systemctl restart awg-control
```

Если собрать не удаётся (нет headers, переустановили `amneziawg-dkms`) — грузитесь в ядро,
для которого модуль уже собран (`grub-reboot`/`GRUB_DEFAULT` → Advanced options), и уберите
новые ядра: `apt-get purge linux-image-<k> linux-headers-<k> linux-modules-<k>`, затем
`update-grub`. Пока панель не обновлена до 0.6.0, можно не пускать ядра: `apt-mark hold linux-image-generic
linux-headers-generic` (снимает и security-обновления ядра — после обновления панели
`apt-mark unhold`).

