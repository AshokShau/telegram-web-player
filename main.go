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
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/AshokShau/gotdbot"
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

	if err = db.InitDatabase(); err != nil {
		panic("failed to connect database: " + err.Error())
	}

	tdDir := "td"
	_ = os.Remove(tdDir)
	manager := gotdbot.NewClientManager("")
	key := strings.SplitN(config.Token, ":", 2)[1]
	clientConfig := &gotdbot.ClientOpts{
		DatabaseDirectory:     tdDir,
		FilesDirectory:        filepath.Join(downloadsDir, "main"),
		UseFileDatabase:       true,
		UseChatInfoDatabase:   true,
		UseMessageDatabase:    false,
		DatabaseEncryptionKey: key,
		DropPendingUpdates:    true,
		UpdateWorkers:         16,
		UpdateQueueSize:       1000,
		ParseMode:             gotdbot.ParseModeHTML,
		AutoRetry: &gotdbot.AutoRetry{
			ChatNotFound:    true,
			MessageNotFound: true,
			MaxFloodWait:    time.Second * 5,
		},
	}

	client, err := manager.RegisterClient(config.ApiId, config.ApiHash, config.Token, clientConfig)
	if err != nil {
		panic("failed to register client: " + err.Error())
	}

	botEnabled := true
	inlineFeedbackRate := int32(1)
	inlinePlaceholder := "Search for a song or paste a URL"
	if err = client.SetMySettings(&gotdbot.SetMySettingsOpts{
		SupportsInlineQueries:          &botEnabled,
		InlineQueryPlaceholder:         &inlinePlaceholder,
		InlineFeedbackShareDenominator: &inlineFeedbackRate,
		CanJoinGroups:                  &botEnabled,
	}); err != nil {
		client.Logger.Warnf("failed to configure bot settings: %s", err)
	}

	if err = bot.ConfigureCommandMenus(client); err != nil {
		client.Logger.Warnf("failed to configure command menus: %s", err)
	}

	if config.DlBotToken != "" {
		dlClientConfig := gotdbot.DefaultClientConfig()
		dlClientConfig.AutoRetry = &gotdbot.AutoRetry{
			ChatNotFound: true,
		}
		dlClientConfig.DatabaseDirectory = tdDir + "_dl"
		dlClientConfig.FilesDirectory = filepath.Join(downloadsDir, "dl")
		_ = os.Remove(dlClientConfig.DatabaseDirectory)

		dlClient, err := manager.RegisterClient(config.ApiId, config.ApiHash, config.DlBotToken, dlClientConfig)
		if err != nil {
			client.Logger.Warnf("failed to register dl client: %s", err.Error())
			downloader.DlBot = client
		} else {
			downloader.DlBot = dlClient
			dlClient.Logger.Infof("dl client registered")
		}
	}

	cleanupScheduler, stopCleanup := cleanup.Start(client)
	bot.LoadModules(client, cleanupScheduler.CancelChat)
	_, _ = client.SendMessage(config.LoggerId, "The bot has started!", nil)
	webapp.RegisterRoutes(client, cleanupScheduler.CancelChat)

	manager.Idle()
	stopCleanup()
	_ = db.Instance.Close()
	client.Logger.Info("The bot is shutting down...")
}
