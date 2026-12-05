package app

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/motivated2die/flit/internal/capture"
	"github.com/motivated2die/flit/internal/detect"
	"github.com/motivated2die/flit/internal/session"
	"github.com/motivated2die/flit/internal/ui"
)

// startHarness runs recording starts as the app does, with the devices
// faked: each start blocks until the test lets it open (or fail), and work
// posted back to the UI thread runs when the test pumps it.
type startHarness struct {
	a       *App
	posted  []func()
	release chan error // what the next opening returns: nil opens it
	opened  []*capture.Recording
	pump    func() // runs what was posted to the UI thread
}

func newStartHarness(t *testing.T, a *App) *startHarness {
	t.Helper()
	h := &startHarness{a: a, release: make(chan error)}
	posted := make(chan func(), 16)
	a.poster = func(fn func()) { posted <- fn }
	a.devs.names = map[string]string{} // no device enumeration in tests
	old := recordAudio
	recordAudio = func(dir, meFile, themFile string, mic, them capture.Source, _ func(capture.Event)) (*capture.Recording, error) {
		if err := <-h.release; err != nil {
			return nil, err
		}
		r := &capture.Recording{MeSource: mic, ThemSource: them}
		h.opened = append(h.opened, r)
		return r, nil
	}
	t.Cleanup(func() {
		recordAudio = old
		a.rec = nil // its fake recording has nothing to stop
	})
	h.pump = func() { // until nothing more comes for a while, as background work settles
		for {
			select {
			case fn := <-posted:
				fn()
			case <-time.After(300 * time.Millisecond):
				return
			}
		}
	}
	return h
}

// open lets the start in progress open (err nil) or fail, and runs what it
// posts back.
func (h *startHarness) open(err error) {
	h.release <- err
	h.pump()
}

func (h *startHarness) dirs(t *testing.T) int {
	t.Helper()
	ents, _ := os.ReadDir(session.Root(h.a.dataDir))
	return len(ents)
}

// homeSplit is the home page's split button as built now.
func homeSplit(t *testing.T, a *App) ui.SplitAction {
	t.Helper()
	for _, n := range a.homeActions() {
		if s, ok := n.(ui.SplitAction); ok {
			return s
		}
	}
	t.Fatal("no split button on Home")
	return ui.SplitAction{}
}

// TestStartRecordingShowsAtOnce: the click shows the recording at once,
// Transcribe and the trash included, and nothing on Home changes when the
// devices have opened: the controls move once, from the click.
func TestStartRecordingShowsAtOnce(t *testing.T) {
	a := testApp(t)
	h := newStartHarness(t, a)
	before := h.dirs(t)

	a.startRecording(nil)
	if a.starting == nil || a.rec != nil {
		t.Fatal("the click should start, not finish, starting")
	}
	sp, status := homeSplit(t, a), a.homeStatus()
	if sp.State != ui.SplitLive {
		t.Fatalf("while starting: state %v, want recording", sp.State)
	}
	f := a.frame()
	if a.liveCard() == nil || !f.Live || f.Status == "" || f.Status[:9] != "Recording" {
		t.Fatalf("while starting the window should show the recording: card %v, live %v, status %q", a.liveCard() != nil, f.Live, f.Status)
	}
	a.startRecording(nil) // a second click while it starts does nothing
	h.open(nil)
	if a.rec == nil || a.starting != nil {
		t.Fatal("not recording after the devices opened")
	}
	if len(h.opened) != 1 {
		t.Fatalf("%d recordings opened, want 1", len(h.opened))
	}
	if after := homeSplit(t, a); after.State != sp.State || a.homeStatus() != status {
		t.Fatalf("Home changed when the devices opened: %v %q -> %v %q", sp.State, status, after.State, a.homeStatus())
	}
	if f := a.frame(); a.liveCard() == nil || !f.Live || f.Status[:9] != "Recording" {
		t.Fatal("the recording card, live dot or sidebar line changed when the devices opened")
	}
	if h.dirs(t) != before+1 {
		t.Fatal("no session folder for the recording")
	}
	if a.rec.sess.Meta.ThemSource == "" || len(a.rec.sess.Meta.Devices) == 0 {
		t.Fatalf("the session wasn't completed off the UI thread: %+v", a.rec.sess.Meta)
	}
}

// TestStopBeforeStarted: Transcribe before the devices opened lets go of
// the start (nothing was recorded), at once.
func TestStopBeforeStarted(t *testing.T) {
	a := testApp(t)
	h := newStartHarness(t, a)
	before := h.dirs(t)
	a.startRecording(nil)
	homeSplit(t, a).OnRight()
	if a.starting != nil || homeSplit(t, a).State != ui.SplitIdle {
		t.Fatal("Transcribe while starting should let go of it at once")
	}
	h.open(nil)
	if a.rec != nil || h.dirs(t) != before {
		t.Fatal("a start stopped before it began was kept")
	}
}

// TestStopReturnsAtOnce: Transcribe takes the recording off the window at
// once; the session is saved as recorded once its files are closed.
func TestStopReturnsAtOnce(t *testing.T) {
	a := testApp(t)
	h := newStartHarness(t, a)
	a.startRecording(nil)
	h.open(nil)
	s := a.rec.sess
	a.stopRecording()
	if a.rec != nil || homeSplit(t, a).State != ui.SplitIdle {
		t.Fatal("stopping should show at once")
	}
	h.pump()
	saved, err := session.Load(s.Dir)
	if err != nil || saved.Meta.State != session.Recorded || saved.Meta.Ended.IsZero() {
		t.Fatalf("not saved as recorded: %+v %v", saved, err)
	}
}

// TestDiscardRunningRecording: discarding a recording deletes its folder
// once its files are closed.
func TestDiscardRunningRecording(t *testing.T) {
	a := testApp(t)
	h := newStartHarness(t, a)
	before := h.dirs(t)
	a.startRecording(nil)
	h.open(nil)
	homeSplit(t, a).OnLeft()
	homeSplit(t, a).OnConfirm()
	if a.rec != nil {
		t.Fatal("still recording after discarding")
	}
	h.pump()
	if h.dirs(t) != before {
		t.Fatal("the discarded recording's folder is still there")
	}
}

// TestDiscardWhileStarting: the trash and its confirmation work while the
// recording starts; the window goes back at once, and what the start
// opens afterwards is stopped and deleted.
func TestDiscardWhileStarting(t *testing.T) {
	a := testApp(t)
	h := newStartHarness(t, a)
	before := h.dirs(t)

	a.startRecording(nil)
	sp := homeSplit(t, a)
	sp.OnLeft()
	if sp := homeSplit(t, a); sp.State != ui.SplitConfirm {
		t.Fatalf("the trash while starting: state %v, want the confirmation", sp.State)
	}
	homeSplit(t, a).OnConfirm()
	if a.starting != nil || a.rec != nil {
		t.Fatal("discarding should let go of the start at once")
	}
	if sp := homeSplit(t, a); sp.State != ui.SplitIdle {
		t.Fatalf("after discarding: state %v, want Start recording", sp.State)
	}
	h.open(nil) // the devices open after all
	if a.rec != nil {
		t.Fatal("a discarded start became a recording")
	}
	if h.dirs(t) != before {
		t.Fatal("the discarded recording's folder was left behind")
	}
	// Starting again works.
	a.startRecording(nil)
	h.open(nil)
	if a.rec == nil {
		t.Fatal("couldn't start again after discarding")
	}
}

// TestStartFails: a device that won't open takes the button back to Start
// recording, says why, and leaves no folder.
func TestStartFails(t *testing.T) {
	a := testApp(t)
	h := newStartHarness(t, a)
	before := h.dirs(t)
	a.startRecording(nil)
	homeSplit(t, a).OnLeft() // even mid-confirmation
	h.open(errors.New("microphone: device in use"))
	if a.rec != nil || a.starting != nil || a.failed == nil {
		t.Fatalf("after failing: rec %v starting %v failed %v", a.rec, a.starting, a.failed)
	}
	if sp := homeSplit(t, a); sp.State != ui.SplitIdle {
		t.Fatalf("after failing: state %v, want Start recording", sp.State)
	}
	if a.confirm != "" {
		t.Fatal("a confirmation outlived the start it was for")
	}
	if h.dirs(t) != before {
		t.Fatal("a failed start left its folder")
	}
}

// TestMeetingEndsWhileStarting: a detected meeting that ends before its
// recording started is not recorded.
func TestMeetingEndsWhileStarting(t *testing.T) {
	a := testApp(t)
	h := newStartHarness(t, a)
	before := h.dirs(t)
	c := detect.Candidate{Provider: "zoom", Target: 4242, Title: "Zoom Meeting"}
	a.detected = &c
	a.startRecording(&c)
	a.onMeeting(detect.Event{Kind: detect.Started, Candidate: detect.Candidate{Provider: "teams"}})
	if a.detected == nil || a.detected.Provider != "zoom" {
		t.Fatal("another meeting's start replaced the one being recorded")
	}
	a.onMeeting(detect.Event{Kind: detect.Ended, Candidate: c})
	if a.starting != nil {
		t.Fatal("still starting after the meeting ended")
	}
	h.open(nil)
	if a.rec != nil || h.dirs(t) != before {
		t.Fatal("recorded a meeting that had ended")
	}
}

// TestRecordCalendarMeetingAsync: recording from the calendar names the
// recording after the meeting once it runs.
func TestRecordCalendarMeetingAsync(t *testing.T) {
	a := calendarApp(t)
	h := newStartHarness(t, a)
	m := a.cal.status.Meetings[0]
	a.recordMeeting(m)
	if a.page != pageHome || a.starting == nil {
		t.Fatal("should show Home with the recording starting")
	}
	h.open(nil)
	if a.rec == nil || a.rec.sess.Meta.Meeting == nil || a.rec.sess.Meta.Meeting.Title != m.Title {
		t.Fatalf("not named after the meeting: %+v", a.rec)
	}
}
