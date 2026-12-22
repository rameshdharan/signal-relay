package store

import (
	"context"
	"path/filepath"
	"testing"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestMigrationIdempotency(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "idem.db")
	s1, err := Open(dbPath)
	if err != nil {
		t.Fatalf("first open: %v", err)
	}
	if err := s1.SetMeta(context.Background(), "foo", "bar"); err != nil {
		t.Fatalf("SetMeta: %v", err)
	}
	_ = s1.Close()

	s2, err := Open(dbPath)
	if err != nil {
		t.Fatalf("second open: %v", err)
	}
	defer s2.Close()
	val, err := s2.GetMeta(context.Background(), "foo")
	if err != nil || val != "bar" {
		t.Fatalf("expected bar, got %q (err=%v)", val, err)
	}
}

func TestContactMergePhoneAndUUID(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	// 1. Insert phone-only contact & direct conversation & message
	c1, err := st.UpsertContact(ctx, Contact{
		PhoneNumber: "+15551234567",
		ProfileName: "Alice",
	})
	if err != nil {
		t.Fatalf("UpsertContact phone-only: %v", err)
	}
	if c1.ID != "+15551234567" {
		t.Fatalf("expected phone id, got %q", c1.ID)
	}
	if _, err := st.UpsertConversation(ctx, Conversation{ID: c1.ID, Type: "direct", Title: "Alice"}); err != nil {
		t.Fatalf("UpsertConversation: %v", err)
	}
	if _, inserted, err := st.UpsertMessage(ctx, Message{
		ConversationID:  c1.ID,
		SignalTimestamp: 1000,
		SenderID:        c1.ID,
		Body:            "hello before uuid",
	}); err != nil || !inserted {
		t.Fatalf("UpsertMessage: inserted=%v err=%v", inserted, err)
	}

	// 2. Later learn Alice's ACI UUID -> should merge into canonical UUID ID and migrate conversation + message
	uuid := "11111111-2222-3333-4444-555555555555"
	c2, err := st.UpsertContact(ctx, Contact{
		UUID:        uuid,
		PhoneNumber: "+15551234567",
		ContactName: "Alice Smith",
	})
	if err != nil {
		t.Fatalf("UpsertContact merged: %v", err)
	}
	if c2.ID != uuid {
		t.Fatalf("expected canonical uuid id %q, got %q", uuid, c2.ID)
	}
	if c2.ProfileName != "Alice" || c2.ContactName != "Alice Smith" {
		t.Fatalf("expected merged names, got %+v", c2)
	}

	contacts, err := st.ListContacts(ctx)
	if err != nil || len(contacts) != 1 {
		t.Fatalf("expected 1 merged contact, got %d (err=%v)", len(contacts), err)
	}

	msgs, _, err := st.ListMessages(ctx, uuid, 0, 10)
	if err != nil || len(msgs) != 1 {
		t.Fatalf("expected 1 migrated message under uuid conv, got %d (err=%v)", len(msgs), err)
	}
	if msgs[0].SenderID != uuid || msgs[0].Body != "hello before uuid" {
		t.Fatalf("unexpected migrated message: %+v", msgs[0])
	}
}

func TestMessageDedupPaginationReceiptsReactionsEvents(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	convID := "peer-uuid-1"
	_, _ = st.UpsertContact(ctx, Contact{ID: convID, UUID: convID, ProfileName: "Bob"})
	_, err := st.UpsertConversation(ctx, Conversation{ID: convID, Type: "direct", Title: "Bob"})
	if err != nil {
		t.Fatalf("UpsertConversation: %v", err)
	}

	// Insert 3 messages
	for i := 1; i <= 3; i++ {
		_, inserted, err := st.UpsertMessage(ctx, Message{
			ConversationID:  convID,
			SignalTimestamp: int64(i * 1000),
			SenderID:        convID,
			IsOutgoing:      false,
			Body:            "msg",
		})
		if err != nil || !inserted {
			t.Fatalf("insert %d: inserted=%v err=%v", i, inserted, err)
		}
	}

	// Duplicate insert (e.g. sync echo) should NOT insert or double-increment unread
	mDup, inserted, err := st.UpsertMessage(ctx, Message{
		ConversationID:  convID,
		SignalTimestamp: 2000,
		SenderID:        convID,
		IsOutgoing:      false,
		Body:            "msg",
	})
	if err != nil || inserted {
		t.Fatalf("expected dedup, got inserted=%v err=%v", inserted, err)
	}

	conv, err := st.GetConversation(ctx, convID)
	if err != nil {
		t.Fatalf("GetConversation: %v", err)
	}
	if conv.UnreadCount != 3 || conv.LastMessageTS != 3000 {
		t.Fatalf("unexpected conv stats: unread=%d last_ts=%d", conv.UnreadCount, conv.LastMessageTS)
	}

	// Pagination: latest 2 (2000, 3000) in ascending order with hasMore=true
	page1, hasMore, err := st.ListMessages(ctx, convID, 0, 2)
	if err != nil || !hasMore || len(page1) != 2 {
		t.Fatalf("page1: len=%d hasMore=%v err=%v", len(page1), hasMore, err)
	}
	if page1[0].SignalTimestamp != 2000 || page1[1].SignalTimestamp != 3000 {
		t.Fatalf("unexpected page1 order: %d, %d", page1[0].SignalTimestamp, page1[1].SignalTimestamp)
	}

	// Page 2 before 2000 -> [1000], hasMore=false
	page2, hasMore, err := st.ListMessages(ctx, convID, 2000, 2)
	if err != nil || hasMore || len(page2) != 1 || page2[0].SignalTimestamp != 1000 {
		t.Fatalf("page2: len=%d hasMore=%v err=%v", len(page2), hasMore, err)
	}

	// Outgoing reply quoting Bob resolves quote_author_name to "Bob" instead of raw UUID
	qts := int64(2000)
	outMsg, _, err := st.UpsertMessage(ctx, Message{
		ConversationID:  convID,
		SignalTimestamp: 4000,
		SenderID:        "self-uuid",
		IsOutgoing:      true,
		Body:            "outgoing",
		QuoteTimestamp:  &qts,
		QuoteAuthorID:   convID,
		QuoteBody:       "msg",
		DeliveryStatus:  "sent",
	})
	if err != nil {
		t.Fatalf("outgoing upsert: %v", err)
	}
	if outMsg.QuoteAuthorName != "Bob" {
		t.Fatalf("expected quote_author_name 'Bob', got %q", outMsg.QuoteAuthorName)
	}
	upd, err := st.UpdateDeliveryStatus(ctx, []int64{4000}, "read")
	if err != nil || len(upd) != 1 || upd[0].DeliveryStatus != "read" {
		t.Fatalf("expected upgrade to read, got %+v (err=%v)", upd, err)
	}
	// Attempting downgrade to delivered should be ignored
	upd2, err := st.UpdateDeliveryStatus(ctx, []int64{4000}, "delivered")
	if err != nil || len(upd2) != 0 {
		t.Fatalf("expected no downgrade, got %+v (err=%v)", upd2, err)
	}

	// Reactions add & remove
	if err := st.UpsertReaction(ctx, Reaction{MessageID: mDup.ID, SenderID: "self-uuid", Emoji: "🔥"}); err != nil {
		t.Fatalf("UpsertReaction: %v", err)
	}
	got, _ := st.GetMessage(ctx, mDup.ID)
	if len(got.Reactions) != 1 || got.Reactions[0].Emoji != "🔥" {
		t.Fatalf("expected fire reaction, got %+v", got.Reactions)
	}
	if err := st.DeleteReaction(ctx, mDup.ID, "self-uuid"); err != nil {
		t.Fatalf("DeleteReaction: %v", err)
	}
	got, _ = st.GetMessage(ctx, mDup.ID)
	if len(got.Reactions) != 0 {
		t.Fatalf("expected reaction removed, got %+v", got.Reactions)
	}

	// EditMessageByID updates body, sets is_edited=1 & edited_at, and preserves delivery status
	editedMsg, err := st.EditMessageByID(ctx, outMsg.ID, "outgoing edited", 4500)
	if err != nil {
		t.Fatalf("EditMessageByID: %v", err)
	}
	if editedMsg.Body != "outgoing edited" || !editedMsg.IsEdited || editedMsg.EditedAt == nil || *editedMsg.EditedAt != 4500 {
		t.Fatalf("unexpected edited message: %+v", editedMsg)
	}
	if editedMsg.DeliveryStatus != "read" {
		t.Fatalf("expected delivery_status preserved as 'read', got %q", editedMsg.DeliveryStatus)
	}

	// MarkConversationRead clears unread and returns incoming sender timestamps
	receipts, err := st.MarkConversationRead(ctx, convID, 0)
	if err != nil || len(receipts) != 1 || len(receipts[0].Timestamps) != 3 {
		t.Fatalf("unexpected receipts: %+v (err=%v)", receipts, err)
	}
	conv, _ = st.GetConversation(ctx, convID)
	if conv.UnreadCount != 0 {
		t.Fatalf("expected unread 0, got %d", conv.UnreadCount)
	}

	// Event cursor replay
	e1, err := st.AppendEvent(ctx, "message.created", `{"id":1}`)
	if err != nil {
		t.Fatalf("AppendEvent 1: %v", err)
	}
	e2, err := st.AppendEvent(ctx, "message.updated", `{"id":2}`)
	if err != nil {
		t.Fatalf("AppendEvent 2: %v", err)
	}
	replay, err := st.ListEventsSince(ctx, e1.Seq, 100)
	if err != nil || len(replay) != 1 || replay[0].Seq != e2.Seq {
		t.Fatalf("unexpected replay: %+v (err=%v)", replay, err)
	}
	_ = outMsg
}
