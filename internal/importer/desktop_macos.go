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
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/signal-relay/signal-relay/internal/media"
	"github.com/signal-relay/signal-relay/internal/store"
	"golang.org/x/crypto/pbkdf2"
)

const (
	osCryptSalt       = "saltysalt"
	osCryptIterations = 1003
	osCryptKeyLen     = 16
	osCryptIV         = "                " // 16 ASCII spaces
)

type Options struct {
	SignalDir string
	DryRun    bool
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
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Library", "Application Support", "Signal")
}

// UnwrapOSCryptKey decrypts Electron/Chromium safeStorage v10 encryptedKey (hex-encoded)
// using macOS Keychain secret ("Signal Safe Storage").
func UnwrapOSCryptKey(encryptedHex string, keychainSecret string) (string, error) {
	raw, err := hex.DecodeString(strings.TrimSpace(encryptedHex))
	if err != nil {
		return "", fmt.Errorf("hex decode encryptedKey: %w", err)
	}
	if len(raw) < 3+aes.BlockSize || string(raw[:3]) != "v10" {
		return "", errors.New("unsupported encryptedKey format (expected v10 prefix)")
	}
	ciphertext := raw[3:]
	if len(ciphertext)%aes.BlockSize != 0 {
		return "", errors.New("encryptedKey ciphertext is not block-aligned")
	}

	derivedKey := pbkdf2.Key([]byte(keychainSecret), []byte(osCryptSalt), osCryptIterations, osCryptKeyLen, sha1.New)
	block, err := aes.NewCipher(derivedKey)
	if err != nil {
		return "", err
	}
	plain := make([]byte, len(ciphertext))
	cipher.NewCBCDecrypter(block, []byte(osCryptIV)).CryptBlocks(plain, ciphertext)

	unpadded, err := pkcs7Unpad(plain, aes.BlockSize)
	if err != nil {
		return "", fmt.Errorf("unpad OSCrypt key (wrong Keychain secret?): %w", err)
	}
	return strings.TrimSpace(string(unpadded)), nil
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

	sqlKey := strings.TrimSpace(sdCfg.Key)
	if sqlKey == "" {
		if sdCfg.EncryptedKey == "" {
			return nil, errors.New("Signal Desktop config.json contains neither 'key' nor 'encryptedKey'")
		}
		secret := opts.KeychainSecret
		if secret == "" {
			secret, err = readMacKeychainSecret(ctx)
			if err != nil {
				return nil, fmt.Errorf("read macOS Keychain 'Signal Safe Storage': %w", err)
			}
		}
		sqlKey, err = UnwrapOSCryptKey(sdCfg.EncryptedKey, secret)
		if err != nil {
			return nil, fmt.Errorf("unwrap Signal Desktop SQLCipher key: %w", err)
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

	// 3. Query conversations
	type sdConv struct {
		ID               string `json:"id"`
		Type             string `json:"type"`
		E164             string `json:"e164"`
		ServiceID        string `json:"serviceId"`
		UUID             string `json:"uuid"`
		GroupID          string `json:"groupId"`
		Name             string `json:"name"`
		ProfileName      string `json:"profileName"`
		ProfileFullName  string `json:"profileFullName"`
		ActiveAt         int64  `json:"active_at"`
	}
	var convRows []sdConv
	if err := runSQLCipherJSON(ctx, sqlcipherBin, dstDB, sqlKey, `
		SELECT
			COALESCE(id, '') AS id,
			COALESCE(type, '') AS type,
			COALESCE(e164, '') AS e164,
			COALESCE(serviceId, '') AS serviceId,
			COALESCE(uuid, '') AS uuid,
			COALESCE(groupId, '') AS groupId,
			COALESCE(name, '') AS name,
			COALESCE(profileName, '') AS profileName,
			COALESCE(profileFullName, '') AS profileFullName,
			COALESCE(active_at, 0) AS active_at
		FROM conversations;
	`, &convRows); err != nil {
		return nil, fmt.Errorf("query Signal Desktop conversations: %w", err)
	}

	report := &Report{}
	convIDMap := make(map[string]string, len(convRows)) // Signal Desktop conv.id -> SignalRelay canonical conv.id

	for _, c := range convRows {
		if c.ID == "" {
			continue
		}
		if c.Type == "group" {
			gid := c.GroupID
			if gid == "" {
				gid = c.ID
			}
			// Signal Desktop may store groupId as raw bytes/hex or base64; keep consistent string ID.
			convIDMap[c.ID] = gid
			report.Conversations++
			if !opts.DryRun {
				_, _ = st.UpsertConversation(ctx, store.Conversation{
					ID:        gid,
					Type:      "group",
					Title:     c.Name,
					UpdatedAt: c.ActiveAt,
				})
			}
		} else {
			uid := strings.TrimPrefix(firstNonEmpty(c.ServiceID, c.UUID), "ACI:")
			if uid == "" && c.E164 == "" {
				report.Skipped++
				continue
			}
			profName := firstNonEmpty(c.ProfileFullName, c.ProfileName)
			canonicalID := firstNonEmpty(uid, c.E164)
			convIDMap[c.ID] = canonicalID
			report.Contacts++
			report.Conversations++
			if !opts.DryRun {
				contact, err := st.UpsertContact(ctx, store.Contact{
					UUID:        uid,
					PhoneNumber: c.E164,
					ContactName: c.Name,
					ProfileName: profName,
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
						ID:        contact.ID,
						Type:      cType,
						Title:     title,
						UpdatedAt: c.ActiveAt,
					})
				}
			}
		}
	}

	// 4. Query messages (including JSON blob for attachments, quotes, and reactions)
	type sdMsg struct {
		ID             string `json:"id"`
		ConversationID string `json:"conversationId"`
		SentAt         int64  `json:"sent_at"`
		Type           string `json:"type"`
		Source         string `json:"source"`
		SourceService  string `json:"sourceServiceId"`
		SourceUUID     string `json:"sourceUuid"`
		Body           string `json:"body"`
		JSON           string `json:"json"`
	}
	var msgRows []sdMsg
	if err := runSQLCipherJSON(ctx, sqlcipherBin, dstDB, sqlKey, `
		SELECT
			COALESCE(id, '') AS id,
			COALESCE(conversationId, '') AS conversationId,
			COALESCE(sent_at, 0) AS sent_at,
			COALESCE(type, '') AS type,
			COALESCE(source, '') AS source,
			COALESCE(sourceServiceId, '') AS sourceServiceId,
			COALESCE(sourceUuid, '') AS sourceUuid,
			COALESCE(body, '') AS body,
			COALESCE(json, '{}') AS json
		FROM messages
		WHERE sent_at > 0 AND type IN ('incoming', 'outgoing')
		ORDER BY sent_at ASC;
	`, &msgRows); err != nil {
		return nil, fmt.Errorf("query Signal Desktop messages: %w", err)
	}

	selfID := ""
	if self, err := st.GetSelfContact(ctx); err == nil {
		selfID = self.ID
	}

	attachDir := filepath.Join(signalDir, "attachments.noindex")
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
			Attachments []struct {
				ContentType string `json:"contentType"`
				FileName    string `json:"fileName"`
				Path        string `json:"path"`
				Size        int64  `json:"size"`
				Width       *int   `json:"width"`
				Height      *int   `json:"height"`
				LocalKey    string `json:"localKey"`
				Flags       int    `json:"flags"`
			} `json:"attachments"`
			Reactions []struct {
				Emoji     string `json:"emoji"`
				FromID    string `json:"fromId"`
				Timestamp int64  `json:"timestamp"`
			} `json:"reactions"`
			IsDeleted bool `json:"isDeleted"`
		}
		_ = json.Unmarshal([]byte(m.JSON), &meta)

		isOutgoing := m.Type == "outgoing"
		senderID := firstNonEmpty(strings.TrimPrefix(m.SourceService, "ACI:"), m.SourceUUID, m.Source)
		if isOutgoing && selfID != "" {
			senderID = selfID
		}
		if senderID == "" {
			senderID = targetConvID
		}

		report.Messages++
		if opts.DryRun {
			report.Attachments += len(meta.Attachments)
			report.Reactions += len(meta.Reactions)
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
		for _, rx := range meta.Reactions {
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
		if ms != nil && len(meta.Attachments) > 0 && len(persisted.Attachments) == 0 {
			for _, att := range meta.Attachments {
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
					VoiceNote:   (att.Flags & 1) != 0,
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

func readMacKeychainSecret(ctx context.Context) (string, error) {
	cmd := exec.CommandContext(ctx, "security", "find-generic-password", "-ws", "Signal Safe Storage")
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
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
