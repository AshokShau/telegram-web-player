package webapp

import (
	"ashokshau/tg-web/internal/config"
	"net/http"
	"sync"
	"time"
)

const requestLimitMessage = "You're sending too many requests. Stop repeated actions and wait 1 minute before trying again."

var (
	webRequests    = &requestLimiter{limit: 180}
	wsMessages     = &requestLimiter{limit: 3600}
	streamRequests = &requestLimiter{limit: 240} // Includes Worker authorization probes and cache misses.
)

type requestUsage struct {
	window time.Time
	count  int
}

type requestLimiter struct {
	limit   int
	mu      sync.Mutex
	users   map[int64]requestUsage
	cleanup time.Time
}

func (l *requestLimiter) allow(userID int64) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if l.users == nil {
		l.users = make(map[int64]requestUsage)
	}
	if now.Sub(l.cleanup) >= time.Minute {
		for id, usage := range l.users {
			if now.Sub(usage.window) >= time.Minute {
				delete(l.users, id)
			}
		}
		l.cleanup = now
	}
	usage := l.users[userID]
	if now.Sub(usage.window) >= time.Minute {
		usage = requestUsage{window: now}
	}
	if usage.count >= l.limit {
		log.Info("[WebApp] Request limit reached", "user_id", userID, "limit_per_minute", l.limit)
		return false
	}
	usage.count++
	l.users[userID] = usage
	return true
}

func authenticateMediaRequest(w http.ResponseWriter, r *http.Request) (int64, bool) {
	raw := r.Header.Get("X-Telegram-Init-Data")
	data, valid := verifyTelegramInitData(raw, config.Token)
	if !valid {
		http.Error(w, "valid Telegram authentication required", http.StatusUnauthorized)
		return 0, false
	}
	log.Info("[WebApp] User action", "user_id", data.User.ID, "action", r.URL.Path, "method", r.Method)
	if !webRequests.allow(data.User.ID) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Retry-After", "60")
		http.Error(w, requestLimitMessage, http.StatusTooManyRequests)
		return 0, false
	}
	return data.User.ID, true
}
