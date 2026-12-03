package ui

// Мастер-ключи по умолчанию живут на sen-канале. Исторически они создавались на awg1,
// и установщик до сих пор знает только awg1: SEN-порт он готовит, а канал создаёт
// панель. Этот файл закрывает оба разрыва — заводит sen0 на сервере с мастер-ключами
// и переводит на него существующих устройств. Старые пиры awg1 не удаляются сразу:
// switchActiveSlot оставляет их в draining, чтобы клиент успел получить новый config.

import (
	"context"
	"fmt"
	"net/url"
)

const senDefaultSlot = "sen0"

// senDefaultBusy — на сервере идёт ротация или перенос SEN. В этот момент нельзя
// переключать активный канал: ротация сама управляет sen0/sen1 и дренажом, а перенос
// уже держит старые пиры. Следующий обычный проход доведёт перевод до sen0.
func (s *Sub) senDefaultBusy(serverID int64) bool {
	var n int
	if err := s.a.db.QueryRow(`SELECT COUNT(*) FROM rotation_runs
        WHERE server_id = ? AND result IN (?, ?, ?)`,
		serverID, rotationRunQueued, rotationRunRunning, rotationRunPaused).Scan(&n); err == nil && n > 0 {
		return true
	}
	if err := s.a.db.QueryRow(`SELECT COUNT(*) FROM maintenance_jobs
        WHERE kind = ? AND scope = ? AND state IN (?, ?)`,
		migrationJobKind, fmt.Sprint(serverID), jobPending, jobRunning).Scan(&n); err == nil && n > 0 {
		return true
	}
	return false
}

// masterServers — серверы, к которым привязан хотя бы один живой мастер-ключ.
func (s *Sub) masterServers() []int64 {
	rows, err := s.a.db.Query(`SELECT DISTINCT ms.server_id FROM master_servers ms
        JOIN master_keys mk ON mk.id = ms.master_id
        WHERE mk.revoked_at IS NULL AND mk.blocked_at IS NULL ORDER BY ms.server_id`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			out = append(out, id)
		}
	}
	return out
}

// ensureSEN0All — плановый проход по всем серверам с мастер-ключами. Не трогает
// серверы, где уже идёт ротация/перенос: это делает senDefaultBusy внутри ensure.
func (s *Sub) ensureSEN0All() {
	for _, sid := range s.masterServers() {
		if err := s.ensureSEN0Default(sid); err != nil {
			warnf("sub: sen0 на сервере #%d: %v", sid, err)
		}
	}
}

// serverHasMasters — есть ли на сервере хотя бы один живой мастер-ключ. Отозванные и
// заблокированные не считаются: их пиры снимаются обычным проходом и SEN им не нужен.
func (s *Sub) serverHasMasters(serverID int64) bool {
	var n int
	err := s.a.db.QueryRow(`
        SELECT COUNT(*) FROM master_servers ms
        JOIN master_keys mk ON mk.id = ms.master_id
        WHERE ms.server_id = ? AND mk.revoked_at IS NULL AND mk.blocked_at IS NULL`,
		serverID).Scan(&n)
	return err == nil && n > 0
}

// devicesForServer — устройства живых мастер-ключей, которым нужен пир на этом сервере.
func (s *Sub) devicesForServer(serverID int64) ([]*deviceRow, error) {
	rows, err := s.a.db.Query(`SELECT `+deviceCols+` FROM devices d
        WHERE d.master_id IN (
            SELECT ms.master_id FROM master_servers ms
            JOIN master_keys mk ON mk.id = ms.master_id
            WHERE ms.server_id = ? AND mk.revoked_at IS NULL AND mk.blocked_at IS NULL)
        ORDER BY d.id`, serverID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*deviceRow
	for rows.Next() {
		if d := scanDevice(rows); d != nil {
			out = append(out, d)
		}
	}
	return out, rows.Err()
}

// ensureSEN0Default приводит сервер к состоянию «мастер-ключи на sen0». Идемпотентно:
// существующий канал не пересоздаётся, готовые пиры не трогаются, повторный вызов после
// успешного переключения только проверяет состояние. Ошибка не отменяет обычный reconcile:
// вызывающие логируют её и повторяют на следующем проходе.
func (s *Sub) ensureSEN0Default(serverID int64) error {
	s.senMu.Lock()
	defer s.senMu.Unlock()

	if s.a == nil || s.a.db == nil {
		return fmt.Errorf("sen0: нет базы панели")
	}
	if s.ctrlFor == nil && s.a.nodes == nil {
		return fmt.Errorf("sen0: нет реестра серверов")
	}
	if !s.serverHasMasters(serverID) {
		return nil
	}
	if s.senDefaultBusy(serverID) {
		return nil
	}

	id := int(serverID)
	ctrl := s.ctrl(id)
	if ok, err := s.refreshProfile(id, ctrl); err != nil {
		return fmt.Errorf("sen0: профиль сервера #%d: %w", serverID, err)
	} else if !ok {
		return fmt.Errorf("sen0: сервер #%d недоступен", serverID)
	}

	has, err := rotationCtrlHasSlot(ctrl, senDefaultSlot)
	if err != nil {
		return fmt.Errorf("sen0: список каналов: %w", err)
	}
	if !has {
		if err := s.createReserveSlot(context.Background(), ctrl, serverID, senDefaultSlot); err != nil {
			return fmt.Errorf("sen0: создать канал: %w", err)
		}
	}
	// createReserveSlot добавляет имя в профиль, если профиль уже есть; повторный вызов
	// безопасен и нужен для случая «канал в ctrl есть, панель о нём ещё не знает».
	if err := s.addProfileSlot(serverID, senDefaultSlot); err != nil {
		return fmt.Errorf("sen0: добавить в профиль: %w", err)
	}
	if _, err := s.refreshProfile(id, ctrl); err != nil {
		return fmt.Errorf("sen0: обновить профиль: %w", err)
	}

	up, err := ctrl("POST", "/api/slots/"+url.PathEscape(senDefaultSlot)+"/up", nil)
	if err != nil {
		return fmt.Errorf("sen0: поднять канал: %w", err)
	}
	if !ok2xx(up.Status) {
		return fmt.Errorf("sen0: поднять канал: %d %s", up.Status, ctrlErrorText(up))
	}

	devices, err := s.devicesForServer(serverID)
	if err != nil {
		return fmt.Errorf("sen0: устройства: %w", err)
	}
	for _, d := range devices {
		if _, err := s.migrationEnsurePeer(ctrl, d, serverID, senDefaultSlot); err != nil {
			return fmt.Errorf("sen0: пир %s: %w", d.PubKey, err)
		}
	}

	active := s.activeSlot(serverID)
	if active == slotDefault {
		if err := s.switchActiveSlot(serverID, active, senDefaultSlot); err != nil {
			return fmt.Errorf("sen0: переключить активный канал: %w", err)
		}
		return nil
	}
	if active != senDefaultSlot {
		// Активен sen1 — это результат структурной ротации, не возвращаем его на sen0.
		// Иначе ротация и «sen0 по умолчанию» перетягивали бы канал друг у друга.
		return nil
	}
	// server_state уже sen0, но профиль мог остаться на awg1 (старая запись): без этого
	// refreshProfile снова записал бы верхние поля awg1 и клиент получил бы старый конфиг.
	if profileActive, _, found := s.profileSlotsQ(s.a.db, serverID); found && profileActive != senDefaultSlot {
		if err := s.setActiveSlot(serverID, senDefaultSlot); err != nil {
			return fmt.Errorf("sen0: поправить профиль: %w", err)
		}
	}
	return nil
}
