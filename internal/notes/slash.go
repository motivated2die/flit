package notes

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// SlashCommand describes one formatting or action entry triggered by `/`
// inside the Markdown notes editor.
type SlashCommand struct {
	ID      string
	Name    string
	Hint    string
	Glyph   string
	Aliases []string
}

// SlashCommands lists the formatting options offered by the `/` menu.
var SlashCommands = []SlashCommand{
	{ID: "h2", Name: "Heading 2", Hint: "##", Glyph: "h-2", Aliases: []string{"h2", "heading", "heading2", "title", "##"}},
	{ID: "h3", Name: "Heading 3", Hint: "###", Glyph: "h-3", Aliases: []string{"h3", "heading3", "subheading", "###"}},
	{ID: "bullet", Name: "Bullet list", Hint: "-", Glyph: "list", Aliases: []string{"bullet", "list", "ul", "unordered", "-"}},
	{ID: "numbered", Name: "Numbered list", Hint: "1.", Glyph: "list-numbers", Aliases: []string{"numbered", "number", "ol", "ordered", "1."}},
	{ID: "task", Name: "Task", Hint: "[]", Glyph: "square", Aliases: []string{"task", "todo", "checkbox", "check", "[]"}},
	{ID: "para", Name: "Paragraph", Hint: "Text", Glyph: "notes", Aliases: []string{"text", "paragraph", "p", "normal", "plain"}},
	{ID: "bold", Name: "Bold", Hint: "**", Glyph: "bold", Aliases: []string{"bold", "strong", "b", "**"}},
	{ID: "italic", Name: "Italic", Hint: "*", Glyph: "italic", Aliases: []string{"italic", "em", "emphasis", "i", "*"}},
	{ID: "flit", Name: "Ask flit", Hint: "@flit", Glyph: "at", Aliases: []string{"flit", "ask", "ai", "mention", "@flit"}},
}

// SlashQuery detects an active `/query` token directly before the caret.
// It ignores `/` mid-word (such as URLs or dates) and previously dismissed slashes.
func (e *Editor) SlashQuery() (from int, query string, ok bool) {
	if e.HasSel() || e.InMention() || e.Caret.B < 0 || e.Caret.B >= len(e.Doc.Blocks) {
		return 0, "", false
	}
	b := e.Doc.Blocks[e.Caret.B]
	head := b.Text[:e.Caret.O]
	tail := b.Text[e.Caret.O:]
	if tail != "" {
		if r, _ := utf8.DecodeRuneInString(tail); !unicode.IsSpace(r) {
			return 0, "", false
		}
	}
	at := -1
	for i := len(head); i > 0; {
		r, n := utf8.DecodeLastRuneInString(head[:i])
		if unicode.IsSpace(r) {
			break
		}
		if r == '/' {
			at = i - n
			break
		}
		i -= n
	}
	if at < 0 {
		return 0, "", false
	}
	if at > 0 {
		if r, _ := utf8.DecodeLastRuneInString(head[:at]); !unicode.IsSpace(r) {
			return 0, "", false
		}
	}
	if e.slashHasDismiss {
		if e.slashDismissed == (Pos{B: e.Caret.B, O: at}) {
			return 0, "", false
		}
		e.slashHasDismiss = false
	}
	return at, head[at+1:], true
}

// SlashMatches returns matching formatting commands sorted by relevance
// (prefix matches on Name or Aliases first, then substring matches). When no
// command matches the typed query, nil is returned so the menu closes.
func (e *Editor) SlashMatches() []SlashCommand {
	_, query, ok := e.SlashQuery()
	if !ok {
		return nil
	}
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		out := append([]SlashCommand(nil), SlashCommands...)
		e.SlashSel = max(0, min(len(out)-1, e.SlashSel))
		return out
	}
	var prefix, sub []SlashCommand
	for _, cmd := range SlashCommands {
		switch slashRank(cmd, q) {
		case 1:
			prefix = append(prefix, cmd)
		case 2:
			sub = append(sub, cmd)
		}
	}
	out := append(prefix, sub...)
	if len(out) == 0 {
		e.SlashSel = 0
		return nil
	}
	e.SlashSel = max(0, min(len(out)-1, e.SlashSel))
	return out
}

func slashRank(cmd SlashCommand, q string) int {
	if strings.HasPrefix(strings.ToLower(cmd.Name), q) {
		return 1
	}
	for _, a := range cmd.Aliases {
		if strings.HasPrefix(strings.ToLower(a), q) {
			return 1
		}
	}
	if strings.Contains(strings.ToLower(cmd.Name), q) {
		return 2
	}
	for _, a := range cmd.Aliases {
		if strings.Contains(strings.ToLower(a), q) {
			return 2
		}
	}
	return 0
}

// MoveSlash moves the active slash-menu selection up or down, wrapping around.
func (e *Editor) MoveSlash(delta int) {
	matches := e.SlashMatches()
	if len(matches) == 0 {
		return
	}
	n := len(matches)
	e.SlashSel = ((e.SlashSel+delta)%n + n) % n
	e.SlashReveal = true
}

// DismissSlash hides the active slash popover without erasing the typed text.
func (e *Editor) DismissSlash() {
	at, _, ok := e.SlashQuery()
	if !ok {
		return
	}
	e.slashDismissed = Pos{B: e.Caret.B, O: at}
	e.slashHasDismiss = true
}

// ApplySlash replaces the active `/query` token with the formatting or action
// named by id in a single undoable step.
func (e *Editor) ApplySlash(id string) bool {
	at, _, ok := e.SlashQuery()
	if !ok {
		return false
	}
	var target *SlashCommand
	for i := range SlashCommands {
		if SlashCommands[i].ID == id {
			target = &SlashCommands[i]
			break
		}
	}
	if target == nil {
		return false
	}
	return e.edit("slash", func() bool {
		b := e.block(e.Caret.B)
		b.Text = b.Text[:at] + b.Text[e.Caret.O:]
		e.Caret.O = at
		e.Anchor = e.Caret
		e.SlashSel = 0
		e.slashHasDismiss = false

		switch target.ID {
		case "h2":
			e.setBlockKind(b, e.Caret.B, H2)
		case "h3":
			e.setBlockKind(b, e.Caret.B, H3)
		case "bullet":
			e.setBlockKind(b, e.Caret.B, Bullet)
		case "numbered":
			e.setBlockKind(b, e.Caret.B, Numbered)
		case "task":
			e.setBlockKind(b, e.Caret.B, Task)
		case "para":
			e.setBlockKind(b, e.Caret.B, Para)
		case "bold":
			b.Text = b.Text[:at] + "**" + "**" + b.Text[at:]
			e.Caret.O = at + 2
			e.Anchor = e.Caret
		case "italic":
			b.Text = b.Text[:at] + "**" + b.Text[at:]
			e.Caret.O = at + 1
			e.Anchor = e.Caret
		case "flit":
			open := "[@flit: "
			if t := e.clock(); t != Unknown {
				open = "[@flit " + Clock(t) + ": "
			}
			b.Text = b.Text[:at] + open + "]" + b.Text[at:]
			e.Caret.O = at + len(open)
			e.Anchor = e.Caret
		default:
			return false
		}
		if b.Typed == Unknown {
			b.Typed = e.clock()
		}
		return true
	})
}

func (e *Editor) setBlockKind(b *Block, idx int, k Kind) {
	if b.Kind.List() && k.List() {
		// keeps existing indent
	} else if k.List() {
		b.Indent = e.indentAfter(idx)
	} else {
		b.Indent = 0
	}
	if k != Task {
		b.Done = false
	}
	b.Kind = k
}
