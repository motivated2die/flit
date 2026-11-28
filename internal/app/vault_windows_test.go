package app

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/motivated2die/flit/internal/audio/m4a"
	"github.com/motivated2die/flit/internal/audio/track"
	"github.com/motivated2die/flit/internal/audio/wav"
	"github.com/motivated2die/flit/internal/config"
	"github.com/motivated2die/flit/internal/notes"
	"github.com/motivated2die/flit/internal/session"
	"github.com/motivated2die/flit/internal/speakerid"
	"github.com/motivated2die/flit/internal/transcript"
	"github.com/motivated2die/flit/internal/ui"
	"github.com/motivated2die/flit/internal/vault"
)

func TestVaultUIPagesRender(t *testing.T) {
	a := testApp(t)
	if !a.ensurePendingVault() {
		t.Fatal("ensurePendingVault failed")
	}
	defer func() {
		if a.pendingVault != nil {
			a.pendingVault.Discard()
		}
		if a.pendingRotation != nil {
			a.pendingRotation.Discard()
		}
	}()

	render := func(name string) {
		t.Helper()
		f := a.frame()
		if _, err := ui.RenderFrame(f, 960, 640, 1, "", nil); err != nil {
			t.Fatalf("%s render failed: %v", name, err)
		}
	}

	// Welcome Step 0 (Name + Import link), Step 1 (Recovery Key), Step 2 (Import passphrase).
	a.vaultState = vaultSetupNew
	a.page = pageWelcome
	a.welcomeStep = 0
	render("welcome-step0")

	a.welcomeStep = 1
	render("welcome-step1")

	a.welcomeStep = 2
	a.importZipPath = filepath.Join(t.TempDir(), "flit-backup-2026-11-28.zip")
	a.importInfo = vault.ArchiveInfo{
		Manifest: vault.ArchiveManifest{
			Version:  1,
			Created:  time.Now(),
			Sessions: 3,
		},
	}
	render("welcome-step2-import")

	// Unlock locked & missing data states.
	a.vaultState = vaultLocked
	a.page = pageUnlock
	a.unlockErr = "Recovery key checksum mismatch"
	render("unlock-locked")

	a.vaultState = vaultMissingData
	render("unlock-missing")

	// Settings + Rotate Recovery Key modal.
	p, err := vault.PrepareNew()
	if err != nil {
		t.Fatal(err)
	}
	v, err := p.Commit(a.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	a.vault = v
	a.vaultState = vaultUnlocked
	a.page = pageSettings
	render("settings-encryption")

	a.openRotateRecoveryModal()
	render("settings-rotate-modal")
}

func TestFirstRunSetupFlowAndSecrets(t *testing.T) {
	dir := t.TempDir()
	a := &App{
		dataDir:   dir,
		cfg:       config.Default(),
		dismissed: map[string]bool{},
		previews:  map[string]string{},
	}
	a.initVault()
	if a.vaultState != vaultSetupNew || a.page != pageWelcome || a.welcomeStep != 0 {
		t.Fatalf("unexpected initial state: state=%d page=%q step=%d", a.vaultState, a.page, a.welcomeStep)
	}

	// Entering name during Step 0 must NOT write plaintext config.json before vault commit.
	a.setName("Moritz", "SecretSurname")
	if _, err := os.Stat(config.Path(dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("config.json should not be written before vault setup finishes")
	}

	// Step 1: prepare recovery key.
	if !a.ensurePendingVault() {
		t.Fatalf("ensurePendingVault failed: %s", a.setupErr)
	}
	code := a.pendingVault.Code()
	if !strings.HasPrefix(code, "FLIT-") {
		t.Fatalf("unexpected recovery code %q", code)
	}
	if _, err := vault.ParseRecoveryCode(code); err != nil {
		t.Fatalf("ParseRecoveryCode(%q): %v", code, err)
	}

	// Finish setup -> commits vault, encrypts secrets, unlocks app.
	a.setupKeySaved = true
	a.finishVaultSetup()
	defer func() {
		if a.migrateDone != nil {
			<-a.migrateDone
		}
		if a.vaultUnreg != nil {
			a.vaultUnreg()
		}
		if a.vault != nil {
			a.vault.Close()
		}
	}()

	if !a.vaultReady() || !a.cfg.SetupComplete || a.page != pageHome {
		t.Fatalf("after finish: ready=%v setup=%v page=%q", a.vaultReady(), a.cfg.SetupComplete, a.page)
	}
	if _, err := os.Stat(filepath.Join(dir, vault.VaultFile)); err != nil {
		t.Fatalf("vault.json missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, vault.VaultBackupFile)); err != nil {
		t.Fatalf("vault.json.bak missing: %v", err)
	}

	rawCfg, err := os.ReadFile(config.Path(dir))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawCfg), "SecretSurname") || strings.Contains(string(rawCfg), "Moritz") {
		t.Fatalf("config.json leaked plaintext name:\n%s", rawCfg)
	}
	if !vault.IsEncryptedFile(config.SecretsPath(dir)) {
		t.Fatal("secrets.json is not encrypted")
	}

	// Cold reload reads name back transparently via DPAPI + secrets.json.
	if a.vaultUnreg != nil {
		a.vaultUnreg()
	}
	a.vault.Close()

	v2, err := vault.Open(dir)
	if err != nil {
		t.Fatalf("cold Open: %v", err)
	}
	defer v2.Close()
	unreg2 := vault.RegisterDir(dir, v2)
	defer unreg2()

	reloadedCfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if reloadedCfg.FirstName != "Moritz" || reloadedCfg.LastName != "SecretSurname" {
		t.Fatalf("reloaded name mismatch: %+v", reloadedCfg)
	}
}

func TestEndToEndEncryptedLifecycleExportImportAndAudioDecode(t *testing.T) {
	if !m4a.Available() {
		t.Skip("Media Foundation AAC unavailable on this system")
	}
	dirA := t.TempDir()
	a := &App{
		dataDir:   dirA,
		cfg:       config.Default(),
		dismissed: map[string]bool{},
		previews:  map[string]string{},
	}
	a.initVault()
	a.setName("Alice", "Vance")
	a.cfg.CalendarURL = "https://calendar.example/secret-feed.ics"
	a.cfg.Vocabulary = []string{"ProjectHelios"}
	a.ensurePendingVault()
	recoveryCode := a.pendingVault.Code()
	a.setupKeySaved = true
	a.finishVaultSetup()

	// Create a rich encrypted session with M4A audio, transcript, notes, summary, speakers, vectors.
	s, err := session.Create(dirA, session.Meta{
		Provider: "teams",
		Title:    "Project Helios Launch",
		Language: "en",
		Started:  time.Date(2026, 11, 28, 10, 30, 0, 0, time.Local),
		Ended:    time.Date(2026, 11, 28, 11, 0, 0, 0, time.Local),
		State:    session.Ready,
	})
	if err != nil {
		t.Fatal(err)
	}
	writeEncryptedToneM4A := func(path string, ch int, freq float64) {
		w, err := m4a.Create(path, m4a.Format{SampleRate: 48000, Channels: ch})
		if err != nil {
			t.Fatal(err)
		}
		buf := make([]float32, 48000*ch)
		for i := range 48000 {
			val := float32(0.4 * math.Sin(2*math.Pi*freq*float64(i)/48000))
			for c := range ch {
				buf[i*ch+c] = val
			}
		}
		if err := w.Write(buf); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
	}
	writeEncryptedToneM4A(s.Path(session.MeM4A), 1, 440)
	writeEncryptedToneM4A(s.Path(session.ThemM4A), 2, 880)

	segs := []transcript.Segment{
		{Track: transcript.Me, Start: 0, End: 2 * time.Second, Text: "Helios launch is approved for Monday."},
		{Track: transcript.Them, Speaker: 1, Start: 3 * time.Second, End: 5 * time.Second, Text: "Confirmed by Bob."},
	}
	tb, _ := json.Marshal(session.Result{Segments: segs})
	if err := vault.WriteFileAtomic(s.Path(session.TranscriptJSON), tb); err != nil {
		t.Fatal(err)
	}
	if err := s.SetNames(transcript.Names{Me: "Alice", Speakers: map[int]string{1: "Bob Helios"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveNotes(notes.Parse("## Notes\n- Ship Helios on Monday")); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveSummary("Executive summary: Helios approved.", session.SummaryInfo{Model: "qwen3.5-4b", Written: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveSpeakerVectors(session.VectorFile{
		ModelID: "3dspeaker-campplus-en",
		Vectors: []session.SpeakerVector{{Track: transcript.Me, Speaker: 0, Vector: []float32{0.6, 0.8}}},
	}); err != nil {
		t.Fatal(err)
	}

	// Known people & calendar cache.
	lib := a.peopleLib()
	pBob, err := lib.AddPerson("Bob Helios", false)
	if err != nil {
		t.Fatal(err)
	}
	_, _, _ = lib.Enroll(pBob.ID, speakerid.Fingerprint{ModelID: "3dspeaker-campplus-en", Vector: []float32{0.8, 0.6}}, 0.78, 16)
	a.savePeople()
	if err := vault.WriteFileAtomic(filepath.Join(dirA, "calendar.json"), []byte(`{"name":"Helios Cal","meetings":[]}`)); err != nil {
		t.Fatal(err)
	}

	// Verify ZERO plaintext leakage on disk across sessions, people, calendar, secrets, config.
	forbidden := []string{
		"Project Helios Launch",
		"Helios launch is approved",
		"Ship Helios on Monday",
		"Executive summary",
		"Bob Helios",
		"Alice",
		"Vance",
		"secret-feed.ics",
		"ProjectHelios",
		"ftyp",
	}
	checkNoPlaintext := func(path string, raw []byte) {
		t.Helper()
		for _, word := range forbidden {
			if bytes.Contains(raw, []byte(word)) {
				t.Fatalf("file %s leaked plaintext %q", path, word)
			}
		}
	}
	for _, top := range []string{"config.json", "secrets.json", "people.json", "calendar.json"} {
		p := filepath.Join(dirA, top)
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		checkNoPlaintext(top, raw)
	}
	sessEntries, _ := os.ReadDir(s.Dir)
	for _, e := range sessEntries {
		raw, err := os.ReadFile(s.Path(e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if !vault.IsEncryptedHeader(raw) {
			t.Fatalf("session file %s is not encrypted", e.Name())
		}
		checkNoPlaintext(e.Name(), raw)
	}

	// Export encrypted archive.
	if a.migrateDone != nil {
		<-a.migrateDone
	}
	zipPath := filepath.Join(t.TempDir(), "flit-e2e-backup.zip")
	if err := vault.ExportArchive(dirA, zipPath, "0.4.0-test", a.vault); err != nil {
		t.Fatalf("ExportArchive: %v", err)
	}
	a.vaultUnreg()
	a.vault.Close()

	// Verify zip itself has no DPAPI blob and no plaintext leakage.
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range zr.File {
		rc, _ := f.Open()
		raw, _ := io.ReadAll(rc)
		rc.Close()
		if f.Name == vault.VaultFile && bytes.Contains(raw, []byte(`"dpapi"`)) {
			zr.Close()
			t.Fatal("exported archive contained machine DPAPI blob")
		}
		checkNoPlaintext("zip:"+f.Name, raw)
	}
	zr.Close()

	// Inspect and import into brand-new directory dirB.
	info, err := vault.InspectArchive(zipPath)
	if err != nil || info.Manifest.Sessions != 1 {
		t.Fatalf("InspectArchive: %+v err=%v", info, err)
	}

	dirB := t.TempDir()
	wrongCode, _, _ := vault.GenerateRecoveryCode()
	if _, err := vault.ImportArchive(zipPath, wrongCode, dirB); !errors.Is(err, vault.ErrWrongRecoveryKey) {
		t.Fatalf("wrong code import: got %v, want ErrWrongRecoveryKey", err)
	}

	normalizedInput := strings.ToLower(strings.ReplaceAll(recoveryCode, "-", " "))
	vB, err := vault.ImportArchive(zipPath, normalizedInput, dirB)
	if err != nil {
		t.Fatalf("ImportArchive: %v", err)
	}
	vB.Close()

	// Simulate cold restart on dirB (opens via newly sealed DPAPI slot!).
	bApp := &App{
		dataDir:   dirB,
		dismissed: map[string]bool{},
		previews:  map[string]string{},
	}
	var lerr error
	if bApp.cfg, lerr = config.Load(dirB); lerr != nil {
		t.Fatal(lerr)
	}
	bApp.initVault()
	if !bApp.vaultReady() {
		t.Fatalf("cold restart on imported dirB did not unlock via DPAPI (state=%d)", bApp.vaultState)
	}
	bApp.onVaultReady()
	defer func() {
		if bApp.vaultUnreg != nil {
			bApp.vaultUnreg()
		}
		if bApp.vault != nil {
			bApp.vault.Close()
		}
	}()

	if bApp.cfg.FirstName != "Alice" || bApp.cfg.LastName != "Vance" || bApp.cfg.CalendarURL != "https://calendar.example/secret-feed.ics" {
		t.Fatalf("restored secrets mismatch: %+v", bApp.cfg)
	}
	if len(bApp.sessions) != 1 || bApp.sessions[0].Meta.Title != "Project Helios Launch" {
		t.Fatalf("restored sessions mismatch: %+v", bApp.sessions)
	}
	rs := bApp.sessions[0]
	if txt, err := rs.Transcript(false); err != nil || !strings.Contains(txt, "Helios launch is approved") || !strings.Contains(txt, "Bob Helios") {
		t.Fatalf("restored transcript mismatch: %q err=%v", txt, err)
	}
	if nd, err := rs.Notes(); err != nil || !strings.Contains(nd.Markdown(), "Ship Helios on Monday") {
		t.Fatalf("restored notes mismatch: %q err=%v", nd.Markdown(), err)
	}
	if sm, _, err := rs.Summary(); err != nil || !strings.Contains(sm, "Helios approved") {
		t.Fatalf("restored summary mismatch: %q err=%v", sm, err)
	}
	if len(bApp.peopleLib().People) != 1 || bApp.peopleLib().People[0].Name != "Bob Helios" {
		t.Fatalf("restored people mismatch: %+v", bApp.peopleLib().People)
	}

	// Verify restored encrypted M4A decodes cleanly to 16 kHz mono PCM via track.ReadAllMono.
	pcm, err := track.ReadAllMono(rs.Path(session.MeM4A), 16000)
	if err != nil || len(pcm) < 12000 {
		t.Fatalf("ReadAllMono on restored encrypted M4A: len=%d err=%v", len(pcm), err)
	}
}

func TestUpgradeMigrationFromUnencryptedApp(t *testing.T) {
	dir := t.TempDir()

	// Create existing unencrypted install (SetupComplete=true, no vault.json).
	cfg := config.Default()
	cfg.SetupComplete = true
	cfg.FirstName = "Legacy"
	cfg.LastName = "User"
	cfg.CalendarURL = "https://legacy.example/cal.ics"
	if err := config.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	s, err := session.Create(dir, session.Meta{
		Title:    "Legacy Unencrypted Call",
		Language: "en",
		Started:  time.Now().Add(-time.Hour),
		State:    session.Ready,
	})
	if err != nil {
		t.Fatal(err)
	}
	w, err := wav.Create(s.Path(session.MeFile), wav.Format{SampleRate: 16000, Channels: 1})
	if err != nil {
		t.Fatal(err)
	}
	_ = w.Write(make([]float32, 3200))
	_ = w.Close()
	_ = os.WriteFile(s.Path(session.TranscriptText), []byte("Legacy plaintext transcript"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "people.json"), []byte(`{"version":1,"people":[{"id":"p1","name":"Carol Legacy"}]}`), 0o644)

	a := &App{
		dataDir:   dir,
		dismissed: map[string]bool{},
		previews:  map[string]string{},
	}
	a.cfg, _ = config.Load(dir)
	a.initVault()
	if a.vaultState != vaultSetupUpgrade || a.page != pageWelcome || a.welcomeStep != 1 {
		t.Fatalf("upgrade state mismatch: state=%d page=%q step=%d", a.vaultState, a.page, a.welcomeStep)
	}

	a.ensurePendingVault()
	a.setupKeySaved = true
	a.finishVaultSetup()
	defer func() {
		if a.migrateDone != nil {
			<-a.migrateDone
		}
		if a.vaultUnreg != nil {
			a.vaultUnreg()
		}
		if a.vault != nil {
			a.vault.Close()
		}
	}()

	// Wait for background migration to finish (guaranteed complete and idempotent).
	if a.migrateDone != nil {
		<-a.migrateDone
	}
	if _, err := vault.MigrateDir(dir, a.vault, nil); err != nil {
		t.Fatalf("MigrateDir: %v", err)
	}
	for _, p := range []string{
		s.Path(session.MetaFile),
		s.Path(session.MeFile),
		s.Path(session.TranscriptText),
		filepath.Join(dir, "people.json"),
		config.SecretsPath(dir),
	} {
		if !vault.IsEncryptedFile(p) {
			t.Fatalf("upgraded file %s is still plaintext", p)
		}
	}
	if txt, err := s.Transcript(false); err != nil || txt != "Legacy plaintext transcript" {
		t.Fatalf("upgraded transcript read: %q err=%v", txt, err)
	}
	if audio, err := wav.ReadFile(s.Path(session.MeFile)); err != nil || audio.Frames() != 3200 {
		t.Fatalf("upgraded WAV read: frames=%d err=%v", audio.Frames(), err)
	}
}

func TestRecoveryKeyRotationAndCancelSafety(t *testing.T) {
	dir := t.TempDir()
	a := &App{
		dataDir:   dir,
		cfg:       config.Default(),
		dismissed: map[string]bool{},
		previews:  map[string]string{},
	}
	a.initVault()
	a.ensurePendingVault()
	origCode := a.pendingVault.Code()
	a.setupKeySaved = true
	a.finishVaultSetup()
	defer func() {
		if a.migrateDone != nil {
			<-a.migrateDone
		}
		if a.vaultUnreg != nil {
			a.vaultUnreg()
		}
		if a.vault != nil {
			a.vault.Close()
		}
	}()

	s, err := session.Create(dir, session.Meta{Title: "Rotation Test", Language: "en", State: session.Ready})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SaveNotes(notes.Parse("Persistent note across rotation")); err != nil {
		t.Fatal(err)
	}

	// Opening and cancelling rotation must preserve original recovery key.
	a.openRotateRecoveryModal()
	if !a.rotateModal || a.pendingRotation == nil {
		t.Fatal("rotate modal did not open")
	}
	a.closeRotateModal()
	if a.rotateModal || a.pendingRotation != nil {
		t.Fatal("closeRotateModal did not clear pending rotation")
	}
	if vCheck, err := vault.UnlockWithRecovery(dir, origCode); err != nil {
		t.Fatalf("original recovery key broke after cancelled rotation: %v", err)
	} else {
		vCheck.Close()
	}

	// Committing rotation invalidates old key and activates new key without touching session data.
	a.openRotateRecoveryModal()
	newCode := a.pendingRotation.Code()
	a.rotateSaved = true
	a.commitRotateRecovery()
	if a.rotateModal || a.pendingRotation != nil || newCode == origCode {
		t.Fatalf("commitRotateRecovery state unexpected: modal=%v same=%v", a.rotateModal, newCode == origCode)
	}

	if _, err := vault.UnlockWithRecovery(dir, origCode); !errors.Is(err, vault.ErrWrongRecoveryKey) {
		t.Fatalf("old recovery key still worked after rotation: %v", err)
	}
	vNew, err := vault.UnlockWithRecovery(dir, newCode)
	if err != nil {
		t.Fatalf("new recovery key failed: %v", err)
	}
	vNew.Close()

	// Existing encrypted note remains readable.
	nd, err := s.Notes()
	if err != nil || !strings.Contains(nd.Markdown(), "Persistent note across rotation") {
		t.Fatalf("note unreadable after rotation: %q err=%v", nd.Markdown(), err)
	}
}
