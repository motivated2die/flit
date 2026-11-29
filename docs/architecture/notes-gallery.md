# Notes Image Gallery

Users can paste screenshots (`Ctrl+V`) or drag image files (`.png`, `.jpg`, `.jpeg`, `.gif`, `.bmp`) into a meeting's notes — either in the main session page or in the always-on-top floating notes window. Images attach chronologically to a horizontal gallery strip peeking beneath the Markdown notes editor and open in a reusable fullscreen topmost lightbox.

## Why images are stored separately from `notes.md`

- `notes.md` remains pure portable Markdown (`Copy` / `Copy as text` continue to work verbatim in Notion, Obsidian, Outlook, and Word).
- Meeting summaries read `notes.md` directly without inflating LLM context tokens with binary image metadata.
- Image attachments live in `sessions/<id>/images.json` and `sessions/<id>/img-NNN.flimg`, mirroring how timestamps split into `notes.json`.

## Compression & Container Format (`.flimg` / `FLIM` v1)

When an image is pasted or dropped, it is processed on a background goroutine so the UI thread never stalls:

1. **Compositing & Bounding**: Any alpha channel is flattened onto opaque `#FFFFFF` (preventing dark fringes around transparent PNGs), and images larger than `2560` px on their longest side are scaled down using box area-averaging (>2× downscale) or bilinear interpolation.
2. **Dual-Stream Single Container (`FLIM` v1)**: Each file stores a 22-byte header followed by two standard JPEG streams:
   - **Thumbnail JPEG** (`q = 82`, `<= 392 × 180` px — 2× DPI sharp for `68` px gallery tiles): typically **5–15 KB**, decoded lazily when opening notes so large screenshots never touch RAM during gallery scrolling.
   - **Full-Resolution JPEG** (`q = 86`, `<= 2560` px longest edge): typically **100–350 KB** (roughly 5–15× smaller than raw PNG screenshots and much faster to encode in pure Go without cgo), decoded only for the currently viewed lightbox slide and freed when closed.
3. **Universal Sequential Naming**: Original filenames (such as `Screenshot 2026-11-29 142210.png`) are discarded; files are stored strictly as `img-001.flimg`, `img-002.flimg`, … based on `max(existing) + 1` so deletions never collide.
4. **Meeting Timestamps**: At the moment of paste/drop on the UI thread, if a recording is active for that session (`a.rec`), `HasTime` is set to `true` and `MeetingAt = time.Since(a.rec.started)`, matching line-level note timestamps.

## Encryption & Archive Integration

- Both `images.json` and `img-NNN.flimg` are written via `vault.WriteFileAtomic` (AES-256-GCM `KindWhole`, HKDF-SHA256 path-bound subkey) and read via `vault.ReadFile`.
- `vault.MigrateDir` (`internal/vault/migrate.go`) includes `images.json` and any `*.flimg` session file.
- `vault.ExportArchive` and `vault.ImportArchive` (`internal/vault/archive.go`) automatically include all `images.json` and `img-*.flimg` files in portable encrypted `.zip` backups.

## UI Components

- **Gallery Strip (`internal/ui/gallery.go`)**: Uses `ui.ImageGallery` with `Peek: true` under the session page's `Notes` card (inset `10` px with `ColSidebar` surface peeking out below the notes card) or `Peek: false` as a recessed bottom footer in `FloatWindow`. Dragging horizontally with the left mouse button scrolls without a scrollbar; releasing without moving opens the clicked thumbnail; pasting automatically glides `ScrollX` to the right edge.
- **Fullscreen Topmost Lightbox (`internal/ui/lightbox_windows.go`)**: Uses a dedicated borderless `WS_EX_TOPMOST | WS_EX_TOOLWINDOW | WS_EX_LAYERED` window backed by Direct2D `Surface` + `UpdateLayeredWindow` (`84%` dimmed backdrop) above all other windows, reusable from both integrated and floating notes, with Left/Right chevron buttons, `Left`/`Right` arrow keys, `Esc`/backdrop close, and a two-click Delete button.
