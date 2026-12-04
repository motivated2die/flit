package app

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/motivated2die/flit/internal/config"
	"github.com/motivated2die/flit/internal/session"
	"github.com/motivated2die/flit/internal/speakerid"
	"github.com/motivated2die/flit/internal/transcript"
	"github.com/motivated2die/flit/internal/ui"
	"github.com/motivated2die/flit/internal/vault"
)

// Frame benchmarks: the window's work per frame (Build, layout, paint) on
// pages with a lot in them, with mock data like a real data folder's
// (encrypted at rest, people tagged across meetings, a long transcript).
//
//	go test ./internal/app -run '^$' -bench Frame -benchtime 50x
//
// Results and how to read them: docs/research/window-rendering.md.

// perfData sizes a mock data folder.
type perfData struct {
	people, sessions int
	paras            int // paragraphs in the long transcript (the newest session)
	encrypt          bool
}

var perfFirst = []string{"Anna", "Ben", "Clara", "David", "Elena", "Felix", "Greta", "Hannes", "Ida", "Jonas", "Klara", "Lukas", "Mia", "Noah", "Olivia", "Paul", "Rosa", "Simon", "Tara", "Viktor"}
var perfLast = []string{"Schmidt", "Weber", "Fischer", "Wagner", "Becker", "Hoffmann", "Koch", "Richter", "Klein", "Wolf", "Neumann", "Braun"}
var perfWords = strings.Fields("we should look at the release plan again because the installer still has two open points and the numbers from last week look good for friday " +
	"I think the customer wants a clear answer on pricing before the next review so let us prepare a short summary with the risks and what we need from them " +
	"the team agreed to move the migration to next sprint while support keeps an eye on the tickets that came in after the update")

// perfSentence is n words of plausible meeting talk.
func perfSentence(r *rand.Rand, n int) string {
	w := make([]string, n)
	for i := range w {
		w[i] = perfWords[r.Intn(len(perfWords))]
	}
	s := strings.Join(w, " ")
	return strings.ToUpper(s[:1]) + s[1:] + "."
}

// perfApp makes an App over a mock data folder: d.people known people with
// a voiceprint each, d.sessions ready meetings each with three named remote
// speakers tagged to people (confirmed), the newest with a d.paras-paragraph
// transcript and the rest with 30.
func perfApp(tb testing.TB, d perfData) *App {
	tb.Helper()
	dir := tb.TempDir()
	if d.encrypt {
		p, err := vault.PrepareNew()
		if err != nil {
			tb.Fatal(err)
		}
		v, err := p.Commit(dir)
		if err != nil {
			tb.Skipf("no vault here: %v", err)
		}
		unreg := vault.RegisterDir(dir, v)
		tb.Cleanup(func() { unreg(); v.Close() })
	}
	a := &App{dataDir: dir, cfg: config.Default(), dismissed: map[string]bool{}, previews: map[string]string{}, page: pageHome}
	a.cfg.SetupComplete = true
	a.cfg.SpeakerVoices = true
	r := rand.New(rand.NewSource(1))

	lib := speakerid.NewLibrary()
	var ids []string
	for i := 0; len(ids) < d.people; i++ {
		name := perfFirst[i%len(perfFirst)] + " " + perfLast[(i/len(perfFirst)+i)%len(perfLast)]
		if i >= len(perfFirst)*len(perfLast) {
			name += fmt.Sprintf(" %d", i)
		}
		p, err := lib.AddPerson(name, false)
		if err != nil {
			continue
		}
		p.Fingerprints = []speakerid.Fingerprint{{ID: fmt.Sprintf("fp%d", i), ModelID: "m", Vector: make([]float32, 192), SpeechSec: 42, CreatedAt: time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)}}
		ids = append(ids, p.ID)
	}
	a.people = lib
	a.savePeople()

	start := time.Date(2026, 11, 30, 9, 0, 0, 0, time.Local)
	for i := 0; i < d.sessions; i++ {
		paras := 30
		if i == 0 {
			paras = d.paras
		}
		at := start.Add(-time.Duration(i) * 26 * time.Hour)
		m := session.Meta{Provider: "teams", Title: fmt.Sprintf("Weekly sync %d", i+1), Language: "en", Started: at, Ended: at.Add(time.Duration(paras) * 20 * time.Second), State: session.Ready, Speakers: 3}
		s, err := session.Create(dir, m)
		if err != nil {
			tb.Fatal(err)
		}
		var segs []transcript.Segment
		for k := 0; k < paras; k++ {
			seg := transcript.Segment{Start: time.Duration(k) * 20 * time.Second, End: time.Duration(k)*20*time.Second + 15*time.Second, Text: perfSentence(r, 25+r.Intn(30))}
			if k%4 == 0 {
				seg.Track = transcript.Me
			} else {
				seg.Track, seg.Speaker = transcript.Them, k%4
			}
			segs = append(segs, seg)
		}
		b, _ := json.Marshal(session.Result{Segments: segs})
		if err := vault.WriteFileAtomic(s.Path(session.TranscriptJSON), b); err != nil {
			tb.Fatal(err)
		}
		n := transcript.Names{Speakers: map[int]string{}, Meta: map[string]transcript.SpeakerMeta{}}
		for k := 1; k <= 3 && len(ids) > 0; k++ {
			pid := ids[(i*3+k)%len(ids)]
			n.Speakers[k] = lib.ByID(pid).Name
			n.Meta[transcript.SlotKey(transcript.Them, k)] = transcript.SpeakerMeta{PersonID: pid, Confirmed: true}
		}
		if err := s.SetNames(n); err != nil {
			tb.Fatal(err)
		}
	}
	a.reloadSessions()
	return a
}

// perfScene is a page as the user would have it.
type perfScene struct {
	name  string
	setup func(a *App)
}

func perfScenes(a *App) []perfScene {
	long := a.sessions[0].Meta.ID
	return []perfScene{
		{"home", func(a *App) { a.page = pageHome }},
		{"people", func(a *App) { a.page = pagePeople }},
		{"people-search", func(a *App) { a.page, a.peopleSearch = pagePeople, "an" }},
		{"recordings", func(a *App) { a.page = pageRecordings }},
		{"recordings-search", func(a *App) { a.page, a.search = pageRecordings, "anna" }},
		{"session", func(a *App) { a.page = pageSession + long }},
		{"session-search", func(a *App) { a.page, a.tsQuery = pageSession+long, "release" }},
	}
}

// frameOf builds a's frame as the main window does.
func frameOf(a *App) ui.Frame {
	f := a.frame()
	f.Caption = true
	return f
}

// BenchmarkFrame scrolls each page 40 px a frame (wrapping at its end), as
// a wheel turn does, and reports Build, layout and paint per frame. It runs
// at 960×660 at 150% (a common laptop) over 40 people and 120 encrypted
// meetings, the newest 400 paragraphs long. Painting goes to a hidden
// window's hardware target as the window's does (gpu: the CPU's part of
// the frame), and to the software target (cpu: everything on the CPU, as
// the fallback and the notch draw).
func BenchmarkFrame(b *testing.B) {
	a := perfApp(b, perfData{people: 40, sessions: 120, paras: 400, encrypt: true})
	for _, sc := range perfScenes(a) {
		for _, target := range []string{"gpu", "cpu"} {
			b.Run(sc.name+"/"+target, func(b *testing.B) {
				runtime.LockOSThread()
				defer runtime.UnlockOSThread()
				a.page, a.peopleSearch, a.search, a.tsQuery = pageHome, "", "", ""
				sc.setup(a)
				fb, err := ui.NewFrameBench(1440, 990, 1.5)
				if err != nil {
					b.Skip(err)
				}
				defer fb.Free()
				if target == "gpu" {
					if err := fb.UseWindow(); err != nil {
						b.Skip(err)
					}
				}
				benchScroll(b, a, fb)
			})
		}
	}
}

// benchScroll runs b.N frames of a's page on fb, scrolling as it goes, and
// reports each phase's mean and the frame time's 99th percentile and
// maximum. FLIT_BENCH_SLOW=ms logs the phases of frames slower than that.
func benchScroll(b *testing.B, a *App, fb *ui.FrameBench) {
	id := ui.FrameScrollID(a.page)
	var build, layout, paint, end time.Duration
	var frames []time.Duration
	slow, _ := strconv.ParseFloat(os.Getenv("FLIT_BENCH_SLOW"), 64)
	frame := func(i int) {
		t0 := time.Now()
		f := frameOf(a)
		bt := time.Since(t0)
		ft, c, err := fb.Frame(f, time.Now())
		if err != nil {
			b.Fatal(err)
		}
		build, layout, paint, end = build+bt, layout+ft.Layout, paint+ft.Paint, end+ft.End
		total := bt + ft.Layout + ft.Paint + ft.End
		frames = append(frames, total)
		if slow > 0 && total > time.Duration(slow*float64(time.Millisecond)) {
			b.Logf("frame %d at %.0f px: build %v layout %v paint %v end %v", i, fb.Scroll[id], bt, ft.Layout, ft.Paint, ft.End)
		}
		if m := ui.MaxScroll(c, id); m > 0 {
			fb.Scroll[id] += 60 // 40 logical px at 150%
			if fb.Scroll[id] > m {
				fb.Scroll[id] = 0
			}
		}
	}
	frame(-1) // caches warm, as after the page's first frame
	build, layout, paint, end, frames = 0, 0, 0, 0, nil
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		frame(i)
	}
	n := float64(b.N)
	ms := func(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }
	b.ReportMetric(ms(build)/n, "build-ms")
	b.ReportMetric(ms(layout)/n, "layout-ms")
	b.ReportMetric(ms(paint)/n, "paint-ms")
	b.ReportMetric(ms(end)/n, "end-ms")
	sort.Slice(frames, func(i, j int) bool { return frames[i] < frames[j] })
	b.ReportMetric(ms(frames[len(frames)*99/100]), "p99-ms")
	b.ReportMetric(ms(frames[len(frames)-1]), "max-ms")
}

// BenchmarkNavigate switches page on every frame (Home, Meetings, People,
// Calendar, Settings, a long recording, Audio's neighbour Debug), as
// clicking through the sidebar does, on one hardware target kept between
// frames as the window's is. The first pass over each page is not timed.
// click-ms is what navigating does before the frame (go_); p50/p99/max are
// the click and the frame together.
func BenchmarkNavigate(b *testing.B) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	a := perfApp(b, perfData{people: 40, sessions: 120, paras: 400, encrypt: true})
	pages := []string{pageHome, pageRecordings, pagePeople, pageCalendar, pageSettings, pageSession + a.sessions[0].Meta.ID, pageDebug}
	fb, err := ui.NewFrameBench(1440, 990, 1.5)
	if err != nil {
		b.Skip(err)
	}
	defer fb.Free()
	if err := fb.UseWindow(); err != nil {
		b.Skip(err)
	}
	// Work posted back from other goroutines runs between frames, as the
	// window's message loop runs it.
	posted := make(chan func(), 64)
	a.poster = func(fn func()) { posted <- fn }
	var frames []time.Duration
	var nav time.Duration
	frame := func(i int) {
		for more := true; more; {
			select {
			case fn := <-posted:
				fn()
			default:
				more = false
			}
		}
		t0 := time.Now()
		a.go_(pages[i%len(pages)]) // the click, on the UI thread before the frame
		t1 := time.Now()
		f := frameOf(a)
		_, _, err := fb.Frame(f, time.Now())
		if err != nil {
			b.Fatal(err)
		}
		nav += t1.Sub(t0)
		frames = append(frames, time.Since(t0))
	}
	for i := range pages {
		frame(i)
	}
	frames, nav = nil, 0
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		frame(i)
	}
	sort.Slice(frames, func(i, j int) bool { return frames[i] < frames[j] })
	ms := func(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }
	b.ReportMetric(ms(nav)/float64(b.N), "click-ms")
	b.ReportMetric(ms(frames[len(frames)/2]), "p50-ms")
	b.ReportMetric(ms(frames[len(frames)*99/100]), "p99-ms")
	b.ReportMetric(ms(frames[len(frames)-1]), "max-ms")
}

// TestFramesReadNothingFromDisk: once a page has been shown, its frames
// (each wheel step, hover change and animation frame rebuilds it) read no
// files. A read costs about 80 µs with decryption; a 120 Hz frame has 8.3 ms.
func TestFramesReadNothingFromDisk(t *testing.T) {
	a := perfApp(t, perfData{people: 6, sessions: 8, paras: 40, encrypt: true})
	m, err := ui.D2DMetrics()
	if err != nil {
		t.Skip(err)
	}
	for _, sc := range perfScenes(a) {
		a.page, a.peopleSearch, a.search, a.tsQuery = pageHome, "", "", ""
		sc.setup(a)
		lay := func() {
			c := ui.NewCtx(1, m, time.Now(), "", "", nil)
			frameOf(a).Layout(c, 960, 660)
		}
		lay() // the first frame may load what the page shows
		before := vault.ReadFileCalls()
		for i := 0; i < 3; i++ {
			lay()
		}
		if n := vault.ReadFileCalls() - before; n != 0 {
			t.Errorf("%s: 3 frames read %d files", sc.name, n)
		}
	}
}

// TestPerfAppData checks the mock data looks like a real folder's: every
// meeting has its people, and they are found from the People page.
func TestPerfAppData(t *testing.T) {
	a := perfApp(t, perfData{people: 5, sessions: 6, paras: 12, encrypt: true})
	if len(a.sessions) != 6 || len(a.peopleLib().People) != 5 {
		t.Fatalf("got %d sessions, %d people", len(a.sessions), len(a.peopleLib().People))
	}
	raw, err := os.ReadFile(a.sessions[0].Path(session.SpeakersFile))
	if err != nil || !vault.IsEncryptedHeader(raw) {
		t.Fatalf("speakers.json not encrypted: %v", err)
	}
	var total int
	var counts []int
	for _, p := range a.peopleLib().People {
		n := len(a.personMeetings(p.ID))
		counts = append(counts, n)
		total += n
	}
	sort.Ints(counts)
	if total != 6*3 || counts[0] == 0 {
		t.Fatalf("meetings per person %v (total %d), want 18 spread over everyone", counts, total)
	}
}

// TestLiveScroll scrolls real pages in a real window: the window's own
// message handling, VSync pacing and hardware target, with wheel turns
// posted as Windows posts them, and reports the window's frame statistics
// (UI-thread time per frame, frames more than 1.5 refreshes apart while
// scrolling). It shows a window, so it runs only with FLIT_UI_LIVE=1:
//
//	FLIT_UI_LIVE=1 go test ./internal/app -run TestLiveScroll -v
func TestLiveScroll(t *testing.T) {
	if os.Getenv("FLIT_UI_LIVE") == "" {
		t.Skip("shows a window: set FLIT_UI_LIVE=1")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	a := perfApp(t, perfData{people: 60, sessions: 150, paras: 600, encrypt: true})
	w, err := ui.NewWindow("flit live scroll")
	if err != nil {
		t.Skip(err)
	}
	defer w.Hide()
	w.Build = a.frame
	a.win = w
	w.Show()
	ui.PumpMessages(500*time.Millisecond, nil)
	for _, sc := range []struct {
		page  string
		input string
	}{
		{pagePeople, "wheel"}, {pagePeople, "touchpad"},
		{pageRecordings, "wheel"},
		{pageSession + a.sessions[0].Meta.ID, "wheel"}, {pageSession + a.sessions[0].Meta.ID, "touchpad"},
	} {
		a.go_(sc.page)
		ui.PumpMessages(300*time.Millisecond, nil)
		w.ResetFrameStats()
		next, sent, dir := time.Duration(0), 0, -1
		ui.PumpMessages(3*time.Second, func(el time.Duration) {
			if el < next {
				return
			}
			if sc.input == "wheel" { // a notch every 50 ms, as a quick turn of the wheel
				w.WheelAt(600, 400, 120*dir)
				next += 50 * time.Millisecond
			} else { // a touchpad: small steps at about 125 Hz
				w.WheelAt(600, 400, 24*dir)
				next += 8 * time.Millisecond
			}
			if sent++; sent%30 == 0 {
				dir = -dir
			}
		})
		s := w.FrameStats()
		t.Logf("%-12s %-8s frames %4d  cpu %v / %v / %v (median/p99/max)  paced %3d late %2d  period %v",
			strings.SplitN(sc.page, ":", 2)[0], sc.input, s.Frames, s.CPU50.Round(10*time.Microsecond), s.CPU99.Round(10*time.Microsecond), s.CPUMax.Round(10*time.Microsecond), s.Paced, s.Late, s.Period.Round(10*time.Microsecond))
	}
}

// TestShownNamesFollowChanges: what rows keep of the speakers' names
// follows renaming a person, and naming a speaker in a meeting.
func TestShownNamesFollowChanges(t *testing.T) {
	a := perfApp(t, perfData{people: 4, sessions: 3, paras: 8})
	s := a.sessions[0]
	before := a.namedSpeakers(s)
	if len(before) == 0 {
		t.Fatal("no named speakers")
	}
	p := a.peopleLib().ByName(before[0])
	if p == nil {
		t.Fatalf("%q is no known person", before[0])
	}
	a.renameKnownPerson(p.ID, "Renamed Person")
	if got := a.namedSpeakers(s); !slices.Contains(got, "Renamed Person") || slices.Contains(got, before[0]) {
		t.Fatalf("after renaming %q: %v", before[0], got)
	}
	if !strings.Contains(a.shown(s).search, "Renamed Person") {
		t.Fatalf("search names not updated: %q", a.shown(s).search)
	}
	a.rename(s, transcript.Them, 2, "Zelda")
	if got := a.namedSpeakers(s); !slices.Contains(got, "Zelda") {
		t.Fatalf("after naming a speaker: %v", got)
	}
}
