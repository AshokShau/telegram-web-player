/*
 * TgMusicBot - Telegram Music Bot
 *  Copyright (c) 2025-2026 Ashok Shau
 *
 *  Licensed under GNU GPL v3
 *  See https://github.com/AshokShau/TgMusicBot
 */

package downloader

import (
	"ashokshau/tg-web/internal/disk"
	"ashokshau/tg-web/internal/utils"
	"fmt"
	"net/url"
	"strings"

	td "github.com/AshokShau/gotdbot"
)

func DlCachedTrack(cached *utils.PlayerCache, bot *td.Client, message *td.Message) (path string, err error) {
	if cached.Platform != utils.Telegram && !ValidPlaybackURL(cached.Platform, cached.URL) {
		return "", fmt.Errorf("unsupported playback source")
	}
	finished := disk.Downloading()
	defer func() {
		if err == nil {
			disk.Fresh(path)
		}
		finished()
	}()

	if cached.Platform == utils.Telegram {
		if message != nil {
			path, err = downloadTelegramMessage(message, bot)
		} else {
			path, err = downloadTelegramFile(cached, bot)
		}
	} else {
		path, err = downloadViaWrapper(cached, bot)
	}

	if err != nil || path == "" || strings.HasPrefix(path, "http://") || strings.HasPrefix(path, "https://") {
		return path, err
	}
	if cached.Platform == utils.Telegram {
		if cover := embeddedCoverURL(path); cover != "" {
			cached.Thumbnail = cover
		}
	}

	return playbackPath(path)
}

// Playback URLs must belong to a supported media service, including when
// their platform came from a client or a saved playlist.
func ValidPlaybackURL(platform, raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return false
	}
	if platform == utils.YouTube {
		for _, pattern := range youtubePatterns {
			if pattern.MatchString(raw) {
				return true
			}
		}
		return false
	}
	pattern, ok := apiPatterns[platform]
	return ok && pattern.MatchString(raw)
}

func downloadViaWrapper(cached *utils.PlayerCache, bot *td.Client) (string, error) {
	wrapper := NewDlWrapper(cached.URL)
	if !wrapper.IsValid() {
		return "", fmt.Errorf("invalid cached URL: %s", cached.URL)
	}

	track, err := wrapper.GetTrack()
	if err != nil {
		return "", fmt.Errorf("get track info: %w", err)
	}

	path, err := wrapper.DownloadTrack(track, cached.IsVideo)
	if err != nil {
		return "", err
	}

	if match := utils.TelegramMessageRegex.FindStringSubmatch(path); match != nil {
		if DownloadClient != nil && match[1] != "" {
			return path, nil
		}
		return downloadFromTelegramMessage(bot, path)
	}

	return path, nil
}

func downloadTelegramFile(cached *utils.PlayerCache, bot *td.Client) (string, error) {
	file, err := bot.GetRemoteFile(cached.TrackID, nil)
	if err != nil {
		return "", err
	}
	if file == nil {
		return "", fmt.Errorf("Telegram file was not found")
	}

	d, err := file.Download(bot, 1, &td.DownloadFileOpts{Synchronous: true})
	if err != nil {
		return "", err
	}
	if d == nil || d.Local == nil || d.Local.Path == "" {
		return "", fmt.Errorf("Telegram download returned no local file")
	}

	return d.Local.Path, nil
}

func downloadFromTelegramMessage(bot *td.Client, msgURL string) (string, error) {
	msg, err := utils.GetMessage(bot, msgURL)
	if err != nil {
		return "", fmt.Errorf("get telegram message: %w", err)
	}
	return downloadTelegramMessage(msg, bot)
}

func downloadTelegramMessage(msg *td.Message, bot *td.Client) (string, error) {
	if msg == nil {
		return "", fmt.Errorf("Telegram message was not found")
	}
	file, err := msg.Download(bot, 1, &td.DownloadFileOpts{Synchronous: true})
	if err != nil {
		return "", err
	}

	if file == nil || file.Local == nil || file.Local.Path == "" {
		return "", fmt.Errorf("failed to download file from Telegram message")
	}

	return file.Local.Path, nil
}
