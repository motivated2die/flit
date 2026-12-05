package session

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/motivated2die/flit/internal/transcript"
	"github.com/motivated2die/flit/internal/vault"
)

// TestNamesKept: names are read from disk once, follow every write (also
// one through another Session value on the same folder), and can't be
// changed through what Names returns.
func TestNamesKept(t *testing.T) {
	dir := t.TempDir()
	s, err := Create(dir, Meta{Language: "en", Started: time.Now(), State: Ready})
	if err != nil {
		t.Fatal(err)
	}
	if n := s.Names(); n.Speakers != nil || n.Meta != nil {
		t.Fatalf("no file yet: %+v", n)
	}
	reads := vault.ReadFileCalls()
	s.Names()
	s.Names()
	if d := vault.ReadFileCalls() - reads; d != 0 {
		t.Fatalf("a missing file was read again %d times", d)
	}

	in := transcript.Names{Speakers: map[int]string{1: "Anna"}, Meta: map[string]transcript.SpeakerMeta{
		"them:1": {PersonID: "p1", Confirmed: true, Candidates: []transcript.SpeakerCandidate{{PersonID: "p2", Confidence: 40}}},
	}}
	if err := s.saveNames(in); err != nil {
		t.Fatal(err)
	}
	reads = vault.ReadFileCalls()
	got := s.Names()
	if vault.ReadFileCalls() != reads {
		t.Fatal("names read from disk right after being written")
	}
	if got.Speakers[1] != "Anna" || got.Meta["them:1"].PersonID != "p1" {
		t.Fatalf("got %+v", got)
	}

	// Changing what came back changes nothing kept.
	got.Speakers[1] = "Changed"
	got.Meta["them:1"].Candidates[0].PersonID = "changed"
	delete(got.Meta, "them:1")
	if again := s.Names(); again.Speakers[1] != "Anna" || again.Meta["them:1"].Candidates[0].PersonID != "p2" {
		t.Fatalf("the kept names changed with the caller's copy: %+v", again)
	}

	// Another Session value on the same folder (a job's) writes; both see it.
	other, err := Load(s.Dir)
	if err != nil {
		t.Fatal(err)
	}
	n := other.Names()
	n.Speakers[1] = "Ben"
	if err := other.saveNames(n); err != nil {
		t.Fatal(err)
	}
	if s.Names().Speakers[1] != "Ben" {
		t.Fatal("a write through another Session value isn't seen")
	}

	// What is kept equals what a fresh read of the file gives (empty maps
	// dropped by JSON, as before the cache).
	if err := s.saveNames(transcript.Names{Speakers: map[int]string{1: "  "}, MeSpeakers: map[int]string{}}); err != nil {
		t.Fatal(err)
	}
	kept := s.Names()
	Forget()
	fresh := s.Names()
	if !reflect.DeepEqual(kept, fresh) || kept.Speakers != nil || kept.MeSpeakers != nil {
		t.Fatalf("kept %+v, fresh read %+v", kept, fresh)
	}

	// A change to the file outside saveNames (an import) shows after
	// RevalidateNames, as the app calls it when reloading sessions; an
	// unchanged file stays kept.
	reads = vault.ReadFileCalls()
	RevalidateNames()
	s.Names()
	if vault.ReadFileCalls() != reads {
		t.Fatal("RevalidateNames dropped names whose file didn't change")
	}
	b, _ := json.Marshal(transcript.Names{Them: "Customer"})
	if err := os.WriteFile(s.Path(SpeakersFile), b, 0o644); err != nil {
		t.Fatal(err)
	}
	RevalidateNames()
	if s.Names().Them != "Customer" {
		t.Fatal("RevalidateNames kept names whose file changed")
	}
}

// TestNamesNotKeptWhileLocked: an encrypted file read without its vault
// gives the defaults, and isn't remembered as having none.
func TestNamesNotKeptWhileLocked(t *testing.T) {
	dir := t.TempDir()
	p, err := vault.PrepareNew()
	if err != nil {
		t.Fatal(err)
	}
	v, err := p.Commit(dir)
	if err != nil {
		t.Skipf("no vault here: %v", err)
	}
	defer v.Close()
	unreg := vault.RegisterDir(dir, v)
	s, err := Create(dir, Meta{Language: "en", Started: time.Now(), State: Ready})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.saveNames(transcript.Names{Them: "Customer"}); err != nil {
		t.Fatal(err)
	}
	if s.Names().Them != "Customer" { // kept while unlocked
		t.Fatal("names not kept")
	}
	unreg()
	if n := s.Names(); n.Them != "" {
		t.Fatalf("kept names served while locked: %+v", n)
	}
	Forget()
	if n := s.Names(); n.Them != "" {
		t.Fatalf("read without the vault: %+v", n)
	}
	unreg = vault.RegisterDir(dir, v)
	defer unreg()
	if n := s.Names(); n.Them != "Customer" {
		t.Fatalf("the locked read was remembered: %+v", n)
	}
}

// TestMetaKept: listing sessions again reads no meta file that didn't
// change, still gives each Session its own Meta, and sees a change.
func TestMetaKept(t *testing.T) {
	dir := t.TempDir()
	at := time.Now()
	for i := 0; i < 3; i++ {
		if _, err := Create(dir, Meta{Language: "en", Started: at.Add(time.Duration(i) * time.Hour), State: Ready, Devices: []DeviceUse{{}}}); err != nil {
			t.Fatal(err)
		}
	}
	first := List(dir)
	reads := vault.ReadFileCalls()
	second := List(dir)
	if d := vault.ReadFileCalls() - reads; d != 0 || len(second) != 3 {
		t.Fatalf("listing again read %d files, found %d sessions", d, len(second))
	}
	second[0].Meta.Title = "Changed in memory"
	second[0].Meta.Devices[0].Device = "changed"
	if again := List(dir); again[0].Meta.Title != "" || again[0].Meta.Devices[0].Device != "" || first[0].Meta.Devices[0].Device != "" {
		t.Fatal("sessions share their Meta")
	}
	second[1].Meta.Title = "Renamed"
	if err := second[1].Save(); err != nil {
		t.Fatal(err)
	}
	if got := List(dir)[1].Meta.Title; got != "Renamed" {
		t.Fatalf("a saved change wasn't read: %q", got)
	}
}

// TestRemoveDirHeldOpen: a session folder with a file held open (Windows
// then refuses to delete the file) is hidden from List at once, removed
// once the file is let go of, and PurgeDiscarded clears what is left.
func TestRemoveDirHeldOpen(t *testing.T) {
	dir := t.TempDir()
	s, err := Create(dir, Meta{Language: "en", Started: time.Now(), State: Ready})
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(s.Path(MetaFile))
	if err != nil {
		t.Fatal(err)
	}
	old := removeTries
	removeTries = nil // one attempt: the file stays held
	defer func() { removeTries = old }()
	if err := RemoveDir(s.Dir); err == nil {
		t.Skip("this file system deletes open files")
	}
	if len(List(dir)) != 0 {
		t.Fatal("a folder being deleted is still listed")
	}
	if len(Recover(dir)) != 0 {
		t.Fatal("a folder being deleted would be picked up again")
	}
	f.Close()
	if n := PurgeDiscarded(dir); n != 1 {
		t.Fatalf("purged %d, want 1", n)
	}
	if _, err := os.Stat(s.Dir); !os.IsNotExist(err) {
		t.Fatal("the folder is still there")
	}
}
