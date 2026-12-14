/*
 * TgMusicBot - Telegram Music Bot
 *  Copyright (c) 2025-2026 Ashok Shau
 *
 *  Licensed under GNU GPL v3
 *  See https://github.com/AshokShau/telegram-web-player
 */

package webapp

import (
	"ashokshau/tg-web/internal/cache"
	"ashokshau/tg-web/internal/config"
	"ashokshau/tg-web/internal/disk"
	"ashokshau/tg-web/internal/downloader"
	"ashokshau/tg-web/internal/utils"
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"html/template"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	td "github.com/AshokShau/gotdbot"
	"golang.org/x/net/websocket"
)

//go:embed static/*
var staticFS embed.FS

var publicPages = template.Must(template.ParseFS(staticFS, "static/home.html", "static/privacy.html"))

var staticJSVersion = func() string {
	hash := sha256.New()
	err := fs.WalkDir(staticFS, "static", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".js") {
			return nil
		}
		content, err := staticFS.ReadFile(path)
		if err != nil {
			return err
		}
		_, _ = hash.Write([]byte(path))
		_, _ = hash.Write(content)
		return nil
	})
	if err != nil {
		panic(err)
	}
	return hex.EncodeToString(hash.Sum(nil)[:8])
}()

func servePublicPage(w http.ResponseWriter, r *http.Request, path, name string) {
	if r.URL.Path != path {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cross-Origin-Opener-Policy", "same-origin-allow-popups")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if err := publicPages.ExecuteTemplate(w, name, struct{ SupportURL string }{config.SupportGroup}); err != nil {
		log.Error("[WebApp] Failed to render public page", "page", name, "error", err)
	}
}

func ServeHomeHTML(w http.ResponseWriter, r *http.Request) {
	servePublicPage(w, r, "/", "home.html")
}

func ServePrivacyHTML(w http.ResponseWriter, r *http.Request) {
	servePublicPage(w, r, "/privacy", "privacy.html")
}

func ServeWebAppHTML(w http.ResponseWriter, r *http.Request) {
	content, err := staticFS.ReadFile("static/room.html")
	if err != nil {
		http.Error(w, "web app page not found", http.StatusInternalServerError)
		return
	}

	content = bytes.Replace(content, []byte(`src="/static/app.js"`), []byte(`src="/static/v`+staticJSVersion+`/app.js"`), 1)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Permissions-Policy", "microphone=*")
	_, _ = w.Write(content)
}

func streamHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	trackID := strings.TrimSpace(r.URL.Query().Get("track_id"))
	chatID, err := strconv.ParseInt(r.URL.Query().Get("chat_id"), 10, 64)
	if err != nil || chatID == 0 || trackID == "" || len(trackID) > 256 {
		http.Error(w, "invalid track or chat ID", http.StatusBadRequest)
		return
	}
	finish, status := HubInstance.beginStream(chatID, r.URL.Query().Get("session"))
	if status != 0 {
		if status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable {
			w.Header().Set("Retry-After", "60")
		}
		http.Error(w, http.StatusText(status), status)
		return
	}
	defer finish()
	if value := r.Header.Get("Range"); value != "" && (len(value) > 64 || strings.Contains(value, ",")) {
		http.Error(w, "only a single byte range is supported", http.StatusBadRequest)
		return
	}

	ctx := r.Context()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()

	timeout := time.After(6 * time.Second)

	var track *utils.PlayerCache
	for {
		track = cache.ChatCache.GetTrackIfExists(chatID, trackID)
		if track == nil {
			playing := cache.ChatCache.GetPlayingTrack(chatID)
			if playing != nil && playing.TrackID == trackID {
				track = playing
			}
		}

		if track != nil && track.FilePath != "" {
			break
		}

		select {
		case <-ctx.Done():
			return
		case <-timeout:
			if track == nil {
				http.Error(w, "track not found", http.StatusNotFound)
			} else {
				http.Error(w, "track file download timeout", http.StatusGatewayTimeout)
			}
			return
		case <-ticker.C:
		}
	}

	filePath := track.FilePath
	if strings.HasPrefix(filePath, "http://") || strings.HasPrefix(filePath, "https://") {
		http.Redirect(w, r, filePath, http.StatusFound)
		return
	}
	downloadsDir, err := filepath.Abs(config.DownloadsDir)
	if err != nil {
		http.Error(w, "invalid file path", http.StatusForbidden)
		return
	}
	absPath, err := filepath.Abs(filePath)
	if err != nil {
		http.Error(w, "invalid file path", http.StatusForbidden)
		return
	}
	rel, err := filepath.Rel(downloadsDir, absPath)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		http.Error(w, "invalid file path", http.StatusForbidden)
		return
	}
	root, err := os.OpenRoot(downloadsDir)
	if err != nil {
		http.Error(w, "track file not found on server", http.StatusNotFound)
		return
	}
	defer root.Close()
	release := disk.Hold(filePath)
	defer release()

	file, err := root.Open(rel)
	if err != nil {
		http.Error(w, "track file not found on server", http.StatusNotFound)
		return
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		http.Error(w, "track info error", http.StatusInternalServerError)
		return
	}
	if !info.Mode().IsRegular() {
		http.Error(w, "invalid track file", http.StatusForbidden)
		return
	}

	w.Header().Set("X-Stream-Version", streamVersion(filePath, info))
	w.Header().Set("Cache-Control", "private, max-age=3600")
	w.Header().Set("Accept-Ranges", "bytes")
	contentType := mime.TypeByExtension(filepath.Ext(filePath))
	switch strings.ToLower(filepath.Ext(filePath)) {
	case ".m4a", ".mp4":
		contentType = "audio/mp4"
	case ".mp3":
		contentType = "audio/mpeg"
	}
	if contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}

	http.ServeContent(w, r, info.Name(), info.ModTime(), file)
}

func RegisterRoutes(bot *td.Client, cancelCleanup func(int64)) {
	http.HandleFunc("/static/bot-avatar.jpg", botAvatar.servePhoto)
	http.HandleFunc("/thumbnail/telegram/", func(w http.ResponseWriter, r *http.Request) {
		telegramThumbnailHandler(bot, w, r)
	})
	http.Handle("/static/", staticHandler())

	http.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		websocket.Handler(func(ws *websocket.Conn) {
			handleWebSocket(bot, ws, cancelCleanup)
		}).ServeHTTP(w, r)
	})
	http.HandleFunc("/", ServeHomeHTML)
	http.HandleFunc("/privacy", ServePrivacyHTML)
	http.HandleFunc("/stream", streamHandler)
	http.HandleFunc("/room", ServeWebAppHTML)
	http.HandleFunc("/api/search", searchHandler)
	http.HandleFunc("/api/music-discovery", musicDiscoveryHandler)
	http.HandleFunc("/api/music-collection", musicCollectionHandler)
	http.HandleFunc("/api/music-artist", musicArtistHandler)
	http.HandleFunc("/api/lyrics", lyricsHandler)
	http.HandleFunc("/api/share", func(w http.ResponseWriter, r *http.Request) { prepareShareHandler(bot, w, r) })

	log.Info("[WebApp] Web App routes registered successfully")
	go http.ListenAndServe("0.0.0.0:"+config.Port, nil)
}

func staticHandler() http.Handler {
	staticSub, err := fs.Sub(staticFS, "static")
	if err != nil {
		panic(err)
	}
	files := http.StripPrefix("/static/", http.FileServer(http.FS(staticSub)))
	versionedPrefix := "/static/v" + staticJSVersion + "/"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, versionedPrefix) {
			path := strings.TrimPrefix(r.URL.Path, versionedPrefix)
			if !strings.HasSuffix(path, ".js") {
				http.NotFound(w, r)
				return
			}
			request := r.Clone(r.Context())
			request.URL.Path = "/static/" + path
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			files.ServeHTTP(w, request)
			return
		}
		if strings.HasSuffix(r.URL.Path, ".js") {
			w.Header().Set("Cache-Control", "no-store")
		}
		files.ServeHTTP(w, r)
	})
}

func searchHandler(w http.ResponseWriter, r *http.Request) {
	initDataRaw := r.URL.Query().Get("init_data")
	if initDataRaw == "" {
		initDataRaw = r.Header.Get("X-Telegram-Init-Data")
	}

	initData, valid := verifyTelegramInitData(initDataRaw, config.Token)
	if !valid || initData == nil || initData.User == nil || initData.User.ID <= 0 {
		http.Error(w, "unauthorized: valid Telegram authentication required", http.StatusUnauthorized)
		return
	}

	w.Header().Set("Access-Control-Allow-Origin", "*")
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	if query == "" {
		http.Error(w, "query parameter 'q' required", http.StatusBadRequest)
		return
	}
	if len([]rune(query)) > maxSearchLength {
		http.Error(w, "Searches can contain up to 200 characters.", http.StatusBadRequest)
		return
	}

	wrapper := downloader.NewDlWrapper(query)
	results, err := wrapper.Search()
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error":   err.Error(),
			"results": []any{},
		})
		return
	}

	var tracks []*TrackData
	if results != nil && len(results.Results) > 0 {
		for _, t := range results.Results {
			if !allowedTrackDuration(t.Duration) {
				continue
			}
			tracks = append(tracks, &TrackData{
				ID:        t.Id,
				Title:     t.Title,
				Artist:    t.Channel,
				Duration:  t.Duration,
				Thumbnail: t.Thumbnail,
				Platform:  t.Platform,
				URL:       t.Url,
			})
		}
	}

	w.Header().Set("Content-Type", "application/json")
	response := map[string]any{"results": tracks, "maxDuration": config.SongDurationLimit}
	_ = json.NewEncoder(w).Encode(response)
}
