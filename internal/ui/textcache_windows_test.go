package ui

import (
	"fmt"
	"strings"
	"testing"
	"unsafe"
)

// TestTextLayoutCacheMatchesDrawText: text drawn from kept layouts looks
// exactly as DrawText draws it (labels centred and clipped, right-aligned,
// wrapped paragraphs), also from the cache on a second pass.
func TestTextLayoutCacheMatchesDrawText(t *testing.T) {
	const w, h = 420, 220
	para := strings.Repeat("Gerne. Ich habe gestern noch die Zahlen aktualisiert — it looks good for Friday. ", 3)
	draw := func(cached bool) []byte {
		g, err := getD2D()
		if err != nil {
			t.Skip(err)
		}
		s, err := NewSurface(w, h)
		if err != nil {
			t.Skip(err)
		}
		defer s.Free()
		if !cached {
			g.layouts.free()
		}
		for pass := 0; pass < 2; pass++ {
			p, err := BeginWith(s, col(ColCard))
			if err != nil {
				t.Fatal(err)
			}
			if !cached {
				// The old path: DrawText for everything.
				old := g.layouts
				g.layouts = layoutCache{cur: map[layoutKey]*comObj{}}
				defer func() { g.layouts.free(); g.layouts = old }()
				drawTextOld(p, "Weekly sync · 43 min", RectF{4, 4, 160, 26}, fontBody, col(ColText))
				fr := fontSmall
				fr.Right = true
				drawTextOld(p, "12 meetings · 3 voiceprints", RectF{200, 4, 410, 26}, fr, col(ColMuted))
				drawTextOld(p, "A label far too long to fit in its little box", RectF{4, 30, 120, 50}, fontBodySemi, col(ColText))
				paraOld(p, para, RectF{4, 56, 410, 216}, fontBody, col(ColText))
			} else {
				p.Text("Weekly sync · 43 min", RectF{4, 4, 160, 26}, fontBody, col(ColText))
				fr := fontSmall
				fr.Right = true
				p.Text("12 meetings · 3 voiceprints", RectF{200, 4, 410, 26}, fr, col(ColMuted))
				p.Text("A label far too long to fit in its little box", RectF{4, 30, 120, 50}, fontBodySemi, col(ColText))
				p.Paragraph(para, RectF{4, 56, 410, 216}, fontBody, col(ColText))
			}
			if err := p.End(); err != nil {
				t.Fatal(err)
			}
		}
		return append([]byte(nil), s.Bits...)
	}
	old, cached := draw(false), draw(true)
	diff := 0
	for i := range old {
		if old[i] != cached[i] {
			diff++
		}
	}
	if diff != 0 {
		t.Fatalf("%d bytes differ between DrawText and kept layouts", diff)
	}
	// Heights and lines come from the same layouts.
	g, _ := getD2D()
	if hh := g.ParagraphHeight(para, fontBody, 406); hh < 40 || len(g.ParagraphLines(para, fontBody, 406).Lines) < 2 {
		t.Fatalf("height %v", hh)
	}
}

// drawTextOld and paraOld draw as Painter did before layouts were kept.
func drawTextOld(p *Painter, s string, r RectF, f Font, c ColorF) {
	tf, _ := p.g.format(f)
	u := utf16Units(s)
	p.rt.call(rtDrawText, uintptr(unsafe.Pointer(&u[0])), uintptr(len(u)-1), uintptr(unsafe.Pointer(tf)), uintptr(unsafe.Pointer(&r)), p.brush(c), 2, 0)
}

func paraOld(p *Painter, s string, r RectF, f Font, c ColorF) {
	tf, _ := p.g.formatFor(fmtKey{Font: f, wrap: true})
	u := utf16Units(s)
	p.rt.call(rtDrawText, uintptr(unsafe.Pointer(&u[0])), uintptr(len(u)-1), uintptr(unsafe.Pointer(tf)), uintptr(unsafe.Pointer(&r)), p.brush(c), 0, 0)
}

// TestTextLayoutCacheBounded: the cache turns over instead of growing.
func TestTextLayoutCacheBounded(t *testing.T) {
	g, err := getD2D()
	if err != nil {
		t.Skip(err)
	}
	for i := 0; i < 3*layoutsMax; i++ {
		if g.textLayout(fmt.Sprintf("line %d", i), fmtKey{Font: fontBody}, 200, 20) == nil {
			t.Fatal("no layout")
		}
	}
	if n := len(g.layouts.cur) + len(g.layouts.old); n > 2*layoutsMax {
		t.Fatalf("%d layouts kept, want at most %d", n, 2*layoutsMax)
	}
	// Recently used ones survive a turnover.
	a := g.textLayout("keep me", fmtKey{Font: fontBody}, 200, 20)
	for i := 0; i < layoutsMax-1; i++ {
		g.textLayout(fmt.Sprintf("filler %d", i), fmtKey{Font: fontBody}, 200, 20)
	}
	if b := g.textLayout("keep me", fmtKey{Font: fontBody}, 200, 20); a != b {
		t.Fatal("a layout used in the last generation was made again")
	}
}
