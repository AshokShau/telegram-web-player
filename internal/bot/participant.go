/*
 * TgMusicBot - Telegram Music Bot
 *  Copyright (c) 2025-2026 Ashok Shau
 *
 *  Licensed under GNU GPL v3
 */

package bot

import (
	"ashokshau/tg-web/internal/cache"
	"ashokshau/tg-web/internal/config"
	"ashokshau/tg-web/internal/db"
	"ashokshau/tg-web/internal/webapp"
	"fmt"
	"html"

	"github.com/AshokShau/gotdbot"
)

// handleParticipant tracks the bot's membership in private chats and groups.
func handleParticipant(client *gotdbot.Client, update *gotdbot.UpdateChatMember) error {
	if update == nil || update.OldChatMember == nil || update.NewChatMember == nil || update.NewChatMember.MemberId == nil {
		return gotdbot.EndGroups
	}

	chatID := update.ChatId
	memberID := SenderID(update.NewChatMember.MemberId)
	oldStatus := update.OldChatMember.Status
	newStatus := update.NewChatMember.Status
	if memberID == 0 || newStatus == nil {
		return gotdbot.EndGroups
	}

	wasActive := isActiveBotStatus(oldStatus)
	isActive := isActiveBotStatus(newStatus)
	botID := client.Me().Id

	// Private member updates report when a user blocks or unblocks the bot.
	if chatID > 0 {
		if memberID != botID {
			return gotdbot.EndGroups
		}
		switch {
		case !isActive:
			if err := db.Instance.RemoveUser(chatID); err != nil {
				client.Logger.Error("Failed to remove blocked user", "user_id", chatID, "error", err)
			}
			if wasActive {
				sendLog(client, fmt.Sprintf("#USER_BLOCKED\n<b>User:</b> %s", actorMention(chatID)))
			}
		case !wasActive:
			if err := db.Instance.AddUser(chatID); err != nil {
				client.Logger.Error("Failed to save unblocked user", "user_id", chatID, "error", err)
			}
			sendLog(client, fmt.Sprintf("#USER_RETURNED\n<b>User:</b> %s", actorMention(chatID)))
		}
		return gotdbot.EndGroups
	}
	if chatID == 0 {
		return gotdbot.EndGroups
	}

	cache.UpdateAdminCache(chatID, update.NewChatMember)
	if memberID != botID {
		return gotdbot.EndGroups
	}
	if err := syncGroupAdminCommands(client, chatID, newStatus); err != nil {
		client.Logger.Warn("Failed to update group administrator commands", "chat_id", chatID, "error", err)
	}

	// Removal must be handled before GetChat, which can fail after access is lost.
	if !isActive {
		cache.ClearAdminCache(chatID)
		if wasActive {
			webapp.StopPlayback(client, chatID)
		}
		if err := db.Instance.RemoveChat(chatID); err != nil {
			client.Logger.Error("Failed to remove departed bot chat", "chat_id", chatID, "error", err)
		}
		if wasActive {
			sendLog(client, fmt.Sprintf("#CHAT_REMOVED\n<b>Chat ID:</b> <code>%d</code>\n<b>Removed by:</b> %s", chatID, actorMention(update.ActorUserId)))
		}
		return gotdbot.EndGroups
	}

	hasDeleteRights := false
	if admin, ok := newStatus.(*gotdbot.ChatMemberStatusAdministrator); ok && admin.Rights != nil {
		hasDeleteRights = admin.Rights.CanDeleteMessages
	}
	if !hasDeleteRights && db.Instance.GetCmdDelete(chatID) {
		if err := db.Instance.SetCmdDelete(chatID, false); err != nil {
			client.Logger.Warn("Failed to disable cmd_delete after bot permission change", "chat_id", chatID, "error", err)
		}
	}

	chat, err := client.GetChat(chatID)
	if err != nil || chat == nil {
		client.Logger.Warn("Failed to check member update chat type", "chat_id", chatID, "error", err)
		return gotdbot.EndGroups
	}
	if kind, ok := chat.Type.(*gotdbot.ChatTypeSupergroup); ok {
		if kind.IsChannel {
			if err = db.Instance.RemoveChat(chatID); err != nil {
				client.Logger.Warn("Failed to remove channel from chat DB", "chat_id", chatID, "error", err)
			}
			return gotdbot.EndGroups
		}
		group, err := client.GetSupergroup(kind.SupergroupId)
		if err != nil || group == nil {
			client.Logger.Warn("Failed to fetch supergroup", "chat_id", chatID, "error", err)
			return gotdbot.EndGroups
		}
		if group.IsDirectMessagesGroup {
			_ = client.LeaveChat(chatID)
			return gotdbot.EndGroups
		}
	}

	if err = db.Instance.AddChat(chatID); err != nil {
		client.Logger.Error("Failed to save joined bot chat", "chat_id", chatID, "error", err)
	}

	if !wasActive {
		sendLog(client, fmt.Sprintf("#NEW_CHAT\n<b>Chat:</b> %s (<code>%d</code>)\n<b>Added by:</b> %s", html.EscapeString(chat.Title), chatID, actorMention(update.ActorUserId)))
	}
	return gotdbot.EndGroups
}

func sendLog(client *gotdbot.Client, text string) {
	if config.LoggerId == 0 {
		return
	}
	if _, err := client.SendMessage(config.LoggerId, text, &gotdbot.SendMessageOpts{ParseMode: gotdbot.ParseModeHTML}); err != nil {
		client.Logger.Warn("Failed to send membership log", "error", err)
	}
}

func actorMention(userID int64) string {
	if userID <= 0 {
		return "unknown user"
	}
	return fmt.Sprintf("<a href=\"tg://user?id=%d\">user %d</a>", userID, userID)
}

func isActiveBotStatus(status gotdbot.ChatMemberStatus) bool {
	switch member := status.(type) {
	case *gotdbot.ChatMemberStatusCreator:
		return member.IsMember
	case *gotdbot.ChatMemberStatusAdministrator, *gotdbot.ChatMemberStatusMember:
		return true
	case *gotdbot.ChatMemberStatusRestricted:
		return member.IsMember
	default:
		return false
	}
}

// isAdmin reports whether a ChatMemberStatus is admin-level.
func isAdmin(status gotdbot.ChatMemberStatus) bool {
	switch status.(type) {
	case *gotdbot.ChatMemberStatusAdministrator, *gotdbot.ChatMemberStatusCreator:
		return true
	default:
		return false
	}
}
