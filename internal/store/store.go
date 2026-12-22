package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

var ErrNotFound = errors.New("not found")

type Store struct {
	db *sql.DB
}

func Open(dbPath string) (*Store, error) {
	if dbPath != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
			return nil, fmt.Errorf("create db directory: %w", err)
		}
	}

	dsn := dbPath
	if dbPath != ":memory:" {
		// Convert Windows backslashes to forward slashes for SQLite URI compatibility.
		dsn = fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)", filepath.ToSlash(dbPath))
	}

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}

	// Single writer connection keeps SQLite WAL predictable and eliminates SQLITE_BUSY under concurrency.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	if dbPath == ":memory:" {
		if _, err := db.Exec(`PRAGMA foreign_keys = ON; PRAGMA busy_timeout = 5000;`); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("configure pragmas: %w", err)
		}
	} else {
		if _, err := db.Exec(`PRAGMA journal_mode = WAL; PRAGMA foreign_keys = ON; PRAGMA busy_timeout = 5000;`); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("configure pragmas: %w", err)
		}
	}

	s := &Store{db: db}
	if err := s.migrate(context.Background()); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error {
	return s.db.Close()
}

func (s *Store) DB() *sql.DB {
	return s.db
}

func (s *Store) migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version TEXT PRIMARY KEY,
			applied_at INTEGER NOT NULL
		)
	`); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}

	entries, err := fs.ReadDir(migrationsFS, "migrations")
	if err != nil {
		return fmt.Errorf("read migrations: %w", err)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })

	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		version := entry.Name()
		var exists int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM schema_migrations WHERE version = ?`, version).Scan(&exists); err != nil {
			return fmt.Errorf("check migration %s: %w", version, err)
		}
		if exists > 0 {
			continue
		}

		sqlBytes, err := migrationsFS.ReadFile("migrations/" + version)
		if err != nil {
			return fmt.Errorf("read migration %s: %w", version, err)
		}

		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin migration tx %s: %w", version, err)
		}
		if _, err := tx.ExecContext(ctx, string(sqlBytes)); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("apply migration %s: %w", version, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version, applied_at) VALUES (?, ?)`, version, time.Now().UnixMilli()); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("record migration %s: %w", version, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit migration %s: %w", version, err)
		}
	}
	return nil
}

// --- KV Meta ---

func (s *Store) GetMeta(ctx context.Context, key string) (string, error) {
	var val string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM kv_meta WHERE key = ?`, key).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return val, err
}

func (s *Store) SetMeta(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO kv_meta(key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value
	`, key, value)
	return err
}

// --- Contacts ---

func nullableString(s string) sql.NullString {
	if s == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: s, Valid: true}
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// UpsertContact inserts or updates a contact, merging separate phone-only and UUID-only records
// into a single canonical contact (preferring UUID as the canonical id).
func (s *Store) UpsertContact(ctx context.Context, c Contact) (Contact, error) {
	c.UUID = strings.TrimSpace(c.UUID)
	c.PhoneNumber = strings.TrimSpace(c.PhoneNumber)
	c.ID = strings.TrimSpace(c.ID)
	if c.ID == "" {
		if c.UUID != "" {
			c.ID = c.UUID
		} else if c.PhoneNumber != "" {
			c.ID = c.PhoneNumber
		} else {
			return Contact{}, errors.New("contact requires id, uuid, or phone_number")
		}
	}
	if c.UpdatedAt == 0 {
		c.UpdatedAt = time.Now().UnixMilli()
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Contact{}, err
	}
	defer func() { _ = tx.Rollback() }()

	// Find any existing records matching id, uuid, or phone_number.
	var byUUID, byPhone, byID *Contact
	if c.UUID != "" {
		byUUID, err = getContactTx(ctx, tx, `SELECT id, COALESCE(uuid,''), COALESCE(phone_number,''), COALESCE(username,''), profile_name, contact_name, COALESCE(avatar_path,''), is_self, updated_at FROM contacts WHERE uuid = ?`, c.UUID)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return Contact{}, err
		}
	}
	if c.PhoneNumber != "" {
		byPhone, err = getContactTx(ctx, tx, `SELECT id, COALESCE(uuid,''), COALESCE(phone_number,''), COALESCE(username,''), profile_name, contact_name, COALESCE(avatar_path,''), is_self, updated_at FROM contacts WHERE phone_number = ?`, c.PhoneNumber)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return Contact{}, err
		}
	}
	byID, err = getContactTx(ctx, tx, `SELECT id, COALESCE(uuid,''), COALESCE(phone_number,''), COALESCE(username,''), profile_name, contact_name, COALESCE(avatar_path,''), is_self, updated_at FROM contacts WHERE id = ?`, c.ID)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return Contact{}, err
	}

	// Determine canonical target ID: prefer UUID when known.
	canonicalID := c.ID
	if c.UUID != "" {
		canonicalID = c.UUID
	} else if byUUID != nil {
		canonicalID = byUUID.ID
	} else if byPhone != nil {
		canonicalID = byPhone.ID
	} else if byID != nil {
		canonicalID = byID.ID
	}

	// Collect all existing matching records to merge fields from.
	existingMap := map[string]*Contact{}
	for _, rec := range []*Contact{byID, byPhone, byUUID} {
		if rec != nil {
			existingMap[rec.ID] = rec
		}
	}

	merged := c
	merged.ID = canonicalID
	for _, rec := range existingMap {
		if merged.UUID == "" {
			merged.UUID = rec.UUID
		}
		if merged.PhoneNumber == "" {
			merged.PhoneNumber = rec.PhoneNumber
		}
		if merged.Username == "" {
			merged.Username = rec.Username
		}
		if merged.ProfileName == "" {
			merged.ProfileName = rec.ProfileName
		}
		if merged.ContactName == "" {
			merged.ContactName = rec.ContactName
		}
		if merged.AvatarPath == "" {
			merged.AvatarPath = rec.AvatarPath
		}
		if rec.IsSelf {
			merged.IsSelf = true
		}
	}

	// Find any obsolete alias IDs that need to be migrated into canonicalID.
	obsoleteIDs := make([]string, 0)
	for id := range existingMap {
		if id != canonicalID {
			obsoleteIDs = append(obsoleteIDs, id)
		}
	}

	// Clear unique columns on obsolete rows before inserting/updating canonical row so UNIQUE(uuid)/(phone_number) won't collide.
	for _, oldID := range obsoleteIDs {
		if _, err := tx.ExecContext(ctx, `UPDATE contacts SET uuid = NULL, phone_number = NULL WHERE id = ?`, oldID); err != nil {
			return Contact{}, fmt.Errorf("clear obsolete contact unique keys: %w", err)
		}
	}

	// Upsert the canonical contact row.
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO contacts(id, uuid, phone_number, username, profile_name, contact_name, avatar_path, is_self, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			uuid = COALESCE(excluded.uuid, contacts.uuid),
			phone_number = COALESCE(excluded.phone_number, contacts.phone_number),
			username = COALESCE(excluded.username, contacts.username),
			profile_name = CASE WHEN excluded.profile_name != '' THEN excluded.profile_name ELSE contacts.profile_name END,
			contact_name = CASE WHEN excluded.contact_name != '' THEN excluded.contact_name ELSE contacts.contact_name END,
			avatar_path = COALESCE(excluded.avatar_path, contacts.avatar_path),
			is_self = CASE WHEN excluded.is_self = 1 THEN 1 ELSE contacts.is_self END,
			updated_at = excluded.updated_at
	`, merged.ID, nullableString(merged.UUID), nullableString(merged.PhoneNumber), nullableString(merged.Username),
		merged.ProfileName, merged.ContactName, nullableString(merged.AvatarPath), boolToInt(merged.IsSelf), merged.UpdatedAt); err != nil {
		return Contact{}, fmt.Errorf("upsert canonical contact: %w", err)
	}

	// Migrate references from obsolete contact IDs into canonicalID.
	for _, oldID := range obsoleteIDs {
		if err := migrateContactReferencesTx(ctx, tx, oldID, canonicalID); err != nil {
			return Contact{}, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM contacts WHERE id = ?`, oldID); err != nil {
			return Contact{}, fmt.Errorf("delete obsolete contact %s: %w", oldID, err)
		}
	}

	// Keep direct conversation title fresh if it's currently blank or matches raw phone/id.
	if name := merged.DisplayName(); name != "" {
		_, _ = tx.ExecContext(ctx, `
			UPDATE conversations
			SET title = ?, updated_at = ?
			WHERE id = ? AND type = 'direct' AND (title = '' OR title = ? OR title = ?)
		`, name, merged.UpdatedAt, canonicalID, merged.PhoneNumber, canonicalID)
	}

	if err := tx.Commit(); err != nil {
		return Contact{}, err
	}
	merged.HasAvatar = merged.AvatarPath != ""
	return merged, nil
}

func migrateContactReferencesTx(ctx context.Context, tx *sql.Tx, oldID, newID string) error {
	// 1. group_members: move oldID -> newID avoiding PK collision
	if _, err := tx.ExecContext(ctx, `
		INSERT OR IGNORE INTO group_members(conversation_id, contact_id, role)
		SELECT conversation_id, ?, role FROM group_members WHERE contact_id = ?
	`, newID, oldID); err != nil {
		return fmt.Errorf("migrate group_members: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM group_members WHERE contact_id = ?`, oldID); err != nil {
		return fmt.Errorf("cleanup old group_members: %w", err)
	}

	// 2. conversations: if a direct conversation exists for oldID, merge it into newID
	var hasOldConv, hasNewConv int
	_ = tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM conversations WHERE id = ?`, oldID).Scan(&hasOldConv)
	_ = tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM conversations WHERE id = ?`, newID).Scan(&hasNewConv)

	if hasOldConv > 0 {
		if hasNewConv == 0 {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO conversations(id, type, title, avatar_path, last_message_id, last_message_ts, unread_count, muted, archived, updated_at)
				SELECT ?, type, title, avatar_path, last_message_id, last_message_ts, unread_count, muted, archived, updated_at
				FROM conversations WHERE id = ?
			`, newID, oldID); err != nil {
				return fmt.Errorf("clone conversation to canonical id: %w", err)
			}
		} else {
			if _, err := tx.ExecContext(ctx, `
				UPDATE conversations
				SET unread_count = unread_count + (SELECT unread_count FROM conversations WHERE id = ?),
				    last_message_ts = MAX(last_message_ts, (SELECT last_message_ts FROM conversations WHERE id = ?))
				WHERE id = ?
			`, oldID, oldID, newID); err != nil {
				return fmt.Errorf("merge conversation metadata: %w", err)
			}
		}

		// Move messages from oldID conversation to newID conversation (ignoring duplicates)
		if _, err := tx.ExecContext(ctx, `
			UPDATE OR IGNORE messages SET conversation_id = ? WHERE conversation_id = ?
		`, newID, oldID); err != nil {
			return fmt.Errorf("migrate conversation messages: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM conversations WHERE id = ?`, oldID); err != nil {
			return fmt.Errorf("delete obsolete conversation: %w", err)
		}
	}

	// 3. messages.sender_id & reactions.sender_id
	if _, err := tx.ExecContext(ctx, `UPDATE OR IGNORE messages SET sender_id = ? WHERE sender_id = ?`, newID, oldID); err != nil {
		return fmt.Errorf("migrate message sender_id: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE OR IGNORE reactions SET sender_id = ? WHERE sender_id = ?`, newID, oldID); err != nil {
		return fmt.Errorf("migrate reaction sender_id: %w", err)
	}
	return nil
}

func getContactTx(ctx context.Context, tx *sql.Tx, query string, arg any) (*Contact, error) {
	var c Contact
	var isSelf int
	err := tx.QueryRowContext(ctx, query, arg).Scan(
		&c.ID, &c.UUID, &c.PhoneNumber, &c.Username, &c.ProfileName, &c.ContactName, &c.AvatarPath, &isSelf, &c.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	c.IsSelf = isSelf == 1
	c.HasAvatar = c.AvatarPath != ""
	return &c, nil
}

func (s *Store) GetContact(ctx context.Context, identifier string) (Contact, error) {
	var c Contact
	var isSelf int
	err := s.db.QueryRowContext(ctx, `
		SELECT id, COALESCE(uuid,''), COALESCE(phone_number,''), COALESCE(username,''), profile_name, contact_name, COALESCE(avatar_path,''), is_self, updated_at
		FROM contacts
		WHERE id = ? OR uuid = ? OR phone_number = ?
		LIMIT 1
	`, identifier, identifier, identifier).Scan(
		&c.ID, &c.UUID, &c.PhoneNumber, &c.Username, &c.ProfileName, &c.ContactName, &c.AvatarPath, &isSelf, &c.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Contact{}, ErrNotFound
	}
	if err != nil {
		return Contact{}, err
	}
	c.IsSelf = isSelf == 1
	c.HasAvatar = c.AvatarPath != ""
	return c, nil
}

func (s *Store) GetSelfContact(ctx context.Context) (Contact, error) {
	var c Contact
	var isSelf int
	err := s.db.QueryRowContext(ctx, `
		SELECT id, COALESCE(uuid,''), COALESCE(phone_number,''), COALESCE(username,''), profile_name, contact_name, COALESCE(avatar_path,''), is_self, updated_at
		FROM contacts
		WHERE is_self = 1
		LIMIT 1
	`).Scan(
		&c.ID, &c.UUID, &c.PhoneNumber, &c.Username, &c.ProfileName, &c.ContactName, &c.AvatarPath, &isSelf, &c.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Contact{}, ErrNotFound
	}
	if err != nil {
		return Contact{}, err
	}
	c.IsSelf = isSelf == 1
	c.HasAvatar = c.AvatarPath != ""
	return c, nil
}

func (s *Store) ListContacts(ctx context.Context) ([]Contact, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, COALESCE(uuid,''), COALESCE(phone_number,''), COALESCE(username,''), profile_name, contact_name, COALESCE(avatar_path,''), is_self, updated_at
		FROM contacts
		ORDER BY is_self DESC, LOWER(CASE WHEN contact_name != '' THEN contact_name WHEN profile_name != '' THEN profile_name ELSE id END) ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]Contact, 0)
	for rows.Next() {
		var c Contact
		var isSelf int
		if err := rows.Scan(&c.ID, &c.UUID, &c.PhoneNumber, &c.Username, &c.ProfileName, &c.ContactName, &c.AvatarPath, &isSelf, &c.UpdatedAt); err != nil {
			return nil, err
		}
		c.IsSelf = isSelf == 1
		c.HasAvatar = c.AvatarPath != ""
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) SetContactAvatar(ctx context.Context, contactID, avatarPath string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE contacts SET avatar_path = ?, updated_at = ? WHERE id = ?`,
		nullableString(avatarPath), time.Now().UnixMilli(), contactID)
	return err
}

func (s *Store) SetConversationAvatar(ctx context.Context, convID, avatarPath string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE conversations SET avatar_path = ?, updated_at = ? WHERE id = ?`,
		nullableString(avatarPath), time.Now().UnixMilli(), convID)
	return err
}

// --- Conversations & Groups ---

func (s *Store) UpsertConversation(ctx context.Context, conv Conversation) (Conversation, error) {
	if conv.ID == "" {
		return Conversation{}, errors.New("conversation id required")
	}
	if conv.Type == "" {
		conv.Type = "direct"
	}
	if conv.UpdatedAt == 0 {
		conv.UpdatedAt = time.Now().UnixMilli()
	}

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO conversations(id, type, title, avatar_path, last_message_id, last_message_ts, unread_count, muted, archived, updated_at)
		VALUES (?, ?, ?, ?, NULLIF(?, 0), ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			type = excluded.type,
			title = CASE WHEN excluded.title != '' THEN excluded.title ELSE conversations.title END,
			avatar_path = COALESCE(excluded.avatar_path, conversations.avatar_path),
			updated_at = MAX(conversations.updated_at, excluded.updated_at)
	`, conv.ID, conv.Type, conv.Title, nullableString(conv.AvatarPath), conv.LastMessageID, conv.LastMessageTS,
		conv.UnreadCount, boolToInt(conv.Muted), boolToInt(conv.Archived), conv.UpdatedAt)
	if err != nil {
		return Conversation{}, err
	}
	return s.GetConversation(ctx, conv.ID)
}

func (s *Store) GetConversation(ctx context.Context, id string) (Conversation, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT
			c.id, c.type,
			CASE
				WHEN c.type = 'note_to_self' THEN 'Note to Self'
				WHEN c.title != '' THEN c.title
				WHEN ct.contact_name != '' THEN ct.contact_name
				WHEN ct.profile_name != '' THEN ct.profile_name
				WHEN ct.phone_number IS NOT NULL THEN ct.phone_number
				ELSE c.id
			END AS resolved_title,
			COALESCE(NULLIF(c.avatar_path, ''), NULLIF(ct.avatar_path, ''), ''),
			COALESCE(c.last_message_id, 0),
			c.last_message_ts,
			COALESCE(m.body, ''),
			COALESCE(m.sender_id, ''),
			COALESCE(m.is_outgoing, 0),
			c.unread_count, c.muted, c.archived, c.updated_at,
			COALESCE(ct.phone_number, ''),
			COALESCE(ct.uuid, '')
		FROM conversations c
		LEFT JOIN contacts ct ON ct.id = c.id
		LEFT JOIN messages m ON m.id = c.last_message_id
		WHERE c.id = ?
	`, id)
	return scanConversation(row)
}

func (s *Store) ListConversations(ctx context.Context, search string, includeArchived bool) ([]Conversation, error) {
	var args []any
	where := []string{"1=1"}
	if !includeArchived {
		where = append(where, "c.archived = 0")
	}
	if q := strings.TrimSpace(search); q != "" {
		like := "%" + strings.ToLower(q) + "%"
		where = append(where, `(
			LOWER(c.title) LIKE ? OR
			LOWER(COALESCE(ct.contact_name, '')) LIKE ? OR
			LOWER(COALESCE(ct.profile_name, '')) LIKE ? OR
			LOWER(COALESCE(ct.phone_number, '')) LIKE ? OR
			LOWER(COALESCE(m.body, '')) LIKE ?
		)`)
		args = append(args, like, like, like, like, like)
	}

	query := fmt.Sprintf(`
		SELECT
			c.id, c.type,
			CASE
				WHEN c.type = 'note_to_self' THEN 'Note to Self'
				WHEN c.title != '' THEN c.title
				WHEN ct.contact_name != '' THEN ct.contact_name
				WHEN ct.profile_name != '' THEN ct.profile_name
				WHEN ct.phone_number IS NOT NULL THEN ct.phone_number
				ELSE c.id
			END AS resolved_title,
			COALESCE(NULLIF(c.avatar_path, ''), NULLIF(ct.avatar_path, ''), ''),
			COALESCE(c.last_message_id, 0),
			c.last_message_ts,
			COALESCE(m.body, ''),
			COALESCE(m.sender_id, ''),
			COALESCE(m.is_outgoing, 0),
			c.unread_count, c.muted, c.archived, c.updated_at,
			COALESCE(ct.phone_number, ''),
			COALESCE(ct.uuid, '')
		FROM conversations c
		LEFT JOIN contacts ct ON ct.id = c.id
		LEFT JOIN messages m ON m.id = c.last_message_id
		WHERE %s
		ORDER BY c.last_message_ts DESC, c.updated_at DESC
	`, strings.Join(where, " AND "))

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]Conversation, 0)
	for rows.Next() {
		c, err := scanConversation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanConversation(r rowScanner) (Conversation, error) {
	var c Conversation
	var lastOut, muted, archived int
	err := r.Scan(
		&c.ID, &c.Type, &c.Title, &c.AvatarPath,
		&c.LastMessageID, &c.LastMessageTS, &c.LastMessageBody, &c.LastMessageSender, &lastOut,
		&c.UnreadCount, &muted, &archived, &c.UpdatedAt,
		&c.PeerPhone, &c.PeerUUID,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Conversation{}, ErrNotFound
	}
	if err != nil {
		return Conversation{}, err
	}
	c.HasAvatar = c.AvatarPath != ""
	c.LastMessageOut = lastOut == 1
	c.Muted = muted == 1
	c.Archived = archived == 1
	return c, nil
}

func (s *Store) SetGroupMembers(ctx context.Context, conversationID string, members []GroupMember) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `DELETE FROM group_members WHERE conversation_id = ?`, conversationID); err != nil {
		return err
	}
	for _, m := range members {
		role := m.Role
		if role == "" {
			role = "member"
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT OR IGNORE INTO group_members(conversation_id, contact_id, role) VALUES (?, ?, ?)
		`, conversationID, m.ContactID, role); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) ListGroupMembers(ctx context.Context, conversationID string) ([]Contact, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT ct.id, COALESCE(ct.uuid,''), COALESCE(ct.phone_number,''), COALESCE(ct.username,''), ct.profile_name, ct.contact_name, COALESCE(ct.avatar_path,''), ct.is_self, ct.updated_at
		FROM group_members gm
		JOIN contacts ct ON ct.id = gm.contact_id
		WHERE gm.conversation_id = ?
	`, conversationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]Contact, 0)
	for rows.Next() {
		var c Contact
		var isSelf int
		if err := rows.Scan(&c.ID, &c.UUID, &c.PhoneNumber, &c.Username, &c.ProfileName, &c.ContactName, &c.AvatarPath, &isSelf, &c.UpdatedAt); err != nil {
			return nil, err
		}
		c.IsSelf = isSelf == 1
		c.HasAvatar = c.AvatarPath != ""
		out = append(out, c)
	}
	return out, rows.Err()
}

// --- Messages ---

// UpsertMessage inserts or updates a message deduplicated by (conversation_id, signal_timestamp, sender_id).
// Returns the persisted message, whether it was newly inserted, and any error.
func (s *Store) UpsertMessage(ctx context.Context, m Message) (Message, bool, error) {
	if m.ConversationID == "" {
		return Message{}, false, errors.New("conversation_id required")
	}
	if m.DeliveryStatus == "" {
		m.DeliveryStatus = "sent"
	}
	if m.CreatedAt == 0 {
		m.CreatedAt = time.Now().UnixMilli()
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Message{}, false, err
	}
	defer func() { _ = tx.Rollback() }()

	var existingID int64
	err = tx.QueryRowContext(ctx, `
		SELECT id FROM messages WHERE conversation_id = ? AND signal_timestamp = ? AND sender_id = ?
	`, m.ConversationID, m.SignalTimestamp, m.SenderID).Scan(&existingID)
	inserted := errors.Is(err, sql.ErrNoRows)
	if err != nil && !inserted {
		return Message{}, false, err
	}

	if inserted {
		res, err := tx.ExecContext(ctx, `
			INSERT INTO messages(
				conversation_id, signal_timestamp, sender_id, is_outgoing, body,
				quote_timestamp, quote_author_id, quote_body, delivery_status,
				is_deleted, expires_in_seconds, client_id, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, m.ConversationID, m.SignalTimestamp, m.SenderID, boolToInt(m.IsOutgoing), m.Body,
			m.QuoteTimestamp, nullableString(m.QuoteAuthorID), nullableString(m.QuoteBody), m.DeliveryStatus,
			boolToInt(m.IsDeleted), m.ExpiresInSeconds, nullableString(m.ClientID), m.CreatedAt)
		if err != nil {
			return Message{}, false, fmt.Errorf("insert message: %w", err)
		}
		existingID, err = res.LastInsertId()
		if err != nil {
			return Message{}, false, err
		}

		// Update conversation latest message and unread count
		unreadDelta := 0
		if !m.IsOutgoing && !m.IsDeleted {
			unreadDelta = 1
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE conversations
			SET
				last_message_id = CASE WHEN ? >= last_message_ts THEN ? ELSE last_message_id END,
				last_message_ts = MAX(last_message_ts, ?),
				unread_count = unread_count + ?,
				updated_at = MAX(updated_at, ?)
			WHERE id = ?
		`, m.SignalTimestamp, existingID, m.SignalTimestamp, unreadDelta, m.CreatedAt, m.ConversationID); err != nil {
			return Message{}, false, fmt.Errorf("update conversation stats: %w", err)
		}
	} else {
		// Update existing row cleanly without regressing delivery status or clearing client_id/body.
		if _, err := tx.ExecContext(ctx, `
			UPDATE messages SET
				body = CASE WHEN ? != '' THEN ? ELSE body END,
				quote_timestamp = COALESCE(?, quote_timestamp),
				quote_author_id = COALESCE(?, quote_author_id),
				quote_body = COALESCE(?, quote_body),
				is_deleted = CASE WHEN ? = 1 THEN 1 ELSE is_deleted END,
				client_id = COALESCE(?, client_id)
			WHERE id = ?
		`, m.Body, m.Body, m.QuoteTimestamp, nullableString(m.QuoteAuthorID), nullableString(m.QuoteBody),
			boolToInt(m.IsDeleted), nullableString(m.ClientID), existingID); err != nil {
			return Message{}, false, fmt.Errorf("update message: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return Message{}, false, err
	}

	msg, err := s.GetMessage(ctx, existingID)
	return msg, inserted, err
}

func (s *Store) GetMessage(ctx context.Context, id int64) (Message, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT
			m.id, m.conversation_id, m.signal_timestamp, m.sender_id,
			COALESCE(NULLIF(ct.contact_name,''), NULLIF(ct.profile_name,''), ct.phone_number, m.sender_id),
			CASE WHEN COALESCE(ct.avatar_path,'') != '' THEN 1 ELSE 0 END,
			m.is_outgoing, m.body,
			m.quote_timestamp, COALESCE(m.quote_author_id,''),
			COALESCE(NULLIF(qct.contact_name,''), NULLIF(qct.profile_name,''), qct.phone_number, m.quote_author_id, ''),
			COALESCE(m.quote_body,''),
			m.delivery_status, m.is_deleted, m.is_edited, m.edited_at, m.expires_in_seconds, COALESCE(m.client_id,''), m.created_at
		FROM messages m
		LEFT JOIN contacts ct ON ct.id = m.sender_id
		LEFT JOIN contacts qct ON m.quote_author_id IS NOT NULL AND (qct.id = m.quote_author_id OR qct.uuid = m.quote_author_id OR qct.phone_number = m.quote_author_id)
		WHERE m.id = ?
		LIMIT 1
	`, id)
	msg, err := scanMessage(row)
	if err != nil {
		return Message{}, err
	}
	if err := s.hydrateMessages(ctx, []Message{msg}, func(i int, m Message) { msg = m }); err != nil {
		return Message{}, err
	}
	return msg, nil
}

func (s *Store) GetMessageByTimestamp(ctx context.Context, convID string, signalTS int64) (Message, error) {
	var id int64
	err := s.db.QueryRowContext(ctx, `
		SELECT id FROM messages WHERE conversation_id = ? AND signal_timestamp = ? LIMIT 1
	`, convID, signalTS).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return Message{}, ErrNotFound
	}
	if err != nil {
		return Message{}, err
	}
	return s.GetMessage(ctx, id)
}

func (s *Store) GetMessageByTimestampAndSender(ctx context.Context, convID string, signalTS int64, senderID string) (Message, error) {
	var id int64
	var err error
	if convID != "" && senderID != "" {
		err = s.db.QueryRowContext(ctx, `
			SELECT id FROM messages WHERE conversation_id = ? AND signal_timestamp = ? AND sender_id = ? LIMIT 1
		`, convID, signalTS, senderID).Scan(&id)
	}
	if errors.Is(err, sql.ErrNoRows) || convID == "" || senderID == "" {
		if convID != "" {
			err = s.db.QueryRowContext(ctx, `
				SELECT id FROM messages WHERE conversation_id = ? AND signal_timestamp = ? LIMIT 1
			`, convID, signalTS).Scan(&id)
		} else {
			err = s.db.QueryRowContext(ctx, `
				SELECT id FROM messages WHERE signal_timestamp = ? LIMIT 1
			`, signalTS).Scan(&id)
		}
	}
	if errors.Is(err, sql.ErrNoRows) {
		return Message{}, ErrNotFound
	}
	if err != nil {
		return Message{}, err
	}
	return s.GetMessage(ctx, id)
}

// ListMessages returns up to limit messages strictly older than beforeTS (or newest if beforeTS == 0),
// ordered chronologically ascending (oldest -> newest), along with hasMore.
func (s *Store) ListMessages(ctx context.Context, convID string, beforeTS int64, limit int) ([]Message, bool, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}

	var rows *sql.Rows
	var err error
	if beforeTS > 0 {
		rows, err = s.db.QueryContext(ctx, `
			SELECT
				m.id, m.conversation_id, m.signal_timestamp, m.sender_id,
				COALESCE(NULLIF(ct.contact_name,''), NULLIF(ct.profile_name,''), ct.phone_number, m.sender_id),
				CASE WHEN COALESCE(ct.avatar_path,'') != '' THEN 1 ELSE 0 END,
				m.is_outgoing, m.body,
				m.quote_timestamp, COALESCE(m.quote_author_id,''),
				COALESCE(NULLIF(qct.contact_name,''), NULLIF(qct.profile_name,''), qct.phone_number, m.quote_author_id, ''),
				COALESCE(m.quote_body,''),
				m.delivery_status, m.is_deleted, m.is_edited, m.edited_at, m.expires_in_seconds, COALESCE(m.client_id,''), m.created_at
			FROM messages m
			LEFT JOIN contacts ct ON ct.id = m.sender_id
			LEFT JOIN contacts qct ON qct.id = (
				SELECT id FROM contacts
				WHERE m.quote_author_id IS NOT NULL AND (id = m.quote_author_id OR uuid = m.quote_author_id OR phone_number = m.quote_author_id)
				LIMIT 1
			)
			WHERE m.conversation_id = ? AND m.signal_timestamp < ?
			ORDER BY m.signal_timestamp DESC, m.id DESC
			LIMIT ?
		`, convID, beforeTS, limit+1)
	} else {
		rows, err = s.db.QueryContext(ctx, `
			SELECT
				m.id, m.conversation_id, m.signal_timestamp, m.sender_id,
				COALESCE(NULLIF(ct.contact_name,''), NULLIF(ct.profile_name,''), ct.phone_number, m.sender_id),
				CASE WHEN COALESCE(ct.avatar_path,'') != '' THEN 1 ELSE 0 END,
				m.is_outgoing, m.body,
				m.quote_timestamp, COALESCE(m.quote_author_id,''),
				COALESCE(NULLIF(qct.contact_name,''), NULLIF(qct.profile_name,''), qct.phone_number, m.quote_author_id, ''),
				COALESCE(m.quote_body,''),
				m.delivery_status, m.is_deleted, m.is_edited, m.edited_at, m.expires_in_seconds, COALESCE(m.client_id,''), m.created_at
			FROM messages m
			LEFT JOIN contacts ct ON ct.id = m.sender_id
			LEFT JOIN contacts qct ON qct.id = (
				SELECT id FROM contacts
				WHERE m.quote_author_id IS NOT NULL AND (id = m.quote_author_id OR uuid = m.quote_author_id OR phone_number = m.quote_author_id)
				LIMIT 1
			)
			WHERE m.conversation_id = ?
			ORDER BY m.signal_timestamp DESC, m.id DESC
			LIMIT ?
		`, convID, limit+1)
	}
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()

	msgs := make([]Message, 0, limit)
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, false, err
		}
		msgs = append(msgs, m)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}

	hasMore := false
	if len(msgs) > limit {
		hasMore = true
		msgs = msgs[:limit]
	}

	// Reverse to chronological ascending order
	for i, j := 0, len(msgs)-1; i < j; i, j = i+1, j-1 {
		msgs[i], msgs[j] = msgs[j], msgs[i]
	}

	if err := s.hydrateMessages(ctx, msgs, func(i int, m Message) { msgs[i] = m }); err != nil {
		return nil, false, err
	}
	return msgs, hasMore, nil
}

func scanMessage(r rowScanner) (Message, error) {
	var m Message
	var senderHasAvatar, isOut, isDel, isEdited int
	var quoteTS, editedAt sql.NullInt64
	err := r.Scan(
		&m.ID, &m.ConversationID, &m.SignalTimestamp, &m.SenderID, &m.SenderName, &senderHasAvatar,
		&isOut, &m.Body,
		&quoteTS, &m.QuoteAuthorID, &m.QuoteAuthorName, &m.QuoteBody,
		&m.DeliveryStatus, &isDel, &isEdited, &editedAt, &m.ExpiresInSeconds, &m.ClientID, &m.CreatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Message{}, ErrNotFound
	}
	if err != nil {
		return Message{}, err
	}
	m.SenderHasAvatar = senderHasAvatar == 1
	m.IsOutgoing = isOut == 1
	m.IsDeleted = isDel == 1
	m.IsEdited = isEdited == 1
	if editedAt.Valid {
		ts := editedAt.Int64
		m.EditedAt = &ts
	}
	if quoteTS.Valid {
		ts := quoteTS.Int64
		m.QuoteTimestamp = &ts
	}
	return m, nil
}

func (s *Store) hydrateMessages(ctx context.Context, msgs []Message, set func(int, Message)) error {
	if len(msgs) == 0 {
		return nil
	}
	placeholders := make([]string, len(msgs))
	args := make([]any, len(msgs))
	idxByID := make(map[int64]int, len(msgs))
	for i, m := range msgs {
		placeholders[i] = "?"
		args[i] = m.ID
		idxByID[m.ID] = i
	}
	inClause := strings.Join(placeholders, ",")

	// Attachments
	attRows, err := s.db.QueryContext(ctx, fmt.Sprintf(`
		SELECT id, message_id, COALESCE(signal_attachment_id,''), content_type, filename, size, width, height, voice_note, local_path, sha256, created_at
		FROM attachments
		WHERE message_id IN (%s)
		ORDER BY created_at ASC
	`, inClause), args...)
	if err != nil {
		return err
	}
	for attRows.Next() {
		var a Attachment
		var w, h sql.NullInt64
		var vn int
		if err := attRows.Scan(&a.ID, &a.MessageID, &a.SignalAttachmentID, &a.ContentType, &a.Filename, &a.Size, &w, &h, &vn, &a.LocalPath, &a.SHA256, &a.CreatedAt); err != nil {
			_ = attRows.Close()
			return err
		}
		if w.Valid {
			v := int(w.Int64)
			a.Width = &v
		}
		if h.Valid {
			v := int(h.Int64)
			a.Height = &v
		}
		a.VoiceNote = vn == 1
		i := idxByID[a.MessageID]
		msgs[i].Attachments = append(msgs[i].Attachments, a)
	}
	if err := attRows.Close(); err != nil {
		return err
	}

	// Reactions
	rxRows, err := s.db.QueryContext(ctx, fmt.Sprintf(`
		SELECT message_id, sender_id, emoji, created_at
		FROM reactions
		WHERE message_id IN (%s)
		ORDER BY created_at ASC
	`, inClause), args...)
	if err != nil {
		return err
	}
	for rxRows.Next() {
		var r Reaction
		if err := rxRows.Scan(&r.MessageID, &r.SenderID, &r.Emoji, &r.CreatedAt); err != nil {
			_ = rxRows.Close()
			return err
		}
		i := idxByID[r.MessageID]
		msgs[i].Reactions = append(msgs[i].Reactions, r)
	}
	if err := rxRows.Close(); err != nil {
		return err
	}

	// Link Previews
	pvRows, err := s.db.QueryContext(ctx, fmt.Sprintf(`
		SELECT id, message_id, url, title, description, site_name, author_name, oembed_type, COALESCE(image_path,''), image_width, image_height, created_at
		FROM message_previews
		WHERE message_id IN (%s)
		ORDER BY created_at ASC
	`, inClause), args...)
	if err != nil {
		return err
	}
	for pvRows.Next() {
		var p LinkPreview
		var w, h sql.NullInt64
		if err := pvRows.Scan(&p.ID, &p.MessageID, &p.URL, &p.Title, &p.Description, &p.SiteName, &p.AuthorName, &p.OEmbedType, &p.ImagePath, &w, &h, &p.CreatedAt); err != nil {
			_ = pvRows.Close()
			return err
		}
		p.HasImage = p.ImagePath != ""
		if w.Valid {
			v := int(w.Int64)
			p.ImageWidth = &v
		}
		if h.Valid {
			v := int(h.Int64)
			p.ImageHeight = &v
		}
		i := idxByID[p.MessageID]
		msgs[i].Previews = append(msgs[i].Previews, p)
	}
	if err := pvRows.Close(); err != nil {
		return err
	}

	for i, m := range msgs {
		set(i, m)
	}
	return nil
}

var statusRank = map[string]int{
	"failed":    0,
	"sending":   1,
	"sent":      2,
	"delivered": 3,
	"read":      4,
	"viewed":    5,
}

// UpdateDeliveryStatus monotonically upgrades delivery_status for outgoing messages matching targetTimestamps.
// Returns the updated messages.
func (s *Store) UpdateDeliveryStatus(ctx context.Context, targetTimestamps []int64, newStatus string) ([]Message, error) {
	newRank, ok := statusRank[newStatus]
	if !ok || len(targetTimestamps) == 0 {
		return nil, nil
	}

	placeholders := make([]string, len(targetTimestamps))
	args := make([]any, len(targetTimestamps))
	for i, ts := range targetTimestamps {
		placeholders[i] = "?"
		args[i] = ts
	}

	rows, err := s.db.QueryContext(ctx, fmt.Sprintf(`
		SELECT id, delivery_status FROM messages
		WHERE is_outgoing = 1 AND signal_timestamp IN (%s)
	`, strings.Join(placeholders, ",")), args...)
	if err != nil {
		return nil, err
	}
	var toUpdate []int64
	for rows.Next() {
		var id int64
		var cur string
		if err := rows.Scan(&id, &cur); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if statusRank[cur] < newRank {
			toUpdate = append(toUpdate, id)
		}
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}

	updated := make([]Message, 0, len(toUpdate))
	for _, id := range toUpdate {
		if _, err := s.db.ExecContext(ctx, `UPDATE messages SET delivery_status = ? WHERE id = ?`, newStatus, id); err != nil {
			return nil, err
		}
		m, err := s.GetMessage(ctx, id)
		if err == nil {
			updated = append(updated, m)
		}
	}
	return updated, nil
}

func (s *Store) EditMessageByID(ctx context.Context, messageID int64, newBody string, editedAt int64) (Message, error) {
	if editedAt == 0 {
		editedAt = time.Now().UnixMilli()
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE messages
		SET body = ?, is_edited = 1, edited_at = ?
		WHERE id = ? AND is_deleted = 0
	`, newBody, editedAt, messageID)
	if err != nil {
		return Message{}, err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return Message{}, ErrNotFound
	}
	return s.GetMessage(ctx, messageID)
}

func (s *Store) MarkMessageDeleted(ctx context.Context, convID string, signalTS int64) (Message, error) {
	msg, err := s.GetMessageByTimestamp(ctx, convID, signalTS)
	if err != nil {
		return Message{}, err
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE messages SET is_deleted = 1, body = '' WHERE id = ?`, msg.ID); err != nil {
		return Message{}, err
	}
	_, _ = s.db.ExecContext(ctx, `DELETE FROM attachments WHERE message_id = ?`, msg.ID)
	_, _ = s.db.ExecContext(ctx, `DELETE FROM reactions WHERE message_id = ?`, msg.ID)
	_, _ = s.db.ExecContext(ctx, `DELETE FROM message_previews WHERE message_id = ?`, msg.ID)
	return s.GetMessage(ctx, msg.ID)
}

func (s *Store) MarkMessageDeletedByID(ctx context.Context, messageID int64) (Message, error) {
	if _, err := s.db.ExecContext(ctx, `UPDATE messages SET is_deleted = 1, body = '' WHERE id = ?`, messageID); err != nil {
		return Message{}, err
	}
	_, _ = s.db.ExecContext(ctx, `DELETE FROM attachments WHERE message_id = ?`, messageID)
	_, _ = s.db.ExecContext(ctx, `DELETE FROM reactions WHERE message_id = ?`, messageID)
	_, _ = s.db.ExecContext(ctx, `DELETE FROM message_previews WHERE message_id = ?`, messageID)
	return s.GetMessage(ctx, messageID)
}

type UnreadSenderTimestamps struct {
	SenderID   string
	Timestamps []int64
}

// MarkConversationRead resets unread_count to 0 and returns recent incoming message timestamps grouped by sender
// (up to the latest 25 incoming messages) so the caller can emit Signal read receipts.
func (s *Store) MarkConversationRead(ctx context.Context, convID string, upToTS int64) ([]UnreadSenderTimestamps, error) {
	var unreadCount int
	err := s.db.QueryRowContext(ctx, `SELECT unread_count FROM conversations WHERE id = ?`, convID).Scan(&unreadCount)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}

	limit := unreadCount
	if limit <= 0 {
		limit = 5
	}
	if limit > 25 {
		limit = 25
	}

	var rows *sql.Rows
	if upToTS > 0 {
		rows, err = s.db.QueryContext(ctx, `
			SELECT sender_id, signal_timestamp FROM messages
			WHERE conversation_id = ? AND is_outgoing = 0 AND signal_timestamp <= ?
			ORDER BY signal_timestamp DESC LIMIT ?
		`, convID, upToTS, limit)
	} else {
		rows, err = s.db.QueryContext(ctx, `
			SELECT sender_id, signal_timestamp FROM messages
			WHERE conversation_id = ? AND is_outgoing = 0
			ORDER BY signal_timestamp DESC LIMIT ?
		`, convID, limit)
	}
	if err != nil {
		return nil, err
	}
	grouped := make(map[string][]int64)
	for rows.Next() {
		var sender string
		var ts int64
		if err := rows.Scan(&sender, &ts); err != nil {
			_ = rows.Close()
			return nil, err
		}
		grouped[sender] = append(grouped[sender], ts)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}

	if _, err := s.db.ExecContext(ctx, `UPDATE conversations SET unread_count = 0, updated_at = ? WHERE id = ?`, time.Now().UnixMilli(), convID); err != nil {
		return nil, err
	}

	out := make([]UnreadSenderTimestamps, 0, len(grouped))
	for sender, tsList := range grouped {
		out = append(out, UnreadSenderTimestamps{SenderID: sender, Timestamps: tsList})
	}
	return out, nil
}

// ClearUnreadForSyncRead clears unread_count on conversations containing the given read message timestamps.
func (s *Store) ClearUnreadForSyncRead(ctx context.Context, timestamps []int64) ([]string, error) {
	if len(timestamps) == 0 {
		return nil, nil
	}
	placeholders := make([]string, len(timestamps))
	args := make([]any, len(timestamps))
	for i, ts := range timestamps {
		placeholders[i] = "?"
		args[i] = ts
	}

	rows, err := s.db.QueryContext(ctx, fmt.Sprintf(`
		SELECT DISTINCT conversation_id FROM messages WHERE signal_timestamp IN (%s)
	`, strings.Join(placeholders, ",")), args...)
	if err != nil {
		return nil, err
	}
	var convIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, err
		}
		convIDs = append(convIDs, id)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}

	now := time.Now().UnixMilli()
	for _, cid := range convIDs {
		_, _ = s.db.ExecContext(ctx, `UPDATE conversations SET unread_count = 0, updated_at = ? WHERE id = ?`, now, cid)
	}
	return convIDs, nil
}

// --- Attachments ---

func (s *Store) AddAttachment(ctx context.Context, a Attachment) error {
	if a.CreatedAt == 0 {
		a.CreatedAt = time.Now().UnixMilli()
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT OR REPLACE INTO attachments(
			id, message_id, signal_attachment_id, content_type, filename, size, width, height, voice_note, local_path, sha256, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, a.ID, a.MessageID, nullableString(a.SignalAttachmentID), a.ContentType, a.Filename, a.Size, a.Width, a.Height, boolToInt(a.VoiceNote), a.LocalPath, a.SHA256, a.CreatedAt)
	return err
}

func (s *Store) GetAttachment(ctx context.Context, id string) (Attachment, error) {
	var a Attachment
	var w, h sql.NullInt64
	var vn int
	err := s.db.QueryRowContext(ctx, `
		SELECT id, message_id, COALESCE(signal_attachment_id,''), content_type, filename, size, width, height, voice_note, local_path, sha256, created_at
		FROM attachments WHERE id = ?
	`, id).Scan(&a.ID, &a.MessageID, &a.SignalAttachmentID, &a.ContentType, &a.Filename, &a.Size, &w, &h, &vn, &a.LocalPath, &a.SHA256, &a.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Attachment{}, ErrNotFound
	}
	if err != nil {
		return Attachment{}, err
	}
	if w.Valid {
		v := int(w.Int64)
		a.Width = &v
	}
	if h.Valid {
		v := int(h.Int64)
		a.Height = &v
	}
	a.VoiceNote = vn == 1
	return a, nil
}

// --- Link Previews ---

func (s *Store) AddLinkPreview(ctx context.Context, p LinkPreview) error {
	if p.CreatedAt == 0 {
		p.CreatedAt = time.Now().UnixMilli()
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT OR REPLACE INTO message_previews(
			id, message_id, url, title, description, site_name, author_name, oembed_type, image_path, image_width, image_height, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, p.ID, p.MessageID, p.URL, p.Title, p.Description, p.SiteName, p.AuthorName, p.OEmbedType, nullableString(p.ImagePath), p.ImageWidth, p.ImageHeight, p.CreatedAt)
	return err
}

func (s *Store) GetLinkPreview(ctx context.Context, id string) (LinkPreview, error) {
	var p LinkPreview
	var w, h sql.NullInt64
	err := s.db.QueryRowContext(ctx, `
		SELECT id, message_id, url, title, description, site_name, author_name, oembed_type, COALESCE(image_path,''), image_width, image_height, created_at
		FROM message_previews WHERE id = ?
	`, id).Scan(&p.ID, &p.MessageID, &p.URL, &p.Title, &p.Description, &p.SiteName, &p.AuthorName, &p.OEmbedType, &p.ImagePath, &w, &h, &p.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return LinkPreview{}, ErrNotFound
	}
	if err != nil {
		return LinkPreview{}, err
	}
	p.HasImage = p.ImagePath != ""
	if w.Valid {
		v := int(w.Int64)
		p.ImageWidth = &v
	}
	if h.Valid {
		v := int(h.Int64)
		p.ImageHeight = &v
	}
	return p, nil
}

// --- Reactions ---

func (s *Store) UpsertReaction(ctx context.Context, r Reaction) error {
	if r.CreatedAt == 0 {
		r.CreatedAt = time.Now().UnixMilli()
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO reactions(message_id, sender_id, emoji, created_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(message_id, sender_id) DO UPDATE SET emoji = excluded.emoji, created_at = excluded.created_at
	`, r.MessageID, r.SenderID, r.Emoji, r.CreatedAt)
	return err
}

func (s *Store) DeleteReaction(ctx context.Context, messageID int64, senderID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM reactions WHERE message_id = ? AND sender_id = ?`, messageID, senderID)
	return err
}

// --- Sessions ---

func (s *Store) CreateSession(ctx context.Context, sess Session) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO sessions(id, token_hash, label, user_agent, created_at, last_used_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`, sess.ID, sess.TokenHash, sess.Label, sess.UserAgent, sess.CreatedAt, sess.LastUsedAt, sess.ExpiresAt)
	return err
}

func (s *Store) GetSessionByTokenHash(ctx context.Context, tokenHash string) (Session, error) {
	var sess Session
	err := s.db.QueryRowContext(ctx, `
		SELECT id, token_hash, label, user_agent, created_at, last_used_at, expires_at
		FROM sessions WHERE token_hash = ?
	`, tokenHash).Scan(&sess.ID, &sess.TokenHash, &sess.Label, &sess.UserAgent, &sess.CreatedAt, &sess.LastUsedAt, &sess.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, ErrNotFound
	}
	return sess, err
}

func (s *Store) TouchSession(ctx context.Context, id string, lastUsed int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE sessions SET last_used_at = ? WHERE id = ?`, lastUsed, id)
	return err
}

func (s *Store) ListSessions(ctx context.Context) ([]Session, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, token_hash, label, user_agent, created_at, last_used_at, expires_at
		FROM sessions ORDER BY last_used_at DESC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]Session, 0)
	for rows.Next() {
		var sess Session
		if err := rows.Scan(&sess.ID, &sess.TokenHash, &sess.Label, &sess.UserAgent, &sess.CreatedAt, &sess.LastUsedAt, &sess.ExpiresAt); err != nil {
			return nil, err
		}
		out = append(out, sess)
	}
	return out, rows.Err()
}

func (s *Store) DeleteSession(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, id)
	return err
}

func (s *Store) PruneExpiredSessions(ctx context.Context, nowUnix int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= ?`, nowUnix)
	return err
}

// --- Push Subscriptions ---

func (s *Store) UpsertPushSubscription(ctx context.Context, sub PushSubscription) error {
	if sub.CreatedAt == 0 {
		sub.CreatedAt = time.Now().UnixMilli()
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO push_subscriptions(id, session_id, endpoint, p256dh, auth, hide_preview, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(endpoint) DO UPDATE SET
			session_id = COALESCE(excluded.session_id, push_subscriptions.session_id),
			p256dh = excluded.p256dh,
			auth = excluded.auth,
			hide_preview = excluded.hide_preview
	`, sub.ID, nullableString(sub.SessionID), sub.Endpoint, sub.P256DH, sub.Auth, boolToInt(sub.HidePreview), sub.CreatedAt)
	return err
}

func (s *Store) DeletePushSubscriptionByEndpoint(ctx context.Context, endpoint string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM push_subscriptions WHERE endpoint = ?`, endpoint)
	return err
}

func (s *Store) ListPushSubscriptions(ctx context.Context) ([]PushSubscription, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, COALESCE(session_id,''), endpoint, p256dh, auth, hide_preview, created_at
		FROM push_subscriptions
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]PushSubscription, 0)
	for rows.Next() {
		var sub PushSubscription
		var hide int
		if err := rows.Scan(&sub.ID, &sub.SessionID, &sub.Endpoint, &sub.P256DH, &sub.Auth, &hide, &sub.CreatedAt); err != nil {
			return nil, err
		}
		sub.HidePreview = hide == 1
		out = append(out, sub)
	}
	return out, rows.Err()
}

// --- Event Log ---

func (s *Store) AppendEvent(ctx context.Context, eventType string, payloadJSON string) (Event, error) {
	now := time.Now().UnixMilli()
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO event_log(event_type, payload, created_at) VALUES (?, ?, ?)
	`, eventType, payloadJSON, now)
	if err != nil {
		return Event{}, err
	}
	seq, err := res.LastInsertId()
	if err != nil {
		return Event{}, err
	}
	return Event{Seq: seq, EventType: eventType, Payload: payloadJSON, CreatedAt: now}, nil
}

func (s *Store) ListEventsSince(ctx context.Context, sinceSeq int64, limit int) ([]Event, error) {
	if limit <= 0 || limit > 1000 {
		limit = 500
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT seq, event_type, payload, created_at
		FROM event_log
		WHERE seq > ?
		ORDER BY seq ASC
		LIMIT ?
	`, sinceSeq, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]Event, 0)
	for rows.Next() {
		var ev Event
		if err := rows.Scan(&ev.Seq, &ev.EventType, &ev.Payload, &ev.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

func (s *Store) LatestEventSeq(ctx context.Context) (int64, error) {
	var seq sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT MAX(seq) FROM event_log`).Scan(&seq); err != nil {
		return 0, err
	}
	if !seq.Valid {
		return 0, nil
	}
	return seq.Int64, nil
}

func (s *Store) PruneOldEvents(ctx context.Context, olderThanUnixMilli int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM event_log WHERE created_at < ?`, olderThanUnixMilli)
	return err
}
