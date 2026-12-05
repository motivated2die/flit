package app

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/motivated2die/flit/internal/capture"
	"github.com/motivated2die/flit/internal/coreaudio"
	"github.com/motivated2die/flit/internal/detect"
	"github.com/motivated2die/flit/internal/logx"
	"github.com/motivated2die/flit/internal/ui"
)

// The Audio page: which microphone and which output flit records, each
// with a live level meter, and which apps use a microphone right now, as
// detection sees them. It is where a silent track gets explained.

const pageAudio = "audio"

// devices is what the Audio page shows, read when it opens.
type devices struct {
	mics, outputs  []coreaudio.Endpoint
	defMic, defOut string // Windows' default devices (console role)
	names          map[string]string
}

func (a *App) loadDevices() { a.devs = listDevices() }

// listDevices enumerates the audio devices (on any goroutine).
func listDevices() devices {
	var d devices
	d.names = map[string]string{}
	err := coreaudio.Run(func() error {
		en, err := coreaudio.NewEnumerator()
		if err != nil {
			return err
		}
		defer en.Release()
		if d.mics, err = en.Endpoints(coreaudio.Capture); err != nil {
			return err
		}
		if d.outputs, err = en.Endpoints(coreaudio.Render); err != nil {
			return err
		}
		d.defMic = en.DefaultID(coreaudio.Capture, coreaudio.Console)
		d.defOut = en.DefaultID(coreaudio.Render, coreaudio.Console)
		return nil
	})
	if err != nil {
		logx.Printf("listing audio devices: %v", err)
	}
	for _, l := range [][]coreaudio.Endpoint{d.mics, d.outputs} {
		sort.SliceStable(l, func(i, j int) bool { return strings.ToLower(l[i].Name) < strings.ToLower(l[j].Name) })
		for _, e := range l {
			d.names[e.ID] = e.Name
		}
	}
	return d
}

// audioMeter is a device's level meter on the Audio page (capture.Meter).
type audioMeter interface {
	TakePeak() float32
	Close()
}

// meterSlots is how many meters open at once. All at once, 14 devices
// each starting a thread and activating a device stalled the page's first
// frame now and then (11-15 ms, measured); three at a time never did, and
// all are running as soon (about 170-210 ms on the author's PC): the
// audio service activates devices one after the other anyway.
var meterSlots = make(chan struct{}, 3)

// openMeter starts measuring a device (tests replace it).
var openMeter = func(src capture.Source) (audioMeter, error) {
	m, err := capture.OpenMeter(src)
	if err != nil {
		return nil, err
	}
	return m, nil
}

// syncMeters runs the level meters while the Audio page is on screen and
// stops them otherwise (a microphone meter records, and Windows shows its
// microphone-in-use icon meanwhile). Opening and closing a meter waits for
// its device: 5-95 ms each, about 260 ms for 15 devices one after the
// other, and as long again to close them, which froze the window on
// entering and leaving the page. So they are opened and closed off the UI
// thread (a few at a time, meterSlots); each row's meter starts when its
// device has opened, the page meanwhile showing its bar at rest.
func (a *App) syncMeters() {
	want := a.win != nil && a.win.Shown() && a.page == pageAudio
	if !want {
		a.closeMeters()
		return
	}
	a.openMeters()
}

// meterSources are the devices of the current list with a meter each, by
// meter key.
func (a *App) meterSources() map[string]capture.Source {
	out := map[string]capture.Source{}
	for _, e := range a.devs.mics {
		out["in:"+e.ID] = capture.Source{Kind: capture.Mic, DeviceID: e.ID}
	}
	for _, e := range a.devs.outputs {
		out["out:"+e.ID] = capture.Source{Kind: capture.Loopback, DeviceID: e.ID}
	}
	return out
}

// openMeters opens a meter for every listed device without one, and
// closes those of devices no longer listed.
func (a *App) openMeters() {
	if a.audioMeters == nil {
		a.audioMeters = map[string]audioMeter{}
	}
	if a.meterOpening == nil {
		a.meterOpening = map[string]bool{}
	}
	srcs := a.meterSources()
	var gone []audioMeter
	for k, m := range a.audioMeters {
		if _, ok := srcs[k]; !ok {
			gone = append(gone, m)
			delete(a.audioMeters, k)
		}
	}
	a.closeMetersSoon(gone)
	post := a.postLater()
	gen := a.meterGen
	for key, src := range srcs {
		if a.audioMeters[key] != nil || a.meterOpening[key] {
			continue
		}
		if post == nil { // no message loop (tests): at once
			m, err := openMeter(src)
			a.meterOpened(gen, key, m, err)
			continue
		}
		a.meterOpening[key] = true
		go func() {
			meterSlots <- struct{}{}
			m, err := openMeter(src)
			<-meterSlots
			post(func() { a.meterOpened(gen, key, m, err) })
		}()
	}
}

// meterOpened puts a meter opened off the UI thread in place, unless the
// page was left (or the devices listed again) since it was asked for:
// then it is closed.
func (a *App) meterOpened(gen int, key string, m audioMeter, err error) {
	if gen != a.meterGen {
		if m != nil {
			a.closeMetersSoon([]audioMeter{m})
		}
		return
	}
	delete(a.meterOpening, key)
	if err != nil {
		logx.Printf("meter %s: %v", key, err)
		return
	}
	a.audioMeters[key] = m
}

// closeMeters stops every meter, and those still opening once they have.
func (a *App) closeMeters() {
	a.meterGen++
	clear(a.meterOpening)
	var ms []audioMeter
	for k, m := range a.audioMeters {
		ms = append(ms, m)
		delete(a.audioMeters, k)
	}
	a.closeMetersSoon(ms)
}

// closeMetersSoon closes meters off the UI thread, all at once (at once
// without a message loop: tests, quitting).
func (a *App) closeMetersSoon(ms []audioMeter) {
	if a.postLater() == nil {
		for _, m := range ms {
			m.Close()
		}
		return
	}
	for _, m := range ms {
		go m.Close()
	}
}

// meterLevel is device key's live meter level (Ctx.DrawLive calls it on
// every frame of its bar): its peaks rising at once and falling gently,
// at rest while its meter opens or if its device can't be measured.
func (a *App) meterLevel(key string) func(now time.Time) float32 {
	return func(now time.Time) float32 {
		if a.audioPeaks == nil {
			a.audioPeaks = map[string]*ui.PeakMeter{}
		}
		pm := a.audioPeaks[key]
		if pm == nil {
			pm = &ui.PeakMeter{}
			a.audioPeaks[key] = pm
		}
		var peak float32
		if m := a.audioMeters[key]; m != nil {
			peak = m.TakePeak()
		}
		return pm.Step(peak, now)
	}
}

// refreshDevices lists the audio devices off the UI thread (about 15 ms)
// and shows them, with their meters, once listed: the page shows the last
// list meanwhile.
func (a *App) refreshDevices() {
	post := a.postLater()
	if post == nil {
		a.loadDevices()
		a.syncMeters()
		return
	}
	if a.devsBusy {
		a.devsAgain = true
		return
	}
	a.devsBusy = true
	go func() {
		d := listDevices()
		post(func() {
			a.devsBusy = false
			a.devs = d
			a.syncMeters()
			a.invalidate()
			if a.devsAgain {
				a.devsAgain = false
				a.refreshDevices()
			}
		})
	}()
}

func (a *App) audioPage() ui.Node {
	d := a.devs
	defName := func(id string) string {
		if n := d.names[id]; n != "" {
			return n
		}
		return "none"
	}
	tags := func(e coreaudio.Endpoint, def string) string {
		switch {
		case e.ID == def && e.Default:
			return "Windows default, also for calls"
		case e.ID == def:
			return "Windows default"
		case e.Default:
			return "Windows default for calls"
		}
		return ""
	}

	looking := a.devsBusy && len(d.mics) == 0 && len(d.outputs) == 0 // the first list, still coming
	mics := []ui.Node{ui.ChoiceRow{ID: "mic:auto", Title: "Automatic",
		Detail:   "The meeting app's microphone, else Windows' default: " + defName(d.defMic),
		Selected: a.cfg.MicID == "", Level: -1, OnClick: func() { a.setMic("", "") }}}
	for _, e := range d.mics {
		e := e
		mics = append(mics, ui.ChoiceRow{ID: "mic:" + e.ID, Title: e.Name, Detail: a.recordingNow(tags(e, d.defMic), "me", e.ID),
			Selected: a.cfg.MicID == e.ID, Meter: a.meterLevel("in:" + e.ID), OnClick: func() { a.setMic(e.ID, e.Name) }})
	}
	if looking {
		mics = append(mics, ui.Para{Text: "Looking for devices…", Muted: true, Small: true})
	}
	outs := []ui.Node{ui.ChoiceRow{ID: "out:auto", Title: "Automatic",
		Detail:   "Windows' default: " + defName(d.defOut),
		Selected: a.cfg.OutputID == "", Level: -1, OnClick: func() { a.setOutput("", "") }}}
	for _, e := range d.outputs {
		e := e
		outs = append(outs, ui.ChoiceRow{ID: "out:" + e.ID, Title: e.Name, Detail: a.recordingNow(tags(e, d.defOut), "them", e.ID),
			Selected: a.cfg.OutputID == e.ID, Meter: a.meterLevel("out:" + e.ID), OnClick: func() { a.setOutput(e.ID, e.Name) }})
	}

	if looking {
		outs = append(outs, ui.Para{Text: "Looking for devices…", Muted: true, Small: true})
	}
	return ui.VStack{Gap: 12, Items: []ui.Node{
		ui.Title("Audio"),
		ui.Para{Text: "Speak, and play something: the bars show which device hears it. Choosing another device during a recording switches the recording over. While this page is open, Windows shows that flit uses the microphone.", Muted: true},
		ui.HStack{Items: []ui.Node{ui.Link{ID: "audio:reload", Glyph: ui.GlyphRefresh, Label: "Look for devices again", OnClick: func() { a.reloadDevices() }}}},
		ui.Caption("Your microphone (Me)"),
		ui.Card{Gap: 0, Pad: ui.ListCardPad, Items: mics},
		ui.Caption("What this PC plays (Them)"),
		ui.Para{Text: "A detected meeting is recorded from the meeting app itself, whatever device it plays to. This choice is for recording by hand, and for when that isn't possible.", Muted: true, Small: true},
		ui.Card{Gap: 0, Pad: ui.ListCardPad, Items: outs},
		ui.Caption("Apps using a microphone now"),
		a.micUsersCard(),
	}}
}

func (a *App) micUsersCard() ui.Node {
	var users []detect.MicUser
	if a.watcher != nil {
		users = a.watcher.MicUsers()
	}
	if len(users) == 0 {
		return ui.Card{Items: []ui.Node{ui.Para{Text: "None. When a meeting starts, its app appears here; if it doesn't, flit can't notice the meeting.", Muted: true}}}
	}
	var rows []ui.Node
	for _, u := range users {
		title, state := u.Exe, "Not a meeting app"
		if u.Provider != "" {
			p, _ := detect.ProviderByID(u.Provider)
			title = p.Name
			state = "Meeting app"
			if !a.cfg.ProviderEnabled(p.ID, p.On) {
				state = "Meeting app, off in Settings"
			}
		}
		mic := a.devs.names[u.Mic]
		if mic == "" {
			mic = "a microphone"
		}
		rows = append(rows, ui.ListRow{ID: fmt.Sprintf("user:%d", u.PID), Glyph: ui.GlyphMic, Title: title,
			Detail: fmt.Sprintf("%s (process %d) uses %s", u.Exe, u.PID, mic), Trailing: state})
	}
	return ui.Card{Gap: 0, Pad: ui.ListCardPad, Items: rows}
}

func (a *App) setMic(id, name string) {
	a.cfg.MicID, a.cfg.MicName = id, name
	a.save()
	a.switchMic() // a running recording follows
	a.invalidate()
}

func (a *App) setOutput(id, name string) {
	a.cfg.OutputID, a.cfg.OutputName = id, name
	a.save()
	a.switchOutput()
	a.invalidate()
}

// recordingNow marks the device a running recording records from.
func (a *App) recordingNow(detail string, track string, id string) string {
	if a.rec == nil {
		return detail
	}
	cur := a.rec.r.MeSource.DeviceID
	def := a.devs.defMic
	if track == "them" {
		if a.rec.r.ThemSource.Kind != capture.Loopback {
			return detail
		}
		cur, def = a.rec.r.ThemSource.DeviceID, a.devs.defOut
	}
	if cur == "" {
		cur = def
	}
	if id != cur {
		return detail
	}
	if detail == "" {
		return "Recording now"
	}
	return "Recording now · " + detail
}

func (a *App) reloadDevices() {
	a.closeMeters() // each device's meter opens again, on the new list
	a.refreshDevices()
	a.invalidate()
}

// micSource is the microphone to record for a meeting (c nil: by hand).
func (a *App) micSource(c *detect.Candidate) capture.Source {
	src := capture.Source{Kind: capture.Mic, DeviceID: a.cfg.MicID, DeviceName: a.cfg.MicName}
	if a.cfg.MicID == "" && c != nil && c.Mic != "" {
		src.DeviceID = c.Mic // what the meeting hears
	}
	return src
}

// silentDB is the level below which a recorded track counts as silent.
const silentDB = -70 // a real microphone's noise floor peaks well above this

// micSilent logs a finished recording's loudest moments and reports
// whether the microphone recorded nothing (the sign of the wrong device,
// worth a warning). It reads only rec's tracks: any goroutine, once they
// are closed.
func micSilent(rec *recording) bool {
	db := func(p float32) float64 {
		if p <= 0 {
			return -120
		}
		return 20 * math.Log10(float64(p))
	}
	if rec.r == nil || rec.r.Me == nil || rec.r.Them == nil {
		return false // nothing was opened
	}
	me, them := db(rec.r.Me.MaxPeak()), db(rec.r.Them.MaxPeak())
	logx.Printf("levels of %s: mic peak %.0f dBFS, meeting peak %.0f dBFS", rec.sess.Meta.ID, me, them)
	return me < silentDB && time.Since(rec.started) > 20*time.Second
}
