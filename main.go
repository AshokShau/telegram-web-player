/*
 * TgMusicBot - Telegram Music Bot
 *  Copyright (c) 2025-2026 Ashok Shau
 *
 *  Licensed under GNU GPL v3
 *  See https://github.com/AshokShau/TgMusicBot
 */

package main

import (
	"ashokshau/tg-web/internal/bot"
	"ashokshau/tg-web/internal/cleanup"
	"ashokshau/tg-web/internal/config"
	"ashokshau/tg-web/internal/db"
	"ashokshau/tg-web/internal/disk"
	"ashokshau/tg-web/internal/downloader"
	"ashokshau/tg-web/internal/webapp"
	"context"
	"path/filepath"
	"time"

	"github.com/AshokShau/gotdbot"
	"github.com/xAmarnath/gogram/telegram"
)

//go:generate go run github.com/AshokShau/gotdbot/scripts/tools

func main() {
	if err := config.LoadEnv(); err != nil {
		panic(err)
	}
	downloadsDir, err := filepath.Abs(config.DownloadsDir)
	if err != nil {
		panic(err)
	}
	diskContext, stopDisk := context.WithCancel(context.Background())
	defer stopDisk()
	disk.Start(diskContext, downloadsDir)

	if err := db.InitDatabase(); err != nil {
		panic("failed to connect database: " + err.Error())
	}

	client, err := gotdbot.NewClient(config.ApiId, config.ApiHash, config.Token, &gotdbot.ClientOpts{
		AutoRetry:         &gotdbot.AutoRetry{ChatNotFound: true, MaxFloodWait: 5 * time.Second},
		UpdateWorkers:     8,
		DatabaseDirectory: "td",
		FilesDirectory:    filepath.Join(downloadsDir, "main"),
	})
	if err != nil {
		panic("failed to create bot client: " + err.Error())
	}
	if err := client.Start(); err != nil {
		panic("failed to start bot client: " + err.Error())
	}
	botEnabled := true
	inlineFeedbackRate := int32(1)
	inlinePlaceholder := "Search for a song or paste a URL"
	if err := client.SetMySettings(&gotdbot.SetMySettingsOpts{
		SupportsGuestQueries:           &botEnabled,
		SupportsInlineQueries:          &botEnabled,
		InlineQueryPlaceholder:         &inlinePlaceholder,
		InlineFeedbackShareDenominator: &inlineFeedbackRate,
		CanJoinGroups:                  &botEnabled,
	}); err != nil {
		client.Logger.Warnf("failed to configure bot settings: %s", err)
	}
	if err := bot.ConfigureCommandMenus(client); err != nil {
		panic("failed to configure command menus: " + err.Error())
	}

	startDownloadClient(client)

	cleanupScheduler, stopCleanup := cleanup.Start(client)
	bot.LoadModules(client, cleanupScheduler.CancelChat)
	_, _ = client.SendMessage(config.LoggerId, "The bot has started!", nil)
	webapp.RegisterRoutes(client, cleanupScheduler.CancelChat)

	client.Idle()
	if downloader.DownloadClient != nil {
		_ = downloader.DownloadClient.Terminate()
	}
	stopCleanup()
	_ = db.Instance.Close()
	client.Logger.Info("The bot is shutting down...")
}

func startDownloadClient(bot *gotdbot.Client) {
	if config.DlBotToken == "" {
		return
	}
	client, err := telegram.NewClient(telegram.ClientConfig{
		AppID: config.ApiId, AppHash: config.ApiHash,
		MemorySession: true, DisableCache: true, NoUpdates: true,
	})
	if err != nil {
		bot.Logger.Warnf("failed to create download client: %s", err)
		return
	}
	if _, err := client.Conn(); err != nil {
		bot.Logger.Warnf("failed to connect download client: %s", err)
		_ = client.Terminate()
		return
	}
	if err := client.LoginBot(config.DlBotToken); err != nil {
		bot.Logger.Warnf("failed to start download client: %s", err)
		_ = client.Terminate()
		return
	}
	downloader.DownloadClient = client
}
