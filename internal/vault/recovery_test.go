package vault

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestRecoveryCodeRoundTrip(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		code, secret, err := GenerateRecoveryCode()
		if err != nil {
			t.Fatalf("generate: %v", err)
		}
		if seen[code] {
			t.Fatalf("duplicate code generated: %s", code)
		}
		seen[code] = true
		if !strings.HasPrefix(code, "FLIT-") {
			t.Fatalf("missing FLIT- prefix: %q", code)
		}
		parts := strings.Split(code, "-")
		if len(parts) != 8 {
			t.Fatalf("expected 8 dash-separated parts, got %d (%q)", len(parts), code)
		}
		for _, p := range parts[1:] {
			if len(p) != 4 {
				t.Fatalf("expected 4-char group, got %q in %q", p, code)
			}
		}

		parsed, err := ParseRecoveryCode(code)
		if err != nil {
			t.Fatalf("parse %q: %v", code, err)
		}
		if parsed != secret {
			t.Fatalf("secret mismatch for %q", code)
		}
	}
}

func TestRecoveryCodeNormalizationAndErrors(t *testing.T) {
	code, secret, err := GenerateRecoveryCode()
	if err != nil {
		t.Fatal(err)
	}

	// Lowercase, spaces instead of hyphens, missing FLIT prefix, O/I/L aliases.
	lowerNoPrefix := strings.ToLower(strings.TrimPrefix(code, "FLIT-"))
	withSpaces := "  flit " + strings.ReplaceAll(lowerNoPrefix, "-", "  ") + "\n"
	got, err := ParseRecoveryCode(withSpaces)
	if err != nil || got != secret {
		t.Fatalf("normalized parse failed: got=%x want=%x err=%v", got, secret, err)
	}

	noPrefix := strings.ReplaceAll(lowerNoPrefix, "-", "")
	if got, err := ParseRecoveryCode(noPrefix); err != nil || got != secret {
		t.Fatalf("no-prefix parse failed: err=%v", err)
	}

	// Verify Crockford alias tolerance: replace '0'->'O', '1'->'I' or 'L' if present.
	aliased := strings.ReplaceAll(code, "0", "O")
	aliased = strings.ReplaceAll(aliased, "1", "l")
	if got, err := ParseRecoveryCode(aliased); err != nil || got != secret {
		t.Fatalf("alias parse failed: err=%v", err)
	}

	// Flip a single character and verify checksum error.
	chars := []byte(code)
	idx := len(chars) - 1
	if chars[idx] == '2' {
		chars[idx] = '3'
	} else {
		chars[idx] = '2'
	}
	if _, err := ParseRecoveryCode(string(chars)); !errors.Is(err, ErrRecoveryChecksum) {
		t.Fatalf("single-char flip: want ErrRecoveryChecksum, got %v", err)
	}

	// Invalid formats.
	for _, bad := range []string{"", "FLIT-1234", "FLIT-UUUU-UUUU-UUUU-UUUU-UUUU-UUUU-UUUU", code + "A"} {
		if _, err := ParseRecoveryCode(bad); !errors.Is(err, ErrInvalidRecoveryFormat) {
			t.Errorf("bad %q: want ErrInvalidRecoveryFormat, got %v", bad, err)
		}
	}
}

func TestFormatRecoveryFile(t *testing.T) {
	code, _, err := GenerateRecoveryCode()
	if err != nil {
		t.Fatal(err)
	}
	txt := FormatRecoveryFile(code, time.Date(2026, 11, 28, 14, 0, 0, 0, time.UTC))
	if !strings.Contains(txt, code) || !strings.Contains(txt, "flit Recovery Key") {
		t.Fatalf("unexpected recovery file text:\n%s", txt)
	}
}
