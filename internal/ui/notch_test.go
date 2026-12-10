package ui

import (
	"math"
	"strings"
	"testing"
	"time"
)

// fixedMeasure: 7 px per character at scale 1, scaled with the font.
func fixedMeasure(s string, f Font) float32 { return float32(len([]rune(s))) * f.Size * 0.56 }

func TestLayoutPrompt(t *testing.T) {
	v := NotchView{Mode: NotchPrompt, Title: "Teams meeting", Buttons: []NotchButton{{ID: "record", Label: "Transcribe", Primary: true}, {ID: "dismiss", Label: "Not now"}}}
	l := Layout(v, 1, time.Now(), fixedMeasure)
	if len(l.Buttons) != 2 || l.Buttons[0].R >= l.Buttons[1].L || l.Buttons[1].R > l.W {
		t.Fatalf("buttons %+v in width %v", l.Buttons, l.W)
	}
	if l.Title.L <= l.Icon.R || l.Buttons[0].L <= l.Title.R {
		t.Fatalf("overlap: icon %+v title %+v button %+v", l.Icon, l.Title, l.Buttons[0])
	}
	mid := (l.Buttons[1].T + l.Buttons[1].B) / 2
	if id := l.HitButton(l.Buttons[1].L+2, mid); id != "dismiss" {
		t.Fatalf("hit %q", id)
	}
	if id := l.HitButton(l.Title.L+1, mid); id != "" {
		t.Fatalf("title hit as button %q", id)
	}
}

func TestLayoutScales(t *testing.T) {
	v := NotchView{Mode: NotchReady, Title: "Transcript ready", Buttons: []NotchButton{{ID: "copy", Label: "Copy"}}}
	a := Layout(v, 1, time.Now(), fixedMeasure)
	b := Layout(v, 2, time.Now(), fixedMeasure)
	if b.H != 2*a.H || b.W < 1.95*a.W || b.W > 2.05*a.W {
		t.Fatalf("scale 1: %vx%v, scale 2: %vx%v", a.W, a.H, b.W, b.H)
	}
}

func TestRecordingClockAndStop(t *testing.T) {
	start := time.Date(2026, 11, 21, 14, 0, 0, 0, time.UTC)
	v := NotchView{Mode: NotchRecording, Title: "Recording", Since: start, Buttons: []NotchButton{{ID: "stop", Label: "Stop"}}}
	if d := v.DetailText(start.Add(83 * time.Second)); d != "1:23" {
		t.Fatalf("clock %q", d)
	}
	// Stop is always there: opening the notch is the only step.
	plain := Layout(v, 1, start.Add(5*time.Second), fixedMeasure)
	if len(plain.Buttons) != 1 || plain.IDs[0] != "stop" {
		t.Fatalf("buttons %v", plain.IDs)
	}
	if plain.Levels.W() == 0 {
		t.Fatal("no level bars while recording")
	}
	// The clock's width doesn't change from 0:05 to 9:59.
	later := Layout(v, 1, start.Add(599*time.Second), fixedMeasure)
	if later.W != plain.W {
		t.Fatalf("width jumps with the clock: %v → %v", plain.W, later.W)
	}
}

func TestWorkingDetail(t *testing.T) {
	if d := (NotchView{Mode: NotchWorking, Progress: 0.456}).DetailText(time.Now()); d != "46%" {
		t.Fatalf("%q", d)
	}
	if d := (NotchView{Mode: NotchWorking, Progress: -1}).DetailText(time.Now()); d != "" {
		t.Fatalf("indeterminate shows %q", d)
	}
}

func TestEasing(t *testing.T) {
	if EaseOut(0) != 0 || EaseOut(1) != 1 || EaseOut(2) != 1 || EaseOut(0.5) < 0.8 {
		t.Fatal("EaseOut")
	}
	if p := Pulse(0, time.Second); p != 0 {
		t.Fatalf("pulse at 0: %v", p)
	}
	if p := Pulse(500*time.Millisecond, time.Second); p < 0.99 {
		t.Fatalf("pulse at half: %v", p)
	}
}

func TestBounce(t *testing.T) {
	for _, sv := range []float64{notchBounceIn, notchBounceResize} {
		if EaseOutBack(0, sv) != 0 || math.Abs(EaseOutBack(1, sv)-1) > 1e-12 {
			t.Fatalf("s=%v: ends %v, %v", sv, EaseOutBack(0, sv), EaseOutBack(1, sv))
		}
		top := 0.0
		for i := range 101 {
			top = max(top, EaseOutBack(float64(i)/100, sv))
		}
		// Past the end a little, never wildly.
		if top <= 1.01 || top > 1.12 {
			t.Fatalf("s=%v: overshoots to %v", sv, top)
		}
	}
	if Smoothstep(0.3, 0.85, 0.2) != 0 || Smoothstep(0.3, 0.85, 0.9) != 1 || math.Abs(Smoothstep(0.3, 0.85, 0.575)-0.5) > 1e-9 {
		t.Fatal("smoothstep")
	}
}

func TestTitleLink(t *testing.T) {
	measure := func(s string, f Font) float32 { return float32(len(s)) * f.Size * 0.55 }
	v := NotchView{Mode: NotchReady, Title: "Transcript ready", Detail: "52 words", TitleID: "open",
		Buttons: []NotchButton{{ID: "copy", Label: "Copy", Primary: true}}}
	l := Layout(v, 1, time.Now(), measure)
	if l.LinkID != "open" || l.HitButton((l.Title.L+l.Title.R)/2, l.H/2) != "open" || l.HitButton((l.Detail.L+l.Detail.R)/2, l.H/2) != "open" {
		t.Fatalf("title link %+v", l)
	}
	if l.HitButton((l.Buttons[0].L+l.Buttons[0].R)/2, l.H/2) != "copy" {
		t.Fatal("the button lost to the link")
	}
	v.TitleID = ""
	if l := Layout(v, 1, time.Now(), measure); l.HitButton((l.Title.L+l.Title.R)/2, l.H/2) != "" {
		t.Fatal("a title without TitleID is clickable")
	}
}

func TestCollapsedLayout(t *testing.T) {
	for _, sc := range []float32{1, 1.5} {
		plain := CollapsedLayout(sc)
		for _, mode := range []NotchMode{NotchRecording, NotchWorking, NotchReady} {
			l := CollapsedLayoutFor(NotchView{Mode: mode}, sc)
			if l.W != plain.W || l.H != plain.H {
				t.Fatalf("scale %v mode %v: got %vx%v, want %vx%v", sc, mode, l.W, l.H, plain.W, plain.H)
			}
		}
	}
}

func TestCollapser(t *testing.T) {
	t0 := time.Date(2026, 11, 21, 14, 0, 0, 0, time.UTC)
	var c Collapser
	c.Expand(t0)
	// Hovered: stays open however long.
	c.Step(t0.Add(10*time.Second), true, true, false)
	if c.Collapsed {
		t.Fatal("collapsed while hovered")
	}
	// Left alone for 3 s: collapses.
	c.Step(t0.Add(12*time.Second), true, false, false)
	if c.Collapsed {
		t.Fatal("collapsed after 2 s")
	}
	c.Step(t0.Add(13*time.Second), true, false, false)
	if !c.Collapsed {
		t.Fatal("not collapsed after 3 s")
	}
	// A passing pointer doesn't expand it; resting 1 s does.
	at := t0.Add(20 * time.Second)
	if p := c.Step(at, true, false, true); p != 0 || !c.Collapsed {
		t.Fatalf("p %v", p)
	}
	if p := c.Step(at.Add(450*time.Millisecond), true, false, true); p < 0.4 || p > 0.5 || !c.Collapsed {
		t.Fatalf("halfway p %v", p)
	}
	c.Step(at.Add(900*time.Millisecond), true, false, false) // moved away: starts over
	if p := c.Step(at.Add(time.Second), true, false, true); p != 0 {
		t.Fatalf("hover didn't restart: %v", p)
	}
	if p := c.Step(at.Add(1900*time.Millisecond), true, false, true); p < 0.85 || !c.Collapsed {
		t.Fatalf("expanded too early: p %v", p)
	}
	if p := c.Step(at.Add(2*time.Second), true, false, true); p != 1 || c.Collapsed {
		t.Fatalf("not expanded after resting 1 s: p %v", p)
	}
	// Not collapsible (a prompt): never collapses.
	var d Collapser
	d.Expand(t0)
	d.Step(t0.Add(time.Minute), false, false, false)
	if d.Collapsed {
		t.Fatal("a prompt collapsed")
	}
}

func TestCollapserImmediateAndDelayed(t *testing.T) {
	t0 := time.Date(2026, 11, 21, 14, 0, 0, 0, time.UTC)

	// Outside of recording (HoverDelay == 0): hovering on the collapsed capsule
	// expands it immediately without waiting.
	var immediate Collapser
	immediate.Collapse()
	p := immediate.StepWithPolicy(t0, CollapsePolicy{Collapsible: true, HoverDelay: 0}, false, true)
	if p != 1 || immediate.Collapsed {
		t.Fatalf("immediate expand: p=%v collapsed=%v, want 1, false", p, immediate.Collapsed)
	}

	// While recording (HoverDelay == ExpandHover): requires resting for 1 s.
	var delayed Collapser
	delayed.Collapse()
	policy := CollapsePolicy{Collapsible: true, HoverDelay: ExpandHover}
	if p := delayed.StepWithPolicy(t0, policy, false, true); p != 0 || !delayed.Collapsed {
		t.Fatalf("delayed start: p=%v collapsed=%v, want 0, true", p, delayed.Collapsed)
	}
	if p := delayed.StepWithPolicy(t0.Add(500*time.Millisecond), policy, false, true); p < 0.45 || p > 0.55 || !delayed.Collapsed {
		t.Fatalf("delayed half: p=%v collapsed=%v", p, delayed.Collapsed)
	}
	if p := delayed.StepWithPolicy(t0.Add(ExpandHover), policy, false, true); p != 1 || delayed.Collapsed {
		t.Fatalf("delayed done: p=%v collapsed=%v, want 1, false", p, delayed.Collapsed)
	}
}

func TestStashedAndDropLayouts(t *testing.T) {
	now := time.Now()
	drop := Layout(NotchView{Mode: NotchStashDrop, Title: "Stash the notes"}, 1, now, fixedMeasure)
	if drop.H != notchHeight || drop.Title.W() <= 0 {
		t.Fatalf("stash drop layout: %+v", drop)
	}
	dropReady := Layout(NotchView{Mode: NotchStashDrop, Title: "Stash the notes", Highlight: true}, 1, now, fixedMeasure)
	if dropReady.H != notchHeight+notchHighlightGrowH || dropReady.W <= drop.W {
		t.Fatalf("highlighted stash drop layout should grow: normal=%+v ready=%+v", drop, dropReady)
	}
	stashedIdle := Layout(NotchView{Mode: NotchStashed, StashedNotes: true}, 1, now, fixedMeasure)
	if stashedIdle.W != notchStashedW || stashedIdle.H != notchStashedH {
		t.Fatalf("stashed idle layout: %+v", stashedIdle)
	}
	stashedRec := CollapsedLayoutFor(NotchView{Mode: NotchRecording, StashedNotes: true}, 1)
	if stashedRec.W != notchStashedRW || stashedRec.H != notchStashedH {
		t.Fatalf("stashed recording layout: %+v", stashedRec)
	}
}

func TestRecordingChevronAndHideCollapsed(t *testing.T) {
	now := time.Now()
	v := NotchView{
		Mode:          NotchRecording,
		Title:         "Recording",
		Since:         now.Add(-5 * time.Second),
		Collapsible:   true,
		HideCollapsed: true,
		Buttons: []NotchButton{
			{ID: "notes", Label: "Notes"},
			{ID: "stop", Label: "Stop"},
			{ID: "notch-hide", Glyph: GlyphUp},
		},
	}
	l := Layout(v, 1, now, fixedMeasure)
	if len(l.Buttons) != 3 || l.IDs[2] != "notch-hide" || l.Glyphs[2] != GlyphUp {
		t.Fatalf("buttons=%v glyphs=%v", l.IDs, l.Glyphs)
	}
	btn := l.Buttons[2]
	if btn.W() != notchButtonH || btn.H() != notchButtonH {
		t.Fatalf("icon button should be square (%vx%v), got %vx%v", notchButtonH, notchButtonH, btn.W(), btn.H())
	}
	if hit := l.HitButton((btn.L+btn.R)/2, (btn.T+btn.B)/2); hit != "notch-hide" {
		t.Fatalf("hit %q, want notch-hide", hit)
	}

	// HideCollapsed collapses height to 0 (fully hidden), unless notes are stashed.
	hidden := CollapsedLayoutFor(v, 1)
	if hidden.H != 0 {
		t.Fatalf("HideCollapsed height = %v, want 0", hidden.H)
	}
	v.StashedNotes = true
	stashed := CollapsedLayoutFor(v, 1)
	if stashed.H != notchStashedH {
		t.Fatalf("StashedNotes should keep grab handle height %v, got %v", notchStashedH, stashed.H)
	}
}

func TestNotchLayoutFitsLongTitleInsideMaxWidth(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name string
		view NotchView
		last string
	}{
		{
			name: "join-prompt",
			view: NotchView{
				Mode:    NotchPrompt,
				Title:   "Quarterly Engineering Architecture Review & Roadmap Sync with Product",
				Detail:  "starts in 1 min",
				Buttons: []NotchButton{{ID: "join", Label: "Join", Primary: true}, {ID: "join-close", Label: "Close"}},
			},
			last: "join-close",
		},
		{
			name: "countdown-prompt",
			view: NotchView{
				Mode:    NotchPrompt,
				Title:   "Quarterly Engineering Architecture Review detected",
				Detail:  "recording starts automatically",
				Buttons: []NotchButton{{ID: "record", Label: "Record now", Primary: true}, {ID: "dismiss", Label: "Cancel"}},
			},
			last: "dismiss",
		},
		{
			name: "recording-long-title",
			view: NotchView{
				Mode:    NotchRecording,
				Title:   "Very Long Meeting Title That Should Never Push Buttons Out Of The Notch",
				Since:   now.Add(-42 * time.Second),
				Buttons: []NotchButton{{ID: "notes", Label: "Notes"}, {ID: "stop", Label: "Stop"}, {ID: "notch-hide", Glyph: GlyphUp}},
			},
			last: "notch-hide",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := Layout(tc.view, 1, now, fixedMeasure)
			if l.W > notchMaxW {
				t.Fatalf("width %.1f exceeds notchMaxW %d", l.W, notchMaxW)
			}
			lastBtn := l.Buttons[len(l.Buttons)-1]
			if lastBtn.R > l.W {
				t.Fatalf("last button %q right edge %.1f overflows capsule width %.1f", tc.last, lastBtn.R, l.W)
			}
			if hit := l.HitButton((lastBtn.L+lastBtn.R)/2, (lastBtn.T+lastBtn.B)/2); hit != tc.last {
				t.Fatalf("hit %q, want %q", hit, tc.last)
			}
			if !strings.HasSuffix(l.TitleText, "…") {
				t.Fatalf("expected truncated title with ellipsis, got %q", l.TitleText)
			}
		})
	}
}

func TestNotchRecordingLevelBarMuteHits(t *testing.T) {
	now := time.Now()
	v := NotchView{
		Mode:    NotchRecording,
		Title:   "Recording",
		Since:   now.Add(-10 * time.Second),
		Buttons: []NotchButton{{ID: "notes", Label: "Notes"}, {ID: "stop", Label: "Stop"}},
	}
	l := Layout(v, 1, now, fixedMeasure)
	if l.LevelHits[0].W() <= 0 || l.LevelHits[1].W() <= 0 {
		t.Fatalf("expected level mute hit rects, got %+v", l.LevelHits)
	}
	me := l.LevelHits[0]
	them := l.LevelHits[1]
	if hit := l.HitButton((me.L+me.R)/2, (me.T+me.B)/2); hit != "mute-me" {
		t.Fatalf("left bar hit %q, want mute-me", hit)
	}
	if hit := l.HitButton((them.L+them.R)/2, (them.T+them.B)/2); hit != "mute-them" {
		t.Fatalf("right bar hit %q, want mute-them", hit)
	}
}

func TestNotchStashZone(t *testing.T) {
	type tc struct {
		name           string
		workL          int32
		workT          int32
		workR          int32
		scale          float32
		aboveScale     float32
		cx, cy, winTop int32
		want           bool
	}
	cases := []tc{
		// Primary 1920x1080 @ 1x
		{"primary-capsule-center", 0, 0, 1920, 1, 1, 960, 17, -13, true},
		{"primary-below-near", 0, 0, 1920, 1, 1, 960, 64, 34, true},
		{"primary-below-edge", 0, 0, 1920, 1, 1, 960, 70, 40, true},
		{"primary-below-outside", 0, 0, 1920, 1, 1, 960, 75, 45, false},
		{"primary-mid-screen", 0, 0, 1920, 1, 1, 960, 300, 270, false},
		{"primary-right-handle", 0, 0, 1920, 1, 1, 960 + 155, 20, -10, true},
		{"primary-far-left-top", 0, 0, 1920, 1, 1, 200, 10, -20, false},
		{"primary-far-right-top", 0, 0, 1920, 1, 1, 1720, 10, -20, false},
		{"ultrawide-side-top", 0, 0, 3440, 1, 1, 1720 + 500, 10, -20, false},

		// Secondary monitor stacked above primary (y < 0)
		{"upper-overshoot-pocket", 0, 0, 1920, 1, 1, 960, -20, -50, true},
		{"upper-overshoot-boundary", 0, 0, 1920, 1, 1, 960, -56, -86, true},
		{"upper-past-overshoot", 0, 0, 1920, 1, 1, 960, -57, -87, false},
		{"upper-mid-screen", 0, 0, 1920, 1, 1, 960, -300, -330, false},
		{"upper-top-screen", 0, 0, 1920, 1, 1, 960, -900, -930, false},
		{"upper-seam-left", 0, 0, 1920, 1, 1, 400, -10, -40, false},
		{"upper-seam-right", 0, 0, 1920, 1, 1, 1520, -10, -40, false},
		{"upper-diagonal-inside", 0, 0, 1920, 1, 1, 960 + 120, -30, -60, true},
		{"upper-diagonal-outside", 0, 0, 1920, 1, 1, 960 + 190, -45, -75, false},

		// Mixed DPI stacked monitors
		{"mixed-4k-primary-1080p-upper-inside", 0, 0, 3840, 2, 1, 1920, -50, -80, true},
		{"mixed-4k-primary-1080p-upper-outside", 0, 0, 3840, 2, 1, 1920, -65, -95, false},
		{"mixed-1080p-primary-4k-upper-inside", 0, 0, 1920, 1, 2, 960, -100, -140, true},
		{"mixed-1080p-primary-4k-upper-outside", 0, 0, 1920, 1, 2, 960, -120, -160, false},

		// Primary top-docked taskbar (workT = 40)
		{"top-taskbar-inside", 0, 40, 1920, 1, 1, 960, 10, -20, true},
		{"top-taskbar-upper-monitor", 0, 40, 1920, 1, 1, 960, -25, -55, false},

		// Window-top-edge primary fallback
		{"wintop-fallback-inside", 0, 0, 1920, 1, 1, 960, 82, 6, true},
		{"wintop-fallback-cursor-too-low", 0, 0, 1920, 1, 1, 960, 120, 6, false},
		{"wintop-fallback-upper-monitor", 0, 0, 1920, 1, 1, 960, -80, 0, false},

		// Empty / invalid work rect
		{"empty-work-rect", 0, 0, 0, 1, 1, 0, 0, 0, false},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := inNotchStashZone(c.workL, c.workT, c.workR, c.scale, c.aboveScale, c.cx, c.cy, c.winTop)
			if got != c.want {
				t.Fatalf("inNotchStashZone(work=[%d,%d,%d], scale=%.2f, aboveScale=%.2f, cx=%d, cy=%d, winTop=%d) = %v, want %v",
					c.workL, c.workT, c.workR, c.scale, c.aboveScale, c.cx, c.cy, c.winTop, got, c.want)
			}
		})
	}
}
