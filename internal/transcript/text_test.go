package transcript

import (
	"slices"
	"testing"
)

func TestJoinAndWords(t *testing.T) {
	for _, c := range []struct{ a, b, want string }{
		{"Guten", "Tag", "Guten Tag"}, {"", "Tag", "Tag"}, {"技術", "決定", "技術決定"},
		{"は70", "本", "は70本"}, {"です。", "また", "です。また"}, {"다리", "및", "다리 및"}, {"مرحبا", "بك", "مرحبا بك"},
	} {
		if got := Join(c.a, c.b); got != c.want {
			t.Errorf("Join(%q, %q) = %q", c.a, c.b, got)
		}
	}
	if got := Words("Hallo, zusammen!"); !slices.Equal(got, []string{"Hallo,", "zusammen!"}) {
		t.Errorf("%q", got)
	}
	if got := Words("新しいPowerPoint、70本。"); !slices.Equal(got, []string{"新", "し", "い", "PowerPoint", "70", "本"}) {
		t.Errorf("%q", got)
	}
}

func TestFixNames(t *testing.T) {
	names := []string{"Stefan Hoffmann", "Francina", "Tim", "Becker", "Maier"}
	for in, want := range map[string]string{
		"Danke, Stephan.":          "Danke, Stefan.",
		"Herr Hofman-Schulz kommt": "Herr Hoffmann-Schulz kommt",
		"Hofmanns Vorschlag":       "Hoffmanns Vorschlag",
		"Stephan's idea":           "Stefan's idea",
		"Meyer und Becker":         "Maier und Becker",
		"Der Bäcker backt":         "Der Bäcker backt", // another word
		"stephan":                  "stephan",          // not written as a name
		"Timm":                     "Timm",             // too short to be sure
		"Stefanie und Franz":       "Stefanie und Franz",
		"Francena, 田中さん and Φραντσίνα": "Francena, 田中さん and Φραντσίνα",
	} {
		got := FixNames([]Segment{{Text: in, Words: []Word{{Text: in}}}}, names)
		if got[0].Text != want || got[0].Words[0].Text != want {
			t.Errorf("%q: %q, words %q", in, got[0].Text, got[0].Words[0].Text)
		}
	}
	// Two people whose names sound alike: neither is preferred.
	in := []Segment{{Text: "Stefan, Stephan und Stephann"}}
	if got := FixNames(in, []string{"Stefan", "Stephan"}); got[0].Text != in[0].Text {
		t.Errorf("%q", got[0].Text)
	}
	if in[0].Text != "Stefan, Stephan und Stephann" {
		t.Error("changed its input")
	}
}
