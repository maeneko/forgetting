package ctrl

import (
	"net"
	"os"
	"strconv"
	"strings"

	"github.com/maeneko/forgetting/internal/envfile"
)

// endpointHP собирает «хост:порт» с нормализацией IPv6 (в квадратных скобках).
func endpointHP(host string, port int) string {
	return net.JoinHostPort(host, strconv.Itoa(port))
}

// putClientEndpoint — PUT /api/client-endpoint: задать (или сбросить) адрес, который получают
// ключи vpn:// ([Peer] Endpoint). Профиль сервера (/api/profile) и слоты по-прежнему отдают
// реальный адрес сервера (ServerIP), чтобы релей-таргеты и sen://-fallback не уходили в петлю:
// CLIENT_ENDPOINT живёт только в vpn://-ключах (keyEnv).
//
// Тело: {endpoint: "хост:порт" | "" | "off", off?: true, reissue?: bool}. При reissue=true
// после смены адреса перевыпускаются все vpn://-ключи. Значение пишется в cli.env (если задан
// CLI_ENV_FILE) до изменения памяти — ошибка записи не меняет рабочий адрес.
func (s *Server) putClientEndpoint(c *rctx) (result, error) {
	o := c.obj()
	raw := ""
	hasEndpoint := false
	if v, ok := o.Get("endpoint"); ok && v != nil {
		str, isStr := v.(string)
		if !isStr {
			return result{}, httpErr(400, "endpoint: строка «хост:порт» или off")
		}
		raw, hasEndpoint = str, true
	}
	off := o.Get2("off") == true
	trimmed := strings.TrimSpace(raw)
	reset := off || (hasEndpoint && (trimmed == "" || strings.EqualFold(trimmed, "off")))
	if !reset && !hasEndpoint {
		return result{}, httpErr(400, "endpoint: укажите «хост:порт» или off")
	}
	reissue := o.Get2("reissue") == true

	host, port := "", 0
	joined := ""
	if !reset {
		h, p, err := ClientEndpoint(raw)
		if err != nil {
			msg := strings.Replace(err.Error(), "CLIENT_ENDPOINT", "endpoint", 1)
			return result{}, httpErr(400, msg)
		}
		host, port = h, p
		joined = endpointHP(host, port)
	}

	if file := strings.TrimSpace(os.Getenv("CLI_ENV_FILE")); file != "" {
		var err error
		if reset {
			err = envfile.Set(file, nil, "CLIENT_ENDPOINT")
		} else {
			err = envfile.Set(file, [][2]string{{"CLIENT_ENDPOINT", joined}})
		}
		if err != nil {
			return result{}, httpErr(500, "Не удалось сохранить CLIENT_ENDPOINT в cli.env: "+err.Error())
		}
	}

	cfg := s.cfg()
	ownPort := cfg.ServerPort
	if ownPort <= 0 {
		ownPort = s.listenPortFor(s.defaultSlotName())
	}
	s.cfgMu.Lock()
	if reset {
		s.c.ClientIP = s.c.ServerIP
		s.c.ClientPort = ownPort
	} else {
		s.c.ClientIP, s.c.ClientPort = host, port
	}
	s.cfgMu.Unlock()
	if reset {
		s.log.Info("CLIENT_ENDPOINT сброшен — vpn://-ключи получают адрес сервера", "host", cfg.ServerIP, "port", ownPort)
	} else {
		s.log.Info("CLIENT_ENDPOINT обновлён — vpn://-ключи получают адрес релея", "host", host, "port", port)
	}

	var re *reissueResult
	if reissue {
		r, err := s.reissueAll()
		if err != nil {
			return result{}, err
		}
		re = r
	}

	cfg = s.cfg()
	active := !(strings.EqualFold(cfg.ClientIP, cfg.ServerIP) && cfg.ClientPort == ownPort)
	out := ob{
		{"endpoint", endpointHP(cfg.ClientIP, cfg.ClientPort)},
		{"own_endpoint", endpointHP(cfg.ServerIP, ownPort)},
		{"active", active},
		{"reissue", re},
	}
	return ok(out)
}
