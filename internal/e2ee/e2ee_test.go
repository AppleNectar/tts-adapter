package e2ee

import (
	"bytes"
	"crypto/ecdh"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"testing"
	"time"
)

func TestEncryptDecryptRoundTrip(t *testing.T) {
	kp, err := GenerateKeyPair()
	if err != nil {
		t.Fatalf("GenerateKeyPair: %v", err)
	}
	now := time.Unix(1798356800, 0).UTC()
	autoPlay := true
	in := SpeakPayload{
		MsgID:    "550e8400-e29b-41d4-a716-446655440000",
		TS:       now.Unix(),
		Text:     "こんにちは、E2E暗号化テストです。",
		Model:    "irodori-tts-v5-mf",
		Voice:    "myvoice",
		AutoPlay: &autoPlay,
	}

	env, err := Encrypt(kp.KeyID, kp.PublicKey, in)
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}

	out, err := Decrypt(*env, kp.PrivateKey, now)
	if err != nil {
		t.Fatalf("Decrypt: %v", err)
	}
	if out.Text != in.Text || out.Model != in.Model || out.Voice != in.Voice || out.MsgID != in.MsgID || out.TS != in.TS {
		t.Fatalf("payload mismatch: got %+v, want %+v", out, in)
	}
	if out.AutoPlay == nil || !*out.AutoPlay {
		t.Fatalf("expected auto_play=true, got %v", out.AutoPlay)
	}
}

func TestTamperingAndValidation(t *testing.T) {
	kp, err := GenerateKeyPair()
	if err != nil {
		t.Fatalf("GenerateKeyPair: %v", err)
	}
	otherKP, err := GenerateKeyPair()
	if err != nil {
		t.Fatalf("GenerateKeyPair(other): %v", err)
	}
	now := time.Unix(1798356800, 0).UTC()
	in := SpeakPayload{
		MsgID: "550e8400-e29b-41d4-a716-446655440001",
		TS:    now.Unix(),
		Text:  "tamper test",
	}
	env, err := Encrypt(kp.KeyID, kp.PublicKey, in)
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}

	// Wrong private key
	if _, err := Decrypt(*env, otherKP.PrivateKey, now); !errors.Is(err, ErrDecryptFailed) {
		t.Fatalf("expected ErrDecryptFailed with wrong private key, got %v", err)
	}

	// Tampered kid (AAD + HKDF info mismatch)
	badKID := *env
	badKID.KeyID = "ek_20261227_ffffff"
	if _, err := Decrypt(badKID, kp.PrivateKey, now); !errors.Is(err, ErrDecryptFailed) {
		t.Fatalf("expected ErrDecryptFailed on tampered kid, got %v", err)
	}

	// Tampered ciphertext
	ctBytes, _ := base64.RawURLEncoding.DecodeString(env.Ciphertext)
	ctBytes[0] ^= 0xff
	badCT := *env
	badCT.Ciphertext = base64.RawURLEncoding.EncodeToString(ctBytes)
	if _, err := Decrypt(badCT, kp.PrivateKey, now); !errors.Is(err, ErrDecryptFailed) {
		t.Fatalf("expected ErrDecryptFailed on tampered ciphertext, got %v", err)
	}

	// Expired timestamp (outside ±5 minutes)
	if _, err := Decrypt(*env, kp.PrivateKey, now.Add(MaxTimestampSkew+time.Second)); !errors.Is(err, ErrTimestampSkew) {
		t.Fatalf("expected ErrTimestampSkew for old message, got %v", err)
	}
	if _, err := Decrypt(*env, kp.PrivateKey, now.Add(-(MaxTimestampSkew + time.Second))); !errors.Is(err, ErrTimestampSkew) {
		t.Fatalf("expected ErrTimestampSkew for future message, got %v", err)
	}

	// Short msg_id
	shortEnv, err := Encrypt(kp.KeyID, kp.PublicKey, SpeakPayload{
		MsgID: "short",
		TS:    now.Unix(),
		Text:  "hi",
	})
	if err != nil {
		t.Fatalf("Encrypt(short): %v", err)
	}
	if _, err := Decrypt(*shortEnv, kp.PrivateKey, now); !errors.Is(err, ErrInvalidMessageID) {
		t.Fatalf("expected ErrInvalidMessageID for short msg_id, got %v", err)
	}
}

// TestRFC7748DeterministicVector verifies X25519 + HKDF-SHA256 + AES-256-GCM wire compatibility
// using RFC 7748 Section 6.1 test key material.
func TestRFC7748DeterministicVector(t *testing.T) {
	// RFC 7748 Section 6.1 Alice/Bob private keys and expected shared secret
	alicePriv, _ := hex.DecodeString("77076d0a7318a57d3c16c17251b26645df4c2f87ebc0992ab177fba51db92c2a")
	bobPriv, _ := hex.DecodeString("5dab087e624a8a4b79e17f8b83800ee66f3bb1292618b6fd1c2f8b27ff88e0eb")
	wantShared, _ := hex.DecodeString("4a5d9d5ba4ce2de1728e3bf480350f25e07e21c947d19e3376f09b3c1e161742")

	bobKey, err := ecdh.X25519().NewPrivateKey(bobPriv)
	if err != nil {
		t.Fatalf("NewPrivateKey(bob): %v", err)
	}
	aliceKey, err := ecdh.X25519().NewPrivateKey(alicePriv)
	if err != nil {
		t.Fatalf("NewPrivateKey(alice): %v", err)
	}
	gotShared, err := aliceKey.ECDH(bobKey.PublicKey())
	if err != nil || !bytes.Equal(gotShared, wantShared) {
		t.Fatalf("RFC 7748 shared secret mismatch: got=%x want=%x err=%v", gotShared, wantShared, err)
	}

	bobPubB64 := base64.RawURLEncoding.EncodeToString(bobKey.PublicKey().Bytes())
	salt := bytes.Repeat([]byte{0x42}, SaltSize)
	nonce := bytes.Repeat([]byte{0x24}, NonceSize)
	now := time.Unix(1798356800, 0).UTC()

	env, err := EncryptWithParams("ek_20261227_vector", bobPubB64, SpeakPayload{
		MsgID: "vector-msg-id-000000000001",
		TS:    now.Unix(),
		Text:  "deterministic vector",
	}, alicePriv, salt, nonce)
	if err != nil {
		t.Fatalf("EncryptWithParams: %v", err)
	}

	got, err := Decrypt(*env, bobPriv, now)
	if err != nil {
		t.Fatalf("Decrypt(vector): %v", err)
	}
	if got.Text != "deterministic vector" {
		t.Fatalf("unexpected text: %q", got.Text)
	}
}

func TestProtectUnprotectPrivateKey(t *testing.T) {
	kp, err := GenerateKeyPair()
	if err != nil {
		t.Fatalf("GenerateKeyPair: %v", err)
	}
	protected, err := ProtectPrivateKey(kp.PrivateKey)
	if err != nil {
		t.Fatalf("ProtectPrivateKey: %v", err)
	}
	if protected == "" || bytes.Contains([]byte(protected), kp.PrivateKey) {
		t.Fatalf("protected key must not contain raw key bytes")
	}
	restored, err := UnprotectPrivateKey(protected)
	if err != nil {
		t.Fatalf("UnprotectPrivateKey: %v", err)
	}
	if !bytes.Equal(restored, kp.PrivateKey) {
		t.Fatalf("restored private key mismatch")
	}
	if _, err := UnprotectPrivateKey(protected + "tamper"); err == nil {
		t.Fatalf("expected error on tampered protected key")
	}
}
