package ui

// Обновление самой панели из интерфейса — для standalone (панель + VPN) и core
// (LOCAL_NODE=off, панель без VPN). Установщик тот же, что у CLI `awg-ctrl update`
// и у обновления нод по WSS: скрытая команда `update-apply` скачивает свежий install.sh
// и запускает его с ACTION=update AUTO=y. Панель при этом перезапускает свои сервисы,
// поэтому процесс обновления обязан жить вне cgroup awg-control.service: systemd-run
// (транзиентный юнит), а без systemd — отдельная сессия с журналом в logs/update.log.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/maeneko/forgetting/internal/jsjson"
)

// Переменные-обёртки нужны тестам: в тестовой среде панель не под root и не на Linux.
var (
	selfUpdateAvailable = detectPanelUpdate
	selfUpdateStart     = startPanelUpdate
)

// panelUpdateMu охраняет отметку последнего запуска: двойной клик или повторный запрос
// не должны запускать два установщика одновременно. Отметка живёт две минуты — дольше
// панель всё равно уже перезапустилась бы (или обновление сорвалось).
var (
	panelUpdateMu sync.Mutex
	panelUpdateAt time.Time
)

const panelUpdateBusyFor = 2 * time.Minute

// detectPanelUpdate — доступно ли самообновление: установленная панель под root на Linux
// вне контейнера. В контейнере (core можно ставить в Docker) обновлять изнутри нечего —
// образ обновляют снаружи; в dev-режиме на macOS/без root кнопку не показываем.
func detectPanelUpdate() bool {
	if runtime.GOOS != "linux" || os.Geteuid() != 0 {
		return false
	}
	if exists("/.dockerenv") || exists("/run/.containerenv") {
		return false
	}
	return true
}

// panelUpdate — POST /ui/panel/update. Запускает обновление в фоне и сразу отвечает 202:
// панель перезапустится, страница дождётся её возвращения и перезагрузится.
func (a *App) panelUpdate(c *Ctx) bool {
	if !selfUpdateAvailable() {
		return c.Error(409, "Обновление панели из интерфейса недоступно — обновите её вручную (install.sh → «Обновить»)")
	}
	panelUpdateMu.Lock()
	if !panelUpdateAt.IsZero() && time.Since(panelUpdateAt) < panelUpdateBusyFor {
		panelUpdateMu.Unlock()
		return c.Error(409, "Обновление панели уже запущено")
	}
	panelUpdateAt = time.Now()
	panelUpdateMu.Unlock()

	if err := selfUpdateStart(); err != nil {
		panelUpdateMu.Lock()
		panelUpdateAt = time.Time{}
		panelUpdateMu.Unlock()
		warnf("panel: обновление не запущено: %v", err)
		return c.Error(500, "Не удалось запустить обновление: "+err.Error())
	}
	logf("panel: обновление запущено из интерфейса")
	return c.JSON(202, jsjson.Object{{Key: "ok", Val: true}, {Key: "updating", Val: true}})
}

// startPanelUpdate — запустить `awg-control update-apply` вне cgroup панели: systemd-run
// (транзиентный юнит), а без systemd — отдельная сессия с журналом в logs/update.log.
func startPanelUpdate() error {
	if os.Geteuid() != 0 {
		return errors.New("нужен root")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	root := filepath.Dir(exe)
	if _, err := os.Stat("/run/systemd/system"); err == nil {
		if bin, err := exec.LookPath("systemd-run"); err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			out, err := exec.CommandContext(ctx, bin, "--quiet", "--collect",
				"--unit=awg-control-update-"+strconv.FormatInt(time.Now().UnixNano(), 10),
				"--property=Type=exec", exe, "update-apply").CombinedOutput()
			cancel()
			if err == nil {
				return nil
			}
			warnf("panel: systemd-run не сработал (%v: %s), запускаю напрямую", err, strings.TrimSpace(string(out)))
		}
	}
	logDir := filepath.Join(root, "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		return fmt.Errorf("каталог журналов: %w", err)
	}
	lf, err := os.OpenFile(filepath.Join(logDir, "update.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("журнал обновления: %w", err)
	}
	defer lf.Close()
	cmd := exec.Command(exe, "update-apply")
	cmd.Env = os.Environ()
	cmd.Stdout, cmd.Stderr = lf, lf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return nil
}
