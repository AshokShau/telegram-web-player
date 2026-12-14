package webapp

import (
	"net/http"
	"time"
)

func (h *Hub) authorizeStream(roomID int64, token string) (int64, int) {
	if len(token) != 64 {
		return 0, http.StatusUnauthorized
	}
	h.mu.RLock()
	client := h.streamSessions[token]
	if client == nil || client.RoomID != roomID {
		h.mu.RUnlock()
		return 0, http.StatusUnauthorized
	}
	userID, _, _, _, _, data := client.GetInfo()
	h.mu.RUnlock()
	if userID == 0 || data == nil || !time.Now().Before(data.AuthTime().Add(telegramSessionMaxAge)) {
		return 0, http.StatusUnauthorized
	}
	if !streamRequests.allow(userID) {
		return userID, http.StatusTooManyRequests
	}
	return userID, 0
}
