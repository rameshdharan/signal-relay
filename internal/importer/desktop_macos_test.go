package importer

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"testing"

	"golang.org/x/crypto/pbkdf2"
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
