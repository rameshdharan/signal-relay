package signalcli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/google/uuid"
	"github.com/signal-relay/signal-relay/internal/store"
)

// MediaSaver abstracts saving incoming attachment bytes to content-addressed storage.
type MediaSaver interface {
	SaveBytes(data []byte, contentTypeHint, filename string) (SavedMedia, error)
	SaveReader(r io.Reader, contentTypeHint, filename string) (SavedMedia, error)
}

type SavedMedia struct {
	LocalPath   string
	SHA256      string
	Size        int64
	ContentType string
}

// EventBroadcaster publishes persisted and ephemeral real-time events to WebSocket clients.
type EventBroadcaster interface {
	Publish(ctx context.Context, eventType string, data any) error
	BroadcastEphemeral(eventType string, data any)
}

// PushNotifier sends Web Push notifications for incoming messages.
type PushNotifier interface {
	NotifyIncomingMessage(ctx context.Context, conv store.Conversation, msg store.Message)
}

// FetchedPreview is the normalized result from an oEmbed / OpenGraph link preview fetch.
type FetchedPreview struct {
	URL         string
	Title       string
	Description string
	SiteName    string
	AuthorName  string
	OEmbedType  string
	ImagePath   string
	ImageWidth  *int
	ImageHeight *int
}

// LinkPreviewResolver extracts URLs and fetches oEmbed / OpenGraph previews.
type LinkPreviewResolver interface {
	ExtractURL(text string) string
	Resolve(ctx context.Context, rawURL string) (FetchedPreview, error)
}

type Ingestor struct {
	store    *store.Store
	rpc      RPC
	media    MediaSaver
	hub      EventBroadcaster
	push     PushNotifier
	previews LinkPreviewResolver
	logger   *slog.Logger
}

func (in *Ingestor) SetLinkPreviewResolver(r LinkPreviewResolver) {
	in.previews = r
}

func NewIngestor(st *store.Store, rpc RPC, media MediaSaver, hub EventBroadcaster, push PushNotifier, logger *slog.Logger) *Ingestor {
	if logger == nil {
		logger = slog.Default()
	}
	return &Ingestor{
		store:  st,
		rpc:    rpc,
		media:  media,
		hub:    hub,
		push:   push,
		logger: logger,
	}
}

// SyncContactsAndGroups pulls contacts and groups from signal-cli and upserts them into SQLite.
func (in *Ingestor) SyncContactsAndGroups(ctx context.Context) error {
	if in.rpc == nil || !in.rpc.IsConnected() {
		return ErrNotConnected
	}

	// Ensure account is discovered if not already set
	if in.rpc.Account() == "" {
		accounts, err := in.rpc.ListAccounts(ctx)
		if err == nil && len(accounts) > 0 && accounts[0].Number != "" {
			in.rpc.SetAccount(accounts[0].Number)
			_ = in.store.SetMeta(ctx, "linked_account", accounts[0].Number)
		}
	}
	selfAccount := in.rpc.Account()
	if selfAccount == "" {
		return nil
	}

	// Upsert self contact first
	selfContact, err := in.store.UpsertContact(ctx, store.Contact{
		PhoneNumber: selfAccount,
		IsSelf:      true,
	})
	if err != nil {
		in.logger.Warn("upsert self contact", "err", err)
	}

	type avatarTask struct {
		contactID  string
		recipient  string
		groupID    string
	}
	var avatarTasks []avatarTask

	contacts, err := in.rpc.ListContacts(ctx)
	if err != nil {
		return fmt.Errorf("listContacts: %w", err)
	}
	for _, rc := range contacts {
		if rc.UUID == "" && rc.Number == "" {
			continue
		}
		isSelf := rc.Number != "" && rc.Number == selfAccount
		c, err := in.store.UpsertContact(ctx, store.Contact{
			UUID:        rc.UUID,
			PhoneNumber: rc.Number,
			Username:    rc.Username,
			ContactName: rc.EffectiveContactName(),
			ProfileName: rc.EffectiveProfileName(),
			IsSelf:      isSelf,
		})
		if err != nil {
			in.logger.Warn("upsert contact", "number", rc.Number, "uuid", rc.UUID, "err", err)
			continue
		}
		if isSelf {
			selfContact = c
		}
		if target := firstNonEmpty(rc.Number, rc.UUID); target != "" {
			avatarTasks = append(avatarTasks, avatarTask{contactID: c.ID, recipient: target})
		}
	}

	// Ensure Note to Self conversation exists if self contact is known
	if selfContact.ID != "" {
		_, _ = in.store.UpsertConversation(ctx, store.Conversation{
			ID:    selfContact.ID,
			Type:  "note_to_self",
			Title: "Note to Self",
		})
	}

	groups, err := in.rpc.ListGroups(ctx)
	if err != nil {
		return fmt.Errorf("listGroups: %w", err)
	}
	for _, g := range groups {
		if g.ID == "" || !g.IsMember {
			continue
		}
		title := g.Name
		if title == "" {
			title = "Unnamed Group"
		}
		if _, err := in.store.UpsertConversation(ctx, store.Conversation{
			ID:    g.ID,
			Type:  "group",
			Title: title,
		}); err != nil {
			in.logger.Warn("upsert group conversation", "groupId", g.ID, "err", err)
			continue
		}
		avatarTasks = append(avatarTasks, avatarTask{groupID: g.ID})

		adminSet := map[string]bool{}
		for _, a := range g.Admins {
			if a.UUID != "" {
				adminSet[a.UUID] = true
			}
			if a.Number != "" {
				adminSet[a.Number] = true
			}
		}

		members := make([]store.GroupMember, 0, len(g.Members))
		for _, m := range g.Members {
			if m.UUID == "" && m.Number == "" {
				continue
			}
			c, err := in.store.UpsertContact(ctx, store.Contact{
				UUID:        m.UUID,
				PhoneNumber: m.Number,
			})
			if err != nil {
				continue
			}
			role := "member"
			if adminSet[m.UUID] || adminSet[m.Number] {
				role = "admin"
			}
			members = append(members, store.GroupMember{
				ConversationID: g.ID,
				ContactID:      c.ID,
				Role:           role,
			})
		}
		if err := in.store.SetGroupMembers(ctx, g.ID, members); err != nil {
			in.logger.Warn("set group members", "groupId", g.ID, "err", err)
		}
	}

	// Fetch contact & group avatars concurrently (best-effort, bounded concurrency)
	if in.media != nil && len(avatarTasks) > 0 {
		sem := make(chan struct{}, 6)
		var wg sync.WaitGroup
		for _, task := range avatarTasks {
			task := task
			wg.Add(1)
			go func() {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-ctx.Done():
					return
				}

				actx, cancel := context.WithTimeout(ctx, 5*time.Second)
				defer cancel()

				var data []byte
				if task.groupID != "" {
					data, _ = in.rpc.GetAvatar(actx, "", "", task.groupID)
				} else {
					data, _ = in.rpc.GetAvatar(actx, "", task.recipient, "")
					if len(data) == 0 {
						data, _ = in.rpc.GetAvatar(actx, task.recipient, "", "")
					}
				}
				if len(data) == 0 {
					return
				}
				saved, err := in.media.SaveBytes(data, "", "avatar.jpg")
				if err != nil {
					return
				}
				if task.groupID != "" {
					if err := in.store.SetConversationAvatar(actx, task.groupID, saved.LocalPath); err == nil {
						if conv, err := in.store.GetConversation(actx, task.groupID); err == nil {
							in.publish(actx, "conversation.updated", conv)
						}
					}
				} else if task.contactID != "" {
					if err := in.store.SetContactAvatar(actx, task.contactID, saved.LocalPath); err == nil {
						if conv, err := in.store.GetConversation(actx, task.contactID); err == nil {
							in.publish(actx, "conversation.updated", conv)
						}
					}
				}
			}()
		}
		wg.Wait()
	}

	return nil
}

// HandleReceive processes a single JSON-RPC receive notification from signal-cli.
func (in *Ingestor) HandleReceive(ctx context.Context, notif ReceiveNotification) error {
	env := notif.Envelope
	account := notif.Account
	if account == "" && in.rpc != nil {
		account = in.rpc.Account()
	}

	// Resolve source contact
	sourcePhone := env.SourceNumber
	if sourcePhone == "" && strings.HasPrefix(env.Source, "+") {
		sourcePhone = env.Source
	}
	sourceUUID := env.SourceUUID
	if sourceUUID == "" && env.Source != "" && !strings.HasPrefix(env.Source, "+") {
		sourceUUID = env.Source
	}

	var sender store.Contact
	if sourceUUID != "" || sourcePhone != "" {
		isSelf := account != "" && sourcePhone == account
		var err error
		sender, err = in.store.UpsertContact(ctx, store.Contact{
			UUID:        sourceUUID,
			PhoneNumber: sourcePhone,
			ProfileName: env.SourceName,
			IsSelf:      isSelf,
		})
		if err != nil {
			in.logger.Warn("upsert sender contact", "err", err)
		}
	}

	// 1. Typing indicator
	if env.TypingMessage != nil {
		convID := sender.ID
		if env.TypingMessage.GroupID != "" {
			convID = env.TypingMessage.GroupID
		}
		if convID != "" && in.hub != nil {
			in.hub.BroadcastEphemeral("typing", map[string]any{
				"conversation_id": convID,
				"sender_id":       sender.ID,
				"sender_name":     sender.DisplayName(),
				"action":          strings.ToUpper(env.TypingMessage.Action),
				"timestamp":       env.TypingMessage.Timestamp,
			})
		}
	}

	// 2. Delivery / Read / Viewed receipt for outgoing messages
	if env.ReceiptMessage != nil && len(env.ReceiptMessage.Timestamps) > 0 {
		status := ""
		switch {
		case env.ReceiptMessage.IsViewed:
			status = "viewed"
		case env.ReceiptMessage.IsRead:
			status = "read"
		case env.ReceiptMessage.IsDelivery:
			status = "delivered"
		}
		if status != "" {
			updated, err := in.store.UpdateDeliveryStatus(ctx, env.ReceiptMessage.Timestamps, status)
			if err != nil {
				return err
			}
			for _, m := range updated {
				in.publish(ctx, "message.updated", m)
			}
		}
	}

	// 3. Edit message
	if env.EditMessage != nil && env.EditMessage.DataMessage != nil {
		if err := in.handleEditMessage(ctx, sender, false, "", "", env.Timestamp, env.EditMessage); err != nil {
			in.logger.Warn("handle edit message", "err", err)
		}
	}

	// 4. Incoming DataMessage
	if env.DataMessage != nil {
		if err := in.handleDataMessage(ctx, sender, false, "", "", env.Timestamp, env.DataMessage); err != nil {
			return err
		}
	}

	// 5. SyncMessage (sent from phone / Signal Desktop, or read sync)
	if env.SyncMessage != nil {
		if env.SyncMessage.SentMessage != nil {
			sm := env.SyncMessage.SentMessage
			destPhone := sm.DestinationNumber
			if destPhone == "" && strings.HasPrefix(sm.Destination, "+") {
				destPhone = sm.Destination
			}
			destUUID := sm.DestinationUUID
			if destUUID == "" && sm.Destination != "" && !strings.HasPrefix(sm.Destination, "+") {
				destUUID = sm.Destination
			}
			if sm.EditMessage != nil && sm.EditMessage.DataMessage != nil {
				if sm.EditMessage.DataMessage.GroupInfo == nil && sm.GroupInfo != nil {
					sm.EditMessage.DataMessage.GroupInfo = sm.GroupInfo
				}
				if err := in.handleEditMessage(ctx, sender, true, destUUID, destPhone, sm.Timestamp, sm.EditMessage); err != nil {
					in.logger.Warn("handle sync edit message", "err", err)
				}
			} else {
				dm := &DataMessage{
					Timestamp:        sm.Timestamp,
					Message:          sm.Message,
					ExpiresInSeconds: sm.ExpiresInSeconds,
					ViewOnce:         sm.ViewOnce,
					GroupInfo:        sm.GroupInfo,
					Attachments:      sm.Attachments,
					Quote:            sm.Quote,
					Reaction:         sm.Reaction,
					RemoteDelete:     sm.RemoteDelete,
					Mentions:         sm.Mentions,
					Previews:         sm.Previews,
				}
				if err := in.handleDataMessage(ctx, sender, true, destUUID, destPhone, sm.Timestamp, dm); err != nil {
					return err
				}
			}
		}

		if len(env.SyncMessage.ReadMessages) > 0 {
			timestamps := make([]int64, 0, len(env.SyncMessage.ReadMessages))
			for _, rm := range env.SyncMessage.ReadMessages {
				if rm.Timestamp > 0 {
					timestamps = append(timestamps, rm.Timestamp)
				}
			}
			convIDs, err := in.store.ClearUnreadForSyncRead(ctx, timestamps)
			if err != nil {
				return err
			}
			for _, cid := range convIDs {
				in.publish(ctx, "conversation.read", map[string]any{
					"conversation_id": cid,
					"unread_count":    0,
				})
			}
		}
	}

	return nil
}

func (in *Ingestor) handleDataMessage(
	ctx context.Context,
	sender store.Contact,
	isOutgoing bool,
	destUUID, destPhone string,
	envelopeTS int64,
	dm *DataMessage,
) error {
	ts := dm.Timestamp
	if ts == 0 {
		ts = envelopeTS
	}
	if ts == 0 {
		ts = time.Now().UnixMilli()
	}

	// Determine target conversation
	var convID, convType, convTitle string
	var rpcRecipient, rpcGroupID string

	if dm.GroupInfo != nil && dm.GroupInfo.GroupID != "" {
		convID = dm.GroupInfo.GroupID
		convType = "group"
		convTitle = dm.GroupInfo.GroupName
		rpcGroupID = dm.GroupInfo.GroupID
	} else if isOutgoing {
		// Direct message sent from another of our devices (or echoed back)
		destContact, err := in.store.UpsertContact(ctx, store.Contact{
			UUID:        destUUID,
			PhoneNumber: destPhone,
		})
		if err != nil {
			// Might be note-to-self if destination matches self or is empty
			if sender.ID == "" {
				return nil
			}
			destContact = sender
		}
		convID = destContact.ID
		if destContact.ID == sender.ID || destContact.IsSelf {
			convType = "note_to_self"
			convTitle = "Note to Self"
		} else {
			convType = "direct"
			convTitle = destContact.DisplayName()
		}
		rpcRecipient = firstNonEmpty(destContact.PhoneNumber, destContact.UUID, destContact.ID)
	} else {
		if sender.ID == "" {
			return nil
		}
		convID = sender.ID
		if sender.IsSelf {
			convType = "note_to_self"
			convTitle = "Note to Self"
		} else {
			convType = "direct"
			convTitle = sender.DisplayName()
		}
		rpcRecipient = firstNonEmpty(sender.PhoneNumber, sender.UUID, sender.ID)
	}

	conv, err := in.store.UpsertConversation(ctx, store.Conversation{
		ID:    convID,
		Type:  convType,
		Title: convTitle,
	})
	if err != nil {
		return fmt.Errorf("upsert conversation %s: %w", convID, err)
	}

	// Sub-case A: Reaction
	if dm.Reaction != nil && dm.Reaction.TargetSentTimestamp > 0 {
		targetMsg, err := in.store.GetMessageByTimestamp(ctx, convID, dm.Reaction.TargetSentTimestamp)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil
			}
			return err
		}
		actorID := sender.ID
		if actorID == "" {
			if self, err := in.store.GetSelfContact(ctx); err == nil {
				actorID = self.ID
			}
		}
		if dm.Reaction.IsRemove {
			if err := in.store.DeleteReaction(ctx, targetMsg.ID, actorID); err != nil {
				return err
			}
		} else {
			if err := in.store.UpsertReaction(ctx, store.Reaction{
				MessageID: targetMsg.ID,
				SenderID:  actorID,
				Emoji:     dm.Reaction.Emoji,
				CreatedAt: ts,
			}); err != nil {
				return err
			}
		}
		updatedMsg, err := in.store.GetMessage(ctx, targetMsg.ID)
		if err == nil {
			in.publish(ctx, "reaction.updated", map[string]any{
				"conversation_id": convID,
				"message_id":      updatedMsg.ID,
				"reactions":       updatedMsg.Reactions,
			})
		}
		return nil
	}

	// Sub-case B: Remote Delete
	if dm.RemoteDelete != nil && dm.RemoteDelete.Timestamp > 0 {
		updatedMsg, err := in.store.MarkMessageDeleted(ctx, convID, dm.RemoteDelete.Timestamp)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil
			}
			return err
		}
		in.publish(ctx, "message.updated", updatedMsg)
		return nil
	}

	// Ignore empty control messages (no text, no attachments)
	if dm.Message == "" && len(dm.Attachments) == 0 {
		return nil
	}

	senderID := sender.ID
	if senderID == "" && isOutgoing {
		if self, err := in.store.GetSelfContact(ctx); err == nil {
			senderID = self.ID
		} else if in.rpc != nil {
			senderID = in.rpc.Account()
		}
	}

	bodyText := dm.Message
	if len(dm.Mentions) > 0 && bodyText != "" {
		bodyText = in.resolveIncomingMentions(ctx, bodyText, dm.Mentions)
	}

	msgModel := store.Message{
		ConversationID:   convID,
		SignalTimestamp:  ts,
		SenderID:         senderID,
		IsOutgoing:       isOutgoing,
		Body:             bodyText,
		DeliveryStatus:   "sent",
		ExpiresInSeconds: dm.ExpiresInSeconds,
		CreatedAt:        ts,
	}
	if dm.Quote != nil && dm.Quote.ID > 0 {
		qts := dm.Quote.ID
		msgModel.QuoteTimestamp = &qts
		msgModel.QuoteAuthorID = firstNonEmpty(dm.Quote.AuthorUUID, dm.Quote.AuthorNumber, dm.Quote.Author)
		msgModel.QuoteBody = dm.Quote.Text
	}

	persisted, inserted, err := in.store.UpsertMessage(ctx, msgModel)
	if err != nil {
		return fmt.Errorf("upsert message: %w", err)
	}

	// Save attachments if any (only if newly inserted or not yet stored on this message)
	if len(dm.Attachments) > 0 && len(persisted.Attachments) == 0 && in.media != nil {
		for _, att := range dm.Attachments {
			saved, err := in.fetchAndSaveAttachment(ctx, att, rpcRecipient, rpcGroupID)
			if err != nil {
				in.logger.Warn("save incoming attachment failed", "attId", att.ID, "err", err)
				continue
			}
			attID := uuid.NewString()
			filename := att.Filename
			if filename == "" {
				filename = filepath.Base(att.StoredFilename)
				if filename == "." || filename == "/" {
					filename = att.ID
				}
			}
			if err := in.store.AddAttachment(ctx, store.Attachment{
				ID:                 attID,
				MessageID:          persisted.ID,
				SignalAttachmentID: att.ID,
				ContentType:        saved.ContentType,
				Filename:           filename,
				Size:               saved.Size,
				Width:              att.Width,
				Height:             att.Height,
				VoiceNote:          att.VoiceNote,
				LocalPath:          saved.LocalPath,
				SHA256:             saved.SHA256,
				CreatedAt:          ts,
			}); err != nil {
				in.logger.Warn("persist attachment metadata", "err", err)
			}
		}
		if refreshed, err := in.store.GetMessage(ctx, persisted.ID); err == nil {
			persisted = refreshed
		}
	}

	// Save Signal-provided link previews if any
	if len(dm.Previews) > 0 && len(persisted.Previews) == 0 {
		for _, pv := range dm.Previews {
			if pv.URL == "" {
				continue
			}
			var imgPath string
			var imgW, imgH *int
			if pv.Image != nil && in.media != nil {
				if saved, err := in.fetchAndSaveAttachment(ctx, *pv.Image, rpcRecipient, rpcGroupID); err == nil {
					imgPath = saved.LocalPath
					imgW = pv.Image.Width
					imgH = pv.Image.Height
				}
			}
			_ = in.store.AddLinkPreview(ctx, store.LinkPreview{
				ID:          uuid.NewString(),
				MessageID:   persisted.ID,
				URL:         pv.URL,
				Title:       pv.Title,
				Description: pv.Description,
				ImagePath:   imgPath,
				ImageWidth:  imgW,
				ImageHeight: imgH,
				CreatedAt:   ts,
			})
		}
		if refreshed, err := in.store.GetMessage(ctx, persisted.ID); err == nil {
			persisted = refreshed
		}
	}

	// Refresh conversation after message insert
	if updatedConv, err := in.store.GetConversation(ctx, convID); err == nil {
		conv = updatedConv
	}

	if inserted {
		in.publish(ctx, "message.created", persisted)
		in.publish(ctx, "conversation.updated", conv)
		if !isOutgoing && in.push != nil {
			go in.push.NotifyIncomingMessage(context.Background(), conv, persisted)
		}
		// Asynchronously expand link previews for messages containing URLs that didn't include a Signal preview
		if len(persisted.Previews) == 0 && in.previews != nil && persisted.Body != "" {
			if linkURL := in.previews.ExtractURL(persisted.Body); linkURL != "" {
				msgID := persisted.ID
				go func() {
					pctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
					defer cancel()
					fp, err := in.previews.Resolve(pctx, linkURL)
					if err != nil || (fp.Title == "" && fp.Description == "" && fp.ImagePath == "") {
						return
					}
					if err := in.store.AddLinkPreview(pctx, store.LinkPreview{
						ID:          uuid.NewString(),
						MessageID:   msgID,
						URL:         fp.URL,
						Title:       fp.Title,
						Description: fp.Description,
						SiteName:    fp.SiteName,
						AuthorName:  fp.AuthorName,
						OEmbedType:  fp.OEmbedType,
						ImagePath:   fp.ImagePath,
						ImageWidth:  fp.ImageWidth,
						ImageHeight: fp.ImageHeight,
						CreatedAt:   time.Now().UnixMilli(),
					}); err != nil {
						return
					}
					if refreshed, err := in.store.GetMessage(pctx, msgID); err == nil {
						in.publish(pctx, "message.updated", refreshed)
					}
				}()
			}
		}
	} else {
		in.publish(ctx, "message.updated", persisted)
	}
	return nil
}

func (in *Ingestor) handleEditMessage(
	ctx context.Context,
	sender store.Contact,
	isOutgoing bool,
	destUUID, destPhone string,
	envelopeTS int64,
	edit *EditMessage,
) error {
	if edit == nil || edit.DataMessage == nil || edit.TargetSentTimestamp == 0 {
		return nil
	}
	convID := ""
	if edit.DataMessage.GroupInfo != nil && edit.DataMessage.GroupInfo.GroupID != "" {
		convID = edit.DataMessage.GroupInfo.GroupID
	} else if isOutgoing {
		for _, id := range []string{destUUID, destPhone} {
			if id == "" {
				continue
			}
			if c, err := in.store.GetContact(ctx, id); err == nil {
				convID = c.ID
				break
			}
		}
		if convID == "" && sender.ID != "" && destUUID == "" && destPhone == "" {
			convID = sender.ID
		}
	} else {
		convID = sender.ID
	}

	existing, err := in.store.GetMessageByTimestampAndSender(ctx, convID, edit.TargetSentTimestamp, sender.ID)
	if err != nil {
		return err
	}

	bodyText := edit.DataMessage.Message
	if len(edit.DataMessage.Mentions) > 0 && bodyText != "" {
		bodyText = in.resolveIncomingMentions(ctx, bodyText, edit.DataMessage.Mentions)
	}
	editedTS := edit.DataMessage.Timestamp
	if editedTS == 0 {
		editedTS = envelopeTS
	}
	if editedTS == 0 {
		editedTS = time.Now().UnixMilli()
	}

	updated, err := in.store.EditMessageByID(ctx, existing.ID, bodyText, editedTS)
	if err != nil {
		return err
	}
	in.publish(ctx, "message.updated", updated)
	if conv, err := in.store.GetConversation(ctx, updated.ConversationID); err == nil {
		in.publish(ctx, "conversation.updated", conv)
	}
	return nil
}

func (in *Ingestor) fetchAndSaveAttachment(ctx context.Context, att AttachmentIn, recipient, groupID string) (SavedMedia, error) {
	// 1. If signal-cli already saved the attachment on disk, read it directly.
	if att.StoredFilename != "" {
		if f, err := os.Open(att.StoredFilename); err == nil {
			defer f.Close()
			return in.media.SaveReader(f, att.ContentType, att.Filename)
		}
	}

	// 2. Fallback to getAttachment JSON-RPC call.
	if in.rpc != nil && att.ID != "" {
		data, err := in.rpc.GetAttachment(ctx, att.ID, recipient, groupID)
		if err != nil {
			return SavedMedia{}, err
		}
		return in.media.SaveBytes(data, att.ContentType, att.Filename)
	}
	return SavedMedia{}, errors.New("attachment data unavailable")
}

func (in *Ingestor) publish(ctx context.Context, eventType string, data any) {
	if in.hub == nil {
		return
	}
	if err := in.hub.Publish(ctx, eventType, data); err != nil {
		in.logger.Warn("publish event failed", "type", eventType, "err", err)
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// resolveIncomingMentions replaces Signal's U+FFFC mention placeholders (indexed in UTF-16 code units)
// with readable "@DisplayName" text, applying replacements from end to start to preserve offsets.
func (in *Ingestor) resolveIncomingMentions(ctx context.Context, body string, mentions []MentionIn) string {
	units := utf16.Encode([]rune(body))
	sorted := make([]MentionIn, len(mentions))
	copy(sorted, mentions)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Start > sorted[j].Start })

	for _, m := range sorted {
		if m.Start < 0 || m.Length <= 0 || m.Start+m.Length > len(units) {
			continue
		}
		display := ""
		for _, id := range []string{m.UUID, m.Number, m.Name} {
			if id == "" {
				continue
			}
			if c, err := in.store.GetContact(ctx, id); err == nil {
				display = c.DisplayName()
				break
			}
		}
		if display == "" {
			display = firstNonEmpty(m.Number, m.Name, m.UUID)
		}
		if display == "" {
			continue
		}
		repl := utf16.Encode([]rune("@" + display))
		next := make([]uint16, 0, len(units)-m.Length+len(repl))
		next = append(next, units[:m.Start]...)
		next = append(next, repl...)
		next = append(next, units[m.Start+m.Length:]...)
		units = next
	}
	return string(utf16.Decode(units))
}

// Helper for debugging / logging raw JSON when needed
func marshalJSONString(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
