package vault

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type registeredDir struct {
	norm string
	v    *Vault
}

var (
	regMu   sync.RWMutex
	regDirs []registeredDir
	regGen  atomic.Uint64 // bumped on every registration change
)

// RegistrationGeneration changes whenever a vault is registered or
// unregistered: what was decrypted under one generation may be served
// again from memory while it is unchanged, and must be checked with
// ForPath (fail closed) once it changed.
func RegistrationGeneration() uint64 { return regGen.Load() }

// RegisterDir associates dataDir (and everything inside it) with v so storage,
// audio, and config packages automatically encrypt writes and decrypt reads.
// Call the returned function on shutdown or when switching vaults.
func RegisterDir(dataDir string, v *Vault) func() {
	norm := normalizePath(dataDir)
	regMu.Lock()
	// Replace any existing entry for this directory so tests/re-opens don't accumulate.
	replaced := false
	for i := range regDirs {
		if regDirs[i].norm == norm {
			regDirs[i].v = v
			replaced = true
			break
		}
	}
	if !replaced {
		regDirs = append(regDirs, registeredDir{norm: norm, v: v})
	}
	regGen.Add(1)
	regMu.Unlock()

	return func() {
		regMu.Lock()
		defer regMu.Unlock()
		for i := range regDirs {
			if regDirs[i].norm == norm && regDirs[i].v == v {
				regDirs = append(regDirs[:i], regDirs[i+1:]...)
				regGen.Add(1)
				return
			}
		}
	}
}

// ForPath returns the active Vault registered for path's directory tree, or nil.
func ForPath(path string) *Vault {
	norm := normalizePath(path)
	if norm == "" {
		return nil
	}
	regMu.RLock()
	defer regMu.RUnlock()

	var best *Vault
	bestLen := -1
	for _, entry := range regDirs {
		if entry.v == nil {
			continue
		}
		if norm == entry.norm || strings.HasPrefix(norm, entry.norm+string(filepath.Separator)) {
			if len(entry.norm) > bestLen {
				best = entry.v
				bestLen = len(entry.norm)
			}
		}
	}
	return best
}

func normalizePath(p string) string {
	if p == "" {
		return ""
	}
	abs, err := filepath.Abs(p)
	if err == nil {
		p = abs
	}
	p = filepath.Clean(p)
	return strings.ToLower(p)
}

// readCalls counts ReadFile calls (ReadFileCalls).
var readCalls atomic.Uint64

// ReadFileCalls is how many times ReadFile has been called in this process:
// tests check with it that the window's frames read nothing from disk once
// a page has been shown.
func ReadFileCalls() uint64 { return readCalls.Load() }

// ReadFile reads path, transparently decrypting FLIT-encrypted files using the
// registered Vault for path. If the file is encrypted and no Vault is registered
// for path, ReadFile fails closed with ErrVaultLocked. Plaintext files pass
// through unchanged when unencrypted.
func ReadFile(path string) ([]byte, error) {
	readCalls.Add(1)
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if IsEncryptedHeader(b) {
		v := ForPath(path)
		if v == nil {
			return nil, ErrVaultLocked
		}
		if b[5] != KindWhole {
			return nil, ErrCorruptFile
		}
		return v.DecryptBytes(b)
	}
	return b, nil
}

// WriteFileAtomic writes data atomically to path, encrypting it if a Vault is
// registered for path.
func WriteFileAtomic(path string, data []byte) error {
	if v := ForPath(path); v != nil {
		return v.WriteFileAtomic(path, data)
	}
	return writeFileAtomicRaw(path, data)
}

// OpenAudioReader opens an audio file (.m4a, .aac, or .wav), decrypting on
// demand when encrypted. Fails closed with ErrVaultLocked if encrypted without
// an unlocked Vault.
func OpenAudioReader(path string) (AudioReader, error) {
	return openAudioWithVault(path, ForPath(path))
}

// CreateChunkedFile creates a finalized audio file, encrypting with KindChunked
// when a Vault is registered for path, or writing plaintext otherwise.
func CreateChunkedFile(path string) (SyncWriteCloser, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	if v := ForPath(path); v != nil {
		cw, err := v.NewChunkedWriter(f)
		if err != nil {
			f.Close()
			_ = os.Remove(path)
			return nil, err
		}
		return cw, nil
	}
	return f, nil
}

// CreateStreamFile creates a streaming/growing audio file, encrypting with
// KindStream when a Vault is registered for path, or writing plaintext otherwise.
func CreateStreamFile(path string) (SyncWriteCloser, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	if v := ForPath(path); v != nil {
		sw, err := v.NewStreamWriter(f)
		if err != nil {
			f.Close()
			_ = os.Remove(path)
			return nil, err
		}
		return sw, nil
	}
	return f, nil
}

var renameRetryDelays = []time.Duration{
	25 * time.Millisecond,
	50 * time.Millisecond,
	100 * time.Millisecond,
	200 * time.Millisecond,
	400 * time.Millisecond,
}

func writeFileAtomicRaw(path string, b []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(b); err != nil {
		f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := WriteAtomicRenameRetry(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// WriteAtomicRenameRetry renames tmp onto dst, retrying briefly on transient
// Windows file-indexer or antivirus locks.
func WriteAtomicRenameRetry(tmp, dst string) error {
	var err error
	for i := 0; i <= len(renameRetryDelays); i++ {
		err = os.Rename(tmp, dst)
		if err == nil {
			return nil
		}
		if i < len(renameRetryDelays) {
			time.Sleep(renameRetryDelays[i])
		}
	}
	return err
}
