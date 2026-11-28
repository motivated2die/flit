package ui

import (
	"testing"
	"time"
)

func TestEditing(t *testing.T) {
	e := &Editing{Text: []rune("Speaker 2"), Caret: 9, All: true, Max: 12}
	e.Insert("Anna") // replaces the selection
	if string(e.Text) != "Anna" || e.Caret != 4 {
		t.Fatalf("%q %d", string(e.Text), e.Caret)
	}
	e.Move(0)
	e.Insert("Dr.\n")
	if string(e.Text) != "Dr. Anna" || e.Caret != 4 {
		t.Fatalf("%q %d", string(e.Text), e.Caret)
	}
	e.Move(99)
	e.Insert(" Müller-Lüdenscheidt") // cut at Max
	if string(e.Text) != "Dr. Anna Mül" {
		t.Fatalf("max: %q", string(e.Text))
	}
	e.Backspace()
	e.Move(0)
	e.Delete()
	if string(e.Text) != "r. Anna Mü" || e.Caret != 0 {
		t.Fatalf("%q %d", string(e.Text), e.Caret)
	}
	e.All = true
	e.Delete()
	if len(e.Text) != 0 {
		t.Fatal("selection not deleted")
	}
}

func TestTextFieldRender(t *testing.T) {
	m, err := D2DMetrics()
	if err != nil {
		t.Skip(err)
	}
	var started string
	var committed string
	field := TextField{ID: "name", Value: "Speaker 1", W: 200, OnCommit: func(s string) { committed = s }}
	c := NewCtx(1, m, time.Now(), "", "", nil)
	c.StartEdit = func(id, value string, _ int) { started = id + "=" + value }
	field.Layout(c, 0, 0, 400)
	hit, ok := c.HitAt(50, 10)
	if !ok || hit.ID != "name" {
		t.Fatal("field not clickable")
	}
	hit.OnClick()
	if started != "name=Speaker 1" {
		t.Fatalf("started %q", started)
	}
	if commit := c.committer("name"); commit == nil {
		t.Fatal("no committer")
	} else {
		commit("Anna")
	}
	if committed != "Anna" {
		t.Fatal("commit")
	}
	// Editing: drawn with a caret and asks for repaints.
	c = NewCtx(1, m, time.Now(), "", "", nil)
	c.Edit = &Editing{ID: "name", Text: []rune("An"), Caret: 2, Since: c.Now}
	field.Layout(c, 0, 0, 400)
	if !c.Animating {
		t.Fatal("caret doesn't blink")
	}
}

func TestTextFieldSuggestionsOverlayAndClick(t *testing.T) {
	m, err := D2DMetrics()
	if err != nil {
		t.Skip(err)
	}
	var committed string
	var cleared bool
	var selected bool

	c := NewCtx(1, m, time.Now(), "", "", nil)
	c.Edit = &Editing{
		ID:    "spk:1",
		Text:  []rune("al"),
		Caret: 2,
		Sel:   -1,
	}
	c.StartEdit = func(string, string, int) {}
	c.ClearEdit = func() { cleared = true }

	Root(c, TextField{
		ID:       "spk:1",
		W:        200,
		OnCommit: func(s string) { committed = s },
		Suggestions: func(q string) []Suggestion {
			return []Suggestion{
				{Label: "Alice", Detail: "88% match", OnSelect: func() { selected = true }},
				{Label: "Albert", Detail: "known"},
			}
		},
	}, 400, 300)

	hit, ok := c.HitByID("spk:1:sug:0")
	if !ok || hit.OnClick == nil {
		t.Fatalf("expected suggestion hit spk:1:sug:0, got ok=%v", ok)
	}
	hit.OnClick()
	if !cleared || !selected {
		t.Fatalf("expected ClearEdit and OnSelect to run (cleared=%v selected=%v)", cleared, selected)
	}

	hit2, ok2 := c.HitByID("spk:1:sug:1")
	if !ok2 || hit2.OnClick == nil {
		t.Fatalf("expected suggestion hit spk:1:sug:1, got ok=%v", ok2)
	}
	hit2.OnClick()
	if committed != "Albert" {
		t.Fatalf("committed = %q, want %q", committed, "Albert")
	}
}

func TestEditingWordOps(t *testing.T) {
	e := &Editing{Text: []rune("Anna Marie-Smith   "), Caret: 19}
	e.BackspaceWord()
	if got := string(e.Text); got != "Anna Marie-" || e.Caret != 11 {
		t.Fatalf("after BackspaceWord 1: %q caret=%d", got, e.Caret)
	}
	e.MoveWordLeft()
	if e.Caret != 10 {
		t.Fatalf("MoveWordLeft hyphen caret=%d, want 10", e.Caret)
	}
	e.BackspaceWord()
	if got := string(e.Text); got != "Anna -" || e.Caret != 5 {
		t.Fatalf("after BackspaceWord 2: %q caret=%d", got, e.Caret)
	}

	e2 := &Editing{Text: []rune("Hello   world!"), Caret: 0}
	e2.DeleteWord()
	if got := string(e2.Text); got != "world!" || e2.Caret != 0 {
		t.Fatalf("after DeleteWord 1: %q caret=%d", got, e2.Caret)
	}
	e2.MoveWordRight()
	if e2.Caret != 5 {
		t.Fatalf("MoveWordRight caret=%d, want 5", e2.Caret)
	}
	e2.DeleteWord()
	if got := string(e2.Text); got != "world" || e2.Caret != 5 {
		t.Fatalf("after DeleteWord 2: %q caret=%d", got, e2.Caret)
	}

	e3 := &Editing{Text: []rune("SelectAll"), Caret: 9, All: true}
	e3.DeleteWord()
	if len(e3.Text) != 0 || e3.Caret != 0 || e3.All {
		t.Fatalf("DeleteWord with All: %q caret=%d all=%v", string(e3.Text), e3.Caret, e3.All)
	}
}

func TestTextFieldInlineSuggestAcceptEditAndHeading(t *testing.T) {
	m, err := D2DMetrics()
	if err != nil {
		t.Skip(err)
	}
	var accepted bool
	var edited string

	c := NewCtx(1, m, time.Now(), "", "", nil)
	c.StartEdit = func(id, value string, _ int) { edited = id + "=" + value }
	Root(c, TextField{
		ID:                  "spk:1",
		InlineSuggest:       "Alice",
		InlineSuggestDetail: "76%",
		ShowEditIcon:        true,
		OnAccept:            func() { accepted = true },
		W:                   220,
	}, 400, 200)

	accHit, ok := c.HitByID("spk:1:accept")
	if !ok || accHit.OnClick == nil {
		t.Fatal("missing inline accept hit")
	}
	if accHit.R.W() != accHit.R.H() {
		t.Fatalf("accept button should be square: w=%.1f h=%.1f", accHit.R.W(), accHit.R.H())
	}
	accHit.OnClick()
	if !accepted {
		t.Fatal("OnAccept did not fire")
	}

	editHit, ok := c.HitByID("spk:1:edit")
	if !ok || editHit.OnClick == nil {
		t.Fatal("missing inline edit icon hit")
	}
	if editHit.R.W() != editHit.R.H() {
		t.Fatalf("edit button should be square: w=%.1f h=%.1f", editHit.R.W(), editHit.R.H())
	}
	// Right, top, and bottom margins of the rightmost square button must be equal.
	topMargin := editHit.R.T
	bottomMargin := 32 - editHit.R.B
	rightMargin := 220 - editHit.R.R
	if topMargin != bottomMargin || topMargin != rightMargin {
		t.Fatalf("square margins differ: top=%.1f bottom=%.1f right=%.1f", topMargin, bottomMargin, rightMargin)
	}
	editHit.OnClick()
	if edited != "spk:1=Alice" {
		t.Fatalf("edit click started %q, want %q", edited, "spk:1=Alice")
	}

	// Precise click-to-place caret puts cursor at clicked character or end of text.
	var placedPos int = -1
	var placedVal string
	cPlace := NewCtx(1, m, time.Now(), "", "", nil)
	cPlace.StartEdit = func(string, string, int) {}
	cPlace.PlaceEdit = func(id, value string, _ int, caret int) {
		placedVal = value
		placedPos = caret
	}
	Root(cPlace, TextField{
		ID:    "place",
		Value: "Alice Cooper",
		W:     220,
	}, 400, 200)
	placeHit, ok := cPlace.HitByID("place")
	if !ok || placeHit.OnClickAt == nil || !placeHit.ibeam {
		t.Fatalf("expected ibeam ClickField hit, got %+v (ok=%v)", placeHit, ok)
	}
	placeHit.OnClickAt(2, 16)
	if placedVal != "Alice Cooper" || placedPos != 0 {
		t.Fatalf("left-edge click gave val=%q pos=%d, want 0", placedVal, placedPos)
	}
	placeHit.OnClickAt(210, 16)
	if placedPos != len("Alice Cooper") {
		t.Fatalf("right-edge click gave pos=%d, want %d", placedPos, len("Alice Cooper"))
	}
	midX := 10 + m.TextWidth("Alice", fontBody)
	placeHit.OnClickAt(midX, 16)
	if placedPos != 5 {
		t.Fatalf("middle click at x=%.1f gave pos=%d, want 5", midX, placedPos)
	}

	// Heading mode renders compact inline heading and creates PersonHeader hits cleanly.
	var toggled bool
	c2 := NewCtx(1, m, time.Now(), "person:card:1", "", nil)
	c2.StartEdit = func(string, string, int) {}
	Root(c2, Card{Items: []Node{
		PersonHeader{
			ID:       "person:card:1",
			NameID:   "person:name:1",
			Glyph:    GlyphUser,
			Detail:   "2 meetings · 1 voiceprint",
			OnToggle: func() { toggled = true },
			Title: TextField{
				ID:      "person:name:1",
				Heading: true,
				Value:   "Alice",
			},
		},
	}}, 600, 200)

	// Clicking right edge of PersonHeader toggles card; clicking name edits.
	hRight, okR := c2.HitAt(560, 34)
	if !okR || hRight.ID != "person:card:1" {
		t.Fatalf("expected card toggle hit on right side, got %+v (ok=%v)", hRight, okR)
	}
	hRight.OnClick()
	if !toggled {
		t.Fatal("PersonHeader OnToggle did not fire")
	}
	hName, okN := c2.HitAt(60, 26)
	if !okN || hName.ID != "person:name:1" {
		t.Fatalf("expected heading edit hit on name, got %+v (ok=%v)", hName, okN)
	}
}

func TestMeetingRowHoverActions(t *testing.T) {
	m, err := D2DMetrics()
	if err != nil {
		t.Skip(err)
	}
	row := MeetingRow{ID: "cal:1", Time: "14:00", Until: "15:00", Title: "AG", Place: "Zoom",
		Actions:      []Node{Button{ID: "cal:1:join", Label: "Join", OnClick: func() {}}},
		HoverActions: []Node{Button{ID: "cal:1:record", Label: "Record", OnClick: func() {}}}}
	has := func(hover, id string) bool {
		c := NewCtx(1, m, time.Now(), hover, "", nil)
		row.Layout(c, 0, 0, 600)
		for _, h := range c.hits {
			if h.ID == id {
				return true
			}
		}
		return false
	}
	if has("", "cal:1:record") || !has("", "cal:1:join") {
		t.Fatal("record shown without hover")
	}
	if !has("cal:1", "cal:1:record") || !has("cal:1:join", "cal:1:record") {
		t.Fatal("record not shown on hover (row or its buttons)")
	}
	// The row itself isn't clickable: no hand cursor over it.
	c := NewCtx(1, m, time.Now(), "", "", nil)
	row.Layout(c, 0, 0, 600)
	if h, ok := c.HitAt(150, 20); !ok || h.ID != "cal:1" || h.clickable() {
		t.Fatalf("row hit %+v %v", h, ok)
	}
}
