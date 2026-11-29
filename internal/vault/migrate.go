package vault

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

var (
	migrateMapMu sync.Mutex
	migrateLocks = map[string]*sync.Mutex{}
)

func lockMigrateDir(dataDir string) func() {
	norm := normalizePath(dataDir)
	migrateMapMu.Lock()
	mu := migrateLocks[norm]
	if mu == nil {
		mu = &sync.Mutex{}
		migrateLocks[norm] = mu
	}
	migrateMapMu.Unlock()
	mu.Lock()
	return mu.Unlock
}

var wholeSessionFiles = map[string]bool{
	"meta.json":            true,
	"live.json":            true,
	"transcript.json":      true,
	"transcript.txt":       true,
	"transcript.md":        true,
	"speakers.json":        true,
	"speaker_vectors.json": true,
	"notes.md":             true,
	"notes.json":           true,
	"images.json":          true,
	"summary.md":           true,
	"summary.json":         true,
}

var chunkedSessionFiles = map[string]bool{
	"me.m4a":   true,
	"them.m4a": true,
	"me.wav":   true,
	"them.wav": true,
}

var streamSessionFiles = map[string]bool{
	"me.m4a.aac":   true,
	"them.m4a.aac": true,
}

// MigrateDir idempotently encrypts any remaining plaintext user files under
// dataDir using v. Active recording session IDs in skipSessionIDs are skipped.
// Returns the number of files encrypted and any non-fatal error summary.
func MigrateDir(dataDir string, v *Vault, skipSessionIDs map[string]bool) (int, error) {
	if v == nil {
		return 0, ErrVaultLocked
	}
	defer lockMigrateDir(dataDir)()
	encrypted := 0
	var errs []error

	for _, top := range []string{"people.json", "calendar.json"} {
		p := filepath.Join(dataDir, top)
		did, err := migrateWholeFile(p, v)
		if err != nil {
			errs = append(errs, err)
		} else if did {
			encrypted++
		}
	}

	sessRoot := filepath.Join(dataDir, "sessions")
	entries, err := os.ReadDir(sessRoot)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return encrypted, errors.Join(errs...)
		}
		return encrypted, errors.Join(append(errs, err)...)
	}

	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") || skipSessionIDs[e.Name()] {
			continue
		}
		dir := filepath.Join(sessRoot, e.Name())
		files, err := os.ReadDir(dir)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, f := range files {
			if f.IsDir() {
				continue
			}
			name := f.Name()
			p := filepath.Join(dir, name)
			if strings.HasSuffix(name, ".tmp") {
				_ = os.Remove(p)
				continue
			}
			var did bool
			var ferr error
			switch {
			case wholeSessionFiles[name] || strings.HasSuffix(name, ".flimg"):
				did, ferr = migrateWholeFile(p, v)
			case chunkedSessionFiles[name]:
				did, ferr = migrateChunkedFile(p, v)
			case streamSessionFiles[name]:
				did, ferr = migrateStreamFile(p, v)
			}
			if ferr != nil {
				errs = append(errs, ferr)
			} else if did {
				encrypted++
			}
		}
	}
	return encrypted, errors.Join(errs...)
}

func migrateWholeFile(path string, v *Vault) (bool, error) {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	if IsEncryptedFile(path) {
		return false, nil
	}
	plain, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	if err := v.WriteFileAtomic(path, plain); err != nil {
		return false, err
	}
	return true, nil
}

func migrateChunkedFile(path string, v *Vault) (bool, error) {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	if IsEncryptedFile(path) {
		return false, nil
	}
	if err := v.streamEncryptChunkedFromFile(path, path); err != nil {
		return false, err
	}
	return true, nil
}

func migrateStreamFile(path string, v *Vault) (bool, error) {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	if IsEncryptedFile(path) {
		return false, nil
	}
	if err := v.streamEncryptAppendFromFile(path, path); err != nil {
		return false, err
	}
	return true, nil
}
