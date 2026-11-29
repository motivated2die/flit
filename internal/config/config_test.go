package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/motivated2die/flit/internal/vault"
)

func TestLoadMissingGivesDefaults(t *testing.T) {
	cfg, err := Load(t.TempDir())
	if err != nil || cfg.Language != "de" || !cfg.KeepAudio {
		t.Fatalf("%+v %v", cfg, err)
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	in := Default()
	in.Language = "en"
	in.Vocabulary = []string{"flit", "Parakeet"}
	in.Providers = map[string]bool{"discord": true}
	if err := Save(dir, in); err != nil {
		t.Fatal(err)
	}
	out, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if out.Language != "en" || len(out.Vocabulary) != 2 || !out.ProviderEnabled("discord", false) || out.ProviderEnabled("teams", false) {
		t.Fatalf("%+v", out)
	}
	if _, err := os.Stat(Path(dir) + ".tmp"); !os.IsNotExist(err) {
		t.Fatal("temporary file left")
	}
}

func TestOlderFileKeepsNewDefaults(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(Path(dir), []byte(`{"language":"en"}`), 0o644)
	cfg, _ := Load(dir)
	if !cfg.KeepAudio {
		t.Fatal("a field missing from an older file lost its default")
	}
}

func TestBrokenFileIsKept(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(Path(dir), []byte(`{"language": "en",`), 0o644)
	cfg, err := Load(dir)
	if err == nil || cfg.Language != "de" {
		t.Fatalf("%+v %v", cfg, err)
	}
	m, _ := filepath.Glob(filepath.Join(dir, "config.broken-*.json"))
	if len(m) != 1 {
		t.Fatalf("backups %v", m)
	}
	if b, _ := os.ReadFile(m[0]); !strings.Contains(string(b), `"en"`) {
		t.Fatal("backup lost the content")
	}
}

func TestNameMigrationAndHelpers(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(Path(dir), []byte(`{"yourName":"  Moritz   Haisch "}`), 0o644)
	cfg, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.FirstName != "Moritz" || cfg.LastName != "Haisch" || cfg.YourName != "" {
		t.Fatalf("migrated: first=%q last=%q legacy=%q", cfg.FirstName, cfg.LastName, cfg.YourName)
	}
	if got := strings.Join(cfg.NameParts(), ","); got != "Moritz,Haisch" {
		t.Errorf("NameParts: %q", got)
	}
	if cfg.GreetingName() != "Moritz" || cfg.MeName() != "Moritz" {
		t.Errorf("GreetingName=%q MeName=%q", cfg.GreetingName(), cfg.MeName())
	}

	// Only last name entered.
	onlyLast := Config{LastName: "Haisch"}
	if onlyLast.First() != "" || onlyLast.Last() != "Haisch" || onlyLast.GreetingName() != "Haisch" {
		t.Errorf("only last: %+v -> %q", onlyLast, onlyLast.GreetingName())
	}
	if got := strings.Join(onlyLast.NameParts(), ","); got != "Haisch" {
		t.Errorf("only last parts: %q", got)
	}

	// Only first name entered.
	onlyFirst := Config{FirstName: "Moritz"}
	if onlyFirst.GreetingName() != "Moritz" || onlyFirst.Last() != "" {
		t.Errorf("only first: %+v", onlyFirst)
	}

	// Legacy in-memory YourName fallback.
	legacy := Config{YourName: "Ada Lovelace"}
	if legacy.First() != "Ada" || legacy.Last() != "Lovelace" || strings.Join(legacy.NameParts(), ",") != "Ada,Lovelace" {
		t.Errorf("legacy fallback: first=%q last=%q parts=%v", legacy.First(), legacy.Last(), legacy.NameParts())
	}
}

func TestEncryptedSecretsSplitAndMigration(t *testing.T) {
	dir := t.TempDir()

	// Start with a legacy plaintext config.json containing secrets.
	legacyCfg := Default()
	legacyCfg.Language = "en"
	legacyCfg.CalendarURL = "https://calendar.example/private-token.ics"
	legacyCfg.FirstName = "Moritz"
	legacyCfg.LastName = "Tester"
	legacyCfg.Vocabulary = []string{"ProjectApollo", "SecretTerm"}
	if err := Save(dir, legacyCfg); err != nil {
		t.Fatal(err)
	}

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

	// Load before secrets.json exists must still preserve legacy fields so Save migrates them.
	loaded, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.CalendarURL != legacyCfg.CalendarURL || loaded.FirstName != "Moritz" || len(loaded.Vocabulary) != 2 {
		t.Fatalf("legacy load under vault: %+v", loaded)
	}

	// Saving under vault splits secrets into encrypted secrets.json and strips them from config.json.
	if err := Save(dir, loaded); err != nil {
		t.Fatal(err)
	}
	rawCfg, err := os.ReadFile(Path(dir))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"private-token.ics", "Moritz", "Tester", "ProjectApollo", "SecretTerm"} {
		if strings.Contains(string(rawCfg), secret) {
			t.Fatalf("config.json leaked %q:\n%s", secret, rawCfg)
		}
	}
	if !vault.IsEncryptedFile(SecretsPath(dir)) {
		t.Fatal("secrets.json is not encrypted")
	}

	// Clearing FirstName persists cleanly (secrets.json overrides empty config.json).
	loaded.FirstName = ""
	if err := Save(dir, loaded); err != nil {
		t.Fatal(err)
	}
	reloaded, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.FirstName != "" || reloaded.LastName != "Tester" || reloaded.CalendarURL != legacyCfg.CalendarURL {
		t.Fatalf("reloaded mismatch: %+v", reloaded)
	}
}
