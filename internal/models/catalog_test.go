package models

import (
	"regexp"
	"strings"
	"testing"
)

func TestCatalogEntriesAreComplete(t *testing.T) {
	hexRe := regexp.MustCompile(`^[0-9a-f]{64}$`)
	revRe := regexp.MustCompile(`^[0-9a-f]{40}$`)
	seen := map[string]bool{}
	for _, m := range Catalog {
		if seen[m.ID] {
			t.Errorf("duplicate id %s", m.ID)
		}
		seen[m.ID] = true
		if !hexRe.MatchString(m.SHA256) || m.Size <= 0 || m.File == "" || m.License == "" {
			t.Errorf("%s: incomplete pin %+v", m.ID, m)
		}
		if m.Role == RoleASR && len(m.Languages) == 0 {
			t.Errorf("%s: ASR model without languages", m.ID)
		}
		if m.DirectURL != "" {
			if !strings.HasPrefix(m.DirectURL, "https://") || m.URL() != m.DirectURL {
				t.Errorf("%s: URL %s", m.ID, m.URL())
			}
		} else if !revRe.MatchString(m.Revision) || !strings.HasPrefix(m.URL(), "https://huggingface.co/"+m.Repo+"/resolve/"+m.Revision+"/") {
			t.Errorf("%s: URL %s", m.ID, m.URL())
		}
	}
}

func TestDefaults(t *testing.T) {
	for role, want := range map[Role]string{RoleASR: "cohere-transcribe-2.0-nano", RoleDiarize: "nemotron-3-diarization"} {
		if m, ok := Default(role); !ok || m.ID != want {
			t.Errorf("Default(%s) = %s, %v", role, m.ID, ok)
		}
	}
	if m, _ := Default(RoleVAD); m.ID != "silero-vad-v6.2" {
		t.Errorf("VAD default %s", m.ID)
	}
}
