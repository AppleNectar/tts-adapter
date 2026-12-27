package store

import (
	"errors"
	"testing"
	"time"
)

func TestE2EEKeyLifecycleAndNonces(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	// Initial active key is created automatically on Open
	keys, err := st.ListE2EEKeys()
	if err != nil {
		t.Fatalf("ListE2EEKeys: %v", err)
	}
	if len(keys) != 1 || keys[0].Status != E2EEKeyStatusActive {
		t.Fatalf("expected 1 initial active key, got %+v", keys)
	}
	firstKID := keys[0].KeyID

	// Can retrieve private key for active key
	priv1, err := st.GetE2EEPrivateKey(firstKID)
	if err != nil || len(priv1) != 32 {
		t.Fatalf("GetE2EEPrivateKey(first): len=%d err=%v", len(priv1), err)
	}

	// Rotating creates a new active key and moves old key to decrypt_only
	second, err := st.RotateE2EEKey("Rotated Key")
	if err != nil {
		t.Fatalf("RotateE2EEKey: %v", err)
	}
	if second.KeyID == firstKID || second.Status != E2EEKeyStatusActive {
		t.Fatalf("unexpected rotated key: %+v", second)
	}

	keys, err = st.ListE2EEKeys()
	if err != nil || len(keys) != 2 {
		t.Fatalf("expected 2 keys after rotation, got %+v (err=%v)", keys, err)
	}
	if keys[0].KeyID != second.KeyID || keys[0].Status != E2EEKeyStatusActive {
		t.Fatalf("expected new active key first, got %+v", keys[0])
	}
	if keys[1].KeyID != firstKID || keys[1].Status != E2EEKeyStatusDecryptOnly {
		t.Fatalf("expected old key decrypt_only, got %+v", keys[1])
	}

	// Old decrypt_only key is still usable for decryption
	if privOld, err := st.GetE2EEPrivateKey(firstKID); err != nil || len(privOld) != 32 {
		t.Fatalf("expected decrypt_only key to still decrypt, got len=%d err=%v", len(privOld), err)
	}

	// Deleting a non-revoked key must fail
	if err := st.DeleteE2EEKey(firstKID); !errors.Is(err, ErrE2EEKeyNotRevoked) {
		t.Fatalf("expected ErrE2EEKeyNotRevoked, got %v", err)
	}

	// Revoking wipes private key and blocks decryption
	if err := st.RevokeE2EEKey(firstKID); err != nil {
		t.Fatalf("RevokeE2EEKey: %v", err)
	}
	if _, err := st.GetE2EEPrivateKey(firstKID); !errors.Is(err, ErrE2EEKeyRevoked) {
		t.Fatalf("expected ErrE2EEKeyRevoked after revoke, got %v", err)
	}

	// Revoked key can now be deleted
	if err := st.DeleteE2EEKey(firstKID); err != nil {
		t.Fatalf("DeleteE2EEKey: %v", err)
	}

	// Replay nonce tracking
	now := time.Unix(1798356800, 0).UTC()
	fresh, err := st.RecordE2EENonce("msg-replay-test-0001", now, 10*time.Minute)
	if err != nil || !fresh {
		t.Fatalf("expected first nonce to be fresh, got fresh=%v err=%v", fresh, err)
	}
	fresh2, err := st.RecordE2EENonce("msg-replay-test-0001", now.Add(time.Minute), 10*time.Minute)
	if err != nil || fresh2 {
		t.Fatalf("expected duplicate nonce to be rejected, got fresh=%v err=%v", fresh2, err)
	}
	// After expiration, same nonce is pruned and accepted again
	fresh3, err := st.RecordE2EENonce("msg-replay-test-0001", now.Add(11*time.Minute), 10*time.Minute)
	if err != nil || !fresh3 {
		t.Fatalf("expected expired nonce to be pruned, got fresh=%v err=%v", fresh3, err)
	}
}
