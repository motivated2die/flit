# What a frame of the window costs

Question (2026-11-22): the window is rebuilt from the app's state and drawn whole on every repaint (`internal/ui/view.go`, painted by Direct2D's software DC render target in `d2d_windows.go`). Can that carry animations that repaint at the display's pace, such as smooth wheel scrolling, or would they need a different rendering model (cached layers, scrolling by blitting)?

## Measurement

A throw-away test laid out and painted a `Frame` with a long recording page: a title and 400 transcript paragraphs of about 40 words each, the docked player at the bottom, scrolled 40 px further on each of 60 frames. Timed per frame, on the author's PC (Windows 11, 2026-11-22), without the final `BitBlt` to the window:

| Scale | Surface | Layout | Paint |
|---|---|---|---|
| 100% | 960×660 | 0.21 ms | 3.1 ms |
| 150% | 1440×990 | 0.20 ms | 3.9 ms |

Layout stays small because off-screen paragraphs are only measured, not drawn (`Ctx.Visible`), and DirectWrite's paragraph heights are cached per text and width (`d2d.ParagraphHeight`). Painting is dominated by the visible text.

## Consequence

About 4 ms per frame against a 60 Hz frame budget of 16.6 ms (or 6.9 ms at 144 Hz): smooth scrolling fits the current model, with no layer caching. Originally the host drove smooth scrolling, transitions and live regions with `SetTimer`, which Windows quantizes to the ~15.625 ms system clock tick (~64 Hz) and leaves unsynchronized with DWM VSync — causing visible stutter/judder on 120–240 Hz displays.

**Update (2026-11-24 — DWM VSync pacing):** Smooth scrolling, short UI transitions (dock slide, modal fade via `Ctx.AnimatingFast`), window fade transitions (`transition_windows.go`), live regions (`DrawLive`), and edge-selection scrolling are now paced by `vsyncPacer` (`internal/ui/vsync_windows.go`), which blocks a lightweight goroutine on `DwmFlush()` only while active and posts at most one in-flight `wmVsync` message per monitor refresh (`UpdateWindow` paints immediately on receipt). Idle windows have zero pacer goroutines. Precision touchpad / hi-res wheel events (`|delta| < 120`) bypass the 50 ms easing and apply directly for 1:1 tracking. Low-frequency ambient animations (pulsing recording dot, blinking caret, playback clock) remain on `timerAnimate` (20 fps).

**Update (2026-11-24 — Hardware Direct2D for host windows):** Opaque `host` windows (`Window`, `FloatWindow`, `Panel`) now render through a per-window `HwndTarget` (`ID2D1HwndRenderTarget` with `D2D1_RENDER_TARGET_TYPE_DEFAULT` and `D2D1_PRESENT_OPTIONS_IMMEDIATELY` in `internal/ui/d2d_windows.go`), moving rasterization and swap-chain presentation onto the GPU (with automatic WARP fallback and `D2DERR_RECREATE_TARGET` device-loss recovery) and eliminating the full-surface CPU `EndDraw` copy and GDI `BitBlt` that scaled with maximized window area. The transparent `Notch` (`UpdateLayeredWindow`) and offscreen `RenderFrame` tests continue to use the shared software `ID2D1DCRenderTarget`, and `host.paint` keeps the software `Surface` + `BitBlt` path as an automatic fallback if `CreateHwndRenderTarget` ever fails.

## Live regions

Question (2026-11-22): the voice meter's bars should move smoothly (about 60 frames a second) while recording. A full frame is 3–4 ms; 60 of them a second would be a fifth of a core. Measured on the same PC, per frame of the meter's bars (two groups of 9 bars, in a 960×660 surface), with throw-away tests:

| How | 100% | 150% |
|---|---|---|
| Direct2D bound to the whole surface, clipped to the bars | 1.2 ms | 2.4 ms |
| Direct2D bound to each bar group only (BindDC on a sub-rectangle, shifted) | 0.54 ms | 0.58 ms |
| Direct2D bound once to the meter's middle, labels redrawn too | 0.45 ms | 0.46 ms |
| of which: BindDC + BeginDraw + EndDraw with nothing drawn | 0.23 ms | |
| From Go into the surface's pixels (`pixelCanvas`, anti-aliased by distance) | 0.044 ms | 0.10 ms |

Direct2D's DC render target copies everything it is bound to on EndDraw, so its cost grows with the bound area, and a pass has a fixed cost of about a quarter of a millisecond. For a few axis-aligned rounded bars, drawing them in Go is ten times cheaper. `TestLiveRepaintMatches` (`internal/ui/pixelcanvas_windows_test.go`) checks that the Go-drawn bars look like Direct2D's (mean difference under 3 of 255 per channel) and that a frame stays under 1 ms (a margin for slower machines; Direct2D would be 0.45 ms).

So: `Ctx.DrawLive` registers a region that draws only shapes; the host repaints just those regions on a ~64 Hz timer (`timerLive`, the system timer's tick) straight into the kept surface and blits them to the window, with no layout pass (`host.paintLive`). The full paint (20 fps while something live is on screen) stays as it was. At 64 Hz the meter costs about 3–6 ms per second, 0.3–0.6% of one core, only while it is on screen during a recording. The audio side, a 512-point FFT per track per 32 ms, takes 7 µs a window (`BenchmarkSpectrumWindow`), 0.05% of a core for both tracks.

**Update (2026-12-04):** the paragraph above describes the software path, which is now only the fallback. `timerLive` no longer exists. Live regions are paced by `vsyncLive` at the display's refresh rate. On the hardware `HwndTarget`, `host.paintLive` replays **every** draw closure of the last full frame, not just the regions (`internal/ui/host_windows.go`). While the voice meter is on screen, the whole visible page is redrawn at 120–240 Hz on high-refresh displays, not 64 Hz. The 0.3–0.6% CPU figure above therefore no longer applies. It has not been re-measured.

## Audit (2026-12-04)

Question: what keeps the window from holding 120 fps during navigation, scrolling and search, especially on People with many saved persons? This audit is from reading the code at `e660af1`, plus one micro-measurement. The pipeline it describes: [architecture/rendering.md](../architecture/rendering.md).

### Build does disk I/O every frame

Every frame, including each step of a smooth scroll and each hover change, rebuilds the page through `App.frame`. Some builders read files through `vault.ReadFile`. Each read opens the file, derives the per-file key (HKDF), decrypts it (AES-GCM) and parses the JSON:

| Where | What it reads, per frame |
|---|---|
| `peoplePage` → `personMeetings` (`internal/app/people_windows.go`) | `Session.Names()` (`speakers.json`) of **every session, once per person**: people × sessions reads |
| `searchSessions` (`internal/app/pages_windows.go`) while Meetings is searched | `sessionNames` of every listed session |
| `namedSpeakers` (Meetings hover preview), the session page's speakers | `sessionNames` of one session |

Measured (author's PC, Windows 11, 2026-12-04, a throw-away Go program, warm cache): `os.ReadFile` + AES-GCM open + `json.Unmarshal` of a 130-byte file takes **about 80 µs** (550 µs cold). That is a lower bound for `Names()`, which also derives a key. A frame at 120 Hz has 8.3 ms. About 100 such reads fill it. On People, 20 people × 50 meetings is 1000 reads, about 80 ms a frame (expected, not measured in the app): roughly 12 fps. While recording, the 20 fps ticker rebuilds the page too, so the same cost runs 20 times a second even without input.

`filteredPeople` also copies and sorts the whole library every frame, calling `strings.ToLower` in the comparator. While a transcript search is active, `transcriptBlocks` calls `findFold` (lower-casing every paragraph) on every frame, including each frame of the smooth scroll to a result.

### Repaints that don't change the page rebuild it anyway

Smooth scrolling, hover changes and short transitions change only scroll offsets, hover IDs or animation time. They still run Build, then layout. In an immediate-mode UI, Build is the part with no bound: it depends on what each page builder does. Layout and paint are bounded by what is visible.

### Text and icons are rebuilt for every draw

- `Metrics.TextWidth` creates a DirectWrite text layout per call, uncached.
- `DrawText` shapes its text again on every frame.
- `MarkedParagraph` builds a layout and brushes per call.
- Each icon builds a new path geometry.

The paint figures above (3–4 ms for a full transcript page) were taken on the software target before these were looked at. They are dominated by text, and they are about half of a 120 Hz budget.

### Pacing

`DwmFlush` wakes a goroutine, and the UI thread then steps animations with `time.Now()`. With one tick in flight, a frame that overruns misses a VBlank and halves the rate. Animation steps are timed by when the message arrives, not by the VBlank, which adds jitter. `ID2D1HwndRenderTarget` exposes no swap-chain control: no frame-latency waitable object, no flip model, no dirty or scroll rectangles. Whether it uses a flip-model swap chain internally on current Windows is unverified.

### Candidate improvements (proposed, not chosen)

In order of expected gain per effort:

1. **No I/O in Build.** Cache `Names()` per session, invalidated in `SetNames`/`saveNames`. Build a person → meetings index when sessions or people change instead of scanning per frame. Cache `filteredPeople` by (library version, query). Expected to fix People on its own.
2. **Reuse the built tree on frames that only scroll, hover or animate.** Rebuild only after `App.invalidate` or a timer tick that changes content (clock, playback). Host-driven frames (scroll steps, hover, `AnimatingFast`, live) would re-run layout and paint on the cached `Frame`.
3. **Cache DirectWrite layouts.** Keep an LRU of `IDWriteTextLayout` per (text, font, width), and draw with `DrawTextLayout`. Serve `TextWidth`, `ParagraphHeight` and `ParagraphLines` from the same layout. Cache path geometries per (icon, size), drawn with a translation transform.
4. **Instrument the frame.** Record Build, layout, paint and present times, and count frames over budget, on the Debug page or in a `flitdev` bench that builds People and a long transcript at N people / S sessions. This makes the 120 fps target checkable, including on the target laptop.
5. **Swap chain and pacing.** Move to a D3D11 device + DXGI flip-model swap chain + `ID2D1DeviceContext`, and pace with the frame-latency waitable object (latency 1) instead of `DwmFlush` + `PostMessage`. Step animations to the predicted present time (`DwmGetCompositionTimingInfo`). Larger change; do it after 1–4 have been measured.
6. **Live regions:** draw only the meter's region on the hardware path (a `PushAxisAlignedClip` around a replay of just its closures, or a cached page bitmap plus the meter), or cap it at 60 Hz.
7. **Smaller:** make the bitmap cache an LRU instead of clearing all 128 at once (galleries with more than 128 thumbnails thrash), and drop per-frame `fmt.Sprintf` IDs and closures in long lists. Measure with `pprof` before changing these.
