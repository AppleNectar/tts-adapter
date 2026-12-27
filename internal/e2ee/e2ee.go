package e2ee

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	ProtocolVersion = 1
	Algorithm       = "X25519-HKDF-SHA256-AES-256-GCM"
	HKDFInfoPrefix  = "tts-adapter:e2ee:v1:"
	AADPurpose      = "tts-adapter:speak:v1"

	PublicKeySize  = 32
	PrivateKeySize = 32
	SaltSize       = 32
	NonceSize      = 12
	GCMTagSize     = 16

	MaxEnvelopeBytes = 64 * 1024
	MaxTimestampSkew = 5 * time.Minute
	NonceRetention   = 15 * time.Minute

	MinMsgIDLen = 16
	MaxMsgIDLen = 128
)

var (
	ErrInvalidEnvelope   = errors.New("invalid encrypted envelope")
	ErrUnsupportedAlg    = errors.New("unsupported encryption version or algorithm")
	ErrDecryptFailed     = errors.New("decryption or authentication failed")
	ErrInvalidPayload    = errors.New("invalid decrypted payload")
	ErrTimestampSkew     = errors.New("message timestamp is outside the allowed window")
	ErrInvalidMessageID  = errors.New("invalid msg_id in decrypted payload")
	ErrInvalidKeyID      = errors.New("invalid key id")
	ErrInvalidPublicKey  = errors.New("invalid X25519 public key")
	ErrInvalidPrivateKey = errors.New("invalid X25519 private key")
)

// Envelope is the outer E2EE JSON container transmitted over HTTP.
type Envelope struct {
	Version    int    `json:"v"`
	Alg        string `json:"alg"`
	KeyID      string `json:"kid"`
	EPK        string `json:"epk"`
	Salt       string `json:"salt"`
	Nonce      string `json:"nonce"`
	Ciphertext string `json:"ciphertext"`
}

// SpeakPayload is the decrypted inner JSON payload.
type SpeakPayload struct {
	MsgID    string `json:"msg_id"`
	TS       int64  `json:"ts"`
	Text     string `json:"text"`
	Model    string `json:"model,omitempty"`
	Voice    string `json:"voice,omitempty"`
	AutoPlay *bool  `json:"auto_play,omitempty"`
}

// KeyPair holds a newly generated X25519 key pair.
type KeyPair struct {
	KeyID      string
	PublicKey  string // raw 32 bytes, unpadded base64url (matches JWK x)
	PrivateKey []byte // raw 32 bytes
}

// GenerateKeyPair generates a fresh X25519 key pair and key ID.
func GenerateKeyPair() (*KeyPair, error) {
	priv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate x25519 key: %w", err)
	}
	kid, err := NewKeyID()
	if err != nil {
		return nil, err
	}
	return &KeyPair{
		KeyID:      kid,
		PublicKey:  base64.RawURLEncoding.EncodeToString(priv.PublicKey().Bytes()),
		PrivateKey: append([]byte(nil), priv.Bytes()...),
	}, nil
}

// NewKeyID builds a sortable, URL-safe key identifier such as "ek_20261227_a1b2c3".
func NewKeyID() (string, error) {
	var rnd [4]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return "", fmt.Errorf("generate key id: %w", err)
	}
	return fmt.Sprintf("ek_%s_%s", time.Now().UTC().Format("20060102"), hex.EncodeToString(rnd[:3])), nil
}

// IsValidKeyID validates that kid contains only safe ASCII identifier characters.
func IsValidKeyID(kid string) bool {
	if len(kid) == 0 || len(kid) > 64 {
		return false
	}
	for i := 0; i < len(kid); i++ {
		c := kid[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// BuildAAD constructs the canonical Additional Authenticated Data binding all outer envelope metadata.
func BuildAAD(env Envelope) []byte {
	return []byte(fmt.Sprintf("%s\n%d\n%s\n%s\n%s\n%s\n%s",
		AADPurpose, env.Version, env.Alg, env.KeyID, env.EPK, env.Salt, env.Nonce))
}

// ValidateEnvelopeHeader checks structural validity of the envelope before key lookup or crypto.
func ValidateEnvelopeHeader(env Envelope) error {
	if env.Version != ProtocolVersion || env.Alg != Algorithm {
		return ErrUnsupportedAlg
	}
	if !IsValidKeyID(env.KeyID) {
		return ErrInvalidKeyID
	}
	if env.EPK == "" || env.Salt == "" || env.Nonce == "" || env.Ciphertext == "" {
		return ErrInvalidEnvelope
	}
	return nil
}

// Encrypt seals payload into a v1 Envelope for the specified recipient public key (raw 32B unpadded base64url).
func Encrypt(kid string, recipientPubB64 string, payload SpeakPayload) (*Envelope, error) {
	ephemPriv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate ephemeral key: %w", err)
	}
	var salt [SaltSize]byte
	if _, err := rand.Read(salt[:]); err != nil {
		return nil, fmt.Errorf("generate salt: %w", err)
	}
	var nonce [NonceSize]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, fmt.Errorf("generate nonce: %w", err)
	}
	return EncryptWithParams(kid, recipientPubB64, payload, ephemPriv.Bytes(), salt[:], nonce[:])
}

// EncryptWithParams seals payload using caller-supplied ephemeral key, salt, and nonce (used for deterministic test vectors).
func EncryptWithParams(kid string, recipientPubB64 string, payload SpeakPayload, ephemPrivRaw, salt, nonce []byte) (*Envelope, error) {
	if !IsValidKeyID(kid) {
		return nil, ErrInvalidKeyID
	}
	pubRaw, err := decodeExactB64URL(recipientPubB64, PublicKeySize)
	if err != nil {
		return nil, ErrInvalidPublicKey
	}
	recipientPub, err := ecdh.X25519().NewPublicKey(pubRaw)
	if err != nil {
		return nil, ErrInvalidPublicKey
	}
	if len(ephemPrivRaw) != PrivateKeySize {
		return nil, ErrInvalidPrivateKey
	}
	ephemPriv, err := ecdh.X25519().NewPrivateKey(ephemPrivRaw)
	if err != nil {
		return nil, ErrInvalidPrivateKey
	}
	if len(salt) != SaltSize || len(nonce) != NonceSize {
		return nil, ErrInvalidEnvelope
	}

	shared, err := ephemPriv.ECDH(recipientPub)
	if err != nil {
		return nil, fmt.Errorf("ecdh: %w", err)
	}
	defer clear(shared)

	aesKey, err := hkdf.Key(sha256.New, shared, salt, HKDFInfoPrefix+kid, 32)
	if err != nil {
		return nil, fmt.Errorf("hkdf: %w", err)
	}
	defer clear(aesKey)

	env := Envelope{
		Version: ProtocolVersion,
		Alg:     Algorithm,
		KeyID:   kid,
		EPK:     base64.RawURLEncoding.EncodeToString(ephemPriv.PublicKey().Bytes()),
		Salt:    base64.RawURLEncoding.EncodeToString(salt),
		Nonce:   base64.RawURLEncoding.EncodeToString(nonce),
	}

	plaintext, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal payload: %w", err)
	}

	block, err := aes.NewCipher(aesKey)
	if err != nil {
		return nil, fmt.Errorf("aes cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("aes gcm: %w", err)
	}
	sealed := gcm.Seal(nil, nonce, plaintext, BuildAAD(env))
	env.Ciphertext = base64.RawURLEncoding.EncodeToString(sealed)
	return &env, nil
}

// Decrypt authenticates and decrypts env with recipientPrivRaw, then validates msg_id and timestamp against now.
func Decrypt(env Envelope, recipientPrivRaw []byte, now time.Time) (*SpeakPayload, error) {
	if err := ValidateEnvelopeHeader(env); err != nil {
		return nil, err
	}
	if len(recipientPrivRaw) != PrivateKeySize {
		return nil, ErrInvalidPrivateKey
	}

	epkRaw, err := decodeExactB64URL(env.EPK, PublicKeySize)
	if err != nil {
		return nil, ErrInvalidEnvelope
	}
	salt, err := decodeExactB64URL(env.Salt, SaltSize)
	if err != nil {
		return nil, ErrInvalidEnvelope
	}
	nonce, err := decodeExactB64URL(env.Nonce, NonceSize)
	if err != nil {
		return nil, ErrInvalidEnvelope
	}
	ctRaw, err := base64.RawURLEncoding.Strict().DecodeString(env.Ciphertext)
	if err != nil || len(ctRaw) < GCMTagSize {
		return nil, ErrInvalidEnvelope
	}

	priv, err := ecdh.X25519().NewPrivateKey(recipientPrivRaw)
	if err != nil {
		return nil, ErrInvalidPrivateKey
	}
	epk, err := ecdh.X25519().NewPublicKey(epkRaw)
	if err != nil {
		return nil, ErrInvalidEnvelope
	}

	shared, err := priv.ECDH(epk)
	if err != nil {
		return nil, ErrDecryptFailed
	}
	defer clear(shared)

	aesKey, err := hkdf.Key(sha256.New, shared, salt, HKDFInfoPrefix+env.KeyID, 32)
	if err != nil {
		return nil, ErrDecryptFailed
	}
	defer clear(aesKey)

	block, err := aes.NewCipher(aesKey)
	if err != nil {
		return nil, ErrDecryptFailed
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, ErrDecryptFailed
	}

	plaintext, err := gcm.Open(nil, nonce, ctRaw, BuildAAD(env))
	if err != nil {
		return nil, ErrDecryptFailed
	}

	var payload SpeakPayload
	if err := json.Unmarshal(plaintext, &payload); err != nil {
		return nil, ErrInvalidPayload
	}

	if err := ValidatePayload(&payload, now); err != nil {
		return nil, err
	}
	return &payload, nil
}

// ValidatePayload validates replay metadata (msg_id and ts) and basic fields of the decrypted payload.
func ValidatePayload(p *SpeakPayload, now time.Time) error {
	p.MsgID = strings.TrimSpace(p.MsgID)
	if !isValidMsgID(p.MsgID) {
		return ErrInvalidMessageID
	}
	if p.TS <= 0 {
		return ErrTimestampSkew
	}
	skew := now.Unix() - p.TS
	if skew < 0 {
		skew = -skew
	}
	if skew > int64(MaxTimestampSkew.Seconds()) {
		return ErrTimestampSkew
	}
	return nil
}

func isValidMsgID(id string) bool {
	if len(id) < MinMsgIDLen || len(id) > MaxMsgIDLen {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		// Printable ASCII excluding whitespace
		if c <= 0x20 || c >= 0x7f {
			return false
		}
	}
	return true
}

func decodeExactB64URL(s string, expectedLen int) ([]byte, error) {
	b, err := base64.RawURLEncoding.Strict().DecodeString(s)
	if err != nil || len(b) != expectedLen {
		return nil, ErrInvalidEnvelope
	}
	return b, nil
}
