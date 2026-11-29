package speakerid

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/motivated2die/flit/internal/vault"
)

func TestEncryptedLibraryRoundTripAndFailClosed(t *testing.T) {
	dir := t.TempDir()
	p, err := vault.PrepareNew()
	if err != nil {
		t.Fatal(err)
	}
	v, err := p.Commit(dir)
	if err != nil {
		t.Fatal(err)
	}
	unreg := vault.RegisterDir(dir, v)
	defer func() {
		unreg()
		v.Close()
	}()

	lib := NewLibrary()
	person, err := lib.AddPerson("Alice Secret", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := lib.Enroll(person.ID, Fingerprint{
		ModelID: "3dspeaker-campplus-en",
		Vector:  []float32{0.6, 0.8},
	}, DefaultNovelThreshold, DefaultMaxFingerprintsPerPerson); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(dir, PeopleFile)
	if err := lib.Save(path); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !vault.IsEncryptedHeader(raw) || bytes.Contains(raw, []byte("Alice Secret")) {
		t.Fatal("people.json is not encrypted or leaked plaintext")
	}

	loaded, err := LoadLibrary(path)
	if err != nil || len(loaded.People) != 1 || loaded.People[0].Name != "Alice Secret" {
		t.Fatalf("LoadLibrary: %+v err=%v", loaded, err)
	}

	unreg()
	if _, err := LoadLibrary(path); !errors.Is(err, vault.ErrVaultLocked) {
		t.Fatalf("locked LoadLibrary: got %v, want ErrVaultLocked", err)
	}
}
