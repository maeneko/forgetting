package service

// Каналы (slots) 0.6: TUI читает их у локального awg-ctrl. Приватные ключи не
// запрашиваются и не показываются: /api/slots отдаёт только публичный ключ.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"time"
)

// ChannelPeer — пир канала для панели деталей.
type ChannelPeer struct {
	PubKey        string
	IP            string
	Owner         string
	Online        bool
	LastHandshake time.Time
	Rx            int64
	Tx            int64
}

// Channel — один канал сервера: настройки, фактическое состояние и пиры.
// PeersKnown отличает «пиров нет» от «список пиров получить не удалось».
type Channel struct {
	Name       string
	Kind       string // vpn | sen
	State      string // up | down (желаемое состояние из базы)
	Up         bool   // фактическое состояние интерфейса
	ListenPort int
	Subnet     string
	PublicKey  string
	Endpoint   string
	Peers      int
	PeerList   []ChannelPeer
	PeersKnown bool
	CreatedAt  time.Time
}

// Channels читает GET /api/slots. Список пиров — отдельный запрос на канал;
// его ошибка не отменяет список каналов, но PeersKnown остаётся false.
func (s *LocalService) Channels(ctx context.Context) ([]Channel, error) {
	raw, status, err := s.ctrlDo(ctx, http.MethodGet, "/api/slots", nil)
	if err != nil {
		return nil, fmt.Errorf("awg-ctrl недоступен: %w", err)
	}
	switch status {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return nil, fmt.Errorf("каналы недоступны: проверьте ключ %s", s.cfg.AuthKeyFile)
	case http.StatusNotFound:
		return nil, fmt.Errorf("awg-ctrl этой версии не знает каналов — обновите сервер")
	default:
		return nil, apiError(raw, status)
	}

	var body struct {
		Slots []struct {
			Name       string `json:"name"`
			Kind       string `json:"kind"`
			ListenPort int    `json:"listen_port"`
			Subnet     string `json:"subnet"`
			PublicKey  string `json:"public_key"`
			State      string `json:"state"`
			CreatedAt  int64  `json:"created_at"`
			Up         bool   `json:"up"`
			Peers      int    `json:"peers"`
			Endpoint   string `json:"endpoint"`
		} `json:"slots"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, fmt.Errorf("каналы: не удалось разобрать ответ: %w", err)
	}

	out := make([]Channel, 0, len(body.Slots))
	for _, sl := range body.Slots {
		ch := Channel{
			Name:       sl.Name,
			Kind:       sl.Kind,
			State:      sl.State,
			Up:         sl.Up,
			ListenPort: sl.ListenPort,
			Subnet:     sl.Subnet,
			PublicKey:  sl.PublicKey,
			Endpoint:   sl.Endpoint,
			Peers:      sl.Peers,
		}
		if sl.CreatedAt > 0 {
			ch.CreatedAt = time.Unix(sl.CreatedAt, 0)
		}
		out = append(out, ch)
	}
	s.fillChannelPeers(ctx, out)
	return out, nil
}

// fillChannelPeers догружает пиры параллельно. Ошибка одного канала не мешает
// остальным: экран покажет счётчик из /api/slots и honest-подпись.
func (s *LocalService) fillChannelPeers(ctx context.Context, channels []Channel) {
	var wg sync.WaitGroup
	known := make([]bool, len(channels))
	lists := make([][]ChannelPeer, len(channels))
	for i := range channels {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			peers, err := s.channelPeers(ctx, channels[i].Name)
			if err != nil {
				return
			}
			known[i], lists[i] = true, peers
		}()
	}
	wg.Wait()
	for i := range channels {
		channels[i].PeersKnown = known[i]
		channels[i].PeerList = lists[i]
	}
}

func (s *LocalService) channelPeers(ctx context.Context, name string) ([]ChannelPeer, error) {
	raw, status, err := s.ctrlDo(ctx, http.MethodGet, "/api/peers?slot="+url.QueryEscape(name), nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, apiError(raw, status)
	}
	var body struct {
		Peers []struct {
			PubKey        string  `json:"pub_key"`
			IP            string  `json:"ip"`
			Owner         string  `json:"owner"`
			Online        bool    `json:"online"`
			LastHandshake float64 `json:"lastHandshake"`
			Rx            int64   `json:"rx"`
			Tx            int64   `json:"tx"`
		} `json:"peers"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, err
	}
	out := make([]ChannelPeer, 0, len(body.Peers))
	for _, p := range body.Peers {
		peer := ChannelPeer{PubKey: p.PubKey, IP: p.IP, Owner: p.Owner, Online: p.Online, Rx: p.Rx, Tx: p.Tx}
		if p.LastHandshake > 0 {
			peer.LastHandshake = time.Unix(int64(p.LastHandshake), 0)
		}
		out = append(out, peer)
	}
	return out, nil
}

// ChannelAction поднимает или опускает канал через awg-ctrl. Имя канала
// экранируется как сегмент пути: имена ограничены [a-z0-9_-], но проверка
// остаётся на стороне ctrl.
func (s *LocalService) ChannelAction(ctx context.Context, name, action string) error {
	if action != "up" && action != "down" {
		return fmt.Errorf("канал: неизвестное действие %q", action)
	}
	if name == "" {
		return fmt.Errorf("канал: пустое имя")
	}
	raw, status, err := s.ctrlDo(ctx, http.MethodPost, "/api/slots/"+url.PathEscape(name)+"/"+action, nil)
	if err != nil {
		return fmt.Errorf("awg-ctrl недоступен: %w", err)
	}
	switch status {
	case http.StatusOK:
		return nil
	case http.StatusUnauthorized:
		return fmt.Errorf("канал: нет доступа к awg-ctrl — проверьте ключ %s", s.cfg.AuthKeyFile)
	case http.StatusNotFound:
		return fmt.Errorf("канал %s не найден", name)
	default:
		return apiError(raw, status)
	}
}
