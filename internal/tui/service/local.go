package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/maeneko/forgetting/internal/iauth"
	"github.com/maeneko/forgetting/internal/panelapi"
)

const (
	defaultRoot        = "/opt/awg-control"
	defaultCtrlPort    = "3005"
	defaultAuthKeyFile = "/etc/amnezia/amneziawg/internal_auth_private.key"
)

// LocalConfig — то, что LocalService читает из установки. Отдельный тип нужен,
// чтобы тесты могли подставить httptest-сервер и не трогать окружение машины.
type LocalConfig struct {
	CtrlURL          string
	PanelURL         string
	PanelProbeURL    string
	PanelPort        string
	PanelSecret      bool
	PanelUser        string
	PanelPass        string
	AuthKeyFile      string
	AuthToken        string
	Brand            string
	Channel          string
	Version          string
	ServerName       string
	ServerIP         string
	Role             string
	NodeID           string
	AgentConfigured  bool
	AgentMetricsPort string
	OSName           string
	Kernel           string
}

// LocalService — реализация Service поверх локального awg-ctrl. Никаких
// exec.Command: здоровье, журнал и перезапуск идут по HTTP. Панель — ленивый
// panelapi.Client: он создаётся при первом обращении и переиспользует токен.
type LocalService struct {
	cfg    LocalConfig
	client *http.Client

	panelMu sync.Mutex
	panel   *panelapi.Client
}

var _ Service = (*LocalService)(nil)

// NewLocal собирает конфигурацию из cli.env/.env, не меняя окружение процесса.
func NewLocal() *LocalService {
	root := os.Getenv("AWG_ROOT")
	if root == "" {
		root = defaultRoot
	}
	return NewLocalWith(localConfigFromEnv(LoadEnvironment(root)))
}

// NewLocalWith — конструктор для тестов и будущей проводки из CLI.
func NewLocalWith(cfg LocalConfig) *LocalService {
	if cfg.CtrlURL == "" {
		cfg.CtrlURL = "http://127.0.0.1:" + defaultCtrlPort
	}
	if cfg.AuthKeyFile == "" {
		cfg.AuthKeyFile = defaultAuthKeyFile
	}
	if cfg.Brand == "" {
		cfg.Brand = "Forgetting"
	}
	if cfg.PanelProbeURL == "" && cfg.PanelURL != "" {
		cfg.PanelProbeURL = cfg.PanelURL
	}
	return &LocalService{cfg: cfg, client: &http.Client{
		Timeout:   5 * time.Second,
		Transport: &http.Transport{Proxy: nil},
	}}
}

// LoadEnvironment — окружение процесса плюс cli.env и .env установки. Уже
// заданные переменные не перетираются (как loadEnvFile в CLI).
func LoadEnvironment(root string) map[string]string {
	out := map[string]string{}
	for _, kv := range os.Environ() {
		if i := strings.IndexByte(kv, '='); i > 0 {
			out[kv[:i]] = kv[i+1:]
		}
	}
	for _, file := range []string{filepath.Join(root, "cli", "cli.env"), filepath.Join(root, ".env")} {
		raw, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(raw), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			i := strings.IndexByte(line, '=')
			if i <= 0 {
				continue
			}
			k := strings.TrimSpace(line[:i])
			if _, set := out[k]; !set {
				out[k] = strings.TrimSpace(line[i+1:])
			}
		}
	}
	return out
}

func localConfigFromEnv(env map[string]string) LocalConfig {
	ctrlPort := valueOr(env, "AWGCTRL_PORT", defaultCtrlPort)
	cfg := LocalConfig{
		CtrlURL:          "http://127.0.0.1:" + ctrlPort,
		AuthKeyFile:      valueOr(env, "INTERNAL_AUTH_KEY_FILE", defaultAuthKeyFile),
		Brand:            valueOr(env, "BRAND", "Forgetting"),
		Channel:          valueOr(env, "CHANNEL", "Beta"),
		Version:          env["VERSION"],
		ServerName:       env["SERVER_NAME"],
		ServerIP:         env["SERVER_IP"],
		NodeID:           env["NODE_ID"],
		AgentConfigured:  env["CORE_HOST"] != "" || env["NODE_ID"] != "",
		AgentMetricsPort: env["AGENT_METRICS_PORT"],
	}
	if cfg.AgentConfigured {
		cfg.Role = "node"
	} else {
		cfg.Role = "core"
	}
	if port := env["UI_PORT"]; port != "" {
		cfg.PanelPort = port
		cfg.PanelURL = panelURL(env)
		cfg.PanelProbeURL = "http://127.0.0.1:" + port + "/"
		cfg.PanelSecret = strings.Trim(env["UI_PREFIX"], "/") != ""
	}
	cfg.PanelUser = env["UI_USER"]
	cfg.PanelPass = env["UI_PASS"]
	return cfg
}

func valueOr(env map[string]string, key, def string) string {
	if v := env[key]; v != "" {
		return v
	}
	return def
}

// panelURL повторяет panelURL из CLI: секретный путь — часть адреса.
func panelURL(env map[string]string) string {
	port := env["UI_PORT"]
	if port == "" {
		return ""
	}
	host := env["SUB_HOST"]
	if host == "" {
		host = env["SERVER_IP"]
	}
	if host == "" {
		host = "IP"
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	u := "http://" + host + ":" + port + "/"
	if prefix := strings.Trim(env["UI_PREFIX"], "/"); prefix != "" {
		u += prefix + "/"
	}
	return u
}

// Overview собирает снимок: локальная система и адрес панели доступны даже
// когда awg-ctrl лежит; ошибка контроллера возвращается отдельно, чтобы TUI
// показал последний снимок и предупреждение, а не пустой экран.
func (s *LocalService) Overview(ctx context.Context) (Overview, error) {
	ov := Overview{
		Brand:      s.cfg.Brand,
		Channel:    s.cfg.Channel,
		Version:    s.cfg.Version,
		Role:       s.cfg.Role,
		ServerName: s.cfg.ServerName,
		ServerIP:   s.cfg.ServerIP,
		OSName:     s.cfg.OSName,
		Kernel:     s.cfg.Kernel,
	}
	if ov.OSName == "" || ov.Kernel == "" {
		osName, kernel := systemInfo()
		if ov.OSName == "" {
			ov.OSName = osName
		}
		if ov.Kernel == "" {
			ov.Kernel = kernel
		}
	}

	var h healthBody
	var hErr error
	var panel Panel
	var agent ServiceInfo
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		h, hErr = s.ctrlHealth(ctx)
	}()
	go func() {
		defer wg.Done()
		panel, _ = s.Panel(ctx)
	}()
	go func() {
		defer wg.Done()
		agent = s.agentStatus(ctx)
	}()
	wg.Wait()

	ov.Panel = panel
	if h.Server != "" {
		ov.ServerName = h.Server
	}
	if h.IP != "" {
		ov.ServerIP = h.IP
	}
	ov.Module, ov.Tools, ov.Gen, ov.Peers = h.AWG.Module, h.AWG.Tools, h.Gen, h.AWG.Peers

	ctrl := ServiceInfo{Name: "ctrl", Detail: portOfURL(s.cfg.CtrlURL)}
	switch {
	case hErr != nil:
		ctrl.Status = StatusStopped
	case h.Status == "ok":
		ctrl.Status = StatusRunning
	case h.Status == "degraded":
		ctrl.Status = StatusWarning
	default:
		ctrl.Status = StatusUnknown
	}
	ui := ServiceInfo{Name: "ui", Detail: withColon(s.cfg.PanelPort), Status: panel.Status}
	if !panel.Configured {
		ui.Status = StatusNotConfigured
	}

	ov.Services = []ServiceInfo{ctrl, ui, agent}

	if hErr != nil {
		return ov, fmt.Errorf("awg-ctrl не отвечает: %w", hErr)
	}
	return ov, nil
}

// agentStatus — единственный честный локальный признак агента без shell-out:
// его metrics-порт, если он задан. Без порта статус неизвестен, а не «работает».
func (s *LocalService) agentStatus(ctx context.Context) ServiceInfo {
	info := ServiceInfo{Name: "agent", Status: StatusNotConfigured}
	if !s.cfg.AgentConfigured {
		return info
	}
	info.Detail = "WSS"
	info.Status = StatusUnknown
	if s.cfg.AgentMetricsPort == "" {
		return info
	}
	info.Detail = ":" + s.cfg.AgentMetricsPort
	if s.probe(ctx, "http://127.0.0.1:"+s.cfg.AgentMetricsPort+"/metrics") {
		info.Status = StatusRunning
	} else {
		info.Status = StatusStopped
	}
	return info
}

func (s *LocalService) ctrlHealth(ctx context.Context) (healthBody, error) {
	var h healthBody
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(s.cfg.CtrlURL, "/")+"/health", nil)
	if err != nil {
		return h, err
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return h, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return h, err
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusServiceUnavailable {
		return h, apiError(raw, resp.StatusCode)
	}
	if err := json.Unmarshal(raw, &h); err != nil {
		return h, fmt.Errorf("awg-ctrl вернул не JSON: %w", err)
	}
	if h.Status == "" {
		return h, errors.New("awg-ctrl вернул пустой статус")
	}
	return h, nil
}

// Journal читает GET /api/connlog. Без внутреннего ключа журнал недоступен:
// это честная ошибка, а не пустой список.
func (s *LocalService) Journal(ctx context.Context, limit int) (Journal, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	raw, status, err := s.ctrlDo(ctx, http.MethodGet, "/api/connlog?limit="+strconv.Itoa(limit), nil)
	if err != nil {
		return Journal{}, fmt.Errorf("awg-ctrl недоступен: %w", err)
	}
	switch status {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return Journal{}, fmt.Errorf("журнал недоступен: проверьте ключ %s", s.cfg.AuthKeyFile)
	case http.StatusNotFound:
		return Journal{}, errors.New("awg-ctrl этой версии не ведёт журнал — обновите сервер")
	default:
		return Journal{}, apiError(raw, status)
	}

	var body struct {
		Events []struct {
			At       int64  `json:"at"`
			Event    string `json:"event"`
			PubKey   string `json:"pub_key"`
			Name     string `json:"name"`
			Owner    string `json:"owner"`
			IP       string `json:"ip"`
			Duration *int64 `json:"duration"`
			Rx       *int64 `json:"rx"`
			Tx       *int64 `json:"tx"`
		} `json:"events"`
		Since    *int64 `json:"since"`
		KeepDays int    `json:"keep_days"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return Journal{}, fmt.Errorf("журнал: не удалось разобрать ответ: %w", err)
	}
	j := Journal{KeepDays: body.KeepDays, Events: make([]Connection, 0, len(body.Events))}
	if body.Since != nil && *body.Since > 0 {
		j.Since = time.Unix(*body.Since, 0)
	}
	for _, e := range body.Events {
		c := Connection{
			At: time.Unix(e.At, 0), Event: e.Event,
			Name: e.Name, Owner: e.Owner, IP: e.IP, PubKey: e.PubKey,
		}
		if e.Duration != nil {
			c.Duration = time.Duration(*e.Duration) * time.Second
		}
		if e.Rx != nil {
			c.Rx = *e.Rx
		}
		if e.Tx != nil {
			c.Tx = *e.Tx
		}
		j.Events = append(j.Events, c)
	}
	return j, nil
}

// Panel проверяет, слушается ли порт панели. 404 от секретного пути — тоже
// признак живого сервиса, поэтому probe смотрит только на факт ответа.
func (s *LocalService) Panel(ctx context.Context) (Panel, error) {
	p := Panel{Configured: s.cfg.PanelURL != "", URL: s.cfg.PanelURL, SecretPath: s.cfg.PanelSecret}
	if !p.Configured {
		p.Status = StatusNotConfigured
		return p, nil
	}
	p.Status = StatusStopped
	if s.probe(ctx, s.cfg.PanelProbeURL) {
		p.Status = StatusRunning
	}
	return p, nil
}

// Maintenance отдаёт только те действия, которые действительно есть в
// сервисном слое. Обновление/переустановка/удаление сюда не попадают: они
// требуют install.sh, а P5a запрещает TUI запускать внешние команды.
func (s *LocalService) Maintenance(context.Context) ([]Action, error) {
	return []Action{{
		ID:          ActionRestartVPN,
		Title:       "Перезапустить VPN-интерфейс",
		Hint:        "awg1 · текущие сессии переподключатся",
		Confirm:     "Перезапустить awg1? Текущие сессии прервутся на несколько секунд.",
		Destructive: true,
	}}, nil
}

// Perform выполняет действие и подтверждает его повторным чтением /health.
func (s *LocalService) Perform(ctx context.Context, id ActionID) error {
	switch id {
	case ActionRestartVPN:
		raw, status, err := s.ctrlDo(ctx, http.MethodPost, "/awg/restart", nil)
		if err != nil {
			return fmt.Errorf("awg-ctrl недоступен: %w", err)
		}
		if status != http.StatusOK {
			return apiError(raw, status)
		}
		return s.waitHealthy(ctx)
	default:
		return ErrUnsupported
	}
}

func (s *LocalService) waitHealthy(ctx context.Context) error {
	deadline := time.Now().Add(5 * time.Second)
	for {
		if h, err := s.ctrlHealth(ctx); err == nil && h.Status == "ok" {
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("awg-ctrl не подтвердил готовность VPN после перезапуска")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func (s *LocalService) ctrlDo(ctx context.Context, method, path string, body any) ([]byte, int, error) {
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, 0, err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(s.cfg.CtrlURL, "/")+path, rd)
	if err != nil {
		return nil, 0, err
	}
	token, err := s.token()
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	return raw, resp.StatusCode, nil
}

func (s *LocalService) token() (string, error) {
	if s.cfg.AuthToken != "" {
		return s.cfg.AuthToken, nil
	}
	key, err := iauth.LoadPrivate(s.cfg.AuthKeyFile)
	if err != nil {
		return "", fmt.Errorf("нет ключа внутренней авторизации %s: %w", s.cfg.AuthKeyFile, err)
	}
	return iauth.Mint(key, "awg-tui", time.Now()), nil
}

// panelClient — ленивый клиент панели. Пароль и токен живут только внутри
// panelapi.Client и никогда не попадают в ошибки или строки статуса.
func (s *LocalService) panelClient() (*panelapi.Client, error) {
	if s.cfg.PanelURL == "" {
		return nil, fmt.Errorf("%w: не задан адрес панели (UI_PORT)", ErrNoPanel)
	}
	if s.cfg.PanelUser == "" || s.cfg.PanelPass == "" {
		return nil, fmt.Errorf("%w: задайте UI_USER и UI_PASS в cli.env", ErrNoPanel)
	}
	s.panelMu.Lock()
	defer s.panelMu.Unlock()
	if s.panel == nil {
		s.panel = panelapi.New(panelapi.Config{
			BaseURL:    s.cfg.PanelURL,
			User:       s.cfg.PanelUser,
			Pass:       s.cfg.PanelPass,
			HTTPClient: &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil}},
		})
	}
	return s.panel, nil
}

// panelError переводит отказ панели в понятную строку, не раскрывая учётные
// данные. Остальные ошибки (транспорт, адрес) остаются как есть.
func panelError(err error) error {
	if err == nil {
		return nil
	}
	var pe *panelapi.Error
	if errors.As(err, &pe) {
		switch pe.Status {
		case http.StatusUnauthorized:
			return errors.New("панель отклонила вход: проверьте UI_USER и UI_PASS")
		case http.StatusForbidden:
			return errors.New("панель: доступ запрещён для этой учётной записи")
		}
	}
	return fmt.Errorf("панель: %w", err)
}

func (s *LocalService) probe(ctx context.Context, rawURL string) bool {
	if rawURL == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return false
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return true
}

// healthBody — ответ GET /health локального awg-ctrl.
type healthBody struct {
	Status string `json:"status"`
	Server string `json:"server"`
	IP     string `json:"ip"`
	Gen    string `json:"gen"`
	AWG    struct {
		Status string `json:"status"`
		Peers  int    `json:"peers"`
		Module string `json:"module"`
		Tools  string `json:"tools"`
	} `json:"awg"`
}

func apiError(raw []byte, status int) error {
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(raw, &e) == nil && e.Error != "" {
		return errors.New(e.Error)
	}
	return fmt.Errorf("awg-ctrl ответил %d", status)
}

func portOfURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return withColon(u.Port())
}

func withColon(port string) string {
	if port == "" {
		return ""
	}
	return ":" + port
}

// systemInfo читает дистрибутив и ядро без вызова uname/lsb_release.
func systemInfo() (osName, kernel string) {
	if raw, err := os.ReadFile("/etc/os-release"); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			if strings.HasPrefix(line, "PRETTY_NAME=") {
				v := strings.TrimSpace(strings.TrimPrefix(line, "PRETTY_NAME="))
				if unquoted, err := strconv.Unquote(v); err == nil {
					v = unquoted
				}
				osName = v
				break
			}
		}
	}
	if raw, err := os.ReadFile("/proc/sys/kernel/osrelease"); err == nil {
		kernel = strings.TrimSpace(string(raw))
	}
	return osName, kernel
}
