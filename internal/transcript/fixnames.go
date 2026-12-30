package transcript

import (
	"regexp"
	"strings"
	"unicode"
)

// Speech models spell a name as it sounds ("Hoffman", "Stephan"). FixNames
// respells it when a word sounds exactly like a name the user gave flit.
// It is careful, since a wrong change is worse than a wrong spelling: only
// capitalised words of four letters or more, only the same sound by the
// few rules in soundKey, never when two names sound alike, and never a word
// that is itself one of the names.

var letterRuns = regexp.MustCompile(`\p{L}+`)

const minNameLetters = 4

// FixNames returns segs with misspelt names corrected, in the text and in
// the words. segs itself is not changed.
func FixNames(segs []Segment, names []string) []Segment {
	fix := nameFixer(names)
	if fix == nil {
		return segs
	}
	out := make([]Segment, len(segs))
	for i, s := range segs {
		s.Text = fix(s.Text)
		words := make([]Word, len(s.Words))
		for j, w := range s.Words {
			w.Text = fix(w.Text)
			words[j] = w
		}
		if s.Words != nil {
			s.Words = words
		}
		out[i] = s
	}
	return out
}

// nameFixer returns the function that respells the names in a text; nil
// when there is nothing to look for.
func nameFixer(names []string) func(string) string {
	known := map[string]bool{}
	bySound := map[string]string{} // "" when two names sound alike
	for _, n := range names {
		for _, w := range letterRuns.FindAllString(n, -1) {
			if known[w] {
				continue
			}
			known[w] = true
			k := soundKey(w)
			if k == "" {
				continue
			}
			if _, taken := bySound[k]; taken {
				w = ""
			}
			bySound[k] = w
		}
	}
	if len(bySound) == 0 {
		return nil
	}
	return func(text string) string {
		return letterRuns.ReplaceAllStringFunc(text, func(w string) string {
			if known[w] {
				return w
			}
			if n := bySound[soundKey(w)]; n != "" {
				return n
			}
			// "Hoffmans Vorschlag": the genitive of a name.
			if base, ok := strings.CutSuffix(w, "s"); ok && !known[base] {
				if n := bySound[soundKey(base)]; n != "" {
					return n + "s"
				}
			}
			return w
		})
	}
}

// sameSound are spellings that sound the same in names, longest first.
var sameSound = strings.NewReplacer("ae", "ä", "oe", "ö", "ue", "ü",
	"ph", "f", "th", "t", "ck", "k", "dt", "t", "tz", "z",
	"ai", "ei", "ay", "ei", "ey", "ei", "y", "i", "ie", "i",
	"ce", "se", "ci", "si", "c", "k")

// soundKey is how a capitalised Latin word sounds, roughly; "" for others
// and short ones.
func soundKey(w string) string {
	rs := []rune(w)
	if len(rs) < minNameLetters || !unicode.IsUpper(rs[0]) {
		return ""
	}
	for _, r := range rs {
		if r > 0x24F { // Latin letters only
			return ""
		}
	}
	var b strings.Builder
	var last rune
	for _, r := range sameSound.Replace(strings.ToLower(w)) {
		if r != last {
			b.WriteRune(r)
		}
		last = r
	}
	return b.String()
}
