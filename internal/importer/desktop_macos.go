package importer

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/signal-relay/signal-relay/internal/media"
	"github.com/signal-relay/signal-relay/internal/store"
	"golang.org/x/crypto/pbkdf2"
)

const (
	osCryptSalt            = "saltysalt"
	osCryptMacIterations   = 1003
	osCryptLinuxIterations = 1
	osCryptKeyLen          = 16
	osCryptIV              = "                " // 16 ASCII spaces
)

type Options struct {
	SignalDir    string
	DryRun       bool
	SQLCipherKey string
	// Optional overrides for testing
	KeychainSecret string
	SQLCipherBin   string
}

type Report struct {
	Conversations int `json:"conversations"`
	Contacts      int `json:"contacts"`
	Messages      int `json:"messages"`
	Attachments   int `json:"attachments"`
	Reactions     int `json:"reactions"`
	Skipped       int `json:"skipped"`
}

func DefaultSignalDesktopDir() string {
	if cfgDir, err := os.UserConfigDir(); err == nil && cfgDir != "" {
		return filepath.Join(cfgDir, "Signal")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "Signal")
}

// UnwrapOSCryptKey decrypts Electron/Chromium safeStorage v10 encryptedKey (hex-encoded)
// using macOS Keychain secret ("Signal Safe Storage", 1003 PBKDF2 iterations).
func UnwrapOSCryptKey(encryptedHex string, keychainSecret string) (string, error) {
	return unwrapCBCEncryptedKey(encryptedHex, keychainSecret, osCryptMacIterations)
}

// UnwrapLinuxOSCryptKey decrypts Electron/Chromium safeStorage v10/v11 encryptedKey (hex-encoded)
// on Linux (1 PBKDF2 iteration; v10 uses "peanuts", v11 uses GNOME Keyring / KWallet secret).
func UnwrapLinuxOSCryptKey(encryptedHex string, keyringSecret string) (string, error) {
	return unwrapCBCEncryptedKey(encryptedHex, keyringSecret, osCryptLinuxIterations)
}

func unwrapCBCEncryptedKey(encryptedHex string, secret string, iterations int) (string, error) {
	raw, err := hex.DecodeString(strings.TrimSpace(encryptedHex))
	if err != nil {
		return "", fmt.Errorf("hex decode encryptedKey: %w", err)
	}
	if len(raw) < 3+aes.BlockSize || (string(raw[:3]) != "v10" && string(raw[:3]) != "v11") {
		return "", errors.New("unsupported encryptedKey format (expected v10 or v11 prefix)")
	}
	ciphertext := raw[3:]
	if len(ciphertext)%aes.BlockSize != 0 {
		return "", errors.New("encryptedKey ciphertext is not block-aligned")
	}

	derivedKey := pbkdf2.Key([]byte(secret), []byte(osCryptSalt), iterations, osCryptKeyLen, sha1.New)
	block, err := aes.NewCipher(derivedKey)
	if err != nil {
		return "", err
	}
	plain := make([]byte, len(ciphertext))
	cipher.NewCBCDecrypter(block, []byte(osCryptIV)).CryptBlocks(plain, ciphertext)

	unpadded, err := pkcs7Unpad(plain, aes.BlockSize)
	if err != nil {
		return "", fmt.Errorf("unpad OSCrypt key (wrong keychain/keyring secret?): %w", err)
	}
	return strings.TrimSpace(string(unpadded)), nil
}

// UnwrapWindowsOSCryptKey decrypts Electron/Chromium safeStorage v10 AES-256-GCM encryptedKey (hex-encoded)
// using the 32-byte master key unwrapped via Windows DPAPI from Local State.
func UnwrapWindowsOSCryptKey(encryptedHex string, masterKey []byte) (string, error) {
	raw, err := hex.DecodeString(strings.TrimSpace(encryptedHex))
	if err != nil {
		return "", fmt.Errorf("hex decode encryptedKey: %w", err)
	}
	if len(raw) < 3+12+16 || string(raw[:3]) != "v10" {
		return "", errors.New("unsupported Windows encryptedKey format (expected v10 AES-256-GCM)")
	}
	block, err := aes.NewCipher(masterKey)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := raw[3 : 3+gcm.NonceSize()]
	ciphertext := raw[3+gcm.NonceSize():]
	plain, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return "", fmt.Errorf("decrypt Windows OSCrypt key: %w", err)
	}
	return strings.TrimSpace(string(plain)), nil
}

// DecryptSignalDesktopAttachment decrypts Signal Desktop's localKey-encrypted attachment blob:
// Format: [16-byte IV][AES-256-CBC ciphertext][32-byte HMAC-SHA256 over IV||ciphertext]
// where localKey (base64) decodes to 64 bytes: [32-byte AES key][32-byte HMAC key].
func DecryptSignalDesktopAttachment(blob []byte, localKeyBase64 string) ([]byte, error) {
	if strings.TrimSpace(localKeyBase64) == "" {
		return blob, nil
	}
	keyMaterial, err := base64.StdEncoding.DecodeString(strings.TrimSpace(localKeyBase64))
	if err != nil {
		return nil, fmt.Errorf("decode localKey: %w", err)
	}
	if len(keyMaterial) != 64 {
		return nil, fmt.Errorf("unexpected localKey length %d (expected 64)", len(keyMaterial))
	}
	aesKey := keyMaterial[:32]
	macKey := keyMaterial[32:]

	if len(blob) < aes.BlockSize+aes.BlockSize+sha256.Size {
		return nil, errors.New("attachment ciphertext too short")
	}
	iv := blob[:aes.BlockSize]
	macOffset := len(blob) - sha256.Size
	ciphertext := blob[aes.BlockSize:macOffset]
	expectedMAC := blob[macOffset:]

	mac := hmac.New(sha256.New, macKey)
	mac.Write(blob[:macOffset])
	if !hmac.Equal(mac.Sum(nil), expectedMAC) {
		return nil, errors.New("attachment HMAC verification failed")
	}
	if len(ciphertext)%aes.BlockSize != 0 {
		return nil, errors.New("attachment ciphertext not block-aligned")
	}

	block, err := aes.NewCipher(aesKey)
	if err != nil {
		return nil, err
	}
	plain := make([]byte, len(ciphertext))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(plain, ciphertext)
	return pkcs7Unpad(plain, aes.BlockSize)
}

func pkcs7Unpad(data []byte, blockSize int) ([]byte, error) {
	if len(data) == 0 || len(data)%blockSize != 0 {
		return nil, errors.New("invalid padded length")
	}
	pad := int(data[len(data)-1])
	if pad == 0 || pad > blockSize || pad > len(data) {
		return nil, errors.New("invalid pkcs7 padding")
	}
	for i := len(data) - pad; i < len(data); i++ {
		if int(data[i]) != pad {
			return nil, errors.New("corrupt pkcs7 padding")
		}
	}
	return data[:len(data)-pad], nil
}

// ImportDesktop imports Signal Desktop's local macOS history into SignalRelay's SQLite DB and media store.
func ImportDesktop(ctx context.Context, st *store.Store, ms *media.Store, opts Options) (*Report, error) {
	signalDir := opts.SignalDir
	if signalDir == "" {
		signalDir = DefaultSignalDesktopDir()
	}
	sqlcipherBin := opts.SQLCipherBin
	if sqlcipherBin == "" {
		sqlcipherBin = "sqlcipher"
	}
	if _, err := exec.LookPath(sqlcipherBin); err != nil {
		return nil, fmt.Errorf("sqlcipher binary not found (%q): install with `brew install sqlcipher`", sqlcipherBin)
	}

	// 1. Read Signal Desktop config.json for key / encryptedKey
	cfgBytes, err := os.ReadFile(filepath.Join(signalDir, "config.json"))
	if err != nil {
		return nil, fmt.Errorf("read Signal Desktop config.json: %w", err)
	}
	var sdCfg struct {
		Key          string `json:"key"`
		EncryptedKey string `json:"encryptedKey"`
	}
	if err := json.Unmarshal(cfgBytes, &sdCfg); err != nil {
		return nil, fmt.Errorf("parse Signal Desktop config.json: %w", err)
	}

	sqlKey := strings.TrimSpace(opts.SQLCipherKey)
	if sqlKey == "" {
		sqlKey = strings.TrimSpace(sdCfg.Key)
	}
	if sqlKey == "" {
		if sdCfg.EncryptedKey == "" {
			return nil, errors.New("Signal Desktop config.json contains neither 'key' nor 'encryptedKey'")
		}
		sqlKey, err = unwrapDesktopSQLCipherKey(ctx, signalDir, sdCfg.EncryptedKey, opts.KeychainSecret)
		if err != nil {
			return nil, fmt.Errorf("unwrap Signal Desktop SQLCipher key (you can also pass --sqlcipher-key): %w", err)
		}
	}

	// 2. Copy SQLite DB (+ WAL/SHM) to a temp directory so live Signal Desktop is never locked or modified.
	tmpDir, err := os.MkdirTemp("", "signal-relay-import-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)

	srcDB := filepath.Join(signalDir, "sql", "db.sqlite")
	dstDB := filepath.Join(tmpDir, "db.sqlite")
	if err := copyFile(srcDB, dstDB); err != nil {
		return nil, fmt.Errorf("copy Signal Desktop db.sqlite: %w", err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(srcDB + suffix); err == nil {
			_ = copyFile(srcDB+suffix, dstDB+suffix)
		}
	}

	// 3. Introspect conversations schema (Signal Desktop schemas vary across versions, e.g. uuid was removed in favor of serviceId)
	convCols, err := getTableColumns(ctx, sqlcipherBin, dstDB, sqlKey, "conversations")
	if err != nil {
		return nil, fmt.Errorf("inspect Signal Desktop conversations schema: %w", err)
	}

	type sdConv struct {
		ID                string `json:"id"`
		Type              string `json:"type"`
		E164              string `json:"e164"`
		ServiceID         string `json:"serviceId"`
		UUID              string `json:"uuid"`
		ACI               string `json:"aci"`
		GroupID           string `json:"groupId"`
		Name              string `json:"name"`
		ProfileName       string `json:"profileName"`
		ProfileFamilyName string `json:"profileFamilyName"`
		ProfileFullName   string `json:"profileFullName"`
		ActiveAt          int64  `json:"active_at"`
		JSON              string `json:"json"`
	}
	var convRows []sdConv
	if err := runSQLCipherJSON(ctx, sqlcipherBin, dstDB, sqlKey, buildConversationsQuery(convCols), &convRows); err != nil {
		return nil, fmt.Errorf("query Signal Desktop conversations: %w", err)
	}

	report := &Report{}
	convIDMap := make(map[string]string, len(convRows)) // Signal Desktop conv.id -> SignalRelay canonical conv.id
	attachDir := filepath.Join(signalDir, "attachments.noindex")

	importAvatar := func(ref *struct {
		Path     string `json:"path"`
		LocalKey string `json:"localKey"`
	}) string {
		if opts.DryRun || ms == nil || ref == nil || ref.Path == "" {
			return ""
		}
		raw, err := os.ReadFile(filepath.Join(attachDir, ref.Path))
		if err != nil {
			return ""
		}
		plain, err := DecryptSignalDesktopAttachment(raw, ref.LocalKey)
		if err != nil {
			return ""
		}
		saved, err := ms.SaveBytes(plain, "", "avatar.jpg")
		if err != nil {
			return ""
		}
		return saved.LocalPath
	}

	for _, c := range convRows {
		if c.ID == "" {
			continue
		}
		type sdAvatarRef struct {
			Path     string `json:"path"`
			LocalKey string `json:"localKey"`
		}
		var cMeta struct {
			GroupID       string       `json:"groupId"`
			UUID          string       `json:"uuid"`
			E164          string       `json:"e164"`
			Name          string       `json:"name"`
			Avatar        *sdAvatarRef `json:"avatar"`
			ProfileAvatar *sdAvatarRef `json:"profileAvatar"`
		}
		if c.JSON != "" {
			_ = json.Unmarshal([]byte(c.JSON), &cMeta)
		}

		avatarRef := cMeta.ProfileAvatar
		if avatarRef == nil || avatarRef.Path == "" {
			avatarRef = cMeta.Avatar
		}
		var avatarPath string
		if avatarRef != nil && avatarRef.Path != "" {
			avatarPath = importAvatar((*struct {
				Path     string `json:"path"`
				LocalKey string `json:"localKey"`
			})(avatarRef))
		}

		if c.Type == "group" {
			gid := firstNonEmpty(c.GroupID, cMeta.GroupID, c.ID)
			convIDMap[c.ID] = gid
			report.Conversations++
			if !opts.DryRun {
				_, _ = st.UpsertConversation(ctx, store.Conversation{
					ID:         gid,
					Type:       "group",
					Title:      firstNonEmpty(c.Name, cMeta.Name),
					AvatarPath: avatarPath,
					UpdatedAt:  c.ActiveAt,
				})
			}
		} else {
			uid := strings.TrimPrefix(firstNonEmpty(c.ServiceID, c.ACI, c.UUID, cMeta.UUID), "ACI:")
			e164 := firstNonEmpty(c.E164, cMeta.E164)
			if uid == "" && e164 == "" {
				report.Skipped++
				continue
			}
			profName := c.ProfileFullName
			if profName == "" {
				profName = strings.TrimSpace(c.ProfileName + " " + c.ProfileFamilyName)
			}
			canonicalID := firstNonEmpty(uid, e164)
			convIDMap[c.ID] = canonicalID
			report.Contacts++
			report.Conversations++
			if !opts.DryRun {
				contact, err := st.UpsertContact(ctx, store.Contact{
					UUID:        uid,
					PhoneNumber: e164,
					ContactName: firstNonEmpty(c.Name, cMeta.Name),
					ProfileName: profName,
					AvatarPath:  avatarPath,
					UpdatedAt:   c.ActiveAt,
				})
				if err == nil {
					convIDMap[c.ID] = contact.ID
					cType := "direct"
					title := contact.DisplayName()
					if contact.IsSelf {
						cType = "note_to_self"
						title = "Note to Self"
					}
					_, _ = st.UpsertConversation(ctx, store.Conversation{
						ID:         contact.ID,
						Type:       cType,
						Title:      title,
						AvatarPath: avatarPath,
						UpdatedAt:  c.ActiveAt,
					})
				}
			}
		}
	}

	// 4. Introspect messages schema & query messages
	msgCols, err := getTableColumns(ctx, sqlcipherBin, dstDB, sqlKey, "messages")
	if err != nil {
		return nil, fmt.Errorf("inspect Signal Desktop messages schema: %w", err)
	}

	type sdMsg struct {
		ID             string `json:"id"`
		ConversationID string `json:"conversationId"`
		SentAt         int64  `json:"sent_at"`
		Type           string `json:"type"`
		Source         string `json:"source"`
		SourceService  string `json:"sourceServiceId"`
		SourceUUID     string `json:"sourceUuid"`
		SourceACI      string `json:"sourceAci"`
		Body           string `json:"body"`
		JSON           string `json:"json"`
	}
	var msgRows []sdMsg
	if err := runSQLCipherJSON(ctx, sqlcipherBin, dstDB, sqlKey, buildMessagesQuery(msgCols), &msgRows); err != nil {
		return nil, fmt.Errorf("query Signal Desktop messages: %w", err)
	}

	// 4b. Optionally query message_attachments table (present in modern Signal Desktop 7.x+)
	type sdAttachment struct {
		MessageID   string `json:"messageId"`
		ContentType string `json:"contentType"`
		FileName    string `json:"fileName"`
		Path        string `json:"path"`
		Size        int64  `json:"size"`
		Width       *int   `json:"width"`
		Height      *int   `json:"height"`
		LocalKey    string `json:"localKey"`
		Flags       int    `json:"flags"`
		IsVoiceNote int    `json:"isVoiceNote"`
	}
	tableAttachments := make(map[string][]sdAttachment)
	if attCols, err := getTableColumns(ctx, sqlcipherBin, dstDB, sqlKey, "message_attachments"); err == nil && len(attCols) > 0 {
		var attRows []sdAttachment
		if err := runSQLCipherJSON(ctx, sqlcipherBin, dstDB, sqlKey, buildAttachmentsQuery(attCols), &attRows); err == nil {
			for _, a := range attRows {
				if a.MessageID != "" && a.Path != "" {
					tableAttachments[a.MessageID] = append(tableAttachments[a.MessageID], a)
				}
			}
		}
	}

	// 4c. Optionally query reactions table (present in modern Signal Desktop versions)
	type sdReaction struct {
		MessageID string `json:"messageId"`
		Emoji     string `json:"emoji"`
		FromID    string `json:"fromId"`
		Timestamp int64  `json:"timestamp"`
	}
	tableReactions := make(map[string][]sdReaction)
	if rxCols, err := getTableColumns(ctx, sqlcipherBin, dstDB, sqlKey, "reactions"); err == nil && len(rxCols) > 0 {
		var rxRows []sdReaction
		if err := runSQLCipherJSON(ctx, sqlcipherBin, dstDB, sqlKey, buildReactionsQuery(rxCols), &rxRows); err == nil {
			for _, r := range rxRows {
				if r.MessageID != "" && r.Emoji != "" {
					tableReactions[r.MessageID] = append(tableReactions[r.MessageID], r)
				}
			}
		}
	}

	selfID := ""
	if self, err := st.GetSelfContact(ctx); err == nil {
		selfID = self.ID
	}

	for _, m := range msgRows {
		targetConvID, ok := convIDMap[m.ConversationID]
		if !ok || targetConvID == "" {
			report.Skipped++
			continue
		}

		var meta struct {
			Quote *struct {
				ID     int64  `json:"id"`
				Author string `json:"author"`
				Text   string `json:"text"`
			} `json:"quote"`
			Attachments []sdAttachment `json:"attachments"`
			Reactions   []sdReaction   `json:"reactions"`
			IsDeleted   bool           `json:"isDeleted"`
		}
		if m.JSON != "" {
			_ = json.Unmarshal([]byte(m.JSON), &meta)
		}

		// Merge attachments from message_attachments table + inline JSON (deduplicated by path)
		allAttachments := make([]sdAttachment, 0, len(meta.Attachments)+len(tableAttachments[m.ID]))
		seenPaths := make(map[string]bool)
		for _, a := range meta.Attachments {
			if a.Path != "" && !seenPaths[a.Path] {
				seenPaths[a.Path] = true
				allAttachments = append(allAttachments, a)
			}
		}
		for _, a := range tableAttachments[m.ID] {
			if a.Path != "" && !seenPaths[a.Path] {
				seenPaths[a.Path] = true
				allAttachments = append(allAttachments, a)
			}
		}

		// Merge reactions from reactions table + inline JSON
		allReactions := make([]sdReaction, 0, len(meta.Reactions)+len(tableReactions[m.ID]))
		allReactions = append(allReactions, meta.Reactions...)
		allReactions = append(allReactions, tableReactions[m.ID]...)

		isOutgoing := m.Type == "outgoing"
		senderID := firstNonEmpty(
			strings.TrimPrefix(m.SourceService, "ACI:"),
			strings.TrimPrefix(m.SourceACI, "ACI:"),
			m.SourceUUID,
			m.Source,
		)
		if isOutgoing && selfID != "" {
			senderID = selfID
		}
		if senderID == "" {
			senderID = targetConvID
		}

		report.Messages++
		if opts.DryRun {
			report.Attachments += len(allAttachments)
			report.Reactions += len(allReactions)
			continue
		}

		msgModel := store.Message{
			ConversationID:  targetConvID,
			SignalTimestamp: m.SentAt,
			SenderID:        senderID,
			IsOutgoing:      isOutgoing,
			Body:            m.Body,
			DeliveryStatus:  "delivered",
			IsDeleted:       meta.IsDeleted,
			CreatedAt:       m.SentAt,
		}
		if meta.Quote != nil && meta.Quote.ID > 0 {
			qts := meta.Quote.ID
			msgModel.QuoteTimestamp = &qts
			msgModel.QuoteAuthorID = meta.Quote.Author
			msgModel.QuoteBody = meta.Quote.Text
		}

		persisted, _, err := st.UpsertMessage(ctx, msgModel)
		if err != nil {
			report.Skipped++
			continue
		}

		// Import reactions
		for _, rx := range allReactions {
			if rx.Emoji == "" {
				continue
			}
			actor := rx.FromID
			if mapped, ok := convIDMap[actor]; ok {
				actor = mapped
			}
			if actor == "" {
				actor = senderID
			}
			rxTS := rx.Timestamp
			if rxTS == 0 {
				rxTS = m.SentAt
			}
			if err := st.UpsertReaction(ctx, store.Reaction{
				MessageID: persisted.ID,
				SenderID:  actor,
				Emoji:     rx.Emoji,
				CreatedAt: rxTS,
			}); err == nil {
				report.Reactions++
			}
		}

		// Import attachments if not already present on message
		if ms != nil && len(allAttachments) > 0 && len(persisted.Attachments) == 0 {
			for _, att := range allAttachments {
				if att.Path == "" {
					continue
				}
				fullPath := filepath.Join(attachDir, att.Path)
				raw, err := os.ReadFile(fullPath)
				if err != nil {
					continue
				}
				plain, err := DecryptSignalDesktopAttachment(raw, att.LocalKey)
				if err != nil {
					continue
				}
				saved, err := ms.SaveBytes(plain, att.ContentType, att.FileName)
				if err != nil {
					continue
				}
				if err := st.AddAttachment(ctx, store.Attachment{
					ID:          uuid.NewString(),
					MessageID:   persisted.ID,
					ContentType: saved.ContentType,
					Filename:    att.FileName,
					Size:        saved.Size,
					Width:       att.Width,
					Height:      att.Height,
					VoiceNote:   att.IsVoiceNote != 0 || (att.Flags&1) != 0,
					LocalPath:   saved.LocalPath,
					SHA256:      saved.SHA256,
					CreatedAt:   m.SentAt,
				}); err == nil {
					report.Attachments++
				}
			}
		}
	}

	// Reset unread counts on imported historical conversations so history doesn't flood unread badges
	if !opts.DryRun {
		_, _ = st.DB().ExecContext(ctx, `UPDATE conversations SET unread_count = 0, updated_at = ?`, time.Now().UnixMilli())
	}

	return report, nil
}

func getTableColumns(ctx context.Context, bin, dbPath, hexKey, table string) (map[string]bool, error) {
	var rows []struct {
		Name string `json:"name"`
	}
	query := fmt.Sprintf(`PRAGMA table_info("%s");`, table)
	if err := runSQLCipherJSON(ctx, bin, dbPath, hexKey, query, &rows); err != nil {
		return nil, err
	}
	cols := make(map[string]bool, len(rows))
	for _, r := range rows {
		cols[r.Name] = true
	}
	return cols, nil
}

func textCol(cols map[string]bool, colName, alias string) string {
	if cols[colName] {
		return fmt.Sprintf(`COALESCE(CAST("%s" AS TEXT), '') AS %s`, colName, alias)
	}
	return fmt.Sprintf(`'' AS %s`, alias)
}

func intCol(cols map[string]bool, colName, alias string) string {
	if cols[colName] {
		return fmt.Sprintf(`COALESCE("%s", 0) AS %s`, colName, alias)
	}
	return fmt.Sprintf(`0 AS %s`, alias)
}

func nullableIntCol(cols map[string]bool, colName, alias string) string {
	if cols[colName] {
		return fmt.Sprintf(`"%s" AS %s`, colName, alias)
	}
	return fmt.Sprintf(`NULL AS %s`, alias)
}

func buildConversationsQuery(cols map[string]bool) string {
	selects := []string{
		textCol(cols, "id", "id"),
		textCol(cols, "type", "type"),
		textCol(cols, "e164", "e164"),
		textCol(cols, "serviceId", "serviceId"),
		textCol(cols, "uuid", "uuid"),
		textCol(cols, "aci", "aci"),
		textCol(cols, "groupId", "groupId"),
		textCol(cols, "name", "name"),
		textCol(cols, "profileName", "profileName"),
		textCol(cols, "profileFamilyName", "profileFamilyName"),
		textCol(cols, "profileFullName", "profileFullName"),
		intCol(cols, "active_at", "active_at"),
		textCol(cols, "json", "json"),
	}
	return "SELECT\n\t" + strings.Join(selects, ",\n\t") + "\nFROM conversations;"
}

func buildMessagesQuery(cols map[string]bool) string {
	selects := []string{
		textCol(cols, "id", "id"),
		textCol(cols, "conversationId", "conversationId"),
		intCol(cols, "sent_at", "sent_at"),
		textCol(cols, "type", "type"),
		textCol(cols, "source", "source"),
		textCol(cols, "sourceServiceId", "sourceServiceId"),
		textCol(cols, "sourceUuid", "sourceUuid"),
		textCol(cols, "sourceAci", "sourceAci"),
		textCol(cols, "body", "body"),
		textCol(cols, "json", "json"),
	}
	where := make([]string, 0, 2)
	if cols["sent_at"] {
		where = append(where, "sent_at > 0")
	}
	if cols["type"] {
		where = append(where, "type IN ('incoming', 'outgoing')")
	}
	q := "SELECT\n\t" + strings.Join(selects, ",\n\t") + "\nFROM messages"
	if len(where) > 0 {
		q += "\nWHERE " + strings.Join(where, " AND ")
	}
	if cols["sent_at"] {
		q += "\nORDER BY sent_at ASC"
	}
	return q + ";"
}

func buildAttachmentsQuery(cols map[string]bool) string {
	selects := []string{
		textCol(cols, "messageId", "messageId"),
		textCol(cols, "contentType", "contentType"),
		textCol(cols, "fileName", "fileName"),
		textCol(cols, "path", "path"),
		intCol(cols, "size", "size"),
		nullableIntCol(cols, "width", "width"),
		nullableIntCol(cols, "height", "height"),
		textCol(cols, "localKey", "localKey"),
		intCol(cols, "flags", "flags"),
		intCol(cols, "isVoiceNote", "isVoiceNote"),
	}
	q := "SELECT\n\t" + strings.Join(selects, ",\n\t") + "\nFROM message_attachments"
	if cols["path"] {
		q += "\nWHERE path IS NOT NULL AND path != ''"
	}
	return q + ";"
}

func buildReactionsQuery(cols map[string]bool) string {
	tsCol := "timestamp"
	if !cols["timestamp"] && cols["targetTimestamp"] {
		tsCol = "targetTimestamp"
	}
	selects := []string{
		textCol(cols, "messageId", "messageId"),
		textCol(cols, "emoji", "emoji"),
		textCol(cols, "fromId", "fromId"),
		intCol(cols, tsCol, "timestamp"),
	}
	return "SELECT\n\t" + strings.Join(selects, ",\n\t") + "\nFROM reactions;"
}

func unwrapDesktopSQLCipherKey(ctx context.Context, signalDir, encryptedHex, secretOverride string) (string, error) {
	switch runtime.GOOS {
	case "darwin":
		secret := secretOverride
		if secret == "" {
			var err error
			secret, err = readMacKeychainSecret(ctx)
			if err != nil {
				return "", fmt.Errorf("read macOS Keychain 'Signal Safe Storage': %w", err)
			}
		}
		return UnwrapOSCryptKey(encryptedHex, secret)

	case "linux":
		raw, err := hex.DecodeString(strings.TrimSpace(encryptedHex))
		if err != nil {
			return "", fmt.Errorf("hex decode encryptedKey: %w", err)
		}
		prefix := ""
		if len(raw) >= 3 {
			prefix = string(raw[:3])
		}
		secret := secretOverride
		if secret == "" {
			if prefix == "v10" {
				secret = "peanuts"
			} else {
				secret, err = readLinuxKeyringSecret(ctx)
				if err != nil {
					return "", fmt.Errorf("read Linux keyring secret (install libsecret-tools or pass --sqlcipher-key): %w", err)
				}
			}
		}
		return UnwrapLinuxOSCryptKey(encryptedHex, secret)

	case "windows":
		masterKey, err := readWindowsMasterKey(ctx, signalDir)
		if err != nil {
			return "", err
		}
		return UnwrapWindowsOSCryptKey(encryptedHex, masterKey)

	default:
		return "", fmt.Errorf("automatic Signal Desktop key unwrapping is not supported on %s; pass --sqlcipher-key", runtime.GOOS)
	}
}

func readMacKeychainSecret(ctx context.Context) (string, error) {
	cmd := exec.CommandContext(ctx, "security", "find-generic-password", "-ws", "Signal Safe Storage")
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func readLinuxKeyringSecret(ctx context.Context) (string, error) {
	// Electron safeStorage stores the secret under application=Signal in GNOME Keyring / Secret Service.
	for _, args := range [][]string{
		{"lookup", "application", "Signal"},
		{"lookup", "service", "Signal Safe Storage"},
	} {
		cmd := exec.CommandContext(ctx, "secret-tool", args...)
		if out, err := cmd.Output(); err == nil {
			if s := strings.TrimSpace(string(out)); s != "" {
				return s, nil
			}
		}
	}
	return "", errors.New("could not find 'Signal' secret via secret-tool")
}

func readWindowsMasterKey(ctx context.Context, signalDir string) ([]byte, error) {
	lsBytes, err := os.ReadFile(filepath.Join(signalDir, "Local State"))
	if err != nil {
		return nil, fmt.Errorf("read Signal Desktop Local State: %w", err)
	}
	var ls struct {
		OSCrypt struct {
			EncryptedKey string `json:"encrypted_key"`
		} `json:"os_crypt"`
	}
	if err := json.Unmarshal(lsBytes, &ls); err != nil || ls.OSCrypt.EncryptedKey == "" {
		return nil, errors.New("Local State missing os_crypt.encrypted_key")
	}
	raw, err := base64.StdEncoding.DecodeString(ls.OSCrypt.EncryptedKey)
	if err != nil || len(raw) <= 5 || string(raw[:5]) != "DPAPI" {
		return nil, errors.New("unexpected Local State encrypted_key format (expected DPAPI prefix)")
	}
	dpapiB64 := base64.StdEncoding.EncodeToString(raw[5:])
	psScript := fmt.Sprintf(`Add-Type -AssemblyName System.Security; $b=[Convert]::FromBase64String('%s'); $p=[System.Security.Cryptography.ProtectedData]::Unprotect($b,$null,[System.Security.Cryptography.DataProtectionScope]::CurrentUser); [Convert]::ToBase64String($p)`, dpapiB64)
	cmd := exec.CommandContext(ctx, "powershell", "-NoProfile", "-NonInteractive", "-Command", psScript)
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("DPAPI unprotect failed: %w", err)
	}
	return base64.StdEncoding.DecodeString(strings.TrimSpace(string(out)))
}

func runSQLCipherJSON(ctx context.Context, bin, dbPath, hexKey, query string, dst any) error {
	script := fmt.Sprintf("PRAGMA key = \"x'%s'\";\nPRAGMA cipher_compatibility = 4;\n.mode json\n%s\n", hexKey, query)
	cmd := exec.CommandContext(ctx, bin, dbPath)
	cmd.Stdin = strings.NewReader(script)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("sqlcipher failed: %v (%s)", err, strings.TrimSpace(stderr.String()))
	}

	// sqlcipher outputs "ok\n" from PRAGMA before the JSON array; find first '['
	outStr := strings.TrimSpace(stdout.String())
	idx := strings.IndexByte(outStr, '[')
	if idx == -1 {
		// Empty result set in sqlite `.mode json` outputs nothing
		return nil
	}
	return json.Unmarshal([]byte(outStr[idx:]), dst)
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, in)
	return err
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
