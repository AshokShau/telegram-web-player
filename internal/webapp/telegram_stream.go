/*
 * TgMusicBot - Telegram Music Bot
 *  Copyright (c) 2025-2026 Ashok Shau
 *
 *  Licensed under GNU GPL v3
 *  See https://github.com/AshokShau/TgMusicBot
 */

package webapp

import (
	"ashokshau/tg-web/internal/config"
	"ashokshau/tg-web/internal/downloader"
	"ashokshau/tg-web/internal/utils"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/xAmarnath/gogram/telegram"
)

func streamTelegram(w http.ResponseWriter, r *http.Request, link string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	parts := utils.TelegramMessageRegex.FindStringSubmatch(link)
	if parts == nil || parts[1] == "" {
		http.Error(w, "invalid Telegram media link", http.StatusBadGateway)
		return
	}
	messageID, err := strconv.ParseInt(parts[3], 10, 32)
	if err != nil || messageID <= 0 {
		http.Error(w, "invalid Telegram message", http.StatusBadGateway)
		return
	}
	message, err := downloader.DownloadClient.GetMessageByID(parts[1], int32(messageID))
	if err != nil || message == nil {
		http.Error(w, "Telegram media unavailable", http.StatusBadGateway)
		return
	}
	media := message.Media()
	_, _, size, name, err := telegram.GetFileLocation(media)
	if err != nil || size <= 0 || size > config.MaxFileSize {
		http.Error(w, "invalid Telegram media", http.StatusBadGateway)
		return
	}

	start, end := int64(0), size-1
	status := http.StatusOK
	if value := r.Header.Get("Range"); value != "" {
		valid := false
		if strings.HasPrefix(value, "bytes=") && !strings.Contains(value, ",") {
			bounds := strings.SplitN(strings.TrimPrefix(value, "bytes="), "-", 2)
			if len(bounds) == 2 {
				if bounds[0] == "" {
					if suffix, parseErr := strconv.ParseInt(bounds[1], 10, 64); parseErr == nil && suffix > 0 {
						start = max(0, size-suffix)
						valid = true
					}
				} else if offset, parseErr := strconv.ParseInt(bounds[0], 10, 64); parseErr == nil && offset >= 0 && offset < size {
					start = offset
					if bounds[1] == "" {
						valid = true
					} else if last, parseErr := strconv.ParseInt(bounds[1], 10, 64); parseErr == nil && last >= start {
						end = min(last, size-1)
						valid = true
					}
				}
			}
		}
		if !valid {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", size))
			http.Error(w, "invalid range", http.StatusRequestedRangeNotSatisfiable)
			return
		}
		status = http.StatusPartialContent
	}

	contentType := "application/octet-stream"
	if document, ok := media.(*telegram.MessageMediaDocument); ok {
		if file, ok := document.Document.(*telegram.DocumentObj); ok {
			if strings.HasPrefix(file.MimeType, "audio/") || strings.HasPrefix(file.MimeType, "video/") {
				contentType = file.MimeType
			}
		}
	}
	if contentType == "application/octet-stream" {
		switch strings.ToLower(name[strings.LastIndex(name, ".")+1:]) {
		case "mp3":
			contentType = "audio/mpeg"
		case "m4a", "mp4":
			contentType = "audio/mp4"
		case "ogg", "opus":
			contentType = "audio/ogg"
		case "webm":
			contentType = "audio/webm"
		}
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("X-Stream-Version", telegramStreamVersion(link))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	if status == http.StatusPartialContent {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, size))
	}
	if r.Method == http.MethodHead {
		w.WriteHeader(status)
		return
	}

	const chunkSize = 512 * 1024
	for offset := start; offset <= end; {
		limit := min(offset+chunkSize, end+1)
		chunk, _, err := downloader.DownloadClient.DownloadChunkContext(r.Context(), media, int(offset), int(limit), chunkSize)
		if err != nil || len(chunk) != int(limit-offset) {
			if offset == start {
				w.Header().Del("Content-Length")
				w.Header().Del("Content-Range")
				w.Header().Set("Cache-Control", "no-store")
				http.Error(w, "Telegram media download failed", http.StatusBadGateway)
			}
			return
		}
		if offset == start {
			w.WriteHeader(status)
		}
		if _, err := w.Write(chunk); err != nil {
			return
		}
		offset = limit
	}
}
