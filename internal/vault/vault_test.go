package vault

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestVaultPrepareCommitOpenAndBackup(t *testing.T) {
	dir := t.TempDir()

	// Fresh directory returns ErrVaultNotFound.
	if _, err := Open(dir); !errors.Is(err, ErrVaultNotFound) {
		t.Fatalf("empty dir Open: got %v, want ErrVaultNotFound", err)
	}

	p, err := PrepareNew()
	if err != nil {
		t.Fatal(err)
	}
	code := p.Code()
	if _, err := os.Stat(filepath.Join(dir, VaultFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("PrepareNew should not touch disk before Commit")
	}

	v, err := p.Commit(dir)
	if err != nil {
		t.Fatal(err)
	}
	keyID := v.KeyID()
	v.Close()

	// Verify both vault.json and vault.json.bak exist and reopen via DPAPI.
	v2, err := Open(dir)
	if err != nil {
		t.Fatalf("Open via DPAPI: %v", err)
	}
	if v2.KeyID() != keyID {
		t.Fatalf("KeyID mismatch: %q vs %q", v2.KeyID(), keyID)
	}
	v2.Close()

	// Corrupt primary vault.json; Open should recover from vault.json.bak and repair primary.
	if err := os.WriteFile(filepath.Join(dir, VaultFile), []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	v3, err := Open(dir)
	if err != nil {
		t.Fatalf("Open with corrupted primary: %v", err)
	}
	if v3.KeyID() != keyID {
		t.Fatalf("backup KeyID mismatch: %q vs %q", v3.KeyID(), keyID)
	}
	v3.Close()

	// Primary should now be repaired and readable on its own even if .bak is removed.
	_ = os.Remove(filepath.Join(dir, VaultBackupFile))
	v4, err := Open(dir)
	if err != nil || v4.KeyID() != keyID {
		t.Fatalf("Open after repair: err=%v keyID=%q", err, v4.KeyID())
	}
	v4.Close()

	// Recovery unlock also works with the original code.
	v5, err := UnlockWithRecovery(dir, code)
	if err != nil || v5.KeyID() != keyID {
		t.Fatalf("UnlockWithRecovery: err=%v", err)
	}
	v5.Close()
}

func TestVaultDPAPIFailureRecoveryAndRotate(t *testing.T) {
	dir := t.TempDir()
	p, err := PrepareNew()
	if err != nil {
		t.Fatal(err)
	}
	code := p.Code()
	v, err := p.Commit(dir)
	if err != nil {
		t.Fatal(err)
	}
	keyID := v.KeyID()

	// Encrypt a test file with v before closing.
	secretPath := filepath.Join(dir, "sessions", "s1", "notes.md")
	if err := v.WriteFileAtomic(secretPath, []byte("confidential notes")); err != nil {
		t.Fatal(err)
	}
	v.Close()

	// Simulate broken/moved DPAPI profile.
	origUnprotect := dpapiUnprotectFn
	dpapiUnprotectFn = func([]byte) ([]byte, error) {
		return nil, errors.New("simulated DPAPI failure")
	}
	if _, err := Open(dir); !errors.Is(err, ErrVaultLocked) {
		dpapiUnprotectFn = origUnprotect
		t.Fatalf("simulated DPAPI failure: got %v, want ErrVaultLocked", err)
	}
	dpapiUnprotectFn = origUnprotect

	// Wrong recovery code fails.
	otherCode, _, _ := GenerateRecoveryCode()
	if _, err := UnlockWithRecovery(dir, otherCode); !errors.Is(err, ErrWrongRecoveryKey) {
		t.Fatalf("wrong recovery code: got %v, want ErrWrongRecoveryKey", err)
	}

	// Correct recovery code unlocks and re-seals DPAPI.
	v2, err := UnlockWithRecovery(dir, code)
	if err != nil {
		t.Fatalf("UnlockWithRecovery: %v", err)
	}
	got, err := v2.ReadFile(secretPath)
	if err != nil || string(got) != "confidential notes" {
		t.Fatalf("ReadFile after recovery: %q err=%v", got, err)
	}

	// Rotate recovery key; old code must fail, new code must succeed, existing file still decrypts.
	newCode, err := v2.RotateRecovery(dir)
	if err != nil {
		t.Fatal(err)
	}
	if newCode == code {
		t.Fatal("rotated code matched old code")
	}
	v2.Close()

	if _, err := UnlockWithRecovery(dir, code); !errors.Is(err, ErrWrongRecoveryKey) {
		t.Fatalf("old recovery code still worked after rotation: %v", err)
	}
	v3, err := UnlockWithRecovery(dir, newCode)
	if err != nil || v3.KeyID() != keyID {
		t.Fatalf("rotated code failed: err=%v keyID=%q", err, v3.KeyID())
	}
	got2, err := v3.ReadFile(secretPath)
	if err != nil || string(got2) != "confidential notes" {
		t.Fatalf("ReadFile after rotation: %q err=%v", got2, err)
	}
	v3.Close()
}

func TestVaultFailClosedWhenMissingWithEncryptedData(t *testing.T) {
	dir := t.TempDir()
	p, err := PrepareNew()
	if err != nil {
		t.Fatal(err)
	}
	v, err := p.Commit(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := v.WriteFileAtomic(filepath.Join(dir, "sessions", "s1", "transcript.json"), []byte(`{"segments":[]}`)); err != nil {
		t.Fatal(err)
	}
	v.Close()

	_ = os.Remove(filepath.Join(dir, VaultFile))
	_ = os.Remove(filepath.Join(dir, VaultBackupFile))

	if _, err := Open(dir); !errors.Is(err, ErrVaultMissingWithData) {
		t.Fatalf("missing vault with encrypted files: got %v, want ErrVaultMissingWithData", err)
	}
}
