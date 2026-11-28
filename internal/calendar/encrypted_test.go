package calendar

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/motivated2die/flit/internal/vault"
)

func TestEncryptedCalendarCache(t *testing.T) {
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

	cachePath := filepath.Join(dir, "calendar.json")
	svc := &Service{
		CacheFile: cachePath,
		url:       "https://cal.example/secret.ics",
		name:      "Secret Executive Calendar",
		meetings: []Meeting{{
			Title: "M&A Strategy Call",
			Start: time.Now(),
			End:   time.Now().Add(time.Hour),
		}},
		lastOK: time.Now(),
	}
	svc.saveCache()

	raw, err := os.ReadFile(cachePath)
	if err != nil {
		t.Fatal(err)
	}
	if !vault.IsEncryptedHeader(raw) || bytes.Contains(raw, []byte("M&A Strategy Call")) || bytes.Contains(raw, []byte("Executive")) {
		t.Fatal("calendar.json is not encrypted or leaked plaintext")
	}

	svc2 := &Service{
		CacheFile: cachePath,
		url:       "https://cal.example/secret.ics",
	}
	svc2.loadCache()
	if svc2.name != "Secret Executive Calendar" || len(svc2.meetings) != 1 || svc2.meetings[0].Title != "M&A Strategy Call" {
		t.Fatalf("loadCache mismatch: name=%q meetings=%+v", svc2.name, svc2.meetings)
	}
}
