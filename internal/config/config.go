// Package config is flit's config.json in its data folder.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/motivated2die/flit/internal/vault"
)

// Config holds the user's settings. Fields absent from an older file keep
// their defaults (Load starts from Default).
type Config struct {
	// Language is the meeting language ahead of transcription ("de", "en").
	Language string `json:"language"`
	// Model is the ASR model's ID (internal/models); "" picks the default
	// for the language.
	Model string `json:"model,omitempty"`
	// Vocabulary are custom terms (names, products, jargon) the model is
	// nudged towards.
	Vocabulary []string `json:"vocabulary,omitempty"`

	// Mic is the chosen microphone; empty ID = automatic: the microphone
	// the meeting app uses, else Windows' default. The name finds a device
	// again whose ID changed.
	MicID   string `json:"micId,omitempty"`
	MicName string `json:"micName,omitempty"`

	// Output is the device whose playback is recorded when the meeting
	// app itself can't be (manual recordings, fallback); empty ID =
	// Windows' default output.
	OutputID   string `json:"outputId,omitempty"`
	OutputName string `json:"outputName,omitempty"`

	// Providers maps a meeting app's ID (internal/detect) to whether it
	// triggers the meeting prompt. Missing entries use the app's default.
	Providers map[string]bool `json:"providers,omitempty"`

	// KeepAudio keeps both tracks of a session after transcription.
	KeepAudio bool `json:"keepAudio"`
	// Speakers tells the people on the meeting's track apart (diarization).
	Speakers bool `json:"speakers"`
	// SpeakerVoices opts into local voice fingerprinting and cross-meeting
	// speaker recognition. Off by default; runtime and model download only
	// once enabled.
	SpeakerVoices bool `json:"speakerVoices"`
	// SpeakerAutoTag automatically applies high-confidence speaker matches
	// when SpeakerVoices is enabled.
	SpeakerAutoTag bool `json:"speakerAutoTag"`
	// AutoRecord records a detected meeting after a short countdown that
	// can be cancelled, instead of asking.
	AutoRecord bool `json:"autoRecord"`
	// CalendarURL is a calendar subscription link (ICS). It opens the
	// calendar, so it is never logged.
	CalendarURL string `json:"calendarUrl,omitempty"`
	// LiveTranscribe transcribes during meetings, capped at LiveLoad
	// ("light", "balanced", "fast": 15, 25, 40% of the processor).
	LiveTranscribe bool   `json:"liveTranscribe"`
	LiveLoad       string `json:"liveLoad,omitempty"`
	// LimitFinal caps the transcription after a meeting at FinalLoad
	// ("light", "balanced", "fast": 25, 50, 75% of the processor).
	LimitFinal bool   `json:"limitFinal"`
	FinalLoad  string `json:"finalLoad,omitempty"`
	// TranscribeGPU controls Vulkan graphics acceleration for speech
	// transcription and speaker diarization: "" (not yet chosen; first
	// launch picks the hardware recommendation), "off", "final" (after
	// meetings + speakers), or "both" (live during meetings + after).
	TranscribeGPU string `json:"transcribeGpu,omitempty"`

	// NoUpdateCheck stops the twice-daily question to GitHub whether a
	// newer release exists (internal/update); "Check now" still works.
	NoUpdateCheck bool `json:"noUpdateCheck,omitempty"`
	// FirstName and LastName are added separately to the speech model's
	// vocabulary, used in summaries to spot mentions and label the user's
	// turns, and shown in the Home welcome greeting. YourName is the legacy
	// combined field kept for automatic migration from older config files.
	FirstName string `json:"firstName,omitempty"`
	LastName  string `json:"lastName,omitempty"`
	YourName  string `json:"yourName,omitempty"`
	// SummaryCPU keeps summaries off the graphics processor.
	SummaryCPU bool `json:"summaryCpu,omitempty"`
	// UIScale is the user's interface scale percentage (80, 100, 110, 125);
	// 0 defaults to 100%.
	UIScale int `json:"uiScale,omitempty"`
	// LightTheme switches the UI from dark mode (default) to light mode.
	LightTheme bool `json:"lightTheme,omitempty"`

	SetupComplete bool `json:"setupComplete,omitempty"`
}

// UIScaleFactor returns the configured UI zoom multiplier (default 1.0).
func (c Config) UIScaleFactor() float32 {
	if c.UIScale <= 0 {
		return 1
	}
	return float32(max(80, min(125, c.UIScale))) / 100
}

// Values of Config.TranscribeGPU.
const (
	GPUOff   = "off"
	GPUFinal = "final"
	GPUBoth  = "both"
)

// Default returns the settings of a new installation.
func Default() Config {
	return Config{Language: "de", KeepAudio: true, Speakers: true, SpeakerAutoTag: true, AutoRecord: true,
		LiveTranscribe: true, LiveLoad: "balanced", LimitFinal: true, FinalLoad: "balanced"}
}

// Dir is flit's data folder: FLIT_DATA_DIR, else %LOCALAPPDATA%\flit.
func Dir() string {
	if d := os.Getenv("FLIT_DATA_DIR"); d != "" {
		return d
	}
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		base, _ = os.UserConfigDir()
	}
	return filepath.Join(base, "flit")
}

// SecretsFile holds the encrypted sensitive subset of Config in dataDir.
const SecretsFile = "secrets.json"

// Secrets holds sensitive Config fields stored encrypted in secrets.json when
// a vault is active.
type Secrets struct {
	CalendarURL string   `json:"calendarUrl,omitempty"`
	FirstName   string   `json:"firstName,omitempty"`
	LastName    string   `json:"lastName,omitempty"`
	Vocabulary  []string `json:"vocabulary,omitempty"`
}

// Path is config.json in dir.
func Path(dir string) string { return filepath.Join(dir, "config.json") }

// SecretsPath is secrets.json in dir.
func SecretsPath(dir string) string { return filepath.Join(dir, SecretsFile) }

// Load reads dir's config.json (and secrets.json when a vault is active for dir).
// A missing file gives the defaults. A file that can't be parsed is kept as
// config.broken-<time>.json (so nothing is silently lost when the defaults are
// saved over it) and the defaults are returned with an error saying so.
func Load(dir string) (Config, error) {
	cfg := Default()
	b, err := os.ReadFile(Path(dir))
	if errors.Is(err, os.ErrNotExist) {
		if vault.ForPath(dir) != nil {
			if serr := LoadSecrets(dir, &cfg); serr != nil {
				return cfg, serr
			}
		}
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		backup := filepath.Join(dir, "config.broken-"+time.Now().Format("20060102-150405")+".json")
		_ = os.Rename(Path(dir), backup)
		return Default(), fmt.Errorf("config.json unreadable (%v), kept as %s", err, filepath.Base(backup))
	}
	if cfg.Language == "" {
		cfg.Language = Default().Language
	}
	if cfg.FirstName == "" && cfg.LastName == "" && cfg.YourName != "" {
		if parts := strings.Fields(cfg.YourName); len(parts) > 0 {
			cfg.FirstName = parts[0]
			cfg.LastName = strings.Join(parts[1:], " ")
		}
		cfg.YourName = ""
	}
	if vault.ForPath(dir) != nil {
		if serr := LoadSecrets(dir, &cfg); serr != nil {
			return cfg, serr
		}
	}
	return cfg, nil
}

// LoadSecrets reads secrets.json (via vault) and overlays sensitive fields onto
// cfg. Missing secrets.json returns nil so legacy plaintext fields in config.json
// are preserved until the next Save migrates them.
func LoadSecrets(dir string, cfg *Config) error {
	b, err := vault.ReadFile(SecretsPath(dir))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var s Secrets
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("%s: %w", SecretsFile, err)
	}
	cfg.CalendarURL = s.CalendarURL
	cfg.FirstName = s.FirstName
	cfg.LastName = s.LastName
	cfg.YourName = ""
	cfg.Vocabulary = s.Vocabulary
	return nil
}

// SaveSecrets encrypts and persists the sensitive fields of cfg to secrets.json.
func SaveSecrets(dir string, cfg Config) error {
	s := Secrets{
		CalendarURL: cfg.CalendarURL,
		FirstName:   cfg.First(),
		LastName:    cfg.Last(),
		Vocabulary:  cfg.Vocabulary,
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return vault.WriteFileAtomic(SecretsPath(dir), append(b, '\n'))
}

// Save writes cfg atomically (temporary file, then rename). When a vault is
// active for dir, sensitive fields are split into encrypted secrets.json and
// omitted from plaintext config.json.
func Save(dir string, cfg Config) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if vault.ForPath(dir) != nil {
		if err := SaveSecrets(dir, cfg); err != nil {
			return err
		}
		cfg.CalendarURL = ""
		cfg.FirstName = ""
		cfg.LastName = ""
		cfg.YourName = ""
		cfg.Vocabulary = nil
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	tmp := Path(dir) + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return vault.WriteAtomicRenameRetry(tmp, Path(dir))
}

// ProviderEnabled reports whether a meeting app triggers prompts.
func (c Config) ProviderEnabled(id string, def bool) bool {
	if v, ok := c.Providers[id]; ok {
		return v
	}
	return def
}

// First is the user's first name, falling back to the legacy YourName field.
func (c Config) First() string {
	if s := strings.Join(strings.Fields(c.FirstName), " "); s != "" {
		return s
	}
	if strings.TrimSpace(c.LastName) == "" {
		if p := strings.Fields(c.YourName); len(p) > 0 {
			return p[0]
		}
	}
	return ""
}

// Last is the user's last name, falling back to the legacy YourName field.
func (c Config) Last() string {
	if s := strings.Join(strings.Fields(c.LastName), " "); s != "" {
		return s
	}
	if strings.TrimSpace(c.FirstName) == "" {
		if p := strings.Fields(c.YourName); len(p) > 1 {
			return strings.Join(p[1:], " ")
		}
	}
	return ""
}

// NameParts returns the individual words of First and Last (deduplicated,
// preserving order), used for transcription vocabulary and summary cues.
func (c Config) NameParts() []string {
	var out []string
	for _, s := range []string{c.First(), c.Last()} {
		for _, w := range strings.Fields(s) {
			if !slices.Contains(out, w) {
				out = append(out, w)
			}
		}
	}
	return out
}

// MeName is the label used for the user's own turns in summaries: first name
// when set, otherwise last name.
func (c Config) MeName() string {
	if f := c.First(); f != "" {
		return f
	}
	return c.Last()
}

// GreetingName is the name shown in the Home welcome greeting: first name
// when set, otherwise last name.
func (c Config) GreetingName() string { return c.MeName() }
