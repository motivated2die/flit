package ui

import (
	"testing"
)

// TestFillShapeMatchesPolygons: an icon tinted from its cached coverage
// looks as it does filled as polygons, at whole and half pixel places, in
// opaque and translucent colours, also when drawn again from the cache.
func TestFillShapeMatchesPolygons(t *testing.T) {
	const w, h = 160, 60
	draw := func(cached bool) []byte {
		s, err := NewSurface(w, h)
		if err != nil {
			t.Skip(err)
		}
		defer s.Free()
		for pass := 0; pass < 2; pass++ { // the second pass draws from the cache
			p, err := BeginWith(s, col(ColCard))
			if err != nil {
				t.Fatal(err)
			}
			if !cached {
				p.masks = nil
			}
			x := float32(4)
			for _, name := range []string{GlyphUser, GlyphSearch, GlyphPlay, GlyphCopy} {
				for _, k := range []ColorF{col(ColText), RGBA(ColText, 0.45)} {
					DrawIcon(p, name, RectF{x, 4, x + 18, 22}, 18, k)
					p.FillShape("half:"+name, 18, func() [][]PointF { return iconOutline(name, 18) }, x+0.5, 30.5, k)
					x += 19
				}
			}
			if err := p.End(); err != nil {
				t.Fatal(err)
			}
		}
		return append([]byte(nil), s.Bits...)
	}
	direct, masked := draw(false), draw(true)
	var sum, worst int
	for i := range direct {
		d := int(direct[i]) - int(masked[i])
		if d < 0 {
			d = -d
		}
		sum += d
		worst = max(worst, d)
	}
	mean := float64(sum) / float64(len(direct))
	t.Logf("cached vs polygons: mean %.4f, worst %d of 255", mean, worst)
	if mean > 0.5 || worst > 24 {
		t.Fatalf("cached icons differ from polygons: mean %.3f, worst %d of 255", mean, worst)
	}
	var lit int
	for i := 0; i < len(masked); i += 4 {
		if masked[i] != direct[0] || masked[i+1] != direct[1] {
			lit++
		}
	}
	if lit < 500 {
		t.Fatalf("only %d pixels drawn: the icons are missing", lit)
	}
}
