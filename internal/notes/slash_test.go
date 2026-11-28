package notes

import "testing"

func TestSlashQueryMatchesAndClose(t *testing.T) {
	ed := NewEditor(Doc{})
	ed.Type("/")
	matches := ed.SlashMatches()
	if len(matches) != len(SlashCommands) {
		t.Fatalf("empty query gave %d matches, want %d", len(matches), len(SlashCommands))
	}

	// Alias lookup ("todo" -> task, "ul" -> bullet, "ask" -> flit).
	ed.Type("to")
	matches = ed.SlashMatches()
	if len(matches) == 0 || matches[0].ID != "task" {
		t.Fatalf("'/to' top match = %+v, want task", matches)
	}

	// Typing past any available command automatically closes the popover.
	ed.Type("zzzzz")
	if got := ed.SlashMatches(); len(got) != 0 {
		t.Fatalf("unmatched query should close menu, got %+v", got)
	}

	// Backspacing back into a valid prefix reopens it.
	for range 5 {
		ed.Backspace(false)
	}
	matches = ed.SlashMatches()
	if len(matches) == 0 || matches[0].ID != "task" {
		t.Fatalf("after backspace '/to' = %+v, want task", matches)
	}

	// Typing space closes the slash query cleanly.
	ed.Type(" ")
	if _, _, ok := ed.SlashQuery(); ok {
		t.Fatal("space should close slash query")
	}

	// URLs / paths mid-word must not trigger slash commands.
	ed2 := NewEditor(Parse("https://example.com"))
	if _, _, ok := ed2.SlashQuery(); ok {
		t.Fatal("URL should not trigger slash query")
	}

	// Escape dismissal stays closed until '/' is deleted and retyped.
	ed3 := NewEditor(Parse("notes /bu"))
	ed3.DismissSlash()
	if len(ed3.SlashMatches()) != 0 {
		t.Fatal("dismissed slash should stay closed")
	}
	ed3.Backspace(false)
	ed3.Backspace(false)
	ed3.Backspace(false) // delete '/'
	ed3.Type("/")
	if len(ed3.SlashMatches()) == 0 {
		t.Fatal("retyping '/' should reopen slash menu")
	}
}

func TestSlashApplyAndUndo(t *testing.T) {
	ed := NewEditor(Parse("Meet Alice /h2"))
	if !ed.ApplySlash("h2") {
		t.Fatal("ApplySlash(h2) returned false")
	}
	if ed.Doc.Blocks[0].Kind != H2 || ed.Doc.Blocks[0].Text != "Meet Alice " {
		t.Fatalf("after /h2: kind=%v text=%q", ed.Doc.Blocks[0].Kind, ed.Doc.Blocks[0].Text)
	}
	ed.Undo()
	if ed.Doc.Blocks[0].Kind != Para || ed.Doc.Blocks[0].Text != "Meet Alice /h2" {
		t.Fatalf("after undo: kind=%v text=%q", ed.Doc.Blocks[0].Kind, ed.Doc.Blocks[0].Text)
	}

	// /bold places caret between **|** after removing /bold.
	ed2 := NewEditor(Doc{})
	ed2.Type("/bo")
	if !ed2.ApplySlash("bold") {
		t.Fatal("ApplySlash(bold) returned false")
	}
	if ed2.Doc.Blocks[0].Text != "****" || ed2.Caret.O != 2 {
		t.Fatalf("after /bold: text=%q caret=%d", ed2.Doc.Blocks[0].Text, ed2.Caret.O)
	}

	// /italic places caret between *|* after removing /it.
	ed3 := NewEditor(Doc{})
	ed3.Type("/it")
	if !ed3.ApplySlash("italic") {
		t.Fatal("ApplySlash(italic) returned false")
	}
	if ed3.Doc.Blocks[0].Text != "**" || ed3.Caret.O != 1 {
		t.Fatalf("after /italic: text=%q caret=%d", ed3.Doc.Blocks[0].Text, ed3.Caret.O)
	}

	// /ask opens @flit mention.
	ed4 := NewEditor(Doc{})
	ed4.Type("/ask")
	if !ed4.ApplySlash("flit") {
		t.Fatal("ApplySlash(flit) returned false")
	}
	if !ed4.InMention() {
		t.Fatalf("after /ask expected active mention, got %q", ed4.Doc.Blocks[0].Text)
	}
}
