package app

import (
	"encoding/base64"
	"fmt"
	"html"
	"image"
	"slices"
	"strings"
	"time"

	"github.com/motivated2die/flit/internal/logx"
	"github.com/motivated2die/flit/internal/notes"
	"github.com/motivated2die/flit/internal/session"
	"github.com/motivated2die/flit/internal/ui"
)

// A recording's notes: typed on its page during and after the meeting,
// kept as notes.md (and notes.json, when each line was typed) in its
// folder (docs/research/notes-editor.md). The editor of each recording
// opened stays in memory while flit runs, so undo and the caret survive
// going to another page; saving follows a second after the last change,
// and at once on leaving the page, hiding the window, the end of the
// recording and quitting.

const notesSaveAfter = time.Second

// notesPlaceholder is what an empty editor says.
const notesPlaceholder = "Jot loose cues as you listen — flit covers the rest. **bold** key points · [] tasks · @flit to ask or flag what you missed"

// notesState is one recording's notes being edited.
type notesState struct {
	ed    *notes.Editor
	dir   string // the session folder
	saved int    // the editor's Rev when last saved
	timer *time.Timer
}

// notesFor is the editor of s's notes, read from its folder the first time.
func (a *App) notesFor(s *session.Session) *notesState {
	if a.notes == nil {
		a.notes = map[string]*notesState{}
	}
	if ns, ok := a.notes[s.Meta.ID]; ok {
		return ns
	}
	doc, err := s.Notes()
	if err != nil {
		logx.Printf("reading the notes of %s: %v", s.Meta.ID, err)
	}
	dir := s.Dir
	ed := notes.NewEditor(doc)
	// Lines typed while this recording runs remember when.
	ed.Clock = func() time.Duration {
		if a.rec != nil && a.rec.sess.Dir == dir {
			return time.Since(a.rec.started)
		}
		return notes.Unknown
	}
	ns := &notesState{ed: ed, dir: dir, saved: ed.Rev}
	a.notes[s.Meta.ID] = ns
	return ns
}

// notesChanged saves the notes of recording id a moment after the last change.
func (a *App) notesChanged(id string) {
	ns := a.notes[id]
	if ns == nil {
		return
	}
	if ns.timer != nil {
		ns.timer.Stop()
	}
	ns.timer = time.AfterFunc(notesSaveAfter, func() { a.tray.Post(func() { a.saveNotes(id) }) })
}

// saveNotes writes recording id's notes if they changed since last time.
// Only counts go to the log, never the text.
func (a *App) saveNotes(id string) {
	ns := a.notes[id]
	if ns == nil || ns.ed.Rev == ns.saved {
		return
	}
	if ns.timer != nil {
		ns.timer.Stop()
	}
	if err := (&session.Session{Dir: ns.dir}).SaveNotes(ns.ed.Doc); err != nil {
		logx.Printf("saving the notes of %s: %v", id, err)
		return
	}
	ns.saved = ns.ed.Rev
	logx.Printf("notes of %s saved: %d lines", id, len(ns.ed.Doc.Blocks))
}

// saveAllNotes saves every changed notes (leaving a page, hiding, quitting).
func (a *App) saveAllNotes() {
	for id := range a.notes {
		a.saveNotes(id)
	}
}

// dropNotes forgets recording id's notes (it was deleted).
func (a *App) dropNotes(id string) {
	if a.pinnedNotes == id {
		a.pinnedNotes = ""
		if a.notesFloat != nil {
			a.notesFloat.Hide()
		}
	}
	if a.stashedNotes == id {
		a.stashedNotes = ""
		a.stashDragging = false
		a.stashReady = false
		a.syncNotch()
	}
	if ns := a.notes[id]; ns != nil && ns.timer != nil {
		ns.timer.Stop()
	}
	delete(a.notes, id)
	a.dropGallery(id)
}

// pinNotes pops recording s's notes out into the always-on-top floating panel
// and hides the main window.
func (a *App) pinNotes(s *session.Session) {
	if s == nil {
		return
	}
	a.notesFor(s) // ensure editor exists
	wasStashed := a.stashedNotes != ""
	a.stashedNotes = ""
	a.stashDragging = false
	a.stashReady = false
	a.pinnedNotes = s.Meta.ID
	a.focusFloat = true
	var ax, ay int32
	var hasAnchor bool
	if a.win != nil {
		if a.win.Visible() {
			if _, t, r, _, ok := a.win.Rect(); ok {
				ax, ay, hasAnchor = r, t, true
			}
			a.win.FadeHide()
		}
	}
	if a.notesFloat != nil {
		if wasStashed {
			a.notesFloat.RestorePreDrag()
		}
		a.notesFloat.ShowNear(ax, ay, hasAnchor)
	}
	if wasStashed {
		a.syncNotch()
	}
	logx.Printf("notes of %s pinned", s.Meta.ID)
}

// onFloatDragMove expands the notch into "Stash the notes" as soon as the
// floating notes window is dragged, and highlights its background when close
// enough to the notch to stash.
func (a *App) onFloatDragMove(cx, cy, winTop int32) {
	if a.notch == nil || a.pinnedNotes == "" {
		return
	}
	inZone := a.notch.InStashZone(cx, cy, winTop)
	if !a.stashDragging || inZone != a.stashReady {
		a.stashDragging = true
		a.stashReady = inZone
		a.syncNotch()
	}
}

// onFloatDragEnd stashes the floating notes window into the notch when dropped
// in the top drop zone, or restores the notch otherwise.
func (a *App) onFloatDragEnd(cx, cy, winTop int32) bool {
	if a.notch == nil || a.pinnedNotes == "" {
		a.stashDragging = false
		a.stashReady = false
		return false
	}
	inZone := a.notch.InStashZone(cx, cy, winTop)
	wasDragging := a.stashDragging
	a.stashDragging = false
	a.stashReady = false
	if inZone {
		a.stashNotes(a.pinnedNotes)
		return true
	}
	if wasDragging {
		a.syncNotchCompact()
	}
	return false
}

// stashNotes hides the floating notes window and keeps a grab handle in the
// notch so the user can pull the notes back out at any time.
func (a *App) stashNotes(id string) {
	if id == "" {
		return
	}
	a.saveNotes(id)
	a.pinnedNotes = ""
	a.stashedNotes = id
	if a.notesFloat != nil {
		a.notesFloat.FadeHide()
	}
	a.syncNotchCompact()
	logx.Printf("notes of %s stashed", id)
}

// unstashNotes restores the floating notes window from the notch, either at
// its pre-stash position (click) or directly under the cursor for a continuous
// pull-out drag.
func (a *App) unstashNotes(cx, cy int32, drag bool) {
	id := a.stashedNotes
	if id == "" {
		return
	}
	s := a.sessionByID(id)
	if s == nil && a.rec != nil && a.rec.sess.Meta.ID == id {
		s = a.rec.sess
	}
	a.stashedNotes = ""
	a.stashDragging = false
	a.stashReady = false
	if s == nil {
		a.syncNotchCompact()
		return
	}
	a.notesFor(s)
	a.pinnedNotes = id
	a.focusFloat = true
	if a.win != nil && a.win.Visible() {
		a.win.Hide()
	}
	a.syncNotchCompact()
	if a.notesFloat != nil {
		if drag {
			a.notesFloat.ShowAtDrag(cx, cy)
		} else {
			a.notesFloat.RestorePreDrag()
			a.notesFloat.ShowNear(0, 0, false)
		}
	}
	logx.Printf("notes of %s unstashed", id)
}

// unpinNotes returns the pinned notes back into the main window on that
// recording's page.
func (a *App) unpinNotes() {
	id := a.pinnedNotes
	if id == "" {
		return
	}
	a.saveNotes(id)
	a.pinnedNotes = ""
	if a.notesFloat != nil {
		a.notesFloat.FadeHide()
	}
	a.page = pageSession + id
	a.focusNotes = id
	a.openWindow()
	logx.Printf("notes of %s unpinned", id)
}

// pinnedNotesNode builds the content of the floating notes window.
func (a *App) pinnedNotesNode() ui.Node {
	if a.pinnedNotes == "" {
		return nil
	}
	s := a.sessionByID(a.pinnedNotes)
	if s == nil {
		if a.rec != nil && a.rec.sess.Meta.ID == a.pinnedNotes {
			s = a.rec.sess
		} else {
			return nil
		}
	}
	ns := a.notesFor(s)
	focus := a.focusFloat
	if focus {
		a.focusFloat = false
	}
	id := s.Meta.ID
	return ui.NotesEditor{
		ID:           "float:" + id,
		Ed:           ns.ed,
		Placeholder:  notesPlaceholder,
		Focus:        focus,
		Toolbar:      true,
		Pinned:       true,
		OnPin:        a.unpinNotes,
		MinH:         140,
		OnChange:     func() { a.notesChanged(id) },
		OnPasteImage: func(img image.Image, files []string) { a.ingestImages(s, img, files) },
	}
}

func (a *App) pinnedNotesFooter() ui.Node {
	s := a.sessionForPasteTarget(true)
	if s == nil {
		return nil
	}
	return a.notesGalleryNode(s, false)
}

// openNotes shows s's page ready to type in (the notch's and Home's Notes
// buttons, Home's recording card and row): a running recording without a
// name starts in its title (Enter or Tab then goes to the notes), otherwise
// the notes, the caret at their end.
func (a *App) openNotes(s *session.Session) {
	if s == nil {
		return
	}
	ns := a.notesFor(s)
	ns.ed.End(true, false)
	title := s.Meta.Title
	if cur := a.sessionByID(s.Meta.ID); cur != nil {
		title = cur.Meta.Title // the list's copy is the one renamed
	}
	if a.isRecording(s) && title == "" {
		a.focusTitle, a.focusNotes = s.Meta.ID, ""
	} else {
		a.focusNotes, a.focusTitle = s.Meta.ID, ""
	}
	a.openPage(pageSession + s.Meta.ID)
}

// isRecording reports whether s is the recording running now.
func (a *App) isRecording(s *session.Session) bool {
	return a.rec != nil && s != nil && a.rec.sess.Dir == s.Dir
}

// notesSection is a recording's notes on its page: the editor in a card,
// with a caption and copy links above it (caption), or alone and taller
// (while the meeting records).
func (a *App) notesSection(s *session.Session, caption bool) []ui.Node {
	id := s.Meta.ID
	ns := a.notesFor(s)
	focus := a.focusNotes == id
	if focus {
		a.focusNotes = "" // asked for once
	}
	var gc *galleryCache
	if a.vaultReady() {
		gc = a.galleryFor(s)
	}
	imgCount := 0
	if gc != nil {
		imgCount = len(gc.images)
	}
	hasText := !ns.ed.Doc.Empty()

	var right ui.Node
	if hasText || imgCount > 0 {
		key := "notes:copy:" + id
		label, glyph := "Copy", ui.GlyphCopy
		if a.copied == key && time.Since(a.copiedAt) < copiedFor {
			label, glyph = "Copied", ui.GlyphCheck
		}
		right = ui.Inset{
			Top: 3,
			Child: ui.MenuButton{
				ID:         key,
				Label:      label,
				Glyph:      glyph,
				Small:      true,
				Chevron:    true,
				AlignRight: true,
				Open:       a.notesCopyMenuOpen,
				OnToggle: func() {
					a.copyMenuOpen = false
					a.notesCopyMenuOpen = !a.notesCopyMenuOpen
					a.invalidate()
				},
				OnClose: func() {
					a.notesCopyMenuOpen = false
					a.invalidate()
				},
				Items: a.notesCopyMenuOptions(s, hasText, gc),
			},
		}
	}
	minH := float32(120)
	if !caption {
		minH = 360
	}
	card := ui.Card{Items: []ui.Node{ui.NotesEditor{ID: "notes:" + id, Ed: ns.ed, Placeholder: notesPlaceholder,
		Focus: focus, Toolbar: true, OnPin: func() { a.pinNotes(s) }, MinH: minH, OnChange: func() { a.notesChanged(id) },
		OnPasteImage: func(img image.Image, files []string) { a.ingestImages(s, img, files) }}}}
	var notesNode ui.Node = card
	if gallery := a.notesGalleryNode(s, true); gallery != nil {
		notesNode = ui.PeekStack{Top: card, Bottom: gallery}
	}
	if !caption {
		return []ui.Node{notesNode}
	}
	return []ui.Node{ui.CaptionRow{Text: "Notes", Right: right}, notesNode}
}

// copyNotes copies all of recording id's notes: Markdown (with HTML for
// apps that paste formatting) or plain text.
func (a *App) copyNotes(id string, markdown bool) {
	a.copyNotesAs(id, markdown, "")
}

type portableNoteImage struct {
	Meta session.NoteImage
	JPEG []byte
}

func (a *App) notesCopyMenuOptions(s *session.Session, hasText bool, gc *galleryCache) []ui.MenuOption {
	id := s.Meta.ID
	key := "notes:copy:" + id
	closeAndCopy := func(fn func()) func() {
		return func() {
			a.notesCopyMenuOpen = false
			fn()
		}
	}
	var items []ui.MenuOption
	if hasText {
		items = append(items,
			ui.MenuOption{Label: "Notes", Heading: true},
			ui.MenuOption{ID: "md", Glyph: ui.GlyphArticle, Label: "Markdown", Detail: "Rich text",
				OnClick: closeAndCopy(func() { a.copyNotesAs(id, true, key) })},
			ui.MenuOption{ID: "text", Glyph: ui.GlyphCopy, Label: "Plain text",
				OnClick: closeAndCopy(func() { a.copyNotesAs(id, false, key) })},
		)
	}
	if gc != nil && len(gc.images) > 0 {
		if hasText {
			items = append(items, ui.MenuOption{Divider: true})
			items = append(items, ui.MenuOption{Label: "With images", Heading: true})
		} else {
			items = append(items, ui.MenuOption{Label: "Images", Heading: true})
		}
		richLabel := "Rich text with images"
		if !hasText {
			richLabel = "Images as rich HTML"
		}
		imgLabel := "Copy image"
		if len(gc.images) > 1 {
			imgLabel = "Copy latest image"
		}
		latestID := gc.images[len(gc.images)-1].ID
		items = append(items,
			ui.MenuOption{ID: "rich-images", Glyph: ui.GlyphNotes, Label: richLabel, Detail: "Word, OneNote",
				OnClick: closeAndCopy(func() { a.copyNotesWithImages(s, false, key) })},
			ui.MenuOption{ID: "md-images", Glyph: ui.GlyphArticle, Label: "Markdown with images", Detail: "Inline images",
				OnClick: closeAndCopy(func() { a.copyNotesWithImages(s, true, key) })},
			ui.MenuOption{ID: "image", Glyph: ui.GlyphCopy, Label: imgLabel, Detail: "PNG / bitmap",
				OnClick: closeAndCopy(func() { a.copyGalleryImage(id, latestID, key) })},
		)
	}
	return items
}

// buildNotesWithImages formats notes plus decrypted portable JPEG images as a
// plain/Markdown string alongside an HTML fragment embedding data:image/jpeg URIs.
func buildNotesWithImages(doc notes.Doc, imgs []portableNoteImage, inlineMD bool) (text, htmlFrag string) {
	var hsb strings.Builder
	hsb.WriteString(doc.HTML())
	var msb strings.Builder
	if inlineMD {
		msb.WriteString(strings.TrimSuffix(doc.Markdown(), "\n"))
	} else {
		msb.WriteString(strings.TrimSuffix(doc.Plain(), "\n"))
	}
	count := 0
	for _, im := range imgs {
		if len(im.JPEG) == 0 {
			continue
		}
		count++
		alt := fmt.Sprintf("Note image %d", count)
		var timeTag string
		if im.Meta.HasTime {
			timeTag = ui.Clock(im.Meta.MeetingAt)
			alt += " (" + timeTag + ")"
		}
		uri := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(im.JPEG)

		hsb.WriteString(`<figure><img src="`)
		hsb.WriteString(uri)
		hsb.WriteString(`" alt="`)
		hsb.WriteString(html.EscapeString(alt))
		hsb.WriteString(`" style="max-width:100%;height:auto;" />`)
		if timeTag != "" {
			hsb.WriteString(`<figcaption>`)
			hsb.WriteString(html.EscapeString(timeTag))
			hsb.WriteString(`</figcaption>`)
		}
		hsb.WriteString(`</figure>`)

		if inlineMD {
			if msb.Len() > 0 {
				msb.WriteString("\n\n")
			}
			msb.WriteString("![")
			msb.WriteString(alt)
			msb.WriteString("](")
			msb.WriteString(uri)
			msb.WriteByte(')')
		}
	}
	if !inlineMD && msb.Len() == 0 && count > 0 {
		if count == 1 {
			msb.WriteString("[1 image]")
		} else {
			fmt.Fprintf(&msb, "[%d images]", count)
		}
	}
	return msb.String(), hsb.String()
}

// copyNotesWithImages decrypts all gallery images for s in memory and places the
// notes together with portable inline images onto the clipboard.
func (a *App) copyNotesWithImages(s *session.Session, inlineMD bool, key string) {
	if s == nil || a.tray == nil {
		return
	}
	id := s.Meta.ID
	ns := a.notesFor(s)
	if ns == nil {
		return
	}
	docSnap := notes.Doc{Blocks: slices.Clone(ns.ed.Doc.Blocks)}
	gc := a.galleryFor(s)
	var metas []session.NoteImage
	if gc != nil {
		metas = slices.Clone(gc.images)
	}
	sessCopy := &session.Session{Dir: s.Dir, Meta: s.Meta}
	hwnd := a.tray.Hwnd()
	go func() {
		imgs := make([]portableNoteImage, 0, len(metas))
		for _, m := range metas {
			jpg, err := sessCopy.ReadImageFullJPEG(m)
			if err != nil {
				logx.Printf("reading portable notes image %s/%s: %v", id, m.ID, err)
				continue
			}
			imgs = append(imgs, portableNoteImage{Meta: m, JPEG: jpg})
		}
		text, frag := buildNotesWithImages(docSnap, imgs, inlineMD)
		if err := ui.SetClipboardRich(hwnd, text, frag); err != nil {
			logx.Printf("copying notes with images: %v", err)
			return
		}
		if key == "" {
			key = "notes:copy:" + id
		}
		if a.tray == nil {
			return
		}
		a.tray.Post(func() {
			a.copied, a.copiedAt = key, time.Now()
			a.invalidate()
			time.AfterFunc(copiedFor, func() {
				if a.tray != nil {
					a.tray.Post(a.invalidate)
				}
			})
		})
	}()
}

// copyNotesAs copies recording id's notes as Markdown (with HTML) or plain text
// and flashes "Copied" on key (defaulting to notes:md:<id> or notes:text:<id>).
func (a *App) copyNotesAs(id string, markdown bool, key string) {
	ns := a.notes[id]
	if ns == nil {
		if s := a.sessionByID(id); s != nil {
			ns = a.notesFor(s)
		}
	}
	if ns == nil || a.tray == nil {
		return
	}
	var err error
	if markdown {
		err = ui.SetClipboardRich(a.tray.Hwnd(), strings.TrimSuffix(ns.ed.Doc.Markdown(), "\n"), ns.ed.Doc.HTML())
	} else {
		err = ui.SetClipboard(a.tray.Hwnd(), strings.TrimSuffix(ns.ed.Doc.Plain(), "\n"))
	}
	if err != nil {
		logx.Printf("copying notes: %v", err)
		return
	}
	if key == "" {
		key = "notes:text:" + id
		if markdown {
			key = "notes:md:" + id
		}
	}
	a.copied, a.copiedAt = key, time.Now()
	a.invalidate()
	time.AfterFunc(copiedFor, func() { a.tray.Post(a.invalidate) })
}
