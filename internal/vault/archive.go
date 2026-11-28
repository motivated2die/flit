package vault

import (
	"archive/zip"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	// ArchiveManifestFile is the metadata file inside an exported .zip archive.
	ArchiveManifestFile = "archive.json"
	archiveVersion      = 1
	maxArchiveJSONBytes = 8 << 20
)

var (
	// ErrInvalidArchive reports that the selected zip is not a valid flit encrypted archive.
	ErrInvalidArchive = errors.New("vault: not a valid flit encrypted archive")
)

// ArchiveManifest is archive.json inside an exported .zip archive.
type ArchiveManifest struct {
	Version    int       `json:"version"`
	AppVersion string    `json:"appVersion,omitempty"`
	Created    time.Time `json:"created"`
	KeyID      string    `json:"keyId"`
	Sessions   int       `json:"sessions"`
}

// ArchiveInfo summarizes an archive inspected before importing.
type ArchiveInfo struct {
	Manifest ArchiveManifest
	Size     int64
}

var secretConfigKeys = []string{
	"calendarUrl",
	"firstName",
	"lastName",
	"yourName",
	"vocabulary",
}

// ExportArchive writes a portable encrypted .zip archive of dataDir's user data
// to zipPath. The exported vault.json omits the Windows DPAPI blob so the archive
// unlocks strictly with the user's FLIT- recovery key on any PC.
func ExportArchive(dataDir, zipPath, appVersion string, v *Vault) error {
	if v == nil {
		return ErrVaultLocked
	}
	vf, _, err := loadVaultFile(dataDir)
	if err != nil {
		return err
	}
	// Strip local machine DPAPI binding for portability.
	vf.DPAPI = ""
	vaultBytes, err := json.MarshalIndent(vf, "", "  ")
	if err != nil {
		return err
	}
	vaultBytes = append(vaultBytes, '\n')

	if err := os.MkdirAll(filepath.Dir(zipPath), 0o755); err != nil {
		return err
	}
	tmp := zipPath + ".tmp"
	outFile, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	cleanup := func(e error) error {
		outFile.Close()
		_ = os.Remove(tmp)
		return e
	}

	zw := zip.NewWriter(outFile)

	if err := writeZipBytes(zw, VaultFile, vaultBytes, zip.Deflate); err != nil {
		_ = zw.Close()
		return cleanup(err)
	}

	if cfgBytes, err := sanitizedConfigJSON(filepath.Join(dataDir, "config.json")); err == nil && len(cfgBytes) > 0 {
		if err := writeZipBytes(zw, "config.json", cfgBytes, zip.Deflate); err != nil {
			_ = zw.Close()
			return cleanup(err)
		}
	}

	for _, name := range []string{"secrets.json", "people.json", "calendar.json"} {
		p := filepath.Join(dataDir, name)
		if _, err := os.Stat(p); err != nil {
			continue
		}
		if err := writeEncryptedFileToZip(zw, name, p, v, false); err != nil {
			_ = zw.Close()
			return cleanup(err)
		}
	}

	sessionsCount := 0
	sessRoot := filepath.Join(dataDir, "sessions")
	if entries, err := os.ReadDir(sessRoot); err == nil {
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		for _, e := range entries {
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			sDir := filepath.Join(sessRoot, e.Name())
			files, err := os.ReadDir(sDir)
			if err != nil {
				continue
			}
			wroteAny := false
			sort.Slice(files, func(i, j int) bool { return files[i].Name() < files[j].Name() })
			for _, f := range files {
				if f.IsDir() {
					continue
				}
				name := f.Name()
				if strings.HasSuffix(name, ".tmp") || strings.HasSuffix(name, ".aac") {
					continue
				}
				zipName := path.Join("sessions", e.Name(), name)
				fullPath := filepath.Join(sDir, name)
				chunked := chunkedSessionFiles[name]
				if err := writeEncryptedFileToZip(zw, zipName, fullPath, v, chunked); err != nil {
					_ = zw.Close()
					return cleanup(err)
				}
				wroteAny = true
			}
			if wroteAny {
				sessionsCount++
			}
		}
	}

	manifest := ArchiveManifest{
		Version:    archiveVersion,
		AppVersion: appVersion,
		Created:    time.Now().UTC(),
		KeyID:      v.KeyID(),
		Sessions:   sessionsCount,
	}
	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		_ = zw.Close()
		return cleanup(err)
	}
	if err := writeZipBytes(zw, ArchiveManifestFile, append(manifestBytes, '\n'), zip.Deflate); err != nil {
		_ = zw.Close()
		return cleanup(err)
	}

	if err := zw.Close(); err != nil {
		return cleanup(err)
	}
	if err := outFile.Sync(); err != nil {
		return cleanup(err)
	}
	if err := outFile.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := WriteAtomicRenameRetry(tmp, zipPath); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// InspectArchive validates an exported archive's manifest and vault header without
// unlocking or modifying dataDir.
func InspectArchive(zipPath string) (ArchiveInfo, error) {
	st, err := os.Stat(zipPath)
	if err != nil {
		return ArchiveInfo{}, err
	}
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return ArchiveInfo{}, fmt.Errorf("%w: %v", ErrInvalidArchive, err)
	}
	defer zr.Close()

	var manifest *ArchiveManifest
	hasVault := false
	for _, f := range zr.File {
		switch f.Name {
		case ArchiveManifestFile:
			b, err := readZipFileLimited(f, maxArchiveJSONBytes)
			if err != nil {
				return ArchiveInfo{}, fmt.Errorf("%w: %v", ErrInvalidArchive, err)
			}
			var m ArchiveManifest
			if err := json.Unmarshal(b, &m); err != nil || m.Version != archiveVersion {
				return ArchiveInfo{}, ErrInvalidArchive
			}
			manifest = &m
		case VaultFile:
			b, err := readZipFileLimited(f, maxArchiveJSONBytes)
			if err != nil {
				return ArchiveInfo{}, fmt.Errorf("%w: %v", ErrInvalidArchive, err)
			}
			var vf VaultFileJSON
			if err := json.Unmarshal(b, &vf); err != nil || vf.Version != vaultFormatVersion || vf.Recovery == nil {
				return ArchiveInfo{}, ErrInvalidArchive
			}
			hasVault = true
		}
	}
	if manifest == nil || !hasVault {
		return ArchiveInfo{}, ErrInvalidArchive
	}
	return ArchiveInfo{Manifest: *manifest, Size: st.Size()}, nil
}

// ImportArchive validates an exported archive against recoveryCode, verifies
// ciphertext integrity before mutating dataDir, extracts all encrypted files,
// seals a fresh local Windows DPAPI slot, and returns the unlocked Vault.
func ImportArchive(zipPath, recoveryCode, dataDir string) (*Vault, error) {
	secret, err := ParseRecoveryCode(recoveryCode)
	if err != nil {
		return nil, err
	}
	defer clear(secret[:])

	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidArchive, err)
	}
	defer zr.Close()

	var manifest *ArchiveManifest
	var vf *VaultFileJSON
	var verifyEntry *zip.File

	for _, f := range zr.File {
		if !isAllowedArchiveEntry(f.Name) {
			return nil, fmt.Errorf("%w: unexpected entry %q", ErrInvalidArchive, f.Name)
		}
		switch f.Name {
		case ArchiveManifestFile:
			b, err := readZipFileLimited(f, maxArchiveJSONBytes)
			if err != nil {
				return nil, fmt.Errorf("%w: %v", ErrInvalidArchive, err)
			}
			var m ArchiveManifest
			if err := json.Unmarshal(b, &m); err != nil || m.Version != archiveVersion {
				return nil, ErrInvalidArchive
			}
			manifest = &m
		case VaultFile:
			b, err := readZipFileLimited(f, maxArchiveJSONBytes)
			if err != nil {
				return nil, fmt.Errorf("%w: %v", ErrInvalidArchive, err)
			}
			var vParsed VaultFileJSON
			if err := json.Unmarshal(b, &vParsed); err != nil || vParsed.Version != vaultFormatVersion || vParsed.Recovery == nil {
				return nil, ErrInvalidArchive
			}
			vf = &vParsed
		default:
			if verifyEntry == nil && strings.HasSuffix(f.Name, ".json") && f.Name != "config.json" {
				verifyEntry = f
			}
		}
	}
	if manifest == nil || vf == nil {
		return nil, ErrInvalidArchive
	}

	vmkBytes, err := unwrapRecoverySlot(vf.Recovery, secret)
	if err != nil {
		return nil, err
	}
	defer clear(vmkBytes)

	if vf.KeyID != "" && computeKeyID(vmkBytes) != vf.KeyID {
		return nil, ErrWrongRecoveryKey
	}

	var vmk [keySize]byte
	copy(vmk[:], vmkBytes)
	v := &Vault{
		vmk:     vmk,
		keyID:   computeKeyID(vmk[:]),
		created: vf.Created,
	}

	// Verify at least one encrypted JSON payload decrypts cleanly before touching dataDir.
	if verifyEntry != nil {
		b, err := readZipFileLimited(verifyEntry, 64<<20)
		if err != nil {
			v.Close()
			return nil, ErrCorruptFile
		}
		if IsEncryptedHeader(b) && b[5] == KindWhole {
			if _, err := v.DecryptBytes(b); err != nil {
				v.Close()
				return nil, err
			}
		}
	}

	dpapiBlob, err := protectDPAPI(vmkBytes)
	if err != nil {
		v.Close()
		return nil, err
	}
	vf.DPAPI = base64.StdEncoding.EncodeToString(dpapiBlob)

	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		v.Close()
		return nil, err
	}

	// Stage extracted files into dataDir.
	wroteConfig := false
	for _, f := range zr.File {
		if f.Name == ArchiveManifestFile || f.Name == VaultFile {
			continue
		}
		dstPath := filepath.Join(dataDir, filepath.FromSlash(f.Name))
		if f.Name == "config.json" {
			b, err := readZipFileLimited(f, maxArchiveJSONBytes)
			if err != nil {
				v.Close()
				return nil, err
			}
			b = ensureSetupCompleteConfig(b)
			if err := writeFileAtomicRaw(dstPath, b); err != nil {
				v.Close()
				return nil, err
			}
			wroteConfig = true
			continue
		}
		if err := extractZipEntryAtomic(f, dstPath); err != nil {
			v.Close()
			return nil, err
		}
	}
	if !wroteConfig {
		cfgPath := filepath.Join(dataDir, "config.json")
		if _, err := os.Stat(cfgPath); errors.Is(err, os.ErrNotExist) {
			_ = writeFileAtomicRaw(cfgPath, []byte("{\n  \"setupComplete\": true\n}\n"))
		}
	}
	if err := saveVaultFiles(dataDir, *vf); err != nil {
		v.Close()
		return nil, err
	}
	return v, nil
}

func isAllowedArchiveEntry(name string) bool {
	if name == "" || strings.HasPrefix(name, "/") || strings.Contains(name, "\\") {
		return false
	}
	clean := path.Clean(name)
	if clean != name || clean == "." || strings.HasPrefix(clean, "..") {
		return false
	}
	switch clean {
	case ArchiveManifestFile, VaultFile, "config.json", "secrets.json", "people.json", "calendar.json":
		return true
	}
	parts := strings.Split(clean, "/")
	if len(parts) == 3 && parts[0] == "sessions" && parts[1] != "" && parts[1] != "." && parts[1] != ".." && parts[2] != "" && parts[2] != "." && parts[2] != ".." {
		return true
	}
	return false
}

func sanitizedConfigJSON(cfgPath string) ([]byte, error) {
	b, err := os.ReadFile(cfgPath)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	for _, k := range secretConfigKeys {
		delete(m, k)
	}
	out, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

func ensureSetupCompleteConfig(raw []byte) []byte {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return raw
	}
	for _, k := range secretConfigKeys {
		delete(m, k)
	}
	m["setupComplete"] = true
	out, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return raw
	}
	return append(out, '\n')
}

func writeZipBytes(zw *zip.Writer, name string, data []byte, method uint16) error {
	hdr := &zip.FileHeader{
		Name:     name,
		Method:   method,
		Modified: time.Now().UTC(),
	}
	w, err := zw.CreateHeader(hdr)
	if err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}

func writeEncryptedFileToZip(zw *zip.Writer, zipName, fullPath string, v *Vault, chunked bool) error {
	hdr := &zip.FileHeader{
		Name:     zipName,
		Method:   zip.Store, // encrypted payloads are incompressible
		Modified: time.Now().UTC(),
	}
	w, err := zw.CreateHeader(hdr)
	if err != nil {
		return err
	}
	if IsEncryptedFile(fullPath) {
		f, err := os.Open(fullPath)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(w, f)
		return err
	}
	// Plaintext file on disk: encrypt on the fly into the zip stream so no
	// unencrypted user data ever enters the exported archive.
	if !chunked {
		plain, err := os.ReadFile(fullPath)
		if err != nil {
			return err
		}
		enc, err := v.EncryptBytes(plain)
		if err != nil {
			return err
		}
		_, err = w.Write(enc)
		return err
	}
	// For unencrypted audio files, stream-encrypt via temporary chunked file if needed.
	tmpDir, err := os.MkdirTemp("", "flit-zip-enc-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)
	encTmp := filepath.Join(tmpDir, "enc.bin")
	if err := v.streamEncryptChunkedFromFile(fullPath, encTmp); err != nil {
		return err
	}
	ef, err := os.Open(encTmp)
	if err != nil {
		return err
	}
	defer ef.Close()
	_, err = io.Copy(w, ef)
	return err
}

func readZipFileLimited(f *zip.File, limit int64) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("entry %s exceeds size limit", f.Name)
	}
	return data, nil
}

func extractZipEntryAtomic(f *zip.File, dstPath string) error {
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return err
	}
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer rc.Close()

	tmp := dstPath + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, rc); err != nil {
		out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := WriteAtomicRenameRetry(tmp, dstPath); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
