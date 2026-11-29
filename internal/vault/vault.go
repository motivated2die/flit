// Package vault provides envelope encryption at rest for flit's user data:
// a random 256-bit Vault Master Key (VMK) wrapped by Windows DPAPI for
// seamless local startup and a 128-bit Crockford Base32 recovery key for
// portability and OS-reset recovery, plus whole-file, O(1) random-access
// chunked, and crash-safe append-stream AEAD formats.
package vault

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	// VaultFile stores the wrapped Vault Master Key in dataDir.
	VaultFile = "vault.json"
	// VaultBackupFile is a redundant copy of vault.json updated atomically.
	VaultBackupFile = "vault.json.bak"

	keySize             = 32
	vaultFormatVersion  = 1
	vmkIDInfo           = "flit-vmk-id-v1"
	recoverySlotInfo    = "flit-vault-recovery-v1"
	recoverySlotAADInfo = "flit-slot-recovery-v1"
)

var (
	// ErrVaultNotFound reports that no vault.json (or .bak) and no encrypted data exist yet.
	ErrVaultNotFound = errors.New("vault: no vault configured")
	// ErrVaultLocked reports that vault.json exists, but Windows DPAPI could not unlock it automatically.
	ErrVaultLocked = errors.New("vault: locked (recovery key required)")
	// ErrVaultMissingWithData reports encrypted files on disk without vault.json (fail closed).
	ErrVaultMissingWithData = errors.New("vault: encrypted data found without vault.json")
	// ErrWrongRecoveryKey reports that the supplied recovery key did not unwrap the vault.
	ErrWrongRecoveryKey = errors.New("vault: recovery key does not match this vault")
	// ErrCorruptFile reports corrupted or tampered encrypted file content.
	ErrCorruptFile = errors.New("vault: corrupt or tampered encrypted data")
)

// RecoverySlot holds the VMK wrapped under a key derived from the recovery secret.
type RecoverySlot struct {
	Salt    string `json:"salt"`
	Nonce   string `json:"nonce"`
	Wrapped string `json:"wrapped"`
}

// VaultFileJSON is the serialized layout of vault.json.
type VaultFileJSON struct {
	Version  int           `json:"version"`
	KeyID    string        `json:"keyId"`
	Created  time.Time     `json:"created"`
	DPAPI    string        `json:"dpapi,omitempty"`
	Recovery *RecoverySlot `json:"recovery"`
}

// Vault holds the unlocked 256-bit Vault Master Key in memory.
type Vault struct {
	mu      sync.RWMutex
	vmk     [keySize]byte
	keyID   string
	created time.Time
	closed  bool
}

// Pending holds a newly generated Vault Master Key and recovery code in memory
// until the user confirms they saved the recovery key and calls Commit.
type Pending struct {
	vmk     [keySize]byte
	secret  [16]byte
	code    string
	keyID   string
	created time.Time
}

// PrepareNew generates a fresh Vault Master Key and recovery code in memory
// without writing anything to disk yet.
func PrepareNew() (*Pending, error) {
	var vmk [keySize]byte
	if _, err := rand.Read(vmk[:]); err != nil {
		return nil, err
	}
	code, secret, err := GenerateRecoveryCode()
	if err != nil {
		clear(vmk[:])
		return nil, err
	}
	return &Pending{
		vmk:     vmk,
		secret:  secret,
		code:    code,
		keyID:   computeKeyID(vmk[:]),
		created: time.Now().UTC(),
	}, nil
}

// Code returns the formatted FLIT-... recovery code.
func (p *Pending) Code() string { return p.code }

// Created returns when this pending vault was prepared.
func (p *Pending) Created() time.Time { return p.created }

// Discard zeros sensitive key material if setup is abandoned.
func (p *Pending) Discard() {
	clear(p.vmk[:])
	clear(p.secret[:])
}

// Commit wraps the pending VMK with both Windows DPAPI and the recovery slot,
// verifies both, writes vault.json and vault.json.bak atomically, and returns
// the unlocked Vault.
func (p *Pending) Commit(dataDir string) (*Vault, error) {
	if p == nil {
		return nil, errors.New("vault: nil pending setup")
	}
	vf, err := buildVaultFile(p.vmk[:], p.secret, p.keyID, p.created, true)
	if err != nil {
		return nil, err
	}
	if err := saveVaultFiles(dataDir, vf); err != nil {
		return nil, err
	}
	v := &Vault{
		vmk:     p.vmk,
		keyID:   p.keyID,
		created: p.created,
	}
	p.Discard()
	return v, nil
}

// Open attempts to load vault.json (falling back to vault.json.bak) and unlock
// the Vault Master Key via Windows DPAPI.
func Open(dataDir string) (*Vault, error) {
	vf, usedBackup, err := loadVaultFile(dataDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if HasEncryptedData(dataDir) {
				return nil, ErrVaultMissingWithData
			}
			return nil, ErrVaultNotFound
		}
		return nil, err
	}
	if vf.DPAPI == "" {
		return nil, ErrVaultLocked
	}
	blob, err := base64.StdEncoding.DecodeString(vf.DPAPI)
	if err != nil {
		return nil, ErrVaultLocked
	}
	vmkBytes, err := unprotectDPAPI(blob)
	if err != nil {
		return nil, ErrVaultLocked
	}
	defer clear(vmkBytes)

	if vf.KeyID != "" && computeKeyID(vmkBytes) != vf.KeyID {
		return nil, ErrVaultLocked
	}
	var vmk [keySize]byte
	copy(vmk[:], vmkBytes)

	// Repair primary vault.json if we had to fall back to the backup.
	if usedBackup {
		_ = writeVaultJSONAtomic(filepath.Join(dataDir, VaultFile), vf)
	}
	return &Vault{
		vmk:     vmk,
		keyID:   computeKeyID(vmk[:]),
		created: vf.Created,
	}, nil
}

// UnlockWithRecovery unwraps the VMK from vault.json (or .bak) using the user's
// recovery code, re-seals a fresh Windows DPAPI slot for this user profile, and
// saves vault.json + vault.json.bak.
func UnlockWithRecovery(dataDir, recoveryCode string) (*Vault, error) {
	secret, err := ParseRecoveryCode(recoveryCode)
	if err != nil {
		return nil, err
	}
	defer clear(secret[:])

	vf, _, err := loadVaultFile(dataDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrVaultNotFound
		}
		return nil, err
	}
	vmkBytes, err := unwrapRecoverySlot(vf.Recovery, secret)
	if err != nil {
		return nil, err
	}
	defer clear(vmkBytes)

	if vf.KeyID != "" && computeKeyID(vmkBytes) != vf.KeyID {
		return nil, ErrWrongRecoveryKey
	}
	dpapiBlob, err := protectDPAPI(vmkBytes)
	if err != nil {
		return nil, err
	}
	vf.DPAPI = base64.StdEncoding.EncodeToString(dpapiBlob)
	if err := saveVaultFiles(dataDir, vf); err != nil {
		return nil, err
	}
	var vmk [keySize]byte
	copy(vmk[:], vmkBytes)
	return &Vault{
		vmk:     vmk,
		keyID:   computeKeyID(vmk[:]),
		created: vf.Created,
	}, nil
}

// PendingRotation holds a newly generated recovery code ready to replace the
// active vault's recovery slot once the user confirms they saved it.
type PendingRotation struct {
	keyID   string
	secret  [16]byte
	code    string
	created time.Time
}

// Code returns the new FLIT-... recovery code.
func (r *PendingRotation) Code() string { return r.code }

// Created returns when the rotation was prepared.
func (r *PendingRotation) Created() time.Time { return r.created }

// Discard clears sensitive material if rotation is cancelled.
func (r *PendingRotation) Discard() { clear(r.secret[:]) }

// PrepareRotateRecovery generates a new recovery code without modifying vault.json
// yet so cancelling leaves the existing recovery key valid.
func (v *Vault) PrepareRotateRecovery() (*PendingRotation, error) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.closed {
		return nil, ErrVaultLocked
	}
	code, secret, err := GenerateRecoveryCode()
	if err != nil {
		return nil, err
	}
	return &PendingRotation{
		keyID:   v.keyID,
		secret:  secret,
		code:    code,
		created: time.Now().UTC(),
	}, nil
}

// CommitRotateRecovery re-wraps the existing VMK under r's new recovery code and
// updates vault.json + vault.json.bak without touching any encrypted user files.
func (v *Vault) CommitRotateRecovery(dataDir string, r *PendingRotation) error {
	if r == nil {
		return errors.New("vault: nil rotation")
	}
	v.mu.RLock()
	if v.closed {
		v.mu.RUnlock()
		return ErrVaultLocked
	}
	vmk := v.vmk
	keyID := v.keyID
	created := v.created
	v.mu.RUnlock()
	defer clear(vmk[:])

	if r.keyID != keyID {
		return errors.New("vault: rotation does not match active vault")
	}
	vf, err := buildVaultFile(vmk[:], r.secret, keyID, created, true)
	if err != nil {
		return err
	}
	if err := saveVaultFiles(dataDir, vf); err != nil {
		return err
	}
	r.Discard()
	return nil
}

// RotateRecovery immediately generates a new recovery key, updates vault.json,
// and returns the new code.
func (v *Vault) RotateRecovery(dataDir string) (string, error) {
	r, err := v.PrepareRotateRecovery()
	if err != nil {
		return "", err
	}
	code := r.Code()
	if err := v.CommitRotateRecovery(dataDir, r); err != nil {
		r.Discard()
		return "", err
	}
	return code, nil
}

// KeyID returns the short stable identifier of this Vault Master Key.
func (v *Vault) KeyID() string { return v.keyID }

// Close zeros the Vault Master Key in memory.
func (v *Vault) Close() {
	v.mu.Lock()
	defer v.mu.Unlock()
	clear(v.vmk[:])
	v.closed = true
}

func (v *Vault) masterKey() ([keySize]byte, error) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.closed {
		return [keySize]byte{}, ErrVaultLocked
	}
	return v.vmk, nil
}

func (v *Vault) deriveFileKey(salt []byte, info string) ([]byte, error) {
	vmk, err := v.masterKey()
	if err != nil {
		return nil, err
	}
	defer clear(vmk[:])
	return hkdf.Key(sha256.New, vmk[:], salt, info, keySize)
}

// HasEncryptedData reports whether dataDir already contains any FLIT-encrypted
// user files. Used to fail closed when vault.json is missing.
func HasEncryptedData(dataDir string) bool {
	for _, top := range []string{"secrets.json", "people.json", "calendar.json"} {
		if IsEncryptedFile(filepath.Join(dataDir, top)) {
			return true
		}
	}
	sessRoot := filepath.Join(dataDir, "sessions")
	entries, err := os.ReadDir(sessRoot)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(sessRoot, e.Name())
		files, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, f := range files {
			if f.IsDir() {
				continue
			}
			if IsEncryptedFile(filepath.Join(dir, f.Name())) {
				return true
			}
		}
	}
	return false
}

func buildVaultFile(vmk []byte, secret [16]byte, keyID string, created time.Time, includeDPAPI bool) (VaultFileJSON, error) {
	slot, err := wrapRecoverySlot(vmk, secret)
	if err != nil {
		return VaultFileJSON{}, err
	}
	// Verify recovery slot round-trip before returning.
	check, err := unwrapRecoverySlot(slot, secret)
	if err != nil {
		return VaultFileJSON{}, fmt.Errorf("vault: recovery slot self-check failed: %w", err)
	}
	clear(check)

	vf := VaultFileJSON{
		Version:  vaultFormatVersion,
		KeyID:    keyID,
		Created:  created,
		Recovery: slot,
	}
	if includeDPAPI {
		dpapiBlob, err := protectDPAPI(vmk)
		if err != nil {
			return VaultFileJSON{}, err
		}
		vf.DPAPI = base64.StdEncoding.EncodeToString(dpapiBlob)
	}
	return vf, nil
}

func wrapRecoverySlot(vmk []byte, secret [16]byte) (*RecoverySlot, error) {
	var salt [16]byte
	var nonce [12]byte
	if _, err := rand.Read(salt[:]); err != nil {
		return nil, err
	}
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}
	kek, err := hkdf.Key(sha256.New, secret[:], salt[:], recoverySlotInfo, keySize)
	if err != nil {
		return nil, err
	}
	defer clear(kek)

	block, err := aes.NewCipher(kek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	wrapped := gcm.Seal(nil, nonce[:], vmk, []byte(recoverySlotAADInfo))
	return &RecoverySlot{
		Salt:    base64.StdEncoding.EncodeToString(salt[:]),
		Nonce:   base64.StdEncoding.EncodeToString(nonce[:]),
		Wrapped: base64.StdEncoding.EncodeToString(wrapped),
	}, nil
}

func unwrapRecoverySlot(slot *RecoverySlot, secret [16]byte) ([]byte, error) {
	if slot == nil {
		return nil, ErrWrongRecoveryKey
	}
	salt, err := base64.StdEncoding.DecodeString(slot.Salt)
	if err != nil || len(salt) != 16 {
		return nil, ErrWrongRecoveryKey
	}
	nonce, err := base64.StdEncoding.DecodeString(slot.Nonce)
	if err != nil || len(nonce) != 12 {
		return nil, ErrWrongRecoveryKey
	}
	wrapped, err := base64.StdEncoding.DecodeString(slot.Wrapped)
	if err != nil || len(wrapped) < keySize+gcmTagSize {
		return nil, ErrWrongRecoveryKey
	}
	kek, err := hkdf.Key(sha256.New, secret[:], salt, recoverySlotInfo, keySize)
	if err != nil {
		return nil, err
	}
	defer clear(kek)

	block, err := aes.NewCipher(kek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	vmk, err := gcm.Open(nil, nonce, wrapped, []byte(recoverySlotAADInfo))
	if err != nil || len(vmk) != keySize {
		return nil, ErrWrongRecoveryKey
	}
	return vmk, nil
}

func loadVaultFile(dataDir string) (VaultFileJSON, bool, error) {
	primary := filepath.Join(dataDir, VaultFile)
	backup := filepath.Join(dataDir, VaultBackupFile)

	vf, err := readVaultJSON(primary)
	if err == nil {
		return vf, false, nil
	}
	primaryErr := err
	vfBak, errBak := readVaultJSON(backup)
	if errBak == nil {
		return vfBak, true, nil
	}
	if errors.Is(primaryErr, fs.ErrNotExist) && errors.Is(errBak, fs.ErrNotExist) {
		return VaultFileJSON{}, false, os.ErrNotExist
	}
	if !errors.Is(primaryErr, fs.ErrNotExist) {
		return VaultFileJSON{}, false, primaryErr
	}
	return VaultFileJSON{}, false, errBak
}

func readVaultJSON(path string) (VaultFileJSON, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return VaultFileJSON{}, err
	}
	var vf VaultFileJSON
	if err := json.Unmarshal(b, &vf); err != nil {
		return VaultFileJSON{}, fmt.Errorf("vault: parsing %s: %w", filepath.Base(path), err)
	}
	if vf.Version != vaultFormatVersion || vf.Recovery == nil {
		return VaultFileJSON{}, fmt.Errorf("vault: invalid %s", filepath.Base(path))
	}
	return vf, nil
}

func saveVaultFiles(dataDir string, vf VaultFileJSON) error {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return err
	}
	// Write backup first so primary is never left referencing a newer slot than backup.
	if err := writeVaultJSONAtomic(filepath.Join(dataDir, VaultBackupFile), vf); err != nil {
		return err
	}
	return writeVaultJSONAtomic(filepath.Join(dataDir, VaultFile), vf)
}

func writeVaultJSONAtomic(path string, vf VaultFileJSON) error {
	b, err := json.MarshalIndent(vf, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomicRaw(path, append(b, '\n'))
}

func computeKeyID(vmk []byte) string {
	h := sha256.New()
	h.Write([]byte(vmkIDInfo))
	h.Write(vmk)
	sum := h.Sum(nil)
	return hex.EncodeToString(sum[:8])
}
