package engine

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/motivated2die/flit/internal/engine/tcpp"
	"github.com/motivated2die/flit/internal/transcript"
)

// spacelessLanguage is "ja" or "zh" for a text mostly in that language, else
// "". Without a language hint the model gives such text word times only per
// stretch between spaces (whole sentences), too coarse to tell speakers and
// pauses apart; told the language, it times every token.
func spacelessLanguage(text string) string {
	letters, han, kana := 0, 0, 0
	for _, r := range text {
		switch {
		case unicode.In(r, unicode.Hiragana, unicode.Katakana):
			kana++
		case unicode.Is(unicode.Han, r):
			han++
		}
		if unicode.IsLetter(r) {
			letters++
		}
	}
	switch {
	case 2*(han+kana) <= letters:
		return ""
	case 10*kana >= han+kana: // Japanese always has some
		return "ja"
	}
	return "zh"
}

// maxGap is the most text (bytes) looked over for a word's place; one
// further off is taken for a mismatch.
const maxGap = 60

// completeWords makes a segment's words cover its whole text. The engine
// leaves out what it couldn't time (punctuation and rare characters in
// Chinese and Japanese), and flit's transcript is built from the words, so
// it would be lost: it joins the word before. Tokens of one word ("Power",
// "Point") are put together as the text has them.
func completeWords(text string, words []tcpp.Word) []tcpp.Word {
	var out []tcpp.Word
	rest, lead := text, ""
	for _, w := range words {
		w.Text = strings.TrimSpace(w.Text)
		i := strings.Index(rest, w.Text)
		if w.Text == "" || !utf8.ValidString(w.Text) || i < 0 || i > maxGap {
			continue // its text, if any, is picked up as a gap
		}
		gap := rest[:i]
		rest = rest[i+len(w.Text):]
		n := len(out)
		if n == 0 {
			lead = strings.TrimSpace(gap)
			out = append(out, w)
			continue
		}
		out[n-1].Text += strings.TrimRightFunc(gap, unicode.IsSpace)
		a, _ := utf8.DecodeLastRuneInString(out[n-1].Text)
		b, _ := utf8.DecodeRuneInString(w.Text)
		if spaced := strings.TrimRightFunc(gap, unicode.IsSpace) != gap; !spaced && !transcript.Spaceless(a) && !transcript.Spaceless(b) {
			out[n-1].Text += w.Text
			out[n-1].T1 = w.T1
			continue
		}
		out = append(out, w)
	}
	if len(out) == 0 {
		return nil
	}
	out[0].Text = transcript.Join(lead, out[0].Text)
	out[len(out)-1].Text += strings.TrimRightFunc(rest, unicode.IsSpace)
	return out
}
