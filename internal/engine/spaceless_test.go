package engine

import (
	"slices"
	"testing"

	"github.com/motivated2die/flit/internal/engine/tcpp"
)

func TestSpacelessLanguage(t *testing.T) {
	for text, want := range map[string]string{
		"技術の発展自体が文化的な影響を超えた": "ja", "这并不是告别，这是一个篇章的结束": "zh",
		"다리 및 수직 간격은": "", "Guten Tag": "", "We met 田中 in Tokyo": "", "": "", "PPTを使います、はい": "ja",
	} {
		if got := spacelessLanguage(text); got != want {
			t.Errorf("%q: %q", text, got)
		}
	}
}

func TestCompleteWords(t *testing.T) {
	for _, c := range []struct {
		text        string
		words, want []string
	}{
		{"新しいPowerPointをMicrosoft Officeで。", []string{"新", "しい", "Power", "Point", "を", "Micro", "soft", "Office", "で"},
			[]string{"新", "しい", "PowerPoint", "を", "Microsoft", "Office", "で。"}},
		{"「敵対的、環境」", []string{"対", "的", "環境"}, []string{"「敵対", "的、", "環境」"}},
		{"敵対的", []string{"\xe6\x95", "\xb5", "対", "的"}, []string{"敵対", "的"}},
		{" So, that is it.", []string{"So,", "is", "it."}, []string{"So, that", "is", "it."}},
		{"Hello there", []string{"Hello", "there"}, []string{"Hello", "there"}},
		{"nothing timed", nil, nil},
	} {
		var in []tcpp.Word
		for i, w := range c.words {
			in = append(in, tcpp.Word{T0: int64(i * 10), T1: int64(i*10 + 9), Text: w})
		}
		var got []string
		out := completeWords(c.text, in)
		for _, w := range out {
			got = append(got, w.Text)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%q: %q", c.text, got)
		}
		if len(out) > 3 && c.words[0] == "新" && (out[2].T0 != 20 || out[2].T1 != 39) {
			t.Errorf("times %+v", out)
		}
	}
}
