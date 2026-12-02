// Package panelapi — общий HTTP-клиент панели Forgetting для CLI и TUI.
//
// Пакет знает только транспорт: логин по логину/паролю, кэш токена, заголовок
// Authorization и повтор запроса после 401. Формат ответов не навязывается:
// методы возвращают json.RawMessage как есть, чтобы вызывающий сам решал, что
// показывать, и не терял незнакомые поля.
//
// Клиент безопасен для конкурентного использования. Пароль и токен не попадают
// ни в ошибки, ни в логи.
package panelapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ErrNoCredentials — в Config не заданы логин или пароль панели.
var ErrNoCredentials = errors.New("panelapi: не заданы логин и пароль панели")

// defaultTimeout — таймаут HTTP-клиента, если Config.HTTPClient не передан.
const defaultTimeout = 10 * time.Second

// Config — параметры подключения к панели.
type Config struct {
	// BaseURL — адрес панели. Может содержать секретный префикс:
	// "http://host:8080/secret". Хвостовой "/" отбрасывается, префикс сохраняется.
	BaseURL string
	// User и Pass — учётные данные формы входа панели.
	User string
	Pass string
	// HTTPClient — необязательный клиент; nil означает клиент с таймаутом 10с.
	HTTPClient *http.Client
}

// Client — клиент панели. Нулевое значение непригодно, используй New.
type Client struct {
	base     *url.URL
	baseErr  error
	user     string
	pass     string
	http     *http.Client
	mu       sync.Mutex
	tokenVal string
}

// Error — ответ панели с кодом вне 2xx.
type Error struct {
	Status int
	Body   string
	Method string
	Path   string
}

// Error — текст на русском; тело ответа обрезается, чтобы ошибка оставалась читаемой.
func (e *Error) Error() string {
	body := strings.TrimSpace(e.Body)
	if body == "" {
		return fmt.Sprintf("панель: %s %s — HTTP %d", e.Method, e.Path, e.Status)
	}
	const limit = 300
	if r := []rune(body); len(r) > limit {
		body = string(r[:limit]) + "…"
	}
	return fmt.Sprintf("панель: %s %s — HTTP %d: %s", e.Method, e.Path, e.Status, body)
}

// New создаёт клиент. Ошибку адреса он не возвращает (сигнатура фиксирована),
// поэтому неверный BaseURL всплывёт при первом запросе.
func New(cfg Config) *Client {
	c := &Client{
		user: cfg.User,
		pass: cfg.Pass,
		http: cfg.HTTPClient,
	}
	if c.http == nil {
		c.http = &http.Client{Timeout: defaultTimeout}
	}
	raw := strings.TrimSpace(cfg.BaseURL)
	if raw == "" {
		c.baseErr = errors.New("panelapi: не задан адрес панели")
		return c
	}
	u, err := url.Parse(raw)
	if err != nil {
		c.baseErr = fmt.Errorf("panelapi: неверный адрес панели: %w", err)
		return c
	}
	if u.Scheme == "" || u.Host == "" {
		c.baseErr = fmt.Errorf("panelapi: неверный адрес панели %q: нужна схема и хост", raw)
		return c
	}
	// Секретный префикс — часть пути и должен сохраниться; убираем только хвостовой "/".
	// Пустой путь приводим к "/", иначе url.URL.JoinPath сочтёт базу относительной
	// и потеряет ведущий "/" у пути запроса.
	u.Path = strings.TrimRight(u.Path, "/")
	if u.Path == "" {
		u.Path = "/"
	}
	if u.RawPath != "" {
		u.RawPath = strings.TrimRight(u.RawPath, "/")
		if u.RawPath == "" {
			u.RawPath = "/"
		}
	}
	u.RawQuery = ""
	u.Fragment = ""
	c.base = u
	return c
}

// endpoint склеивает базовый путь (с секретным префиксом) и путь запроса.
// Query отделяется заранее, чтобы url.JoinPath не экранировал "?".
func (c *Client) endpoint(path string) (*url.URL, error) {
	if c.baseErr != nil {
		return nil, c.baseErr
	}
	p, rawQuery, _ := strings.Cut(path, "?")
	u := c.base.JoinPath(p)
	u.RawQuery = rawQuery
	u.Fragment = ""
	return u, nil
}

// send выполняет один запрос и возвращает код и тело. Ошибки транспорта
// оборачиваются, чтобы вызывающий мог использовать errors.Is для context.
func (c *Client) send(ctx context.Context, method, path string, body any, token string) (int, []byte, error) {
	u, err := c.endpoint(path)
	if err != nil {
		return 0, nil, err
	}
	var payload io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return 0, nil, fmt.Errorf("panelapi: кодирование тела %s %s: %w", method, path, err)
		}
		payload = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), payload)
	if err != nil {
		return 0, nil, fmt.Errorf("panelapi: запрос %s %s: %w", method, path, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("panelapi: %s %s: панель недоступна: %w", method, path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp.StatusCode, nil, fmt.Errorf("panelapi: чтение ответа %s %s: %w", method, path, err)
	}
	return resp.StatusCode, data, nil
}

// Login принудительно получает новый токен и заменяет закэшированный.
// Ошибка ErrNoCredentials означает, что логин или пароль не заданы.
func (c *Client) Login(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.loginLocked(ctx)
}

// loginLocked — вход в панель; вызывающий держит c.mu.
func (c *Client) loginLocked(ctx context.Context) error {
	if c.user == "" || c.pass == "" {
		return ErrNoCredentials
	}
	body := struct {
		User string `json:"user"`
		Pass string `json:"pass"`
	}{User: c.user, Pass: c.pass}
	status, data, err := c.send(ctx, http.MethodPost, "/login", body, "")
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return &Error{Status: status, Body: string(data), Method: http.MethodPost, Path: "/login"}
	}
	var res struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(data, &res); err != nil {
		return fmt.Errorf("panelapi: разбор ответа логина: %w", err)
	}
	if res.Token == "" {
		return errors.New("panelapi: панель не вернула токен")
	}
	c.tokenVal = res.Token
	return nil
}

// token возвращает закэшированный токен, входя в панель при необходимости.
// Логин сериализован мьютексом, поэтому параллельные первые вызовы входят один раз.
func (c *Client) token(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.tokenVal != "" {
		return c.tokenVal, nil
	}
	if err := c.loginLocked(ctx); err != nil {
		return "", err
	}
	return c.tokenVal, nil
}

// refreshToken обновляет токен после 401. Если другой вызов уже сменил токен,
// повторный логин не выполняется.
func (c *Client) refreshToken(ctx context.Context, stale string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.tokenVal != "" && c.tokenVal != stale {
		return c.tokenVal, nil
	}
	if err := c.loginLocked(ctx); err != nil {
		return "", err
	}
	return c.tokenVal, nil
}

// Do выполняет запрос с Bearer-токеном. body кодируется в JSON, если не nil;
// при 401 клиент один раз входит заново и повторяет запрос. Ответ 2xx с пустым
// телом считается успешным, иначе JSON декодируется в out (если out != nil).
func (c *Client) Do(ctx context.Context, method, path string, body any, out any) error {
	token, err := c.token(ctx)
	if err != nil {
		return err
	}
	status, data, err := c.send(ctx, method, path, body, token)
	if err != nil {
		return err
	}
	if status == http.StatusUnauthorized {
		token, err = c.refreshToken(ctx, token)
		if err != nil {
			return err
		}
		status, data, err = c.send(ctx, method, path, body, token)
		if err != nil {
			return err
		}
	}
	if status < 200 || status >= 300 {
		return &Error{Status: status, Body: string(data), Method: method, Path: path}
	}
	if out == nil || len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("panelapi: разбор ответа %s %s: %w", method, path, err)
	}
	return nil
}

// ── Возможности и сети ─────────────────────────────────────────────────────

// Capabilities — GET /ui/capabilities.
func (c *Client) Capabilities(ctx context.Context) (map[string]any, error) {
	var out map[string]any
	if err := c.Do(ctx, http.MethodGet, "/ui/capabilities", nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// Networks — GET /ui/networks?server=<id>.
func (c *Client) Networks(ctx context.Context, serverID int64) (json.RawMessage, error) {
	return c.raw(ctx, http.MethodGet, "/ui/networks?"+serverQuery(serverID), nil)
}

// ── Ротация ────────────────────────────────────────────────────────────────

// Rotation — GET /ui/rotation?server=<id>&channel=<channel>.
func (c *Client) Rotation(ctx context.Context, serverID int64, channel string) (json.RawMessage, error) {
	q := url.Values{}
	q.Set("server", strconv.FormatInt(serverID, 10))
	q.Set("channel", channel)
	return c.raw(ctx, http.MethodGet, "/ui/rotation?"+q.Encode(), nil)
}

// PutRotationPolicy — PUT /ui/rotation/policy; payload передаётся как есть.
func (c *Client) PutRotationPolicy(ctx context.Context, payload any) (json.RawMessage, error) {
	return c.raw(ctx, http.MethodPut, "/ui/rotation/policy", payload)
}

// StartRotation — POST /ui/rotation/start с {"server_id":...,"dry_run":...}.
func (c *Client) StartRotation(ctx context.Context, serverID int64, dryRun bool) (json.RawMessage, error) {
	body := struct {
		ServerID int64 `json:"server_id"`
		DryRun   bool  `json:"dry_run"`
	}{ServerID: serverID, DryRun: dryRun}
	return c.raw(ctx, http.MethodPost, "/ui/rotation/start", body)
}

// RotationRun — GET /ui/rotation/runs/<id>.
func (c *Client) RotationRun(ctx context.Context, id int64) (json.RawMessage, error) {
	return c.raw(ctx, http.MethodGet, "/ui/rotation/runs/"+strconv.FormatInt(id, 10), nil)
}

// Допустимые действия над запуском ротации.
var rotationActions = map[string]bool{
	"pause":  true,
	"resume": true,
	"skip":   true,
	"abort":  true,
}

// RotationRunAction — POST /ui/rotation/runs/<id>/{pause|resume|skip|abort}.
func (c *Client) RotationRunAction(ctx context.Context, id int64, action string) (json.RawMessage, error) {
	if !rotationActions[action] {
		return nil, fmt.Errorf("panelapi: недопустимое действие ротации %q", action)
	}
	path := "/ui/rotation/runs/" + strconv.FormatInt(id, 10) + "/" + action
	return c.raw(ctx, http.MethodPost, path, nil)
}

// ── Перенос SEN ────────────────────────────────────────────────────────────

// Migrations — GET /ui/migrations?server=<id>.
func (c *Client) Migrations(ctx context.Context, serverID int64) (json.RawMessage, error) {
	return c.raw(ctx, http.MethodGet, "/ui/migrations?"+serverQuery(serverID), nil)
}

// CreateLegacySEN — POST /ui/migrations/legacy-sen.
func (c *Client) CreateLegacySEN(ctx context.Context, serverID int64, toSlot string, hard bool) (json.RawMessage, error) {
	body := struct {
		ServerID int64  `json:"server_id"`
		ToSlot   string `json:"to_slot"`
		Hard     bool   `json:"hard"`
	}{ServerID: serverID, ToSlot: toSlot, Hard: hard}
	return c.raw(ctx, http.MethodPost, "/ui/migrations/legacy-sen", body)
}

// Migration — GET /ui/migrations/<id>.
func (c *Client) Migration(ctx context.Context, id int64) (json.RawMessage, error) {
	return c.raw(ctx, http.MethodGet, "/ui/migrations/"+strconv.FormatInt(id, 10), nil)
}

// Допустимые действия над заданием переноса.
var migrationActions = map[string]bool{
	"start": true,
	"retry": true,
	"abort": true,
}

// MigrationAction — POST /ui/migrations/<id>/{start|retry|abort}.
func (c *Client) MigrationAction(ctx context.Context, id int64, action string) (json.RawMessage, error) {
	if !migrationActions[action] {
		return nil, fmt.Errorf("panelapi: недопустимое действие переноса %q", action)
	}
	path := "/ui/migrations/" + strconv.FormatInt(id, 10) + "/" + action
	return c.raw(ctx, http.MethodPost, path, nil)
}

// ── Вспомогательное ────────────────────────────────────────────────────────

// serverQuery — параметр server для списочных запросов.
func serverQuery(serverID int64) string {
	return "server=" + strconv.FormatInt(serverID, 10)
}

// raw — запрос, тело которого возвращается вызывающему без разбора.
func (c *Client) raw(ctx context.Context, method, path string, body any) (json.RawMessage, error) {
	var out json.RawMessage
	if err := c.Do(ctx, method, path, body, &out); err != nil {
		return nil, err
	}
	return out, nil
}
