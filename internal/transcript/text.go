package transcript

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Spaceless reports whether r belongs to a script written without spaces
// between words (Chinese, Japanese), punctuation included. Korean has
// spaces.
func Spaceless(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana) || r == 'ー' ||
		(r >= 0x3000 && r <= 0x303F) || (r >= 0xFF00 && r <= 0xFF65)
}

// Join appends words to text, with a space between them unless either side
// is written without.
func Join(text, more string) string {
	if text == "" || more == "" {
		return text + more
	}
	a, _ := utf8.DecodeLastRuneInString(text)
	b, _ := utf8.DecodeRuneInString(more)
	if Spaceless(a) || Spaceless(b) {
		return text + more
	}
	return text + " " + more
}

// Words are a text's words for counting and matching: what spaces separate,
// and for Chinese and Japanese every character, punctuation left out.
func Words(text string) []string {
	var out []string
	for _, f := range strings.Fields(text) {
		start := 0
		for i, r := range f {
			if !Spaceless(r) {
				continue
			}
			if i > start {
				out = append(out, f[start:i])
			}
			start = i + utf8.RuneLen(r)
			if unicode.IsLetter(r) {
				out = append(out, f[i:start])
			}
		}
		if start < len(f) {
			out = append(out, f[start:])
		}
	}
	return out
}
