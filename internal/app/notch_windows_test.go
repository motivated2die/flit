package app

import (
	"strings"
	"testing"
	"time"

	"github.com/motivated2die/flit/internal/calendar"
	"github.com/motivated2die/flit/internal/notes"
	"github.com/motivated2die/flit/internal/session"
	"github.com/motivated2die/flit/internal/ui"
)

func TestUpcomingJoinMeeting(t *testing.T) {
	now := time.Date(2026, 11, 23, 14, 59, 15, 0, time.UTC)
	meetings := []calendar.Meeting{
		{UID: "allday", Title: "Holiday", Start: now.Add(30 * time.Second), End: now.Add(24 * time.Hour), AllDay: true, Link: "https://meet.example/allday"},
		{UID: "nolink", Title: "Coffee", Start: now.Add(30 * time.Second), End: now.Add(30 * time.Minute)},
		{UID: "tooearly", Title: "Later", Start: now.Add(3 * time.Minute), End: now.Add(33 * time.Minute), Link: "https://meet.example/later"},
		{UID: "old", Title: "Started ago", Start: now.Add(-2 * time.Minute), End: now.Add(28 * time.Minute), Link: "https://meet.example/old"},
		{UID: "soon", Title: "Weekly sync", Start: now.Add(45 * time.Second), End: now.Add(30 * time.Minute), Link: "https://meet.example/sync"},
	}

	prompted := map[string]bool{}
	m, ok := upcomingJoinMeeting(meetings, now, prompted)
	if !ok || m.UID != "soon" {
		t.Fatalf("upcomingJoinMeeting = (%q, %v), want (soon, true)", m.UID, ok)
	}

	// Once prompted, the same meeting occurrence is not prompted again.
	prompted[meetingReminderKey(m)] = true
	if m2, ok := upcomingJoinMeeting(meetings, now, prompted); ok {
		t.Fatalf("re-prompted already shown meeting %q", m2.UID)
	}
}

func TestNotchJoinPromptState(t *testing.T) {
	a := &App{dataDir: t.TempDir()}
	m := calendar.Meeting{
		UID:   "m1",
		Title: "Design review",
		Start: time.Now().Add(45 * time.Second),
		End:   time.Now().Add(30 * time.Minute),
		Link:  "https://meet.example/design",
	}
	a.showJoinPrompt(m)
	if a.joinPrompt == nil || a.joinPrompt.UID != "m1" {
		t.Fatalf("joinPrompt = %+v, want m1", a.joinPrompt)
	}
	if a.rec != nil {
		t.Fatal("showJoinPrompt must not start recording")
	}
	a.onNotchButton("join-close")
	if a.joinPrompt != nil {
		t.Fatal("join-close did not clear joinPrompt")
	}
}

func TestNotchJoinPromptFullMinuteAndReadyStaysExpanded(t *testing.T) {
	if joinPromptDuration != time.Minute {
		t.Fatalf("joinPromptDuration = %v, want 1m", joinPromptDuration)
	}
	now := time.Date(2026, 12, 8, 10, 59, 0, 0, time.UTC)
	soon := calendar.Meeting{
		UID:   "m1",
		Title: "Design review",
		Start: now.Add(time.Minute),
		End:   now.Add(31 * time.Minute),
		Link:  "https://meet.example/design",
	}
	v1 := joinPromptView(soon, now)
	if v1.CountFor != time.Minute || v1.AutoHide != time.Minute {
		t.Fatalf("joinPromptView timing = (CountFor=%v, AutoHide=%v), want (1m, 1m)", v1.CountFor, v1.AutoHide)
	}
	if v1.Detail != "starts in 1 min" {
		t.Fatalf("joinPromptView detail at 1m = %q, want 'starts in 1 min'", v1.Detail)
	}
	v2 := joinPromptView(soon, now.Add(50*time.Second))
	if v2.Detail != "starting now" {
		t.Fatalf("joinPromptView detail at 10s = %q, want 'starting now'", v2.Detail)
	}

	rv := readyNotchView(128)
	if rv.Mode != ui.NotchReady || rv.Collapsible || rv.AutoHide != 0 || rv.TitleID != "open" {
		t.Fatalf("unexpected readyNotchView = %+v", rv)
	}
	if len(rv.Buttons) != 2 || rv.Buttons[0].ID != "close" || rv.Buttons[1].ID != "copy" {
		t.Fatalf("unexpected readyNotchView buttons = %+v", rv.Buttons)
	}
	var c ui.Collapser
	c.Expand(now)
	c.StepWithPolicy(now.Add(10*time.Minute), ui.CollapsePolicy{Collapsible: rv.Collapsible, HoverDelay: rv.HoverDelay}, false, false)
	if c.Collapsed {
		t.Fatal("ready notch collapsed even though Collapsible is false")
	}
}

func TestPanelIdleUsesHomeGreeting(t *testing.T) {
	a := &App{dataDir: t.TempDir()}
	a.cfg.FirstName = "Moritz"
	st, ok := a.panelStatus().(ui.VStack)
	if !ok || len(st.Items) == 0 {
		t.Fatalf("unexpected panelStatus node %T", a.panelStatus())
	}
	lbl, ok := st.Items[0].(ui.Label)
	if !ok {
		t.Fatalf("first item %T, want ui.Label", st.Items[0])
	}
	if lbl.Text == "Ready and idle" {
		t.Fatalf("idle panel still shows static %q", lbl.Text)
	}
	if !strings.HasSuffix(lbl.Text, ", Moritz") {
		t.Fatalf("idle panel greeting %q does not include user name", lbl.Text)
	}
}

func TestRecordingNotchHideToggle(t *testing.T) {
	a := &App{dataDir: t.TempDir(), rec: &recording{started: time.Now()}}
	if a.hideRecordingNotch {
		t.Fatal("hideRecordingNotch should default to false")
	}
	a.onNotchButton("notch-hide")
	if !a.hideRecordingNotch {
		t.Fatal("first notch-hide click should enable HideCollapsed")
	}
	a.onNotchButton("notch-hide")
	if a.hideRecordingNotch {
		t.Fatal("second notch-hide click should restore the collapsed capsule")
	}
	a.onNotchButton("notch-hide")
	a.rec = nil
	a.syncNotchState(false)
	if a.hideRecordingNotch {
		t.Fatal("syncNotchState without an active recording should reset hideRecordingNotch")
	}
}

func TestMeetingRowIconsAndStatus(t *testing.T) {
	a := &App{dataDir: t.TempDir()}
	s, err := session.Create(a.dataDir, session.Meta{Title: "Sync", Started: time.Now(), State: session.Transcribing})
	if err != nil {
		t.Fatal(err)
	}

	// Transcribing shows a loading spinner.
	if glyph, spin := a.meetingRowIcon(s); !spin || glyph != "" {
		t.Fatalf("transcribing: (%q, %v), want (\"\", true)", glyph, spin)
	}

	// Transcribed only shows file-signal + "Transcribed".
	s.Meta.State = session.Ready
	if glyph, spin := a.meetingRowIcon(s); spin || glyph != ui.GlyphFileSignal {
		t.Fatalf("transcribed: (%q, %v), want (%q, false)", glyph, spin, ui.GlyphFileSignal)
	}
	if got := a.stateText(s); got != "Transcribed" {
		t.Fatalf("transcribed status = %q, want Transcribed", got)
	}

	// With notes shows file-text + "Transcribed".
	if err := s.SaveNotes(notes.Parse("Action item\n")); err != nil {
		t.Fatal(err)
	}
	if glyph, spin := a.meetingRowIcon(s); spin || glyph != ui.GlyphArticle {
		t.Fatalf("with notes: (%q, %v), want (%q, false)", glyph, spin, ui.GlyphArticle)
	}
	if got := a.stateText(s); got != "Transcribed" {
		t.Fatalf("with notes status = %q, want Transcribed", got)
	}

	// With summary shows file-text-ai + "Summarized".
	if err := s.SaveSummary("## Summary\n\nAll good.\n", session.SummaryInfo{}); err != nil {
		t.Fatal(err)
	}
	if glyph, spin := a.meetingRowIcon(s); spin || glyph != ui.GlyphFileTextAI {
		t.Fatalf("summarized: (%q, %v), want (%q, false)", glyph, spin, ui.GlyphFileTextAI)
	}
	if got := a.stateText(s); got != "Summarized" {
		t.Fatalf("summarized status = %q, want Summarized", got)
	}
}

func TestNavigateBack(t *testing.T) {
	a := testApp(t)
	s := a.sessions[0]

	// Meeting detail page -> Meetings -> Home.
	a.page = pageSession + s.Meta.ID
	a.navigateBack()
	if a.page != pageRecordings {
		t.Fatalf("from meeting detail: got %q, want %q", a.page, pageRecordings)
	}
	a.navigateBack()
	if a.page != pageHome {
		t.Fatalf("from Meetings: got %q, want %q", a.page, pageHome)
	}

	// Active recording page -> Home directly.
	a.rec = &recording{sess: s, started: time.Now()}
	a.page = pageSession + s.Meta.ID
	a.navigateBack()
	if a.page != pageHome {
		t.Fatalf("from active recording: got %q, want %q", a.page, pageHome)
	}
	a.rec = nil

	// Other top-level pages -> Home.
	for _, p := range []string{pageCalendar, pageAudio, pageSettings, pageDebug} {
		a.page = p
		a.navigateBack()
		if a.page != pageHome {
			t.Fatalf("from %q: got %q, want %q", p, a.page, pageHome)
		}
	}
}

func TestUIScaleSetting(t *testing.T) {
	a := testApp(t)
	if got := a.cfg.UIScaleFactor(); got != 1 {
		t.Fatalf("default UIScaleFactor = %v, want 1", got)
	}
	if got := a.uiScaleIndex(); got != 1 {
		t.Fatalf("default uiScaleIndex = %d, want 1 (100%%)", got)
	}
	a.setUIScale(80)
	if got := a.cfg.UIScaleFactor(); got != 0.8 {
		t.Fatalf("80%% UIScaleFactor = %v, want 0.8", got)
	}
	a.setUIScale(110)
	if got := a.cfg.UIScaleFactor(); got != 1.1 {
		t.Fatalf("110%% UIScaleFactor = %v, want 1.1", got)
	}
	a.setUIScale(125)
	if got := a.cfg.UIScaleFactor(); got != 1.25 {
		t.Fatalf("125%% UIScaleFactor = %v, want 1.25", got)
	}
	a.setUIScale(100)
	if a.cfg.UIScale != 0 || a.cfg.UIScaleFactor() != 1 {
		t.Fatalf("reset to 100%%: UIScale=%d factor=%v", a.cfg.UIScale, a.cfg.UIScaleFactor())
	}
}

func TestHomeGreeting(t *testing.T) {
	if len(homeGreetings) < 20 {
		t.Fatalf("only %d greetings, want at least 20", len(homeGreetings))
	}
	// Stable within the same 2-hour local window.
	t1 := time.Date(2026, 11, 23, 14, 5, 0, 0, time.Local)
	t2 := time.Date(2026, 11, 23, 15, 55, 0, 0, time.Local)
	g1 := homeGreeting(t1, "Moritz")
	g2 := homeGreeting(t2, "Moritz")
	if g1 != g2 {
		t.Fatalf("greeting changed within 2-hour window: %q vs %q", g1, g2)
	}
	if !strings.HasSuffix(g1, ", Moritz") {
		t.Fatalf("named greeting = %q, want suffix ', Moritz'", g1)
	}
	anon := homeGreeting(t1, "")
	if !strings.HasSuffix(anon, "!") || strings.Contains(anon, ",") {
		t.Fatalf("unnamed greeting = %q, want '!' without comma", anon)
	}
	// Time-of-day windows are respected.
	for _, g := range homeGreetings {
		if g.text == "Good morning" && g.activeAt(22) {
			t.Fatal("Good morning active at 22:00")
		}
		if g.text == "Good evening" && g.activeAt(8) {
			t.Fatal("Good evening active at 08:00")
		}
		if g.text == "Burning the midnight oil" && g.activeAt(14) {
			t.Fatal("Burning the midnight oil active at 14:00")
		}
	}
}

func TestTrayReadyClearsOnAcknowledge(t *testing.T) {
	a := &App{dataDir: t.TempDir()}
	s, err := session.Create(a.dataDir, session.Meta{Title: "Sync", Started: time.Now(), State: session.Ready})
	if err != nil {
		t.Fatal(err)
	}

	// Ready transcript shows TrayReady dot.
	a.lastReady = s
	if st, _ := a.trayState(); st != ui.TrayReady {
		t.Fatalf("trayState with lastReady = %v, want TrayReady", st)
	}

	// Closing the ready notch clears lastReady and returns trayState to TrayIdle.
	a.onNotchButton("close")
	if a.lastReady != nil {
		t.Fatal("notch close did not clear lastReady")
	}
	if st, _ := a.trayState(); st != ui.TrayIdle {
		t.Fatalf("trayState after notch close = %v, want TrayIdle", st)
	}

	// Opening the recording's page clears lastReady and returns trayState to TrayIdle.
	a.lastReady = s
	a.go_(pageSession + s.Meta.ID)
	if a.lastReady != nil {
		t.Fatal("navigating to session page did not clear lastReady")
	}
	if st, _ := a.trayState(); st != ui.TrayIdle {
		t.Fatalf("trayState after go_ = %v, want TrayIdle", st)
	}

	// isLastReady matches reloaded session copies (different pointer, same Dir/ID).
	a.lastReady = s
	reloaded := &session.Session{Dir: s.Dir, Meta: session.Meta{ID: s.Meta.ID, State: session.Ready}}
	if !a.isLastReady(reloaded) {
		t.Fatal("isLastReady did not match reloaded session copy")
	}

	// Deleting the session clears lastReady and returns trayState to TrayIdle.
	if !a.removeSession(reloaded) {
		t.Fatal("removeSession returned false")
	}
	if a.lastReady != nil {
		t.Fatal("removeSession did not clear lastReady")
	}
	if st, _ := a.trayState(); st != ui.TrayIdle {
		t.Fatalf("trayState after removeSession = %v, want TrayIdle", st)
	}
}
