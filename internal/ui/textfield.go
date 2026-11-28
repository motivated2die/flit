package ui

import (
	"fmt"
	"strings"
	"time"
	"unicode"
)

// Suggestion is one entry in a TextField's autocomplete dropdown.
type Suggestion struct {
	Label    string // text inserted/committed on select
	Detail   string // optional right-aligned detail (e.g. "86% match")
	OnSelect func() // optional override called instead of OnCommit(Label)
}

// Editing is the text being edited in a TextField: the window keeps it
// between layout passes and feeds it keys.
type Editing struct {
	ID    string
	Text  []rune
	Caret int  // in runes
	All   bool // everything selected (typing replaces it)
	Since time.Time
	Max   int    // runes; 0 = no limit
	Orig  string // the value before editing (Esc goes back to it)
	Sel   int    // highlighted suggestion index (-1 = none)
}

// Insert types s at the caret (replacing a full selection). Line breaks
// and control characters are dropped: a field is one line.
func (e *Editing) Insert(s string) {
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	if e.All {
		e.Text, e.Caret, e.All = nil, 0, false
	}
	in := []rune(s)
	if e.Max > 0 {
		in = in[:max(0, min(len(in), e.Max-len(e.Text)))]
	}
	e.Text = append(e.Text[:e.Caret], append(in, e.Text[e.Caret:]...)...)
	e.Caret += len(in)
}

// Backspace deletes before the caret (or the selection).
func (e *Editing) Backspace() {
	if e.All {
		e.Text, e.Caret, e.All = nil, 0, false
		return
	}
	if e.Caret > 0 {
		e.Text = append(e.Text[:e.Caret-1], e.Text[e.Caret:]...)
		e.Caret--
	}
}

// Delete deletes after the caret (or the selection).
func (e *Editing) Delete() {
	if e.All {
		e.Backspace()
		return
	}
	if e.Caret < len(e.Text) {
		e.Text = append(e.Text[:e.Caret], e.Text[e.Caret+1:]...)
	}
}

// Move puts the caret at pos (clamped), ending a selection.
func (e *Editing) Move(pos int) {
	if e.All {
		e.All = false
	}
	e.Caret = max(0, min(len(e.Text), pos))
}

func fieldWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_'
}

func prevWordRunes(text []rune, pos int) int {
	for pos > 0 && unicode.IsSpace(text[pos-1]) {
		pos--
	}
	if pos == 0 {
		return 0
	}
	inWord := fieldWordRune(text[pos-1])
	for pos > 0 && !unicode.IsSpace(text[pos-1]) && fieldWordRune(text[pos-1]) == inWord {
		pos--
	}
	return pos
}

func nextWordRunes(text []rune, pos int) int {
	n := len(text)
	if pos < n && !unicode.IsSpace(text[pos]) {
		inWord := fieldWordRune(text[pos])
		for pos < n && !unicode.IsSpace(text[pos]) && fieldWordRune(text[pos]) == inWord {
			pos++
		}
	}
	for pos < n && unicode.IsSpace(text[pos]) {
		pos++
	}
	return pos
}

// BackspaceWord deletes the previous word (or clears a full selection).
func (e *Editing) BackspaceWord() {
	if e.All {
		e.Text, e.Caret, e.All = nil, 0, false
		return
	}
	if e.Caret == 0 {
		return
	}
	from := prevWordRunes(e.Text, e.Caret)
	e.Text = append(e.Text[:from], e.Text[e.Caret:]...)
	e.Caret = from
}

// DeleteWord deletes from the caret to the start of the next word (or clears a full selection).
func (e *Editing) DeleteWord() {
	if e.All {
		e.Backspace()
		return
	}
	if e.Caret >= len(e.Text) {
		return
	}
	to := nextWordRunes(e.Text, e.Caret)
	e.Text = append(e.Text[:e.Caret], e.Text[to:]...)
}

// MoveWordLeft moves the caret to the start of the previous word.
func (e *Editing) MoveWordLeft() {
	if e.All {
		e.All = false
	}
	e.Caret = prevWordRunes(e.Text, e.Caret)
}

// MoveWordRight moves the caret to the start of the next word.
func (e *Editing) MoveWordRight() {
	if e.All {
		e.All = false
	}
	e.Caret = nextWordRunes(e.Text, e.Caret)
}

// TextField is a one-line text input: a click starts editing with all
// text selected; Enter, or clicking anywhere else, saves (OnCommit); Esc
// cancels. While not edited it shows Value, or InlineSuggest / Placeholder.
type TextField struct {
	ID          string
	Value       string
	Placeholder string
	// InlineSuggest, when non-empty and Value is empty, pre-fills the field
	// with a muted suggestion that can be confirmed via OnAccept or edited.
	InlineSuggest string
	// InlineSuggestDetail, when non-empty, appears muted after InlineSuggest
	// (for example "74%") while unconfirmed so it isn't part of the edited text.
	InlineSuggestDetail string
	W                   float32 // logical pixels; 0 = all the width there is
	Round               bool    // fully rounded ends (a pill), as inside another pill
	H                   float32 // logical pixels; 0 = 32
	MaxLen              int
	// Title shows the field as a page title that is edited in place: no
	// box until hovered or edited.
	Title bool
	// Heading shows the field as a compact card heading that is edited in
	// place: larger semibold type, no box until hovered or edited.
	Heading bool
	// Glyph sits before the text (a search field's magnifier).
	Glyph    string
	OnCommit func(string)
	// OnAccept, when set, places a right-aligned checkmark inside the box while
	// not editing so an inline suggestion can be confirmed with one click.
	OnAccept func()
	// ShowEditIcon places a right-aligned pencil inside the box while not editing.
	ShowEditIcon bool
	// OnChange, when set, hears the text as it is typed (a search that
	// filters while typing); Esc gives it the old value back.
	OnChange func(string)
	// OnClear, when set, puts a small × at the right end while there is
	// text, which empties the field.
	OnClear func()
	// Focus starts editing the field as it is shown (once).
	Focus bool
	// Next is an editor (Ctx.Editor's ID) that gets the keyboard when
	// typing here ends with Enter or Tab: a recording's title, then its
	// notes.
	Next string
	// TabNext and TabPrev are TextField (or Editor) IDs jumped to when Tab
	// or Shift+Tab is pressed while editing this field.
	TabNext string
	TabPrev string
	// Suggestions returns autocomplete choices for the current query while editing.
	Suggestions func(query string) []Suggestion
}

// Width is W, or 220 logical pixels (as a SettingRow control).
func (t TextField) Width(c *Ctx) float32 {
	if t.W > 0 {
		return c.Px(t.W)
	}
	return c.Px(220)
}

func (t TextField) Layout(c *Ctx, x, y, w float32) float32 {
	if t.W > 0 {
		w = min(w, c.Px(t.W))
	}
	h := c.Px(32)
	if t.H > 0 {
		h = c.Px(t.H)
	}
	pad := c.Px(10)
	f := c.F(fontBody)
	inline := t.Title || t.Heading
	switch {
	case t.Title:
		h, f = c.Px(42), c.F(fontTitle)
		x -= pad // the text lines up with the page, the box reaches out
		w += pad
	case t.Heading:
		h, f = c.Px(28), c.F(fontLarge)
		pad = c.Px(6)
		x -= pad
		w += pad
	}
	lead := float32(0) // room for the glyph before the text
	if t.Glyph != "" {
		lead = c.Px(22)
	}
	var edit *Editing
	if c.Edit != nil && c.Edit.ID == t.ID {
		edit = c.Edit
		c.Animating = true // the caret blinks
	}
	text, color := t.Value, col(ColText)
	switch {
	case edit != nil:
		text = string(edit.Text)
	case text == "" && t.InlineSuggest != "":
		text, color = t.InlineSuggest, col(ColMuted)
	case text == "":
		text, color = t.Placeholder, col(ColFaint)
	}
	if t.Heading && edit == nil {
		tw := c.M.TextWidth(text, f) + 2*pad + c.Px(26)
		w = min(w, max(c.Px(64), tw))
	}
	r := RectF{x, y, x + w, y + h}
	radius := c.Px(8)
	if t.Round {
		radius = h / 2
	}
	hover := c.Hover == t.ID || c.Hover == t.ID+":accept" || c.Hover == t.ID+":edit" || c.Hover == t.ID+":clear"
	if t.Title && strings.TrimSpace(text) != "" {
		c.AddAnchor(strings.TrimSpace(text), y)
	}
	clear := RectF{}
	acceptRect := RectF{}
	editRect := RectF{}
	var btnR float32
	hasText := t.Value != "" || (edit != nil && len(edit.Text) > 0)
	trailW := float32(0)
	if t.OnClear != nil && hasText {
		clear = RectF{r.R - c.Px(30), r.T, r.R - c.Px(4), r.B}
		trailW = clear.W() + c.Px(4)
	} else if !inline && edit == nil && (t.ShowEditIcon || (t.OnAccept != nil && t.InlineSuggest != "" && t.Value == "")) {
		m := min(c.Px(4), max(c.Px(2), (h-c.Px(16))/2))
		btnS := max(c.Px(16), h-2*m)
		btnR = max(c.Px(4), radius-m)
		if t.Round {
			btnR = btnS / 2
		}
		rx := r.R - m
		if t.ShowEditIcon {
			editRect = RectF{rx - btnS, r.T + m, rx, r.B - m}
			rx -= btnS
		}
		if t.OnAccept != nil && t.InlineSuggest != "" && t.Value == "" {
			if editRect.W() > 0 {
				rx -= c.Px(2)
			}
			acceptRect = RectF{rx - btnS, r.T + m, rx, r.B - m}
			rx -= btnS
		}
		trailW = (r.R - rx) + c.Px(6)
	}
	// Keep the caret in view: shift long text left.
	var shift, caretX, selW float32
	if edit != nil {
		caretX = c.M.TextWidth(string(edit.Text[:edit.Caret]), f)
		if room := w - 2*pad - lead - max(pad, trailW); caretX > room {
			shift = caretX - room
		}
		if edit.All {
			selW = c.M.TextWidth(text, f)
		}
	}
	inner := RectF{r.L + pad + lead, r.T, r.R - max(pad, trailW), r.B}
	tx := inner.L - shift
	blinkOn := edit != nil && c.Now.Sub(edit.Since)%time.Second < 600*time.Millisecond
	c.Draw(func(cv Canvas) {
		bg := col(ColControl)
		if edit != nil || hover {
			bg = col(ColControlHi)
		}
		switch {
		case inline && edit != nil:
			cv.RoundRect(r, c.Px(8), col(ColControl))
		case inline && hover:
			cv.RoundRect(r, c.Px(8), RGBA(ColCardHover, 0.8))
		case !inline:
			cv.RoundRect(r, radius, bg)
		}
		if edit != nil {
			cv.RoundRect(RectF{r.L + radius, r.B - max(1, c.Px(1.5)), r.R - radius, r.B}, 0, RGBA(ColText, 0.7))
		}
		if t.Glyph != "" {
			gc := col(ColFaint)
			if edit != nil || hover {
				gc = col(ColMuted)
			}
			DrawIcon(cv, t.Glyph, RectF{r.L + pad - c.Px(2), r.T, r.L + pad + c.Px(16), r.B}, c.Px(16), gc)
		}
		if clear.W() > 0 {
			gc := col(ColMuted)
			if c.Hover == t.ID+":clear" {
				gc = col(ColText)
			}
			DrawIcon(cv, glyphClose, clear, c.Px(14), gc)
		}
		if acceptRect.W() > 0 {
			gc := col(ColMuted)
			if c.Hover == t.ID+":accept" {
				cv.RoundRect(acceptRect, btnR, RGBA(ColText, 0.14))
				gc = col(ColText)
			}
			DrawIcon(cv, GlyphCheck, acceptRect, c.Px(14), gc)
		}
		if editRect.W() > 0 {
			gc := col(ColFaint)
			if c.Hover == t.ID+":edit" || c.Hover == t.ID {
				gc = col(ColMuted)
			}
			if c.Hover == t.ID+":edit" {
				cv.RoundRect(editRect, btnR, RGBA(ColText, 0.12))
				gc = col(ColText)
			}
			DrawIcon(cv, GlyphEdit, editRect, c.Px(13), gc)
		}
		cv.PushClip(inner)
		if selW > 0 {
			cv.RoundRect(RectF{tx - c.Px(1), r.T + c.Px(7), tx + selW + c.Px(1), r.B - c.Px(7)}, c.Px(3), RGBA(ColText, 0.22))
		}
		nameW := c.M.TextWidth(text, f)
		cv.Text(text, RectF{tx, r.T, tx + max(inner.W(), nameW+c.Px(4)), r.B}, f, color)
		if edit == nil && t.Value == "" && t.InlineSuggest != "" && t.InlineSuggestDetail != "" {
			df := c.F(fontSmall)
			dx := tx + nameW + c.Px(6)
			dw := c.M.TextWidth(t.InlineSuggestDetail, df)
			if dx+dw <= inner.R {
				cv.Text(t.InlineSuggestDetail, RectF{dx, r.T, inner.R, r.B}, df, col(ColFaint))
			}
		}
		if inline && hover && edit == nil {
			// A pencil after the title says it can be renamed.
			px := tx + nameW + c.Px(8)
			isz := c.Px(16)
			if t.Heading {
				isz = c.Px(14)
			}
			DrawIcon(cv, GlyphEdit, RectF{px, r.T, px + c.Px(20), r.B}, isz, col(ColMuted))
		}
		if blinkOn {
			cx := tx + caretX
			cv.RoundRect(RectF{cx, r.T + c.Px(8), cx + max(1, c.Px(1.5)), r.B - c.Px(8)}, 0, col(ColText))
		}
		cv.PopClip()
	})
	if c.StartEdit != nil {
		value, max_ := t.Value, t.MaxLen
		if value == "" && t.InlineSuggest != "" {
			value = t.InlineSuggest
		}
		editRunes := []rune(value)
		if edit != nil {
			editRunes = edit.Text
		}
		metrics := c.M
		c.ClickField(t.ID, r, func() { c.StartEdit(t.ID, value, max_) }, func(px, _ float32) {
			pos := caretAtX(editRunes, f, tx, px, metrics)
			if c.PlaceEdit != nil {
				c.PlaceEdit(t.ID, value, max_, pos)
				return
			}
			c.StartEdit(t.ID, value, max_)
		})
		c.inputs = append(c.inputs, input{id: t.ID, value: value, max: max_, commit: t.OnCommit, change: t.OnChange, suggest: t.Suggestions, next: t.Next, tabNext: t.TabNext, tabPrev: t.TabPrev})
		if t.Focus && edit == nil {
			c.wantEdit = &input{id: t.ID, value: value, max: max_}
		}
	}
	if clear.W() > 0 {
		c.Click(t.ID+":clear", clear, t.OnClear) // over the field
	}
	if acceptRect.W() > 0 {
		c.Click(t.ID+":accept", acceptRect, t.OnAccept)
	}
	if editRect.W() > 0 && c.StartEdit != nil {
		value, max_ := t.Value, t.MaxLen
		if value == "" && t.InlineSuggest != "" {
			value = t.InlineSuggest
		}
		c.Click(t.ID+":edit", editRect, func() { c.StartEdit(t.ID, value, max_) })
	}
	var items []Suggestion
	if edit != nil && t.Suggestions != nil {
		items = t.Suggestions(string(edit.Text))
	}
	if len(items) > 0 {
		if edit.Sel >= len(items) {
			edit.Sel = len(items) - 1
		}
		t.layoutSuggestions(c, r, c.ClipRect(), items, edit.Sel)
	} else {
		if edit != nil {
			edit.Sel = -1
		}
		delete(c.Scroll, t.ID+":sug:scroll")
	}
	return h
}

func caretAtX(runes []rune, f Font, tx, px float32, m Metrics) int {
	if len(runes) == 0 || m == nil || px <= tx {
		return 0
	}
	target := px - tx
	lo, hi := 0, len(runes)
	for lo < hi {
		mid := (lo + hi) / 2
		if m.TextWidth(string(runes[:mid]), f) < target {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if lo == 0 {
		return 0
	}
	wPrev := m.TextWidth(string(runes[:lo-1]), f)
	wCur := m.TextWidth(string(runes[:lo]), f)
	if target-wPrev <= wCur-target {
		return lo - 1
	}
	return lo
}

func (t TextField) layoutSuggestions(c *Ctx, anchor, clip RectF, items []Suggestion, sel int) {
	pad := c.Px(4)
	rowH := c.Px(28)
	menuW := max(anchor.W(), c.Px(220))
	contentH := float32(len(items)) * rowH
	displayH := min(contentH, 6*rowH)
	fieldID := t.ID
	onCommit := t.OnCommit
	c.Overlay(func(oc *Ctx) {
		menu, listH := placePopover(oc, anchor.L, anchor.T, anchor.B, menuW, displayH, rowH, pad, clip)
		radius := oc.Px(10)
		maxScroll := max(0, contentH-listH)
		scrollID := fieldID + ":sug:scroll"
		off := max(0, min(maxScroll, oc.Scroll[scrollID]))
		if maxScroll == 0 {
			off = 0
			delete(oc.Scroll, scrollID)
		} else {
			oc.Scroll[scrollID] = off
		}
		rightInset := pad
		if maxScroll > 0 {
			rightInset += oc.Px(5)
		}
		listR := RectF{menu.L + pad, menu.T + pad, menu.R - rightInset, menu.B - pad}

		oc.AddScroll(ScrollArea{ID: scrollID, R: menu, Max: maxScroll, View: listR, Step: 56})
		oc.Click(fieldID+":sug:pop", menu, func() {})
		oc.Draw(func(cv Canvas) {
			DrawPopoverSurface(cv, menu, radius, oc.Scale)
			drawPopoverScrollThumb(cv, oc, menu, pad, off, listH, contentH)
		})
		fLabel := oc.F(fontBody)
		fDetail := oc.F(fontSmall)
		innerPad := oc.Px(10)
		for idx, item := range items {
			item := item
			top := listR.T + float32(idx)*rowH - off
			ir := RectF{listR.L, top, listR.R, top + rowH}
			hitR := ir.Intersect(listR)
			if hitR.H() <= 0 {
				continue
			}
			sid := fmt.Sprintf("%s:sug:%d", fieldID, idx)
			hi := oc.Hover == sid || idx == sel
			detailW := float32(0)
			if item.Detail != "" {
				detailW = oc.M.TextWidth(item.Detail, fDetail) + oc.Px(8)
			}
			oc.Draw(func(cv Canvas) {
				cv.PushClip(listR)
				if hi {
					cv.RoundRect(ir, oc.Px(6), col(ColControlHi))
				}
				if item.Detail != "" {
					cv.Text(item.Detail, RectF{ir.R - innerPad - detailW, ir.T, ir.R - innerPad, ir.B}, fDetail, col(ColMuted))
				}
				cv.Text(item.Label, RectF{ir.L + innerPad, ir.T, ir.R - innerPad - detailW, ir.B}, fLabel, col(ColText))
				cv.PopClip()
			})
			oc.Click(sid, hitR, func() {
				if oc.ClearEdit != nil {
					oc.ClearEdit()
				}
				if item.OnSelect != nil {
					item.OnSelect()
					return
				}
				if onCommit != nil {
					onCommit(item.Label)
				}
			})
		}
	})
}

type input struct {
	id      string
	commit  func(string)
	change  func(string)
	suggest func(string) []Suggestion
	next    string // the editor after Enter or Tab
	tabNext string // next field/editor on Tab
	tabPrev string // previous field/editor on Shift+Tab
	// A field's current value and length limit (used for wantEdit and Tab focus).
	value string
	max   int
}

// nextOf is the editor that follows field id (Enter, Tab), or "".
func (c *Ctx) nextOf(id string) string {
	for _, in := range c.inputs {
		if in.id == id {
			return in.next
		}
	}
	return ""
}

// tabTargetOf returns the field/editor ID to jump to on Tab (or Shift+Tab).
func (c *Ctx) tabTargetOf(id string, shift bool) string {
	for _, in := range c.inputs {
		if in.id == id {
			if shift {
				return in.tabPrev
			}
			if in.tabNext != "" {
				return in.tabNext
			}
			return in.next
		}
	}
	return ""
}

// inputByID returns the TextField entry registered in this pass, if any.
func (c *Ctx) inputByID(id string) (input, bool) {
	for _, in := range c.inputs {
		if in.id == id {
			return in, true
		}
	}
	return input{}, false
}

// changer returns the OnChange of field id in this pass.
func (c *Ctx) changer(id string) func(string) {
	for _, in := range c.inputs {
		if in.id == id {
			return in.change
		}
	}
	return nil
}

// suggester returns the Suggestions callback of field id in this pass.
func (c *Ctx) suggester(id string) func(string) []Suggestion {
	for _, in := range c.inputs {
		if in.id == id {
			return in.suggest
		}
	}
	return nil
}

// committer returns the OnCommit of field id in this pass.
func (c *Ctx) committer(id string) func(string) {
	for _, in := range c.inputs {
		if in.id == id {
			return in.commit
		}
	}
	return nil
}
