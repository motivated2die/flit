package vault

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRegistryPathScopingAndFailClosed(t *testing.T) {
	dirA := t.TempDir()
	dirB := t.TempDir()
	vA := newTestVault(t)
	vB := newTestVault(t)

	unregA := RegisterDir(dirA, vA)
	defer unregA()
	unregB := RegisterDir(dirB, vB)
	defer unregB()

	pathA := filepath.Join(dirA, "sessions", "s1", "notes.md")
	pathB := filepath.Join(dirB, "sessions", "s1", "notes.md")

	if err := WriteFileAtomic(pathA, []byte("secret A")); err != nil {
		t.Fatal(err)
	}
	if err := WriteFileAtomic(pathB, []byte("secret B")); err != nil {
		t.Fatal(err)
	}

	// Case-insensitive lookup on Windows paths.
	upperA := strings.ToUpper(pathA)
	gotA, err := ReadFile(upperA)
	if err != nil || string(gotA) != "secret A" {
		t.Fatalf("ReadFile A: %q err=%v", gotA, err)
	}
	gotB, err := ReadFile(pathB)
	if err != nil || string(gotB) != "secret B" {
		t.Fatalf("ReadFile B: %q err=%v", gotB, err)
	}

	// Unregister dirA -> reading encrypted file fails closed with ErrVaultLocked.
	unregA()
	if _, err := ReadFile(pathA); !errors.Is(err, ErrVaultLocked) {
		t.Fatalf("locked ReadFile: got %v, want ErrVaultLocked", err)
	}

	// Plaintext file in unregistered dir writes and reads as plaintext.
	plainPath := filepath.Join(dirA, "plain.txt")
	if err := WriteFileAtomic(plainPath, []byte("public")); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(plainPath)
	if string(raw) != "public" {
		t.Fatalf("expected plaintext in unregistered dir, got %q", raw)
	}
	gotPlain, err := ReadFile(plainPath)
	if err != nil || string(gotPlain) != "public" {
		t.Fatalf("ReadFile plain: %q err=%v", gotPlain, err)
	}
}
