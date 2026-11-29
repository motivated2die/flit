package app

import (
	"fmt"
	"image"
	"io"
	"os"
	"strings"
	"time"

	"github.com/motivated2die/flit/internal/logx"
	"github.com/motivated2die/flit/internal/session"
	"github.com/motivated2die/flit/internal/ui"
)

type cachedThumb struct {
	w, h int
	pix  []byte
}

type galleryCache struct {
	dir     string
	images  []session.NoteImage
	thumbs  map[string]*cachedThumb // nil entry = load attempted or failed
	loading map[string]bool
	state   *ui.GalleryState
}

func (a *App) initLightbox() {
	lb, err := ui.NewLightbox()
	if err != nil {
		logx.Printf("lightbox unavailable: %v", err)
		return
	}
	lb.Build = a.lightboxView
	lb.OnStep = a.stepLightbox
	lb.OnCopy = a.copyLightboxCurrent
	lb.OnDelete = a.deleteLightboxCurrent
	lb.OnClose = a.closeLightbox
	a.lightbox = lb
}

func (a *App) galleryFor(s *session.Session) *galleryCache {
	if s == nil {
		return nil
	}
	if a.galleries == nil {
		a.galleries = map[string]*galleryCache{}
	}
	id := s.Meta.ID
	if gc, ok := a.galleries[id]; ok {
		return gc
	}
	imgs, err := s.Images()
	if err != nil {
		logx.Printf("reading gallery of %s: %v", id, err)
	}
	gc := &galleryCache{
		dir:     s.Dir,
		images:  imgs,
		thumbs:  map[string]*cachedThumb{},
		loading: map[string]bool{},
		state:   &ui.GalleryState{},
	}
	a.galleries[id] = gc
	for _, img := range imgs {
		a.ensureThumbLoaded(id, s, gc, img)
	}
	return gc
}

func (a *App) dropGallery(id string) {
	if a.lbSessID == id {
		a.closeLightbox()
		if a.lightbox != nil {
			a.lightbox.Close()
		}
	}
	delete(a.galleries, id)
}

func (a *App) ensureThumbLoaded(sessID string, s *session.Session, gc *galleryCache, meta session.NoteImage) {
	if gc == nil || gc.thumbs[meta.ID] != nil || gc.loading[meta.ID] {
		return
	}
	gc.loading[meta.ID] = true
	go func() {
		im, err := s.ReadImageThumb(meta)
		var ct *cachedThumb
		if err == nil && im != nil {
			pix, w, h := ui.ImageToBGRA(im)
			if len(pix) > 0 {
				ct = &cachedThumb{w: w, h: h, pix: pix}
			}
		} else if err != nil {
			logx.Printf("loading thumbnail %s/%s: %v", sessID, meta.ID, err)
		}
		if a.tray == nil {
			return
		}
		a.tray.Post(func() {
			cur := a.galleries[sessID]
			if cur == nil {
				return
			}
			delete(cur.loading, meta.ID)
			if ct != nil {
				cur.thumbs[meta.ID] = ct
			}
			a.invalidate()
		})
	}()
}

// notesGalleryNode builds the horizontal image gallery for s (peek=true on the
// session page card, peek=false inside FloatWindow's bottom footer). Returns nil
// when the session has no images so nothing extra takes vertical space.
func (a *App) notesGalleryNode(s *session.Session, peek bool) ui.Node {
	if s == nil {
		return nil
	}
	gc := a.galleryFor(s)
	if gc == nil || len(gc.images) == 0 {
		return nil
	}
	items := make([]ui.GalleryItem, len(gc.images))
	id := s.Meta.ID
	var confirmID, copiedID string
	if strings.HasPrefix(a.confirm, "galdel:"+id+":") && time.Since(a.confirmAt) < 5*time.Second {
		confirmID = strings.TrimPrefix(a.confirm, "galdel:"+id+":")
	}
	if strings.HasPrefix(a.copied, "galcopy:"+id+":") && time.Since(a.copiedAt) < copiedFor {
		copiedID = strings.TrimPrefix(a.copied, "galcopy:"+id+":")
	}
	for i, img := range gc.images {
		tw, th := img.ThumbW, img.ThumbH
		var pix []byte
		if ct := gc.thumbs[img.ID]; ct != nil {
			tw, th, pix = ct.w, ct.h, ct.pix
		}
		var ts string
		if img.HasTime {
			ts = ui.Clock(img.MeetingAt)
		}
		key := fmt.Sprintf("thumb:%s:%s:%d:%dx%d", id, img.ID, img.AddedAt.UnixNano(), tw, th)
		pixCopy := pix
		items[i] = ui.GalleryItem{
			ID:        img.ID,
			Key:       key,
			ThumbW:    tw,
			ThumbH:    th,
			Pixels:    func() []byte { return pixCopy },
			Timestamp: ts,
		}
	}
	var owner uintptr
	if peek && a.win != nil {
		owner = a.win.Hwnd()
	} else if !peek && a.notesFloat != nil {
		owner = a.notesFloat.Hwnd()
	}
	return ui.ImageGallery{
		ID:        "gallery:" + id,
		Items:     items,
		State:     gc.state,
		Peek:      peek,
		ConfirmID: confirmID,
		CopiedID:  copiedID,
		OnOpen: func(idx int) {
			a.openLightbox(id, idx, owner)
		},
		OnCopy: func(idx int) {
			if idx < 0 || idx >= len(gc.images) {
				return
			}
			imgID := gc.images[idx].ID
			a.copyGalleryImage(id, imgID, "galcopy:"+id+":"+imgID)
		},
		OnDelete: func(idx int, immediate bool) {
			if idx < 0 || idx >= len(gc.images) {
				return
			}
			imgID := gc.images[idx].ID
			key := "galdel:" + id + ":" + imgID
			if immediate || (a.confirm == key && time.Since(a.confirmAt) < 5*time.Second) {
				a.confirm = ""
				a.deleteGalleryImage(id, imgID)
				return
			}
			a.confirm, a.confirmAt = key, time.Now()
			a.invalidate()
			if a.tray != nil {
				time.AfterFunc(5*time.Second, func() { a.tray.Post(a.invalidate) })
			}
		},
	}
}

func (a *App) sessionForPasteTarget(inFloat bool) *session.Session {
	if inFloat {
		if a.pinnedNotes == "" {
			return nil
		}
		if s := a.sessionByID(a.pinnedNotes); s != nil {
			return s
		}
		if a.rec != nil && a.rec.sess != nil && a.rec.sess.Meta.ID == a.pinnedNotes {
			return a.rec.sess
		}
		return nil
	}
	id, ok := strings.CutPrefix(a.page, pageSession)
	if !ok {
		return nil
	}
	if s := a.sessionByID(id); s != nil {
		return s
	}
	if a.rec != nil && a.rec.sess != nil && a.rec.sess.Meta.ID == id {
		return a.rec.sess
	}
	return nil
}

func (a *App) onWindowDropFiles(paths []string) {
	if s := a.sessionForPasteTarget(false); s != nil {
		a.ingestImages(s, nil, paths)
	}
}

func (a *App) onWindowPasteImage(img image.Image, files []string) {
	if s := a.sessionForPasteTarget(false); s != nil {
		a.ingestImages(s, img, files)
	}
}

func (a *App) onFloatDropFiles(paths []string) {
	if s := a.sessionForPasteTarget(true); s != nil {
		a.ingestImages(s, nil, paths)
	}
}

func (a *App) onFloatPasteImage(img image.Image, files []string) {
	if s := a.sessionForPasteTarget(true); s != nil {
		a.ingestImages(s, img, files)
	}
}

func (a *App) currentMeetingTime(s *session.Session) (time.Duration, bool) {
	if a.isRecording(s) && a.rec != nil {
		return time.Since(a.rec.started), true
	}
	return 0, false
}

// ingestImages compresses, encrypts, and stores clipboard screenshots or dropped
// image files in s on a background goroutine, then updates the gallery and scrolls
// to the right edge.
func (a *App) ingestImages(s *session.Session, pastedImg image.Image, filePaths []string) {
	if s == nil || !a.vaultReady() {
		return
	}
	var validFiles []string
	for _, p := range filePaths {
		if session.IsSupportedImageFile(p) {
			validFiles = append(validFiles, p)
		}
	}
	if pastedImg == nil && len(validFiles) == 0 {
		return
	}

	meetingAt, hasTime := a.currentMeetingTime(s)
	sessCopy := &session.Session{Dir: s.Dir, Meta: s.Meta}
	sessID := s.Meta.ID

	go func() {
		type stored struct {
			meta  session.NoteImage
			thumb *cachedThumb
		}
		var added []stored
		storeOne := func(im image.Image) {
			if im == nil {
				return
			}
			meta, err := sessCopy.AddImage(im, meetingAt, hasTime)
			if err != nil {
				logx.Printf("adding image to %s: %v", sessID, err)
				return
			}
			var ct *cachedThumb
			if th, err := sessCopy.ReadImageThumb(meta); err == nil && th != nil {
				pix, w, h := ui.ImageToBGRA(th)
				if len(pix) > 0 {
					ct = &cachedThumb{w: w, h: h, pix: pix}
				}
			}
			added = append(added, stored{meta: meta, thumb: ct})
			logx.Printf("notes image added to %s: %s (%dx%d)", sessID, meta.ID, meta.Width, meta.Height)
		}

		if pastedImg != nil {
			storeOne(pastedImg)
		}
		for _, path := range validFiles {
			im, err := decodeSupportedImageFile(path)
			if err != nil {
				logx.Printf("decoding dropped image for %s: %v", sessID, err)
				continue
			}
			storeOne(im)
		}
		if len(added) == 0 || a.tray == nil {
			return
		}
		a.tray.Post(func() {
			gc := a.galleryFor(sessCopy)
			seen := make(map[string]bool, len(gc.images))
			for _, cur := range gc.images {
				seen[cur.ID] = true
			}
			for _, item := range added {
				if !seen[item.meta.ID] {
					gc.images = append(gc.images, item.meta)
					seen[item.meta.ID] = true
				}
				if item.thumb != nil {
					gc.thumbs[item.meta.ID] = item.thumb
				}
			}
			gc.state.ScrollToEnd = true
			a.reloadSessions()
			a.invalidate()
		})
	}()
}

func decodeSupportedImageFile(path string) (image.Image, error) {
	const maxBytes = 64 << 20
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) == 0 || len(data) > maxBytes {
		return nil, session.ErrInvalidImage
	}
	if len(data) >= 2 && data[0] == 'B' && data[1] == 'M' {
		return ui.DecodeBMP(data)
	}
	return session.DecodeImageBytes(data)
}

func (a *App) openLightbox(sessID string, idx int, ownerHwnd uintptr) {
	gc := a.galleries[sessID]
	if gc == nil || len(gc.images) == 0 {
		return
	}
	idx = max(0, min(len(gc.images)-1, idx))
	a.lbSessID = sessID
	a.lbIndex = idx
	a.lbFullKey, a.lbFullW, a.lbFullH, a.lbFullPix = "", 0, 0, nil
	a.loadLightboxFull(sessID, gc.images[idx])
	if a.lightbox != nil {
		a.lightbox.Open(ownerHwnd)
	}
}

func (a *App) lightboxView() (img ui.LightboxImage, index, total int, ok bool) {
	if a.lbSessID == "" {
		return ui.LightboxImage{}, 0, 0, false
	}
	gc := a.galleries[a.lbSessID]
	if gc == nil || len(gc.images) == 0 {
		return ui.LightboxImage{}, 0, 0, false
	}
	idx := max(0, min(len(gc.images)-1, a.lbIndex))
	meta := gc.images[idx]
	fullKey := lightboxFullKey(a.lbSessID, meta, a.lbFullW, a.lbFullH)

	caption := fmt.Sprintf("%d / %d", idx+1, len(gc.images))
	if meta.HasTime {
		caption += " · " + ui.Clock(meta.MeetingAt)
	} else if !meta.AddedAt.IsZero() {
		caption += " · " + meta.AddedAt.Local().Format("15:04")
	}

	if a.lbFullKey == fullKey && len(a.lbFullPix) > 0 && a.lbFullW > 0 && a.lbFullH > 0 {
		pix := a.lbFullPix
		return ui.LightboxImage{
			Key:     fullKey,
			W:       a.lbFullW,
			H:       a.lbFullH,
			Pixels:  func() []byte { return pix },
			Caption: caption,
		}, idx, len(gc.images), true
	}

	if ct := gc.thumbs[meta.ID]; ct != nil && len(ct.pix) > 0 {
		pix := ct.pix
		return ui.LightboxImage{
			Key:     fmt.Sprintf("thumb:%s:%s:%d:%dx%d", a.lbSessID, meta.ID, meta.AddedAt.UnixNano(), ct.w, ct.h),
			W:       ct.w,
			H:       ct.h,
			Pixels:  func() []byte { return pix },
			Caption: caption,
		}, idx, len(gc.images), true
	}

	return ui.LightboxImage{Caption: caption}, idx, len(gc.images), true
}

func lightboxFullKey(sessID string, meta session.NoteImage, w, h int) string {
	return fmt.Sprintf("full:%s:%s:%d:%dx%d", sessID, meta.ID, meta.AddedAt.UnixNano(), w, h)
}

func (a *App) stepLightbox(delta int) {
	gc := a.galleries[a.lbSessID]
	if gc == nil || len(gc.images) == 0 {
		return
	}
	next := max(0, min(len(gc.images)-1, a.lbIndex+delta))
	if next == a.lbIndex {
		return
	}
	a.lbIndex = next
	a.lbFullKey, a.lbFullW, a.lbFullH, a.lbFullPix = "", 0, 0, nil
	a.loadLightboxFull(a.lbSessID, gc.images[next])
	if a.lightbox != nil {
		a.lightbox.Refresh()
	}
}

func (a *App) copyLightboxCurrent() {
	sessID := a.lbSessID
	gc := a.galleries[sessID]
	if gc == nil || len(gc.images) == 0 {
		return
	}
	idx := max(0, min(len(gc.images)-1, a.lbIndex))
	a.copyGalleryImage(sessID, gc.images[idx].ID, "")
}

// copyGalleryImage decrypts imgID in memory and writes it to the Windows
// clipboard as portable PNG + CF_DIB bitmap formats (never leaving plaintext
// image files on disk).
func (a *App) copyGalleryImage(sessID, imgID, copiedKey string) {
	if !a.vaultReady() || a.tray == nil {
		return
	}
	gc := a.galleries[sessID]
	if gc == nil {
		if s := a.sessionByID(sessID); s != nil {
			gc = a.galleryFor(s)
		}
	}
	if gc == nil {
		return
	}
	var meta session.NoteImage
	found := false
	for _, img := range gc.images {
		if img.ID == imgID {
			meta = img
			found = true
			break
		}
	}
	if !found {
		return
	}
	s := &session.Session{Dir: gc.dir}
	hwnd := a.tray.Hwnd()
	go func() {
		im, err := s.ReadImageFull(meta)
		if err != nil {
			logx.Printf("copying notes image %s/%s: %v", sessID, imgID, err)
			return
		}
		if err := ui.SetClipboardImage(hwnd, im); err != nil {
			logx.Printf("setting clipboard image %s/%s: %v", sessID, imgID, err)
			return
		}
		if copiedKey == "" || a.tray == nil {
			return
		}
		a.tray.Post(func() {
			a.copied, a.copiedAt = copiedKey, time.Now()
			a.invalidate()
			time.AfterFunc(copiedFor, func() {
				if a.tray != nil {
					a.tray.Post(a.invalidate)
				}
			})
		})
	}()
}

func (a *App) deleteLightboxCurrent() {
	sessID := a.lbSessID
	gc := a.galleries[sessID]
	if gc == nil || len(gc.images) == 0 {
		return
	}
	idx := max(0, min(len(gc.images)-1, a.lbIndex))
	a.deleteGalleryImage(sessID, gc.images[idx].ID)
}

func (a *App) deleteGalleryImage(sessID, imgID string) {
	gc := a.galleries[sessID]
	if gc == nil || len(gc.images) == 0 {
		return
	}
	idx := -1
	for i, img := range gc.images {
		if img.ID == imgID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return
	}
	s := &session.Session{Dir: gc.dir}
	if err := s.DeleteImage(imgID); err != nil {
		logx.Printf("deleting notes image %s/%s: %v", sessID, imgID, err)
		return
	}
	delete(gc.thumbs, imgID)
	gc.images = append(gc.images[:idx], gc.images[idx+1:]...)
	logx.Printf("notes image deleted from %s: %s", sessID, imgID)

	if a.lbSessID == sessID {
		a.lbFullKey, a.lbFullW, a.lbFullH, a.lbFullPix = "", 0, 0, nil
		if len(gc.images) == 0 {
			a.closeLightbox()
			if a.lightbox != nil {
				a.lightbox.Close()
			}
		} else {
			if a.lbIndex >= len(gc.images) {
				a.lbIndex = len(gc.images) - 1
			}
			a.loadLightboxFull(sessID, gc.images[a.lbIndex])
			if a.lightbox != nil {
				a.lightbox.Refresh()
			}
		}
	}
	a.reloadSessions()
	a.invalidate()
}

func (a *App) closeLightbox() {
	a.lbSessID = ""
	a.lbIndex = 0
	a.lbFullKey, a.lbFullW, a.lbFullH, a.lbFullPix = "", 0, 0, nil
}

func (a *App) loadLightboxFull(sessID string, meta session.NoteImage) {
	gc := a.galleries[sessID]
	if gc == nil || a.tray == nil {
		return
	}
	s := &session.Session{Dir: gc.dir}
	go func() {
		im, err := s.ReadImageFull(meta)
		if err != nil {
			logx.Printf("decoding full image %s/%s: %v", sessID, meta.ID, err)
			return
		}
		pix, w, h := ui.ImageToBGRA(im)
		if len(pix) == 0 {
			return
		}
		key := lightboxFullKey(sessID, meta, w, h)
		a.tray.Post(func() {
			if a.lbSessID != sessID {
				return
			}
			curGC := a.galleries[sessID]
			if curGC == nil || a.lbIndex < 0 || a.lbIndex >= len(curGC.images) {
				return
			}
			cur := curGC.images[a.lbIndex]
			if cur.ID != meta.ID || !cur.AddedAt.Equal(meta.AddedAt) {
				return
			}
			a.lbFullKey, a.lbFullW, a.lbFullH, a.lbFullPix = key, w, h, pix
			if a.lightbox != nil && a.lightbox.Visible() {
				a.lightbox.Refresh()
			}
		})
	}()
}
