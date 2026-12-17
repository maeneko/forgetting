package ctrl

import (
	"database/sql"
	"math"
	"strings"
	"time"

	"github.com/maeneko/forgetting/internal/jsjson"
)

func nowFn() time.Time { return time.Now() }

type ob = jsjson.Object
type kv = jsjson.KV

func ok(v any) (result, error)      { return result{200, v}, nil }
func created(v any) (result, error) { return result{201, v}, nil }

// bodyHost — необязательный FakeTLS-домен из тела POST. Пустое поле = «не задан»
// (берётся сохранённый/по умолчанию). Саму валидацию делает mtprotoUp/mtprotoRotate:
// она же нормализует регистр и отвечает 400 с префиксом «host:».
func bodyHost(c *rctx) (string, error) {
	v := c.obj().Get2("host")
	if v == nil {
		return "", nil
	}
	h, isStr := v.(string)
	if !isStr {
		return "", httpErr(400, "host: строка")
	}
	return h, nil
}

// bodyLimitInt — необязательное поле-лимит в PUT /api/users/:name/limits: ключа нет —
// present=false (не трогаем), null — present=true и значение nil (снять ограничение),
// целое ≥ 0 — значение. Строки, дроби и отрицательные — 400.
func bodyLimitInt(c *rctx, key string) (val *int64, present bool, err error) {
	v, ok := c.obj().Get(key)
	if !ok {
		return nil, false, nil
	}
	if v == nil {
		return nil, true, nil
	}
	f, isNum := v.(float64)
	if !isNum || math.IsNaN(f) || f != math.Trunc(f) || f < 0 || f > math.MaxInt64 {
		return nil, true, httpErr(400, key+": целое число ≥ 0 или null")
	}
	n := int64(f)
	return &n, true, nil
}

// limitView — поля лимитов для ответа списка. nil → null: «ограничения нет» и «остатка
// нет» — разные вещи, поэтому отсутствие лимита никогда не превращается в 0.
// Одна функция на /api/users и /api/users/stats, чтобы списки не расходились полями.
func limitView(expires, limit, blockedAt sql.NullInt64, blockReason sql.NullString, used, now int64) ob {
	var expiresAt, limitBytes, remaining, reason any
	if expires.Valid {
		expiresAt = expires.Int64
	}
	if limit.Valid {
		limitBytes = limit.Int64
		remaining = max(int64(0), limit.Int64-used)
	}
	if blockReason.Valid {
		reason = blockReason.String
	}
	return ob{{"expiresAt", expiresAt}, {"trafficLimitBytes", limitBytes},
		{"usedBytes", used}, {"remainingBytes", remaining}, {"blocked", blockedAt.Valid},
		{"blockReason", reason}, {"expired", expires.Valid && expires.Int64 <= now}}
}

// userResult — пользователь для ответа или 404.
func (s *Server) userResult(name string) (result, error) {
	u, err := s.userGet(name)
	if err != nil {
		return result{}, err
	}
	if u == nil {
		return result{}, httpErr(404, "Пользователь не найден")
	}
	return ok(u)
}

// slotRequested — вызывающий явно выбрал канал (?slot= или slot в теле). Без этого
// ответы /health и /awg/status|restart остаются прежними, без нового поля slot.
func slotRequested(c *rctx) bool {
	if _, ok := c.r.URL.Query()["slot"]; ok {
		return true
	}
	if v, ok := c.obj().Get("slot"); ok && v != nil {
		return true
	}
	return false
}

// ifStatusView — ответ /awg/status|start. Без явного slot — прежние поля, с ним —
// ещё и slot, чтобы панель не перепутала каналы.
func ifStatusView(slot string, st ifStatus, withSlot bool) ob {
	out := ob{{"up", st.Up}, {"peers", st.Peers}, {"publicKey", st.PublicKey}}
	if withSlot {
		out = append(ob{{"slot", slot}}, out...)
	}
	return out
}

func (s *Server) routes() []route {
	a := []func(*rctx) error{s.auth}
	an := []func(*rctx) error{s.auth, validateName}
	R := func(method, path string, lock bool, mw []func(*rctx) error, h func(*rctx) (result, error)) route {
		segs := strings.Split(strings.Trim(path, "/"), "/")
		return route{method: method, segs: segs, mw: mw, lock: lock, h: h}
	}

	return []route{
		R("GET", "/health", false, nil, func(c *rctx) (result, error) {
			// ?slot= — здоровье конкретного канала; без него awg1, как раньше. Остальные
			// поля прежние, slot добавляется, чтобы было видно, о каком канале ответ.
			slot, err := querySlot(c)
			if err != nil {
				return result{}, err
			}
			st := s.interfaceStatusFor(slot)
			cfg := s.cfg()
			status, word := 200, "ok"
			awgSt := "ok"
			if !st.Up {
				status, word, awgSt = 503, "degraded", "down"
			}
			out := ob{{"status", word}, {"server", cfg.ServerName}, {"ip", cfg.ServerIP},
				{"gen", s.paramsFor(slot).Gen()},
				{"awg", ob{{"status", awgSt}, {"peers", st.Peers}, {"module", cfg.AwgModule}, {"tools", cfg.AwgTools}}}}
			if slotRequested(c) {
				out = append(ob{{"slot", slot}}, out...)
			}
			return result{status, out}, nil
		}),

		R("GET", "/api/connlog", false, a, func(c *rctx) (result, error) {
			slot, err := querySlot(c)
			if err != nil {
				return result{}, err
			}
			v, err := s.connlog.list(slot, queryInt(c, "limit"), queryInt(c, "before"), c.r.URL.Query().Get("q"))
			if err != nil {
				return result{}, err
			}
			return ok(v)
		}),

		R("GET", "/api/slots", false, a, func(c *rctx) (result, error) {
			return ok(ob{{"slots", s.slotsView()}})
		}),

		// Адрес для ключей vpn:// (CLIENT_ENDPOINT): задать адрес релея или сбросить на
		// собственный. /api/profile и слоты продолжают отдавать реальный адрес сервера.
		R("PUT", "/api/client-endpoint", true, a, s.putClientEndpoint),

		// PUT создаёт sen-канал или меняет порт/подсеть существующего. awg1 создаётся
		// установщиком; его порт/подсеть через API не меняются.
		R("PUT", "/api/slots/:name", true, an, func(c *rctx) (result, error) {
			o := c.obj()
			kind := ""
			if v, ok := o.Get("kind"); ok && v != nil {
				k, isStr := v.(string)
				if !isStr {
					return result{}, httpErr(400, "kind: строка (sen)")
				}
				kind = k
			}
			port := 0
			portSet := false
			if v, ok := o.Get("listen_port"); ok && v != nil {
				n := jsToNumber(v)
				if math.IsNaN(n) || n != math.Trunc(n) || n < 0 || n > 65535 {
					return result{}, httpErr(400, "listen_port: целое число от 0 до 65535 (0 — следующий свободный)")
				}
				port = int(n)
				portSet = true
			}
			subnet := ""
			if v, ok := o.Get("subnet"); ok && v != nil {
				sub, isStr := v.(string)
				if !isStr {
					return result{}, httpErr(400, "subnet: строка, например 10.10")
				}
				subnet = sub
			}
			// Явный 0 — «выдай следующий свободный» (для SEN). Отсутствие поля и null —
			// по-прежнему «не трогать порт»; awg1 отсечёт updateSlot своим 409.
			if portSet && port == 0 {
				port = s.nextFreePort()
				if port == 0 {
					return result{}, httpErr(409, "Свободных портов не осталось")
				}
			}
			_, existedErr := s.slotFromDB(c.params["name"])
			existed := existedErr == nil
			sl, err := s.upsertSlot(c.params["name"], kind, port, subnet)
			if err != nil {
				return result{}, err
			}
			v, err := s.slotView(sl.Name)
			if err != nil {
				return result{}, err
			}
			if existed {
				return ok(v)
			}
			return created(v)
		}),

		R("POST", "/api/slots/:name/up", true, an, func(c *rctx) (result, error) {
			v, err := s.startSlot(c.params["name"])
			if err != nil {
				return result{}, err
			}
			return ok(v)
		}),

		// Структурная ротация SEN: новый приватный ключ канала, порт/подсеть/обфускация
		// и I1 не меняются. Только down-канал без пиров; awg1 не трогаем.
		R("POST", "/api/slots/:name/rotate-key", true, an, func(c *rctx) (result, error) {
			sl, err := s.rotateSlotKey(c.params["name"])
			if err != nil {
				return result{}, err
			}
			return ok(ob{{"ok", true}, {"slot", sl.Name}, {"pub_key", sl.PubKey}})
		}),

		R("POST", "/api/slots/:name/down", true, an, func(c *rctx) (result, error) {
			v, err := s.stopSlot(c.params["name"])
			if err != nil {
				return result{}, err
			}
			return ok(v)
		}),

		// Диагностика для панели: ядро/модуль/DKMS/ABI, каналы, адреса, handshake и
		// transfer, DNS, MTU, публичный IP, проверки TCP/UDP. Без приватных ключей.
		R("GET", "/api/diag", false, a, func(c *rctx) (result, error) {
			return ok(s.diag())
		}),

		R("POST", "/api/users", true, an, func(c *rctx) (result, error) {
			name, _ := c.obj().Get2("name").(string)
			if u, err := s.userGet(name); err != nil {
				return result{}, err
			} else if u != nil {
				return result{}, httpErr(409, "Пользователь уже существует")
			}
			u, err := s.addUser(name)
			if err != nil {
				return result{}, err
			}
			return created(u)
		}),

		// Лимиты — те же поля, что у /api/users/stats (общий limitView): вкладка берёт
		// список отсюда, а статистика дорисовывает только сетевую активность.
		R("GET", "/api/users", true, a, func(c *rctx) (result, error) {
			rows, err := s.db.Query("SELECT name, ip, pub_key, vpn_key, key_gen, expires_at, traffic_limit_bytes, " +
				"used_rx, used_tx, blocked_at, blocked_reason FROM users WHERE vpn_key != ''")
			if err != nil {
				return result{}, err
			}
			stats := s.getPeersData()
			now := time.Now().Unix()
			list := []any{}
			for rows.Next() {
				var n, ip, pub, vk, kg string
				var usedRx, usedTx int64
				var expires, limit, blockedAt sql.NullInt64
				var blockReason sql.NullString
				if err := rows.Scan(&n, &ip, &pub, &vk, &kg, &expires, &limit,
					&usedRx, &usedTx, &blockedAt, &blockReason); err != nil {
					rows.Close()
					return result{}, err
				}
				ps := stats[pub]
				row := ob{{"name", n}, {"ip", ip}, {"pub_key", pub}, {"vpn_key", vk}, {"key_gen", kg},
					{"online", ps.Online}, {"lastHandshake", ps.LastHandshake}}
				row = append(row, limitView(expires, limit, blockedAt, blockReason, usedRx+usedTx, now)...)
				list = append(list, row)
			}
			rows.Close()
			return ok(ob{{"users", list}})
		}),

		R("GET", "/api/users/stats", true, a, func(c *rctx) (result, error) {
			torrent := s.torrent.SeenSet()
			rows, err := s.db.Query("SELECT name, ip, pub_key, key_gen, expires_at, traffic_limit_bytes, " +
				"used_rx, used_tx, blocked_at, blocked_reason FROM users WHERE vpn_key != ''")
			if err != nil {
				return result{}, err
			}
			stats := s.getPeersData()
			now := time.Now().Unix()
			list := []any{}
			for rows.Next() {
				var n, ip, pub, kg string
				var usedRx, usedTx int64
				var expires, limit, blockedAt sql.NullInt64
				var blockReason sql.NullString
				if err := rows.Scan(&n, &ip, &pub, &kg, &expires, &limit,
					&usedRx, &usedTx, &blockedAt, &blockReason); err != nil {
					rows.Close()
					return result{}, err
				}
				ps := stats[pub]
				row := ob{{"name", n}, {"ip", ip}, {"key_gen", kg}, {"online", ps.Online},
					{"lastHandshake", ps.LastHandshake}, {"rx", ps.Rx}, {"tx", ps.Tx}, {"priority", s.shaping.PriorityOf(ip)},
					{"torrent", torrent[ip]}}
				row = append(row, limitView(expires, limit, blockedAt, blockReason, usedRx+usedTx, now)...)
				list = append(list, row)
			}
			rows.Close()
			return ok(ob{{"users", list}})
		}),

		// ⚠️ До «/api/users/:name», иначе тот примет «reissue» за имя пользователя.
		R("POST", "/api/users/reissue", true, a, func(c *rctx) (result, error) {
			r, err := s.reissueAll()
			if err != nil {
				return result{}, err
			}
			return ok(r)
		}),

		// Лимиты обычного пользователя: срок и объём трафика. Поля необязательные, null
		// снимает ограничение; отсутствующее поле не трогаем. Блокировка — отдельными
		// маршрутами ниже, чтобы «поменять лимит» не означало «разблокировать».
		// ⚠️ Объявлено до «/api/users/:name» — как и /reissue.
		R("PUT", "/api/users/:name/limits", true, an, func(c *rctx) (result, error) {
			expires, expiresSet, err := bodyLimitInt(c, "expires_at")
			if err != nil {
				return result{}, err
			}
			limit, limitSet, err := bodyLimitInt(c, "traffic_limit_bytes")
			if err != nil {
				return result{}, err
			}
			if !expiresSet && !limitSet {
				return result{}, httpErr(400, "Укажите expires_at и/или traffic_limit_bytes")
			}
			if _, err := s.setUserLimits(c.params["name"], expires, expiresSet, limit, limitSet); err != nil {
				return result{}, err
			}
			return s.userResult(c.params["name"])
		}),

		// reason: manual (оператор), api (внешняя система), expired/traffic (тик ограничений).
		R("POST", "/api/users/:name/block", true, an, func(c *rctx) (result, error) {
			reason := "manual"
			if v, ok := c.obj().Get("reason"); ok && v != nil {
				r, isStr := v.(string)
				if !isStr || !blockReasons[r] {
					return result{}, httpErr(400, "reason: manual, expired, traffic или api")
				}
				reason = r
			}
			if err := s.blockUser(c.params["name"], reason); err != nil {
				return result{}, err
			}
			return s.userResult(c.params["name"])
		}),

		R("POST", "/api/users/:name/unblock", true, an, func(c *rctx) (result, error) {
			if u, err := s.userGet(c.params["name"]); err != nil {
				return result{}, err
			} else if u == nil {
				return result{}, httpErr(404, "Пользователь не найден")
			}
			if err := s.unblockUser(c.params["name"]); err != nil {
				return result{}, err
			}
			return s.userResult(c.params["name"])
		}),

		// Сброс израсходованного трафика. Блокировку не снимает — для этого /unblock.
		R("POST", "/api/users/:name/usage/reset", true, an, func(c *rctx) (result, error) {
			if err := s.resetUsage(c.params["name"]); err != nil {
				return result{}, err
			}
			return s.userResult(c.params["name"])
		}),

		R("POST", "/api/users/:name", true, an, func(c *rctx) (result, error) {
			u, err := s.userGet(c.params["name"])
			if err != nil {
				return result{}, err
			}
			if u == nil {
				return result{}, httpErr(404, "Пользователь не найден")
			}
			return ok(u)
		}),

		R("DELETE", "/api/users/:name", true, an, func(c *rctx) (result, error) {
			if err := s.removeUser(c.params["name"]); err != nil {
				return result{}, err
			}
			return ok(ob{{"success", true}, {"name", c.params["name"]}})
		}),

		R("POST", "/api/peers", true, a, func(c *rctx) (result, error) {
			slot, err := requestSlot(c)
			if err != nil {
				return result{}, err
			}
			owner, isStr := c.obj().Get2("owner").(string)
			if !isStr || !reOwner.MatchString(owner) {
				return result{}, httpErr(400, "Неверный owner")
			}
			pub, err := checkPubKeyAny(c.obj().Get2("pub_key"))
			if err != nil {
				return result{}, err
			}
			r, err := s.addPeer(slot, pub, owner)
			if err != nil {
				return result{}, err
			}
			return created(r)
		}),

		R("GET", "/api/peers", true, a, func(c *rctx) (result, error) {
			slot, err := querySlot(c)
			if err != nil {
				return result{}, err
			}
			torrent := s.torrent.SeenSetFor(slot)
			stats := s.getPeersDataFor(slot)
			peers, err := s.peersBySlot(s.ifaceFor(slot))
			if err != nil {
				return result{}, err
			}
			list := []any{}
			for _, p := range peers {
				ps := stats[p.PubKey]
				list = append(list, ob{{"pub_key", p.PubKey}, {"ip", p.IP}, {"psk_key", p.PskKey}, {"owner", p.Owner},
					{"slot", p.Slot}, {"online", ps.Online}, {"lastHandshake", ps.LastHandshake}, {"rx", ps.Rx}, {"tx", ps.Tx},
					{"priority", s.shaping.PriorityOfSlot(slot, p.IP)}, {"torrent", torrent[p.IP]}})
			}
			return ok(ob{{"peers", list}})
		}),

		// Пиры, которые стоят в ядре, но неизвестны awg-ctrl (нет ни в users, ни в peers): снять
		// их после сбоя `awg set … remove` некому. Только чтение — панель сама решает, что делать.
		R("GET", "/api/audit", true, a, func(c *rctx) (result, error) {
			slot, err := querySlot(c)
			if err != nil {
				return result{}, err
			}
			r := runCmd("awg", "show", s.ifaceFor(slot), "dump")
			if !r.ok() {
				return result{}, httpErr(503, "awg show не ответил")
			}
			known, err := s.knownPubKeys(slot)
			if err != nil {
				return result{}, err
			}
			now := float64(time.Now().Unix())
			ghosts := []any{}
			lines := strings.Split(r.Stdout, "\n")
			for _, l := range lines[1:] {
				f := strings.Split(l, "\t")
				if f[0] == "" || known[f[0]] {
					continue
				}
				num := func(i int) float64 {
					if i < len(f) {
						return orZero(jsNumber(f[i]))
					}
					return 0
				}
				hs := num(4)
				ghosts = append(ghosts, ob{{"pub_key", f[0]}, {"lastHandshake", hs}, {"online", hs > 0 && now-hs < 180}, {"rx", num(5)}, {"tx", num(6)}})
			}
			return ok(ob{{"ghosts", ghosts}})
		}),

		// Снять «призраков» из ядра. Ключи присылает панель, но здесь каждый перепроверяется:
		// пир, который успел появиться в users/peers, не трогаем. Строк в базе у «призраков»
		// нет — снимается только ядро.
		R("POST", "/api/audit/clean", true, a, func(c *rctx) (result, error) {
			slot, err := requestSlot(c)
			if err != nil {
				return result{}, err
			}
			arr, isArr := c.obj().Get2("pub_keys").([]any)
			if !isArr || len(arr) > syncMax {
				return result{}, httpErr(400, "Неверный список ключей")
			}
			keys, err := checkPubKeys(arr)
			if err != nil {
				return result{}, err
			}
			removed, skipped := []string{}, []string{}
			for _, k := range keys {
				known, err := s.isKnownPub(slot, k)
				if err != nil {
					return result{}, err
				}
				skip := known
				if !skip {
					sp, err := s.serverPublicKeyFor(slot)
					if err != nil {
						return result{}, err
					}
					kp := s.kernelPeersFor(slot)
					skip = k == sp || kp == nil || !kp[k]
				}
				if skip {
					skipped = append(skipped, k)
				} else if s.dropFromKernelFor(slot, k) {
					removed = append(removed, k)
				} else {
					skipped = append(skipped, k)
				}
			}
			if len(removed) > 0 {
				s.log.Warn("ghost peers removed from kernel", "slot", s.ifaceFor(slot), "count", len(removed), "removed", removed)
			}
			return ok(ob{{"removed", removed}, {"skipped", skipped}})
		}),

		// Должен стоять ДО PUT /api/peers/:pub — иначе тот примет «sync» за ключ.
		R("PUT", "/api/peers/sync", true, a, func(c *rctx) (result, error) {
			slot, err := requestSlot(c)
			if err != nil {
				return result{}, err
			}
			owner, isStr := c.obj().Get2("owner").(string)
			if !isStr || !rePanelID.MatchString(owner) {
				return result{}, httpErr(400, "Неверный owner")
			}
			arr, isArr := c.obj().Get2("keep").([]any)
			if !isArr || len(arr) > syncMax {
				return result{}, httpErr(400, "Неверный список ключей")
			}
			keep, err := checkPubKeys(arr)
			if err != nil {
				return result{}, err
			}
			r, err := s.syncOwnedPeers(slot, owner, keep)
			if err != nil {
				return result{}, err
			}
			return ok(r)
		}),

		R("PUT", "/api/peers/:pub", true, a, func(c *rctx) (result, error) {
			slot, err := requestSlot(c)
			if err != nil {
				return result{}, err
			}
			oldPub, err := pubKeyFromParam(c.params["pub"])
			if err != nil {
				return result{}, err
			}
			if _, err := peerInSlot(c, oldPub, slot); err != nil {
				return result{}, err
			}
			newPub, err := checkPubKeyAny(c.obj().Get2("pub_key"))
			if err != nil {
				return result{}, err
			}
			r, err := s.replacePeer(slot, oldPub, newPub)
			if err != nil {
				return result{}, err
			}
			return ok(r)
		}),

		R("POST", "/api/peers/:pub/psk", true, a, func(c *rctx) (result, error) {
			slot, err := requestSlot(c)
			if err != nil {
				return result{}, err
			}
			pub, err := pubKeyFromParam(c.params["pub"])
			if err != nil {
				return result{}, err
			}
			if _, err := peerInSlot(c, pub, slot); err != nil {
				return result{}, err
			}
			r, err := s.rotatePeerPSK(slot, pub)
			if err != nil {
				return result{}, err
			}
			return ok(r)
		}),

		R("DELETE", "/api/peers/:pub", true, a, func(c *rctx) (result, error) {
			slot, err := requestSlot(c)
			if err != nil {
				return result{}, err
			}
			pub, err := pubKeyFromParam(c.params["pub"])
			if err != nil {
				return result{}, err
			}
			if _, err := peerInSlot(c, pub, slot); err != nil {
				return result{}, err
			}
			if err := s.removePeer(slot, pub); err != nil {
				return result{}, err
			}
			return ok(ob{{"success", true}})
		}),

		// Общая часть клиентского конфига для подписки. Ключи obfuscation — именами .conf;
		// пустые (I2–I5, весь 3.x-блок на 2.0) не выводятся, как и в самом conf.
		// Верхние поля — копия awg1 для старых клиентов; slots[] — настройки каждого канала.
		// endpoint — реальный адрес сервера (ServerIP + порты каналов), не CLIENT_ENDPOINT:
		// адрес релея получают только ключи vpn:// ([Peer] Endpoint).
		R("GET", "/api/profile", true, a, func(c *rctx) (result, error) {
			sp, err := s.getServerPublicKey()
			if err != nil {
				return result{}, err
			}
			cfg := s.cfg()
			topPort := cfg.ServerPort
			if topPort <= 0 {
				topPort = s.listenPortFor(s.defaultSlotName())
			}
			slots := []any{}
			for _, name := range s.slotNames() {
				sl, ok := s.slotByName(name)
				if !ok {
					continue
				}
				pub, err := s.serverPublicKeyFor(name)
				if err != nil {
					pub = ""
				}
				p := s.paramsFor(name)
				port := s.listenPortFor(name)
				st := s.interfaceStatusFor(name)
				slots = append(slots, ob{
					{"name", sl.Name}, {"kind", sl.Kind}, {"endpoint", endpointHP(cfg.ServerIP, port)},
					{"server_pub", pub}, {"gen", p.Gen()}, {"dns", []string{cfg.DNS1, cfg.DNS2}},
					{"keepalive", s.keepaliveFor(name)}, {"mtu", s.mtuFor(name)}, {"awg", profileAwg(p)},
					{"subnet", sl.Subnet}, {"listen_port", port}, {"up", st.Up},
				})
			}
			return ok(ob{{"name", cfg.ServerName}, {"endpoint", endpointHP(cfg.ServerIP, topPort)},
				{"server_pub", sp}, {"gen", cfg.Gen}, {"dns", []string{cfg.DNS1, cfg.DNS2}},
				{"keepalive", cfg.Keepalive}, {"mtu", cfg.MTU}, {"awg", profileAwg(cfg.Params)},
				{"slots", slots}})
		}),

		// Маскировка первого пакета (I1): посмотреть и сменить. Путь под /api/ — его пропускает
		// awg-agent нод. Интерфейс не трогается: I1 нужен только клиентам (см. i1.go).
		// ?slot= (или slot в теле POST) выбирает канал; по умолчанию awg1.
		R("GET", "/api/masking", false, a, func(c *rctx) (result, error) {
			slot, err := querySlot(c)
			if err != nil {
				return result{}, err
			}
			return ok(maskingInfo(s.paramsFor(slot).I1))
		}),

		// Telegram MTProto-прокси (mtg). GET — статус; POST {port, host?} — поднять/сменить
		// порт (host — FakeTLS-домен, без него берётся сохранённый); POST /rotate — новый
		// секрет (ссылка утекла); DELETE — остановить (секрет и порт остаются, подъём
		// заново вернёт ту же ссылку).
		R("GET", "/api/mtproto", false, a, func(c *rctx) (result, error) { return ok(s.mtprotoStatus()) }),

		R("POST", "/api/mtproto", true, a, func(c *rctx) (result, error) {
			port := 443
			if v := c.obj().Get2("port"); v != nil {
				n := jsToNumber(v)
				if math.IsNaN(n) || n != math.Trunc(n) || n < 1 || n > 65535 {
					return result{}, httpErr(400, "Порт: целое число от 1 до 65535")
				}
				port = int(n)
			}
			host, err := bodyHost(c)
			if err != nil {
				return result{}, err
			}
			st, err := s.mtprotoUp(port, host)
			if err != nil {
				return result{}, err
			}
			return ok(st)
		}),

		R("POST", "/api/mtproto/rotate", true, a, func(c *rctx) (result, error) {
			host, err := bodyHost(c)
			if err != nil {
				return result{}, err
			}
			st, err := s.mtprotoRotate(host)
			if err != nil {
				return result{}, err
			}
			return ok(st)
		}),

		// mtg: поставить/удалить сам бинарник. Установка качает архив с GitHub и может
		// идти дольше обычного RPC (см. rpcSlow в internal/ui/nodes.go), поэтому без s.mu.
		R("POST", "/api/mtproto/mtg", false, a, func(c *rctx) (result, error) {
			st, err := s.mtprotoInstallBinary()
			if err != nil {
				return result{}, err
			}
			return ok(st)
		}),
		R("DELETE", "/api/mtproto/mtg", false, a, func(c *rctx) (result, error) {
			st, err := s.mtprotoRemoveBinary()
			if err != nil {
				return result{}, err
			}
			return ok(st)
		}),

		// Полное удаление прокси: юнит, конфиг, порт и секрет. Бинарник mtg остаётся.
		R("DELETE", "/api/mtproto/service", true, a, func(c *rctx) (result, error) {
			st, err := s.mtprotoRemoveService()
			if err != nil {
				return result{}, err
			}
			return ok(st)
		}),

		R("DELETE", "/api/mtproto", true, a, func(c *rctx) (result, error) {
			st, err := s.mtprotoStop()
			if err != nil {
				return result{}, err
			}
			return ok(st)
		}),

		R("POST", "/api/masking", true, a, func(c *rctx) (result, error) {
			slot, err := requestSlot(c)
			if err != nil {
				return result{}, err
			}
			return ok(maskingInfo(s.regenI1For(slot)))
		}),

		R("POST", "/awg/restart", true, a, func(c *rctx) (result, error) {
			slot, err := requestSlot(c)
			if err != nil {
				return result{}, err
			}
			if err := s.restartAwgFor(slot); err != nil {
				return result{}, err
			}
			out := ob{{"success", true}}
			if slotRequested(c) {
				out = append(out, kv{"slot", slot})
			}
			return ok(out)
		}),

		// Перевод сервера с 2.0 на 3.1 — включая перевыпуск всех vpn:// ключей. Ошибку отдаём
		// текстом: панель показывает её оператору, а причины отказа (старый модуль, старое ядро,
		// отказ ядра на подъёме) требуют разных действий.
		R("POST", "/awg/upgrade", true, a, func(c *rctx) (result, error) {
			if s.cfg().Gen == "3.1" {
				return result{}, httpErr(409, "Сервер уже работает на AmneziaWG 3.1")
			}
			if blocker := s.checkGen31Support(); blocker != "" {
				return result{}, httpErr(409, blocker)
			}
			r, err := s.upgradeToGen31()
			if err != nil {
				return result{}, httpErr(500, err.Error())
			}
			return ok(r)
		}),

		// Деление канала между устройствами. Путь под /api/ — иначе awg-agent на ноде его не
		// пропустит (и без PATCH: агент отвечает на него 400).
		R("GET", "/api/shaping", false, a, func(c *rctx) (result, error) {
			slot, err := querySlot(c)
			if err != nil {
				return result{}, err
			}
			return ok(s.shaping.StatusFor(slot))
		}),

		R("PUT", "/api/shaping", false, a, func(c *rctx) (result, error) {
			slot, err := querySlot(c)
			if err != nil {
				return result{}, err
			}
			b := c.obj()
			enabled, e1 := b.Get2("enabled").(bool)
			auto, e2 := b.Get2("auto").(bool)
			if !e1 || !e2 {
				return result{}, httpErr(400, "enabled и auto должны быть true/false")
			}
			mbit := func(v any, what string) (int, error) {
				n := jsToNumber(v)
				if math.IsNaN(n) || n != math.Trunc(n) || n < 0 || n > 100_000 {
					return 0, httpErr(400, what+": целое число Мбит/с от 1 до 100000")
				}
				return int(n), nil
			}
			down, err := mbit(b.Get2("downMbit"), "Загрузка")
			if err != nil {
				return result{}, err
			}
			up, err := mbit(b.Get2("upMbit"), "Отдача")
			if err != nil {
				return result{}, err
			}
			if enabled && (down < 1 || up < 1) {
				return result{}, httpErr(400, "Для включения укажите ширину канала в обе стороны")
			}
			// tc/nft/модуль не нашлись или ядро отказало: оператору нужна причина, а не 500.
			// Настройка общая, применяется к каждому каналу со своими правилами.
			if err := s.shaping.Update(ShapingSettings{Enabled: enabled, DownMbit: down, UpMbit: up, Auto: auto}); err != nil {
				return result{}, httpErr(500, err.Error())
			}
			return ok(s.shaping.StatusFor(slot))
		}),

		// Блокировка BitTorrent. Тоже под /api/ и через PUT — чтобы проходила через awg-agent на ноде.
		R("GET", "/api/torrent", false, a, func(c *rctx) (result, error) {
			slot, err := querySlot(c)
			if err != nil {
				return result{}, err
			}
			return ok(s.torrent.StatusFor(slot))
		}),

		R("PUT", "/api/torrent", false, a, func(c *rctx) (result, error) {
			slot, err := querySlot(c)
			if err != nil {
				return result{}, err
			}
			enabled, isBool := c.obj().Get2("enabled").(bool)
			if !isBool {
				return result{}, httpErr(400, "enabled должен быть true/false")
			}
			// nft не нашёлся или ядро отказало: оператору нужна причина, а не 500.
			// Тумблер общий, но таблица у каждого канала своя и со своим iifname.
			if err := s.torrent.Update(TorrentSettings{Enabled: enabled}); err != nil {
				return result{}, httpErr(500, err.Error())
			}
			return ok(s.torrent.StatusFor(slot))
		}),

		R("GET", "/api/metrics", false, a, func(c *rctx) (result, error) {
			d, err := s.metricsCached()
			if err != nil {
				return result{}, err
			}
			return ok(d)
		}),

		R("POST", "/api/monitor/install", false, a, func(c *rctx) (result, error) {
			if err := s.startMonitorJob("install"); err != nil {
				return result{}, err
			}
			return result{202, ob{{"running", true}, {"action", "install"}}}, nil
		}),
		R("POST", "/api/monitor/remove", false, a, func(c *rctx) (result, error) {
			if err := s.startMonitorJob("remove"); err != nil {
				return result{}, err
			}
			return result{202, ob{{"running", true}, {"action", "remove"}}}, nil
		}),
		R("GET", "/api/monitor/job", false, a, func(c *rctx) (result, error) { return ok(s.monitorView()) }),

		R("GET", "/awg/status", true, a, func(c *rctx) (result, error) {
			slot, err := querySlot(c)
			if err != nil {
				return result{}, err
			}
			return ok(ifStatusView(slot, s.interfaceStatusFor(slot), slotRequested(c)))
		}),

		R("POST", "/awg/start", true, a, func(c *rctx) (result, error) {
			slot, err := requestSlot(c)
			if err != nil {
				return result{}, err
			}
			st, err := s.startInterfaceFor(slot)
			if err != nil {
				return result{}, err
			}
			return ok(ifStatusView(slot, st, slotRequested(c)))
		}),
	}
}
