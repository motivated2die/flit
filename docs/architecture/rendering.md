# Window rendering pipeline

How flit's drawn windows (the main window, the tray panel, the floating notes window, the lightbox) produce a frame, as read from the code at `e660af1` (2026-12-04). Measurements and the history of how this came about: [research/window-rendering.md](../research/window-rendering.md). The notch is drawn separately (layered window, software Direct2D, `notch_render_windows.go`) and is not covered here.

## One frame

Every frame is immediate-mode: the page is rebuilt from the app's state, laid out and drawn whole.

1. **Something asks for a frame** (table below). Most paths call `InvalidateRect`; VSync-paced ones call `UpdateWindow` so `WM_PAINT` runs at once.
2. **Build.** `host.paint` (`internal/ui/host_windows.go`) makes a fresh `Ctx` and calls `host.layout`. For the main window that is `Window.layout` (`internal/ui/window_windows.go`), which calls `Window.Build` = `App.frame` (`internal/app/window_windows.go`). `App.frame` builds the whole page's `ui.Node` tree from app state: `peoplePage`, `sessionPage`, `recordingsPage`, … Whatever those functions read (maps, files, the vault), they read every frame.
3. **Layout.** `Frame.Layout` (`internal/ui/frame.go`) lays the tree out. Nodes record draw closures (`Ctx.Draw`), click targets, scroll areas and selectable text into the `Ctx`. Nodes outside the page clip (`Ctx.Visible`) record nothing to draw or click, but they are still built and measured for their height. Paragraph heights are cached (below), so measuring off-screen paragraphs is cheap.
4. **Paint.** `Ctx.Paint` replays the recorded closures onto a `Painter` over the window's `HwndTarget`: an `ID2D1HwndRenderTarget` (hardware, `D2D1_PRESENT_OPTIONS_IMMEDIATELY`, grayscale text AA, `internal/ui/d2d_windows.go`). `EndDraw` presents. If the hardware target can't be made, a software DC render target draws into a DIB and `BitBlt`s it to the window. `D2DERR_RECREATE_TARGET` frees the target and repaints.
5. **After.** The `Ctx` becomes `host.last`. Hit-testing, wheel routing and the selection use it until the next frame. Its flags turn VSync pacing, the 20 fps ticker and live regions on or off.

## What asks for a frame

| Source | Mechanism | Rate | Rebuilds the tree |
|---|---|---|---|
| App state changes (`App.invalidate`), clicks, keys, typing | `InvalidateRect` | per event | yes |
| Hover moving to another hit (`WM_MOUSEMOVE`) | `InvalidateRect` | per change | yes |
| Detented wheel | `scrollSmoothly` → `vsyncScroll` → `stepScroll` (critically damped spring, ω = 26 rad/s, settles in about 190 ms) | display refresh, until settled | yes, every step |
| Precision touchpad / hi-res wheel (`|delta| < 120`) | offset applied directly, `InvalidateRect` | per wheel message | yes |
| Selecting text near the view's edge | `vsyncSelScroll` | display refresh | yes |
| Short motion: button width morphs, dock slide, modal fade, the live dot's ripple, gallery glide, lightbox (`Ctx.AnimatingFast`) | `vsyncAnimate` | display refresh | yes |
| Window show/hide fade (`transition_windows.go`) | `vsyncTransition`, layered-window alpha | display refresh | no |
| Theme ripple | `vsyncRipple`: two bitmap brushes, no layout | display refresh | no |
| Live regions (`Ctx.DrawLive`: the voice meter) | `vsyncLive` → `paintLive` | display refresh | no, but on the hardware target it **replays all of the last frame's draw closures**, not just the region |
| Slow animation (`Ctx.Animating`): recording clock and dot (any page while recording), playback, spinners, level meters, a field's blinking caret | `timerAnimate` (`SetTimer` 50 ms) | 20 fps | yes |
| Delayed hover popovers (`Ctx.RepaintAfter`) | `timerHover` (one shot) | once | yes |

**VSync pacing** (`internal/ui/vsync_windows.go`): while any reason bit is set, one goroutine per window loops on `DwmFlush()` and posts `wmVsync`. At most one tick is in flight: the next post waits until the UI thread has handled the last (`ack` after the paint). The UI thread steps animations with `time.Now()` at handling time, not the VBlank time. If a frame takes longer than one refresh, the pacer misses that VBlank and posts at the next. A frame slightly over budget therefore halves the frame rate rather than dropping a single frame. With no reason set, no goroutine runs.

## What is kept between frames

| Cache | Where | Bound |
|---|---|---|
| Text formats per font | `d2d.formats` | unbounded (few fonts) |
| Paragraph heights per (text, font, width) | `d2d.ParagraphHeight` | 8192, cleared whole when full |
| Paragraph lines and caret stops | `d2d.ParagraphLines` | 4096, cleared whole |
| Styled (notes) lines | `d2d.styledLines` | — |
| Icon outlines per (icon, size) | `iconPolys` (`icon.go`) | 512, cleared whole |
| Bitmaps (glow, thumbnails, avatars) per key | `HwndTarget.bitmaps` | 128, **all released when the 129th arrives** |
| Transcript paragraphs per session | `App.paraCache` | until the transcript changes |
| Lower-cased transcripts for search, word counts, `HasAudio` | `App` maps | until changed |
| `HasNotes` / `HasSummary` | on `session.Session` | until changed |
| Scroll offsets, hover, press, selection, edit state | `host` | — |

## What is redone every frame

- **The page tree** and everything its builder reads. Some builders read from disk; see the findings in [research/window-rendering.md](../research/window-rendering.md#audit-2026-12-04).
- **Text shaping for drawing.** `Painter.Text` and `Painter.Paragraph` use `DrawText`, which builds a DirectWrite layout on every call. `MarkedParagraph` creates a layout and a brush per mark on every call.
- **Text widths.** `d2d.Measure` (`Metrics.TextWidth`) creates and releases an `IDWriteTextLayout` per call, with no cache. It is called from buttons, labels, fields, rows and headers on every layout.
- **Icon geometry.** `DrawIcon` copies the cached outline translated into place. `Painter.Polygons` then builds a new `ID2D1PathGeometry` for each icon drawn.
- **Per-draw allocations:** UTF-16 copies of every string drawn (`utf16Units`), one closure per draw step, a bitmap brush per bitmap drawn, and IDs built with `fmt.Sprintf` in page builders.
