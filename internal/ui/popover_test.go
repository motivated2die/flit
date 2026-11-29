package ui

import (
	"testing"
	"time"
)

func TestCalendarBadgePopoverLayoutAndClicks(t *testing.T) {
	clicked := ""
	unlinked := false
	badge := CalendarBadge{
		ID:        "session:cal",
		Glyph:     GlyphCalendarRepeat,
		Header:    "Recurring meeting",
		Title:     "Weekly Sync",
		When:      "Mon 20 Jan, 10:00–10:30",
		Place:     "Microsoft Teams",
		Action:    "Not this meeting",
		OnAction:  func() { unlinked = true },
		PrevTitle: "Previous meetings",
		Prev: []PopoverLink{
			{ID: "s3", Title: "Weekly Sync (Q1 Kickoff)", Detail: "13 Jan", OnClick: func() { clicked = "s3" }},
			{ID: "s2", Title: "Weekly Sync", Detail: "6 Jan", OnClick: func() { clicked = "s2" }},
		},
	}

	// Below the title row sits another clickable button that must be covered by
	// the overlay popover when open.
	underClicked := false
	page := VStack{Gap: 10, Items: []Node{
		HStack{Gap: 10, Items: []Node{
			badge,
			VStack{Items: []Node{TextField{ID: "session:title", Title: true, Value: "Weekly Sync"}}},
		}},
		Button{ID: "under:btn", Label: "Copy", OnClick: func() { underClicked = true }},
	}}

	// 1. At rest: no popover hits registered.
	c0 := NewCtx(1, fakeMetrics{}, time.Now(), "", "", nil)
	Root(c0, page, 500, 400)
	if _, ok := c0.HitByID("session:cal:pop"); ok {
		t.Fatalf("popover should not be open when not hovered")
	}
	if _, ok := c0.HitByID("session:cal"); !ok {
		t.Fatalf("calendar icon hover area missing")
	}

	// 2. Hovered over calendar icon: popover opens left-aligned with icon,
	// directly below it, and its links win hit-testing over page content.
	c1 := NewCtx(1, fakeMetrics{}, time.Now(), "session:cal", "", nil)
	c1.PushClip(RectF{0, 0, 500, 400})
	page.Layout(c1, 32, 20, 436)
	c1.FlushOverlays()
	c1.PopClip()

	pop, ok := c1.HitByID("session:cal:pop")
	if !ok {
		t.Fatalf("popover should open when calendar icon is hovered")
	}
	if pop.R.L != 32 {
		t.Errorf("popover left edge = %v, want 32 (aligned with icon left edge)", pop.R.L)
	}
	if pop.R.T < 20+calBadgeH {
		t.Errorf("popover top = %v, want below title row (%v)", pop.R.T, 20+calBadgeH)
	}

	// Clicking a previous meeting link hits the popover link, not the button below.
	linkHit, ok := c1.HitByID("session:cal:prev:s3")
	if !ok {
		t.Fatalf("previous meeting link hit missing")
	}
	topHit, ok := c1.HitAt((linkHit.R.L+linkHit.R.R)/2, (linkHit.R.T+linkHit.R.B)/2)
	if !ok || topHit.ID != "session:cal:prev:s3" {
		t.Fatalf("expected top hit at link to be session:cal:prev:s3, got %+v", topHit)
	}
	topHit.OnClick()
	if clicked != "s3" || underClicked {
		t.Fatalf("clicked=%q underClicked=%v, want s3/false", clicked, underClicked)
	}

	// 3. Hovering a link inside the popover keeps the popover open.
	c2 := NewCtx(1, fakeMetrics{}, time.Now(), "session:cal:prev:s2", "", nil)
	Root(c2, page, 500, 400)
	if _, ok := c2.HitByID("session:cal:pop"); !ok {
		t.Fatalf("popover should stay open while hovering a link inside it")
	}
	act, ok := c2.HitByID("session:cal:action")
	if !ok {
		t.Fatalf("unlink action hit missing")
	}
	act.OnClick()
	if !unlinked {
		t.Fatalf("unlink action callback did not fire")
	}
}

func TestMenuButtonOpenClickAndBackdropClose(t *testing.T) {
	open := true
	picked := ""
	mb := MenuButton{
		ID:      "doc:copy",
		Label:   "Copy",
		Glyph:   GlyphCopy,
		Primary: true,
		Chevron: true,
		Open:    open,
		OnClose: func() { open = false },
		Items: []MenuOption{
			{Heading: true, Label: "Summary"},
			{ID: "sum:md", Label: "Markdown", Detail: "with headings", Glyph: GlyphCopy, OnClick: func() { picked = "sum:md" }},
			{Divider: true},
			{Heading: true, Label: "Transcript"},
			{ID: "ts:txt", Label: "Plain text", OnClick: func() { picked = "ts:txt" }},
		},
	}

	c := NewCtx(1, fakeMetrics{}, time.Now(), "", "", nil)
	Root(c, VStack{Items: []Node{mb, Button{ID: "below", Label: "Other", OnClick: func() { picked = "below" }}}}, 500, 400)

	itemHit, ok := c.HitByID("doc:copy:sum:md")
	if !ok {
		t.Fatal("menu item hit missing")
	}
	topHit, ok := c.HitAt((itemHit.R.L+itemHit.R.R)/2, (itemHit.R.T+itemHit.R.B)/2)
	if !ok || topHit.ID != "doc:copy:sum:md" {
		t.Fatalf("top hit = %+v, want doc:copy:sum:md", topHit)
	}
	topHit.OnClick()
	if open || picked != "sum:md" {
		t.Fatalf("open=%v picked=%q, want false / sum:md", open, picked)
	}

	// Clicking outside the menu hits backdrop and closes the menu.
	open = true
	c2 := NewCtx(1, fakeMetrics{}, time.Now(), "", "", nil)
	Root(c2, MenuButton{
		ID:      "doc:copy",
		Label:   "Copy",
		Open:    open,
		OnClose: func() { open = false },
		Items:   mb.Items,
	}, 500, 400)
	outHit, ok := c2.HitAt(480, 380)
	if !ok || outHit.ID != "doc:copy:backdrop" {
		t.Fatalf("outside click hit = %+v, want doc:copy:backdrop", outHit)
	}
	outHit.OnClick()
	if open {
		t.Fatal("backdrop click did not close menu")
	}
}

func TestMenuButtonAlignRightAnchorsFlushWithRightEdge(t *testing.T) {
	mb := MenuButton{
		ID:         "notes:copy:1",
		Label:      "Copy",
		Glyph:      GlyphCopy,
		Small:      true,
		Chevron:    true,
		AlignRight: true,
		Open:       true,
		OnToggle:   func() {},
		Items: []MenuOption{
			{ID: "md", Label: "Markdown", OnClick: func() {}},
			{ID: "rich-images", Label: "Rich text with images", Detail: "Word, OneNote", OnClick: func() {}},
		},
	}
	c := NewCtx(1, fakeMetrics{}, time.Now(), "", "", nil)
	Root(c, CaptionRow{Text: "Notes", Right: mb}, 700, 400)
	btnHit, ok := c.HitByID("notes:copy:1")
	if !ok {
		t.Fatal("missing notes:copy:1 button")
	}
	popHit, ok := c.HitByID("notes:copy:1:pop")
	if !ok {
		t.Fatal("missing notes:copy:1:pop menu surface")
	}
	if diff := popHit.R.R - btnHit.R.R; diff < -1 || diff > 1 {
		t.Fatalf("AlignRight popover right=%v != button right=%v", popHit.R.R, btnHit.R.R)
	}
}

type plainMenuRecorder struct {
	recorder
	roundRects int
	textRect   RectF
}

func (p *plainMenuRecorder) RoundRect(_ RectF, _ float32, _ ColorF) { p.roundRects++ }
func (p *plainMenuRecorder) Text(s string, r RectF, _ Font, _ ColorF) {
	p.texts = append(p.texts, s)
	if s == "Copy" || s == "Copied" {
		p.textRect = r
	}
}

func TestMenuButtonPlainMatchesLinkAndDoesNotClipText(t *testing.T) {
	for _, label := range []string{"Copy", "Copied"} {
		glyph := GlyphCopy
		if label == "Copied" {
			glyph = GlyphCheck
		}
		mb := MenuButton{
			ID:         "notes:copy:1",
			Label:      label,
			Glyph:      glyph,
			Plain:      true,
			Chevron:    true,
			AlignRight: true,
			OnToggle:   func() {},
		}
		c := NewCtx(1, fakeMetrics{}, time.Now(), "", "", nil)
		Root(c, CaptionRow{Text: "Notes", Right: mb}, 700, 400)
		hit, ok := c.HitByID("notes:copy:1")
		if !ok {
			t.Fatalf("%s: missing notes:copy:1 button", label)
		}
		if hit.R.H() != 28 {
			t.Fatalf("%s: height = %v, want 28 matching Link/CaptionRow", label, hit.R.H())
		}
		rec := &plainMenuRecorder{}
		c.Paint(rec)
		if rec.roundRects != 0 {
			t.Fatalf("%s: Plain MenuButton drew %d RoundRect(s), want 0 (no pill)", label, rec.roundRects)
		}
		wantW := fakeMetrics{}.TextWidth(label, c.F(fontBody))
		if rec.textRect.W() < wantW {
			t.Fatalf("%s: text box width %v < measured %v (label clipped)", label, rec.textRect.W(), wantW)
		}
	}
}

func TestRecordingRowSpeakerHoverDelayAndLinkAlign(t *testing.T) {
	now := time.Now()
	row := RecordingRow{
		ID:            "rec:1",
		Title:         "Team sync",
		Facts:         "Mon 20 Jan · 30 min · 400 words",
		SpeakersLabel: "3 speakers",
		SpeakerNames:  []string{"Alice", "Bob", "Carol"},
		OnClick:       func() {},
	}

	// Below 700ms hover: popover stays closed and RepaintAfter is scheduled.
	cEarly := NewCtx(1, fakeMetrics{}, now, "rec:1:speakers", "", nil)
	cEarly.HoverSince = now.Add(-250 * time.Millisecond)
	Root(cEarly, row, 600, 200)
	if cEarly.nextRepaint <= 0 || cEarly.nextRepaint > 500*time.Millisecond {
		t.Fatalf("expected ~450ms RepaintAfter, got %v", cEarly.nextRepaint)
	}
	for _, h := range cEarly.hits {
		if h.ID == "rec:1:speakers:pop" {
			t.Fatal("unexpected popover before 700ms")
		}
	}

	// At >= 700ms hover: popover overlay draws and closes as soon as hover leaves.
	m, err := D2DMetrics()
	if err != nil {
		t.Skip(err)
	}
	s, err := NewSurface(600, 200)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Free()
	cOpen := NewCtx(1, m, now, "rec:1:speakers", "", nil)
	cOpen.HoverSince = now.Add(-750 * time.Millisecond)
	Root(cOpen, row, 600, 200)
	p, err := BeginWith(s, RGBA(ColBase, 1))
	if err != nil {
		t.Fatal(err)
	}
	cOpen.Paint(p)
	_ = p.End()

	// Link without a glyph must not reserve empty glyph space on the left.
	withGlyph := Link{ID: "a", Glyph: GlyphRefresh, Label: "Refresh", OnClick: func() {}}
	noGlyph := Link{ID: "b", Label: "Meeting", OnClick: func() {}}
	if withGlyph.Width(cEarly) <= noGlyph.Width(cEarly)+10 {
		t.Fatalf("expected glyphless Link to omit icon padding (with=%.1f without=%.1f)", withGlyph.Width(cEarly), noGlyph.Width(cEarly))
	}
}

func TestPersonCardCompactPaddingAndRightDetail(t *testing.T) {
	toggled := false
	cardNode := Card{
		Pad: ListCardPad,
		Items: []Node{PersonHeader{
			ID:       "person:card:1",
			NameID:   "person:name:1",
			NameText: "Alice",
			Glyph:    GlyphUser,
			Detail:   "3 meetings · 2 voiceprints",
			OnToggle: func() { toggled = true },
			Title: TextField{
				ID:      "person:name:1",
				Heading: true,
				Value:   "Alice",
			},
		}},
	}

	c := NewCtx(1, fakeMetrics{}, time.Now(), "", "", nil)
	c.StartEdit = func(string, string, int) {}
	h := cardNode.Layout(c, 0, 0, 500)
	if h != 52 {
		t.Fatalf("compact person card height = %v, want 52 (8+36+8)", h)
	}

	nameIdle, ok := c.HitByID("person:name:1")
	if !ok {
		t.Fatal("missing idle name TextField hit")
	}
	// Right-aligned counts leave space on the right that clicks the toggle card.
	rightHit, ok := c.HitAt(430, 26)
	if !ok || rightHit.ID != "person:card:1" {
		t.Fatalf("hit over right-aligned counts = %+v, want person:card:1", rightHit)
	}
	rightHit.OnClick()
	if !toggled {
		t.Fatal("clicking right-aligned detail did not toggle card")
	}

	// Editing hides the right-aligned counts so the name box gets full width up to the chevron.
	cEdit := NewCtx(1, fakeMetrics{}, time.Now(), "", "", nil)
	cEdit.StartEdit = func(string, string, int) {}
	cEdit.Edit = &Editing{ID: "person:name:1", Text: []rune("Alice")}
	cardNode.Layout(cEdit, 0, 0, 500)
	nameEditing, ok := cEdit.HitByID("person:name:1")
	if !ok {
		t.Fatal("missing active name TextField hit")
	}
	if nameEditing.R.R <= nameIdle.R.R+20 {
		t.Fatalf("expected editing name field right edge (%.1f) wider than idle (%.1f)", nameEditing.R.R, nameIdle.R.R)
	}

	// ChoiceRow inside ListCardPad card keeps uniform 8 px gutter with zero bleed.
	cChoice := NewCtx(1, fakeMetrics{}, time.Now(), "", "", nil)
	choiceCard := Card{
		Pad:   ListCardPad,
		Items: []Node{ChoiceRow{ID: "mic:1", Title: "USB Mic", Level: -1, OnClick: func() {}}},
	}
	choiceCard.Layout(cChoice, 0, 0, 500)
	chHit, ok := cChoice.HitByID("mic:1")
	if !ok {
		t.Fatal("missing mic:1 ChoiceRow hit")
	}
	if chHit.R.L != 8 || chHit.R.R != 492 {
		t.Fatalf("ChoiceRow horizontal bounds = [%.1f..%.1f], want [8..492]", chHit.R.L, chHit.R.R)
	}
}

func TestOverlayAboveBottomDock(t *testing.T) {
	dockClicked := false
	menuClicked := false

	var longPage []Node
	for range 12 {
		longPage = append(longPage, Para{Text: "Line of scrollable content above dock."})
	}
	longPage = append(longPage, MenuButton{
		ID:      "top:copy",
		Label:   "Copy",
		Open:    true,
		OnClose: func() {},
		Items: []MenuOption{
			{ID: "md", Label: "Markdown", OnClick: func() { menuClicked = true }},
			{ID: "txt", Label: "Plain text", OnClick: func() {}},
			{ID: "a", Label: "Item A", OnClick: func() {}},
			{ID: "b", Label: "Item B", OnClick: func() {}},
		},
	})

	f := Frame{
		PageID: "test:session",
		Page:   VStack{Gap: 14, Items: longPage},
		Dock: Button{
			ID:      "dock:play",
			Label:   "Play recording",
			Primary: true,
			OnClick: func() { dockClicked = true },
		},
	}

	c, err := LayoutFrame(f, 800, 420, 1, "")
	if err != nil {
		t.Skip("no Direct2D:", err)
	}

	itemHit, ok := c.HitByID("top:copy:md")
	if !ok {
		t.Fatal("missing menu item hit")
	}
	popHit, ok := c.HitByID("top:copy:pop")
	if !ok {
		t.Fatal("missing menu popover hit")
	}

	// HitAt inside menu wins over anything beneath (including dock if overlapping).
	topHit, ok := c.HitAt((itemHit.R.L+itemHit.R.R)/2, (itemHit.R.T+itemHit.R.B)/2)
	if !ok || topHit.ID != "top:copy:md" {
		t.Fatalf("HitAt over menu item = %+v, want top:copy:md", topHit)
	}
	topHit.OnClick()
	if !menuClicked || dockClicked {
		t.Fatalf("menuClicked=%v dockClicked=%v, want true/false", menuClicked, dockClicked)
	}

	// Popover renders above the bottom dock: HitAt over dock where menu overlaps picks menu.
	if dockHit, ok := c.HitByID("dock:play"); ok && popHit.R.B > dockHit.R.T && popHit.R.L < dockHit.R.R && popHit.R.R > dockHit.R.L {
		ix := max(popHit.R.L, dockHit.R.L) + 4
		iy := max(popHit.R.T, dockHit.R.T) + 4
		topOverlap, ok := c.HitAt(ix, iy)
		if !ok || topOverlap.ID == "dock:play" {
			t.Fatalf("dock hit won over overlapping popover at (%.1f, %.1f): %+v", ix, iy, topOverlap)
		}
	}

	// ScrollAt over the popover picks top:copy:scroll instead of the page scrollbar.
	sa, ok := c.ScrollAt((popHit.R.L+popHit.R.R)/2, (popHit.R.T+popHit.R.B)/2)
	if !ok || sa.ID != "top:copy:scroll" {
		t.Fatalf("ScrollAt inside popover = %+v (ok=%v), want top:copy:scroll", sa, ok)
	}
}
