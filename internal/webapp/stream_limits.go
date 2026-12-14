package webapp

import (
	"net/http"
	"time"
)

const (
	streamRequestsPerMinute = 50 // Includes the Worker's HEAD probes and cache misses.
	streamConcurrentLimit   = 2
	maxStreamLimitUsers     = 4096
)

type streamLimit struct {
	window   time.Time
	requests int
	active   int
}

// Limits follow the Telegram user so reconnecting or switching rooms cannot reset them.
func (h *Hub) beginStream(roomID int64, token string) (func(), int) {
	if len(token) != 64 {
		return nil, http.StatusUnauthorized
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	client := h.streamSessions[token]
	if client == nil || client.RoomID != roomID {
		return nil, http.StatusUnauthorized
	}
	userID, _, _, _, _, data := client.GetInfo()
	now := time.Now()
	if userID == 0 || data == nil || !now.Before(data.AuthTime().Add(telegramSessionMaxAge)) {
		return nil, http.StatusUnauthorized
	}
	if h.streamLimits == nil {
		h.streamLimits = make(map[int64]*streamLimit)
	}
	limit := h.streamLimits[userID]
	if limit == nil {
		if len(h.streamLimits) >= maxStreamLimitUsers {
			for id, previous := range h.streamLimits {
				if previous.active == 0 && now.Sub(previous.window) >= time.Minute {
					delete(h.streamLimits, id)
				}
			}
			if len(h.streamLimits) >= maxStreamLimitUsers {
				return nil, http.StatusServiceUnavailable
			}
		}
		limit = &streamLimit{window: now}
		h.streamLimits[userID] = limit
	}
	if now.Sub(limit.window) >= time.Minute {
		limit.window, limit.requests = now, 0
	}
	if limit.requests >= streamRequestsPerMinute {
		return nil, http.StatusTooManyRequests
	}
	limit.requests++
	if limit.active >= streamConcurrentLimit {
		return nil, http.StatusTooManyRequests
	}
	limit.active++
	return func() {
		h.mu.Lock()
		limit.active--
		h.mu.Unlock()
	}, 0
}
