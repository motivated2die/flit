# Window rendering pipeline

This describes how flit's drawn windows produce a frame: the main window, the tray panel, the floating notes window and the lightbox. It reflects the code on branch `perf/ui-rendering` (2026-12-05). Measurements and the history behind it are in [research/window-rendering.md](../research/window-rendering.md). The notch is drawn separately (a layered window with software Direct2D, `notch_render_windows.go`). It shares the text, icon and width caches below.

## One frame

Every frame is immediate-mode: the page is rebuilt from the app's state, laid out and drawn whole. The rebuild is cheap because nothing in it reads the disk and everything costly is kept between frames.

1. **Something asks for a frame** (see [What asks for a frame](#what-asks-for-a-frame)). Most paths call `InvalidateRect`. VSync-paced ones call `UpdateWindow` from the pacer's tick, so `WM_PAINT` runs at once.
2. **Build.** `host.paint` (`internal/ui/host_windows.go`) makes a fresh `Ctx` and calls `host.layout`. For the main window that calls `Window.Build`, which is `App.frame` (`internal/app/window_windows.go`). It builds the whole page's `ui.Node` tree from app state.
   - Page builders must not read files. `TestFramesReadNothingFromDisk` checks this for every page.
   - What they need from disk is kept in memory (see [What is kept between frames](#what-is-kept-between-frames)).
3. **Layout.** `Frame.Layout` (`internal/ui/frame.go`) records draw closures, click targets, scroll areas and selectable text into the `Ctx`. Nodes outside the page's clip (`Ctx.Visible`) record nothing to draw. They are still measured for their height, from cached metrics.
4. **Paint.** `Ctx.Paint` replays the closures onto a `Painter` over the window's `HwndTarget`.
   - The target is an `ID2D1HwndRenderTarget`: hardware, `D2D1_PRESENT_OPTIONS_IMMEDIATELY`, grayscale text antialiasing (`internal/ui/d2d_windows.go`). `EndDraw` presents.
   - While live regions are on screen, the frame is drawn into the target's **layer** first (below).
   - Without a hardware target, a software DC render target draws into a DIB that is `BitBlt`ed to the window.
   - On `D2DERR_RECREATE_TARGET` the target is freed (with its masks, bitmaps and layer) and the window repaints.
5. **After.** The `Ctx` becomes `host.last`. Hit-testing, wheel routing and the selection use it until the next frame. Its flags turn VSync pacing, the 20 fps ticker and live regions on or off. The frame's UI-thread time is recorded (see [Frame statistics](#frame-statistics)).

## What asks for a frame

| Source | Mechanism | Rate | Rebuilds the tree |
|---|---|---|---|
| App state changes (`App.invalidate`), clicks, keys, typing | `InvalidateRect` | per event | yes |
| Hover moving to another hit (`WM_MOUSEMOVE`) | `InvalidateRect` | per change | yes |
| Detented wheel | `scrollSmoothly` → `vsyncScroll` → `stepScroll` (critically damped spring, ω = 26 rad/s, settles in about 190 ms) | display refresh, until settled | yes, every step |
| Precision touchpad or hi-res wheel (`|delta| < 120`) | offset applied at once; frame painted at the next refresh (`frameAtRefresh` → `vsyncInput`) | display refresh while input comes | yes |
| Selecting text near the view's edge | `vsyncSelScroll` | display refresh | yes |
| Middle-button scrolling (click or hold; `autoscroll_windows.go`) | `vsyncAuto` → `stepAutoscroll`: speed from the pointer's distance to the origin, timed with the performance counter; the origin mark is drawn by the host over the page | display refresh, while it runs | yes |
| Short motion (`Ctx.AnimatingFast`): button width morphs, dock slide, modal fade, the live dot's ripple, gallery glide, lightbox | `vsyncAnimate` | display refresh | yes |
| Window show/hide fade (`transition_windows.go`) | `vsyncTransition`, layered-window alpha | display refresh | no |
| Theme ripple | `vsyncRipple`: two bitmap brushes, no layout | display refresh | no |
| Live regions (`Ctx.DrawLive`: the voice meter, the Audio page's level bars) | `vsyncLive` → `paintLive`: the layer, then only the live regions, clipped | display refresh | no |
| Slow animation (`Ctx.Animating`): recording clock and dot (any page while recording), playback, spinners, level meters, a field's blinking caret | `timerAnimate` (`SetTimer` 50 ms) | 20 fps | yes |
| Delayed hover popovers (`Ctx.RepaintAfter`) | `timerHover` (one shot) | once | yes |

### VSync pacing

`internal/ui/vsync_windows.go`:
- While any reason bit is set, one goroutine per window loops on `DwmFlush()` and posts `wmVsync`.
- At most one tick is in flight: the next post waits until the UI thread has handled the last.
- With no reason set, no goroutine runs.
- Animations step with `time.Now()` at handling time.
- A frame that overran one refresh would miss the next VBlank. Frames now take 1–2 ms of an 8.3 ms budget at 120 Hz (see the research doc).

### The live layer

When a frame has live regions and the target is hardware:
- `paintThroughLayer` draws it into a compatible bitmap render target the size of the window (`HwndTarget.BeginLayer`). The layer shares the window target's brush, bitmaps and masks.
- It then fills the window from the layer with one bitmap-brush rectangle.
- Each live tick fills the window from the layer and redraws only the live regions, clipped. `DrawLive` requires a region to paint all of its rectangle.
- The layer is released as soon as a frame has no live regions.

## What is kept between frames

| Cache | Where | Bound and invalidation |
|---|---|---|
| Text formats per font | `d2d.formats` | unbounded (few fonts) |
| **Text layouts** per (text, format, box) for `Text`, `Paragraph`, `ParagraphHeight`, `ParagraphLines` | `d2d.layouts` | two generations of 512 layouts or 128 KB of text; at most about 6 MB |
| **Text widths** per (text, font) | `d2d.widths` | 8192, cleared whole |
| Paragraph heights, lines, styled lines | `d2d.paraHeights`, `paraLines`, `styledLines` | 8192 / 4096, cleared whole |
| Icon outlines per (icon, size) | `iconPolys` (`icon.go`) | 512, cleared whole |
| **Shape coverage masks** per (icon or feather, size, sub-pixel offset) | `HwndTarget.masks`, `d2d.masks` | 512, cleared whole; freed with the target |
| Bitmaps (glow, thumbnails) per key | `HwndTarget.bitmaps` | 128, all released when the 129th arrives |
| **Speaker names** per `speakers.json` | `session.names` | written through by `saveNames`; stamp-checked by `RevalidateNames` on reload; served only while the vault that decrypted them is registered; `session.Forget` on vault close or import |
| **Meta files' decrypted bytes** per `meta.json` | `session.metas` | stamp (mtime, size) checked by `List`; same vault rule; parsed into a fresh `Meta` per load |
| Transcript paragraphs per session | `App.paraCache` | `forget` |
| Rows' first lines | `App.snippets` | `forget` |
| Rows' speaker names (hover preview, search) | `App.shownNames` | valid while `session.NamesGeneration` and `speakerid.Library.Rev` are unchanged; `forget` |
| The shown transcript's block IDs, times, search matches | `App.tsBits` | while its paragraph slice and the query are the same |
| Lower-cased transcripts, previews, word counts | `App` maps | `forget` |
| `HasAudio`, `HasNotes`, `HasSummary` | `App.hasAudioMap`, `session.Session` | reload |
| Scroll offsets, hover, press, selection, edit state | `host` | — |

## What is still redone every frame

- **The page tree:** node structs, closures for clicks, IDs. Build takes 0.1–0.2 ms on every page with 120 meetings (`BenchmarkFrame`).
- **Drawing commands:** Direct2D records them per frame. `EndDraw` (flushing them to the GPU) is now the largest part of a frame at 0.4–0.9 ms.
- **Per-draw allocations:** UTF-16 copies of text drawn through the fallback paths, one closure per draw step, a bitmap brush per cached bitmap drawn. Pages allocate 30–370 KB a frame.

## Navigation

`App.go_` switches the page and invalidates:
- For Meetings, People and a recording's page, it refreshes the session list **off the UI thread** (`reloadSessionsSoon`).
  - On a goroutine it re-lists the folders, revalidates the kept names, checks which recordings have audio, notes and summaries, and sums the folder's size.
  - The results are swapped in through the tray's `Post`.
  - A `reloadSessions` on the UI thread (after the app changed something) bumps a generation, so an older background result is dropped. Clicks while a reload runs coalesce into one more.
- Settings counts its cleanup sizes the same way (`countUsageSoon`).
- Without a tray (tests), both run at once.

## Frame statistics

`internal/ui/framestats_windows.go`:
- The host times every paint with the performance counter: Build, layout, drawing and `EndDraw` on the UI thread.
- For frames painted by VSync-paced motion, it also records the interval since the previous one.
- `FrameStats` gives the median, p99 and maximum of the last 240 frames, how many paced intervals exceeded 1.5 refresh periods, and DWM's refresh period.
- The Debug page shows this as "Window frames".
- How to measure from tests: [BUILDING.md](../BUILDING.md#tests).
