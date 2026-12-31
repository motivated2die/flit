// Package summary writes meeting notes from a transcript and the user's own
// notes with a small local language model, when the user asks for them
// after a meeting. Everything around the model is code: the compact
// transcript, the language, the cues that tell the model where to look
// (the user's @flit questions, when each note line was typed, mentions of
// the user's name), sections, checks of what the model returns, and
// tidying its Markdown. Research and the approaches compared:
// docs/research/summary-pipeline.md.
package summary

import (
	"strings"
	"time"
	"unicode"

	"github.com/motivated2die/flit/internal/notes"
	"github.com/motivated2die/flit/internal/transcript"
)

// Input is what a summary is written from.
type Input struct {
	Title    string
	Segments []transcript.Segment // merged, in time order
	Names    transcript.Names     // the speakers' names the user gave
	Notes    notes.Doc            // the user's notes, with typing times
	// Me is how the user appears in the transcript and the summary (a
	// first name, say); "" reads "Me". MeNames are words that mention the
	// user when others say them (first and last name).
	Me      string
	MeNames []string
	// Instruction is the user's own addition to the prompt for this
	// summary ("shorter", "focus on the budget"); "" for none.
	Instruction string
	// Language is the fallback when the transcript's own words don't tell
	// ("" for English).
	Language string
}

// Turn is one speaker's consecutive speech, as the model reads it.
type Turn struct {
	Who        string
	Me         bool
	Start, End time.Duration
	Text       string
	Marks      []string // cues: "Q1", "N3", "@you"
}

// turnGap joins one speaker's segments into a turn when they are less
// than this apart: the model needs no line per breath.
const turnGap = 8 * time.Second

func (in Input) me() string {
	if s := strings.TrimSpace(in.Me); s != "" {
		return s
	}
	return "Me"
}

// Turns is the compact transcript: one line per turn, the user's speech
// under their name.
func (in Input) Turns() []Turn {
	names := in.Names
	names.Me = in.me()
	var out []Turn
	for _, p := range transcript.Paragraphs(in.Segments, names, turnGap) {
		out = append(out, Turn{Who: p.Speaker, Me: p.Track == transcript.Me, Start: p.Start, End: p.End, Text: p.Text})
	}
	return out
}

// EstimateTokens is about how many tokens the compact transcript is, before
// a tokenizer is at hand: a character count at the rate measured with the
// candidate models.
func EstimateTokens(in Input) int { return estimate(in.Turns()) }

// speakers lists the turns' speakers in order of first appearance.
func speakers(ts []Turn) []string {
	var out []string
	seen := map[string]bool{}
	for _, t := range ts {
		if !seen[t.Who] {
			seen[t.Who] = true
			out = append(out, t.Who)
		}
	}
	return out
}

// Language is the language most of the transcript is in, as an ISO code
// (one of languages): by its script, or for Latin letters by counting common
// short words; the fallback, or else English, when neither shows.
func Language(ts []Turn, fallback string) string {
	scripts, counts := map[string]int{}, map[string]int{}
	for _, t := range ts {
		for _, r := range t.Text {
			switch {
			case r < 0x250:
				if unicode.IsLetter(r) {
					scripts["latin"]++
				}
			case unicode.In(r, unicode.Hiragana, unicode.Katakana):
				scripts["kana"]++
			case unicode.Is(unicode.Han, r):
				scripts["han"]++
			case unicode.Is(unicode.Hangul, r):
				scripts["ko"]++
			case unicode.Is(unicode.Arabic, r):
				scripts["ar"]++
			case unicode.Is(unicode.Greek, r):
				scripts["el"]++
			}
		}
		for _, w := range strings.FieldsFunc(strings.ToLower(t.Text), notLetter) {
			for _, l := range commonWords[w] {
				counts[l]++
			}
		}
	}
	// A letter of these scripts says more than a Latin one: a syllable or
	// a word, and English terms are common in any language's meetings.
	cj := scripts["kana"] + scripts["han"]
	for l, n := range map[string]int{"ko": scripts["ko"], "ar": scripts["ar"], "el": scripts["el"], "zh": cj} {
		if n < 5 || 2*n < scripts["latin"] || n < max(scripts["ko"], scripts["ar"], scripts["el"], cj) {
			continue
		}
		if l == "zh" && 10*scripts["kana"] >= cj {
			return "ja" // Japanese always has some kana
		}
		return l
	}
	best, n := "", 0
	for l, c := range counts {
		if c > n || c == n && (l == fallback || best != fallback && l < best) {
			best, n = l, c
		}
	}
	if n < 5 {
		if _, ok := languages[fallback]; ok {
			return fallback
		}
		return "en"
	}
	return best
}

func notLetter(r rune) bool { return !unicode.IsLetter(r) && r != '\'' }

// commonWords are frequent short words of the languages in Latin letters
// (Yogurt's guessLanguage does the same for two), each with the languages it
// is common in.
var commonWords = func() map[string][]string {
	m := map[string][]string{}
	for l, ws := range map[string]string{
		"de": "der die das und ist nicht ich du wir sie es ein eine einen zu mit auf für den dem von sich auch noch nur aber wie was wenn dass oder hat habe haben bin sind war mal schon jetzt ja nein ganz gut",
		"en": "the and is are not you we it a to of in for on with that this have has be was were they there what if or but so just yes no well can will would",
		"fr": "le la les des et est pas je tu nous vous il elle un une de du que qui dans pour sur avec ce cette ça mais ou où oui non on sont être avoir fait très bien plus aussi donc",
		"es": "el la los las y es no yo tú nosotros un una de del que en para por con se lo pero como más muy sí esto esta este está son hay fue ser porque también cuando bien entonces",
		"it": "il lo la gli le e è non io noi voi un una di del della che per con si ma come più molto sì questo questa sono c'è anche perché quando bene allora quindi abbiamo nel alla",
		"pt": "o a os as e é não eu nós você um uma de do da dos que em para por com se mas como mais muito sim isso esta este está são foi ser porque também quando bem então no na",
		"nl": "de het een en is niet ik jij je we wij ze van te dat die in op voor met zijn maar ook nog wel als er om naar bij wat heeft hebben ja nee dus goed gaan kan",
		"pl": "i w na nie to jest się że z do jak ale co tak o po za od czy dla są był było tego już tylko może my ja jego więc bardzo dobrze tym przez",
		"vi": "là và của có không được cho với một các những này đó thì mà ở để người tôi chúng ta anh em rất cũng đã sẽ đang như khi nào vậy",
	} {
		for _, w := range strings.Fields(ws) {
			m[w] = append(m[w], l)
		}
	}
	return m
}()

// words are the fixed words of a summary in one language.
type words struct {
	Name         string // the language, in English (for the prompt)
	Summary      string
	Questions    string
	Decisions    string
	Tasks        string
	Open         string
	NotDiscussed string
}

// languages are those the speech model writes (internal/models).
var languages = map[string]words{
	"ar": {"Arabic", "الملخص", "أسئلتك", "القرارات", "المهام", "أسئلة مفتوحة", "لم تتم الإجابة عنه في الاجتماع."},
	"de": {"German", "Zusammenfassung", "Deine Fragen", "Entscheidungen", "Aufgaben", "Offene Fragen", "Im Gespräch nicht beantwortet."},
	"el": {"Greek", "Περίληψη", "Οι ερωτήσεις σου", "Αποφάσεις", "Εργασίες", "Ανοιχτά ερωτήματα", "Δεν απαντήθηκε στη συνάντηση."},
	"en": {"English", "Summary", "Your questions", "Decisions", "Tasks", "Open questions", "Not answered in the meeting."},
	"es": {"Spanish", "Resumen", "Tus preguntas", "Decisiones", "Tareas", "Preguntas abiertas", "No se respondió en la reunión."},
	"fr": {"French", "Résumé", "Tes questions", "Décisions", "Tâches", "Questions ouvertes", "Sans réponse pendant la réunion."},
	"it": {"Italian", "Riepilogo", "Le tue domande", "Decisioni", "Attività", "Domande aperte", "Nessuna risposta durante la riunione."},
	"ja": {"Japanese", "要約", "あなたの質問", "決定事項", "タスク", "未解決の質問", "会議では回答がありませんでした。"},
	"ko": {"Korean", "요약", "내 질문", "결정 사항", "할 일", "미해결 질문", "회의에서 답변되지 않았습니다."},
	"nl": {"Dutch", "Samenvatting", "Je vragen", "Beslissingen", "Taken", "Open vragen", "Niet beantwoord in de vergadering."},
	"pl": {"Polish", "Podsumowanie", "Twoje pytania", "Decyzje", "Zadania", "Otwarte pytania", "Bez odpowiedzi na spotkaniu."},
	"pt": {"Portuguese", "Resumo", "Suas perguntas", "Decisões", "Tarefas", "Perguntas em aberto", "Não respondido na reunião."},
	"vi": {"Vietnamese", "Tóm tắt", "Câu hỏi của bạn", "Quyết định", "Nhiệm vụ", "Câu hỏi còn mở", "Chưa được trả lời trong cuộc họp."},
	"zh": {"Chinese", "总结", "你的问题", "决定", "任务", "待解决的问题", "会议中未回答。"},
}

func wordsFor(lang string) words {
	if w, ok := languages[lang]; ok {
		return w
	}
	return languages["en"]
}
