package importer

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"testing"

	"golang.org/x/crypto/pbkdf2"
	_ "modernc.org/sqlite"
)

func pkcs7Pad(data []byte, blockSize int) []byte {
	pad := blockSize - (len(data) % blockSize)
	return append(data, bytes.Repeat([]byte{byte(pad)}, pad)...)
}

func TestUnwrapOSCryptKey(t *testing.T) {
	secret := "super-secret-keychain-value"
	expectedSQLKey := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	// Encrypt using the exact Chromium/Electron macOS OSCrypt v10 specification
	derivedKey := pbkdf2.Key([]byte(secret), []byte("saltysalt"), 1003, 16, sha1.New)
	block, err := aes.NewCipher(derivedKey)
	if err != nil {
		t.Fatalf("aes.NewCipher: %v", err)
	}
	padded := pkcs7Pad([]byte(expectedSQLKey), aes.BlockSize)
	ct := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, []byte("                ")).CryptBlocks(ct, padded)

	blob := append([]byte("v10"), ct...)
	encryptedHex := hex.EncodeToString(blob)

	got, err := UnwrapOSCryptKey(encryptedHex, secret)
	if err != nil {
		t.Fatalf("UnwrapOSCryptKey: %v", err)
	}
	if got != expectedSQLKey {
		t.Fatalf("expected %q, got %q", expectedSQLKey, got)
	}

	// Wrong secret must fail
	if _, err := UnwrapOSCryptKey(encryptedHex, "wrong-secret"); err == nil {
		t.Fatalf("expected error with wrong keychain secret")
	}

	// Linux v10/v11 (1 PBKDF2 iteration)
	linuxKey := pbkdf2.Key([]byte("peanuts"), []byte("saltysalt"), 1, 16, sha1.New)
	lBlock, _ := aes.NewCipher(linuxKey)
	lCT := make([]byte, len(padded))
	cipher.NewCBCEncrypter(lBlock, []byte("                ")).CryptBlocks(lCT, padded)
	linuxHex := hex.EncodeToString(append([]byte("v10"), lCT...))
	if gotLinux, err := UnwrapLinuxOSCryptKey(linuxHex, "peanuts"); err != nil || gotLinux != expectedSQLKey {
		t.Fatalf("UnwrapLinuxOSCryptKey failed: got=%q err=%v", gotLinux, err)
	}

	// Windows v10 AES-256-GCM
	winMaster := bytes.Repeat([]byte{0x42}, 32)
	wBlock, _ := aes.NewCipher(winMaster)
	gcm, _ := cipher.NewGCM(wBlock)
	nonce := bytes.Repeat([]byte{0x07}, gcm.NonceSize())
	wSealed := gcm.Seal(nil, nonce, []byte(expectedSQLKey), nil)
	winBlob := append(append([]byte("v10"), nonce...), wSealed...)
	if gotWin, err := UnwrapWindowsOSCryptKey(hex.EncodeToString(winBlob), winMaster); err != nil || gotWin != expectedSQLKey {
		t.Fatalf("UnwrapWindowsOSCryptKey failed: got=%q err=%v", gotWin, err)
	}
}

func TestDecryptSignalDesktopAttachment(t *testing.T) {
	plaintext := []byte("Hello from Signal Desktop encrypted attachment!")

	// Legacy plaintext passthrough when localKey is empty
	gotLegacy, err := DecryptSignalDesktopAttachment(plaintext, "")
	if err != nil || !bytes.Equal(gotLegacy, plaintext) {
		t.Fatalf("legacy passthrough failed: got=%q err=%v", gotLegacy, err)
	}

	// Modern AES-256-CBC + HMAC-SHA256 localKey
	aesKey := bytes.Repeat([]byte{0x11}, 32)
	macKey := bytes.Repeat([]byte{0x22}, 32)
	localKey := base64.StdEncoding.EncodeToString(append(append([]byte{}, aesKey...), macKey...))
	iv := bytes.Repeat([]byte{0x33}, 16)

	block, _ := aes.NewCipher(aesKey)
	padded := pkcs7Pad(plaintext, aes.BlockSize)
	ct := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(ct, padded)

	ivAndCT := append(append([]byte{}, iv...), ct...)
	h := hmac.New(sha256.New, macKey)
	h.Write(ivAndCT)
	blob := append(ivAndCT, h.Sum(nil)...)

	got, err := DecryptSignalDesktopAttachment(blob, localKey)
	if err != nil {
		t.Fatalf("DecryptSignalDesktopAttachment: %v", err)
	}
	if !bytes.Equal(got, plaintext) {
		t.Fatalf("expected %q, got %q", plaintext, got)
	}

	// Tampered byte must fail HMAC verification
	tampered := append([]byte{}, blob...)
	tampered[20] ^= 0xff
	if _, err := DecryptSignalDesktopAttachment(tampered, localKey); err == nil {
		t.Fatalf("expected HMAC failure on tampered attachment")
	}
}

func TestSchemaIntrospectiveQueriesModernAndLegacy(t *testing.T) {
	// Test modern Signal Desktop schema (no legacy `uuid` or `sourceUuid` columns; separate message_attachments & reactions tables)
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()

	_, err = db.Exec(`
		CREATE TABLE conversations (
			id TEXT PRIMARY KEY,
			type TEXT,
			e164 TEXT,
			serviceId TEXT,
			name TEXT,
			profileName TEXT,
			profileFamilyName TEXT,
			active_at INTEGER,
			json TEXT
		);
		CREATE TABLE messages (
			id TEXT PRIMARY KEY,
			conversationId TEXT,
			sent_at INTEGER,
			type TEXT,
			sourceServiceId TEXT,
			body TEXT,
			json TEXT
		);
		CREATE TABLE message_attachments (
			messageId TEXT,
			contentType TEXT,
			fileName TEXT,
			path TEXT,
			size INTEGER,
			localKey TEXT,
			isVoiceNote INTEGER
		);
		CREATE TABLE reactions (
			messageId TEXT,
			emoji TEXT,
			fromId TEXT,
			targetTimestamp INTEGER
		);
		INSERT INTO conversations VALUES ('c1', 'private', '+15551234567', 'uuid-alice', '', 'Alice', 'Smith', 1700000000, '{}');
		INSERT INTO messages VALUES ('m1', 'c1', 1700000001, 'incoming', 'uuid-alice', 'hello', '{}');
		INSERT INTO message_attachments VALUES ('m1', 'image/png', 'pic.png', 'ab/pic', 123, '', 0);
		INSERT INTO reactions VALUES ('m1', '🔥', 'c1', 1700000001);
	`)
	if err != nil {
		t.Fatalf("seed modern schema: %v", err)
	}

	readCols := func(table string) map[string]bool {
		rows, err := db.Query(`PRAGMA table_info("` + table + `");`)
		if err != nil {
			t.Fatalf("pragma %s: %v", table, err)
		}
		defer rows.Close()
		cols := map[string]bool{}
		for rows.Next() {
			var cid int
			var name, typ string
			var notnull, pk int
			var dflt any
			if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
				t.Fatalf("scan pragma %s: %v", table, err)
			}
			cols[name] = true
		}
		return cols
	}

	queries := []struct {
		name string
		sql  string
	}{
		{"conversations", buildConversationsQuery(readCols("conversations"))},
		{"messages", buildMessagesQuery(readCols("messages"))},
		{"message_attachments", buildAttachmentsQuery(readCols("message_attachments"))},
		{"reactions", buildReactionsQuery(readCols("reactions"))},
	}

	for _, q := range queries {
		rows, err := db.Query(q.sql)
		if err != nil {
			t.Fatalf("query %s failed: %v\nSQL:\n%s", q.name, err, q.sql)
		}
		count := 0
		for rows.Next() {
			count++
		}
		_ = rows.Close()
		if count != 1 {
			t.Fatalf("query %s expected 1 row, got %d", q.name, count)
		}
	}
}
