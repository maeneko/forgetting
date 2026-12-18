package ui

// Проверка наличия новой версии панели: GET /ui/update-check за авторизацией.
// Источник — последний релиз (по умолчанию GitHub API, своё зеркало задаётся
// UPDATE_CHECK_URL). Ответ кэшируется в памяти панели, чтобы открытие вкладок
// не дёргало внешний сервис; при недоступности сети ошибку в UI не отдаём —
// просто available:false (или прошлый успешный ответ, если он уже был).

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/maeneko/forgetting/internal/jsjson"
)

const (
	defaultUpdateCheckURL = "https://api.github.com/repos/maeneko/forgetting/releases/latest"
	updateCheckOKTTL      = 30 * time.Minute
	updateCheckFailTTL    = 2 * time.Minute
)

var reLatestVersion = regexp.MustCompile(`^\d+(\.\d+)*(-[0-9A-Za-z.+-]+)?$`)

type updateCheckInfo struct {
	latest    string
	url       string
	available bool
}

type updateCheckCache struct {
	at   time.Time
	ok   bool // последняя проверка удалась (иначе — короткий TTL и, если было, прошлое значение)
	info updateCheckInfo
}

// normalizeVersion — тег релиза без префикса v: «v0.6.4» → «0.6.4».
func normalizeVersion(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "v")
	s = strings.TrimPrefix(s, "V")
	return s
}

func updateCheckURL() string {
	if v := strings.TrimSpace(os.Getenv("UPDATE_CHECK_URL")); v != "" {
		return v
	}
	return defaultUpdateCheckURL
}

func fetchLatestRelease(current string) (latest, releaseURL string, err error) {
	req, err := http.NewRequest("GET", updateCheckURL(), nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "forgetting/"+normalizeVersion(current))
	cl := &http.Client{Timeout: 8 * time.Second}
	resp, err := cl.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", "", err
	}
	v, err := jsjson.Decode(raw)
	if err != nil {
		return "", "", err
	}
	tag, _ := field(v, "tag_name").(string)
	tag = strings.TrimSpace(tag)
	latest = normalizeVersion(tag)
	if !reLatestVersion.MatchString(latest) {
		return "", "", fmt.Errorf("непонятный тег релиза %q", tag)
	}
	releaseURL, _ = field(v, "html_url").(string)
	releaseURL = strings.TrimSpace(releaseURL)
	if releaseURL == "" {
		releaseURL = "https://github.com/maeneko/forgetting/releases/tag/" + tag
	}
	return latest, releaseURL, nil
}

// updateStatus — кэшированный ответ проверки; current подставляет обработчик.
func (a *App) updateStatus() updateCheckInfo {
	a.updateMu.Lock()
	defer a.updateMu.Unlock()
	ttl := updateCheckOKTTL
	if !a.updateCache.ok {
		ttl = updateCheckFailTTL
	}
	if !a.updateCache.at.IsZero() && time.Since(a.updateCache.at) < ttl {
		return a.updateCache.info
	}
	latest, releaseURL, err := fetchLatestRelease(a.version)
	if err != nil {
		prev := updateCheckInfo{}
		if a.updateCache.ok {
			prev = a.updateCache.info // сеть моргнула — не прячем уже известное обновление
		}
		a.updateCache = updateCheckCache{at: time.Now(), ok: false, info: prev}
		return prev
	}
	info := updateCheckInfo{latest: latest, url: releaseURL}
	if a.version != "" && cmpVersion(latest, a.version) > 0 {
		info.available = true
	}
	a.updateCache = updateCheckCache{at: time.Now(), ok: true, info: info}
	return info
}

func (a *App) updateCheck(c *Ctx) bool {
	info := a.updateStatus()
	var latest, releaseURL any
	if info.latest != "" {
		latest = info.latest
	}
	if info.url != "" {
		releaseURL = info.url
	}
	return c.JSON(200, jsjson.Object{
		{Key: "current", Val: a.version},
		{Key: "latest", Val: latest},
		{Key: "available", Val: info.available},
		{Key: "url", Val: releaseURL},
		{Key: "can_update", Val: selfUpdateAvailable()},
	})
}
