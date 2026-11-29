package session

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/motivated2die/flit/internal/vault"
)

const (
	// imageExt is the extension for encoded note image containers stored inside a session folder.
	imageExt            = ".flimg"
	flimMagic           = "FLIM"
	flimVersion         = 1
	flimHeaderSize      = 22
	maxStoredDim        = 2560
	thumbMaxH           = 180
	thumbMaxW           = 392
	fullJPEGQuality     = 86
	thumbJPEGQuality    = 82
	maxImageDecodeBytes = 64 << 20
)

var (
	// ErrInvalidImage reports malformed or unsupported image container data.
	ErrInvalidImage = errors.New("session: invalid image container")
)

// NoteImage describes an encrypted image attached to a session's notes.
type NoteImage struct {
	ID        string        `json:"id"`                  // universal sequential ID, e.g. "img-001"
	File      string        `json:"file"`                // filename inside session folder, e.g. "img-001.flimg"
	AddedAt   time.Time     `json:"addedAt"`             // UTC timestamp when pasted/dropped
	MeetingAt time.Duration `json:"meetingAt,omitempty"` // elapsed meeting duration when HasTime is true
	HasTime   bool          `json:"hasTime,omitempty"`   // whether pasted during an active recording
	Width     int           `json:"width"`               // stored full-resolution pixel width
	Height    int           `json:"height"`              // stored full-resolution pixel height
	ThumbW    int           `json:"thumbW"`              // embedded thumbnail pixel width
	ThumbH    int           `json:"thumbH"`              // embedded thumbnail pixel height
}

// IsSupportedImageFile reports whether path has a supported image file extension.
func IsSupportedImageFile(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".bmp":
		return true
	}
	return false
}

// DecodeImageBytes decodes an encoded PNG, JPEG, or GIF image (capped at 64 MiB).
func DecodeImageBytes(data []byte) (image.Image, error) {
	if len(data) == 0 || len(data) > maxImageDecodeBytes {
		return nil, ErrInvalidImage
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	return img, err
}

// DecodeImageFile opens and decodes an image file (PNG, JPEG, or GIF), capped at 64 MiB.
func DecodeImageFile(path string) (image.Image, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxImageDecodeBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxImageDecodeBytes {
		return nil, ErrInvalidImage
	}
	return DecodeImageBytes(data)
}

// EncodeNoteImage scales (if oversized), composites transparency onto white,
// embeds a fast-load JPEG thumbnail plus full-res JPEG into a single FLIM v1
// payload ready for vault encryption.
func EncodeNoteImage(src image.Image) (payload []byte, fullW, fullH, thumbW, thumbH int, err error) {
	if src == nil {
		return nil, 0, 0, 0, 0, ErrInvalidImage
	}
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if sw <= 0 || sh <= 0 {
		return nil, 0, 0, 0, 0, ErrInvalidImage
	}

	fullW, fullH = fitWithinMaxDim(sw, sh, maxStoredDim)
	fullImg := resizeImage(src, fullW, fullH)

	var fullBuf bytes.Buffer
	if err := jpeg.Encode(&fullBuf, fullImg, &jpeg.Options{Quality: fullJPEGQuality}); err != nil {
		return nil, 0, 0, 0, 0, err
	}

	thumbW, thumbH = fitThumbnail(fullW, fullH)
	thumbImg := resizeImage(fullImg, thumbW, thumbH)

	var thumbBuf bytes.Buffer
	if err := jpeg.Encode(&thumbBuf, thumbImg, &jpeg.Options{Quality: thumbJPEGQuality}); err != nil {
		return nil, 0, 0, 0, 0, err
	}

	if fullW > math.MaxUint16 || fullH > math.MaxUint16 || thumbW > math.MaxUint16 || thumbH > math.MaxUint16 {
		return nil, 0, 0, 0, 0, ErrInvalidImage
	}

	out := make([]byte, flimHeaderSize+thumbBuf.Len()+fullBuf.Len())
	copy(out[0:4], flimMagic)
	out[4] = flimVersion
	out[5] = 0
	binary.LittleEndian.PutUint16(out[6:8], uint16(fullW))
	binary.LittleEndian.PutUint16(out[8:10], uint16(fullH))
	binary.LittleEndian.PutUint16(out[10:12], uint16(thumbW))
	binary.LittleEndian.PutUint16(out[12:14], uint16(thumbH))
	binary.LittleEndian.PutUint32(out[14:18], uint32(thumbBuf.Len()))
	binary.LittleEndian.PutUint32(out[18:22], uint32(fullBuf.Len()))
	copy(out[flimHeaderSize:], thumbBuf.Bytes())
	copy(out[flimHeaderSize+thumbBuf.Len():], fullBuf.Bytes())

	return out, fullW, fullH, thumbW, thumbH, nil
}

// DecodeNoteImageThumb extracts and decodes only the embedded thumbnail from a FLIM payload.
func DecodeNoteImageThumb(payload []byte) (image.Image, error) {
	thumbData, _, err := parseFLIM(payload)
	if err != nil {
		return nil, err
	}
	return jpeg.Decode(bytes.NewReader(thumbData))
}

// DecodeNoteImageFull extracts and decodes only the stored full-resolution image from a FLIM payload.
func DecodeNoteImageFull(payload []byte) (image.Image, error) {
	_, fullData, err := parseFLIM(payload)
	if err != nil {
		return nil, err
	}
	return jpeg.Decode(bytes.NewReader(fullData))
}

func parseFLIM(payload []byte) (thumbData, fullData []byte, err error) {
	if len(payload) < flimHeaderSize || string(payload[:4]) != flimMagic || payload[4] != flimVersion {
		return nil, nil, ErrInvalidImage
	}
	thumbLen := int(binary.LittleEndian.Uint32(payload[14:18]))
	fullLen := int(binary.LittleEndian.Uint32(payload[18:22]))
	if thumbLen <= 0 || fullLen <= 0 || flimHeaderSize+thumbLen+fullLen > len(payload) {
		return nil, nil, ErrInvalidImage
	}
	off := flimHeaderSize
	return payload[off : off+thumbLen], payload[off+thumbLen : off+thumbLen+fullLen], nil
}

// Images reads the chronological list of images attached to the session's notes.
func (s *Session) Images() ([]NoteImage, error) {
	b, err := vault.ReadFile(s.Path(ImagesFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []NoteImage
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// AddImage encodes, encrypts, and stores src under a universal sequential name
// inside the session folder and appends its metadata entry to images.json.
func (s *Session) AddImage(src image.Image, meetingAt time.Duration, hasTime bool) (NoteImage, error) {
	payload, fullW, fullH, thumbW, thumbH, err := EncodeNoteImage(src)
	if err != nil {
		return NoteImage{}, err
	}

	existing, err := s.Images()
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return NoteImage{}, err
	}
	nextNum := 1
	var maxAdded time.Time
	for _, img := range existing {
		if n := parseImageSeq(img.ID); n >= nextNum {
			nextNum = n + 1
		}
		if img.AddedAt.After(maxAdded) {
			maxAdded = img.AddedAt
		}
	}
	if entries, rerr := os.ReadDir(s.Dir); rerr == nil {
		for _, e := range entries {
			if name, ok := strings.CutSuffix(e.Name(), imageExt); ok {
				if n := parseImageSeq(name); n >= nextNum {
					nextNum = n + 1
				}
			}
		}
	}
	id := fmt.Sprintf("img-%03d", nextNum)
	fileName := id + imageExt

	if err := writeAtomic(s.Path(fileName), payload); err != nil {
		return NoteImage{}, err
	}

	addedAt := time.Now().UTC()
	if !addedAt.After(maxAdded) {
		addedAt = maxAdded.Add(time.Nanosecond)
	}
	meta := NoteImage{
		ID:        id,
		File:      fileName,
		AddedAt:   addedAt,
		MeetingAt: meetingAt,
		HasTime:   hasTime,
		Width:     fullW,
		Height:    fullH,
		ThumbW:    thumbW,
		ThumbH:    thumbH,
	}
	if !hasTime {
		meta.MeetingAt = 0
	}
	existing = append(existing, meta)
	if err := s.saveImages(existing); err != nil {
		_ = os.Remove(s.Path(fileName))
		return NoteImage{}, err
	}
	return meta, nil
}

// DeleteImage removes the stored image file for id and updates images.json.
func (s *Session) DeleteImage(id string) error {
	existing, err := s.Images()
	if err != nil {
		return err
	}
	kept := make([]NoteImage, 0, len(existing))
	var removed NoteImage
	found := false
	for _, img := range existing {
		if img.ID == id && !found {
			removed = img
			found = true
			continue
		}
		kept = append(kept, img)
	}
	if !found {
		return nil
	}
	if err := s.saveImages(kept); err != nil {
		return err
	}
	if removed.File != "" {
		if err := os.Remove(s.Path(removed.File)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// ReadImageThumb reads and decrypts only the thumbnail of img.
func (s *Session) ReadImageThumb(img NoteImage) (image.Image, error) {
	if img.File == "" {
		return nil, ErrInvalidImage
	}
	b, err := vault.ReadFile(s.Path(img.File))
	if err != nil {
		return nil, err
	}
	return DecodeNoteImageThumb(b)
}

// ReadImageFull reads and decrypts the full-resolution image of img.
func (s *Session) ReadImageFull(img NoteImage) (image.Image, error) {
	if img.File == "" {
		return nil, ErrInvalidImage
	}
	b, err := vault.ReadFile(s.Path(img.File))
	if err != nil {
		return nil, err
	}
	return DecodeNoteImageFull(b)
}

// ReadImageFullJPEG reads and decrypts the portable JPEG bytes of img's
// full-resolution image without re-encoding.
func (s *Session) ReadImageFullJPEG(img NoteImage) ([]byte, error) {
	if img.File == "" {
		return nil, ErrInvalidImage
	}
	b, err := vault.ReadFile(s.Path(img.File))
	if err != nil {
		return nil, err
	}
	_, fullData, err := parseFLIM(b)
	if err != nil {
		return nil, err
	}
	return bytes.Clone(fullData), nil
}

func (s *Session) saveImages(imgs []NoteImage) error {
	if len(imgs) == 0 {
		if err := os.Remove(s.Path(ImagesFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	b, err := json.MarshalIndent(imgs, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(s.Path(ImagesFile), append(b, '\n'))
}

func parseImageSeq(id string) int {
	rest, ok := strings.CutPrefix(id, "img-")
	if !ok {
		return 0
	}
	n, err := strconv.Atoi(rest)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func fitWithinMaxDim(sw, sh, maxDim int) (int, int) {
	if sw <= maxDim && sh <= maxDim {
		return sw, sh
	}
	if sw >= sh {
		return maxDim, max(1, int(math.Round(float64(sh)*float64(maxDim)/float64(sw))))
	}
	return max(1, int(math.Round(float64(sw)*float64(maxDim)/float64(sh)))), maxDim
}

func fitThumbnail(sw, sh int) (int, int) {
	tw, th := sw, sh
	if th > thumbMaxH {
		tw = max(1, int(math.Round(float64(tw)*float64(thumbMaxH)/float64(th))))
		th = thumbMaxH
	}
	if tw > thumbMaxW {
		th = max(1, int(math.Round(float64(th)*float64(thumbMaxW)/float64(tw))))
		tw = thumbMaxW
	}
	return max(1, tw), max(1, th)
}

// resizeImage converts src into an opaque white-composited dstW×dstH RGBA image.
// Downscaling by >2× uses area averaging for crisp UI screenshots without moiré;
// otherwise bilinear interpolation (or 1:1 copy) keeps text edges clean.
func resizeImage(src image.Image, dstW, dstH int) *image.RGBA {
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	if sw <= 0 || sh <= 0 || dstW <= 0 || dstH <= 0 {
		return dst
	}

	// Flatten src onto white once so edge sampling avoids dark fringes on transparent PNGs.
	flat := toOpaqueRGBA(src)

	if sw == dstW && sh == dstH {
		copy(dst.Pix, flat.Pix)
		return dst
	}

	scaleX := float64(sw) / float64(dstW)
	scaleY := float64(sh) / float64(dstH)
	if scaleX > 2.0 || scaleY > 2.0 {
		areaResize(flat, sw, sh, dst, dstW, dstH)
		return dst
	}
	bilinearResize(flat, sw, sh, dst, dstW, dstH)
	return dst
}

func toOpaqueRGBA(src image.Image) *image.RGBA {
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	out := image.NewRGBA(image.Rect(0, 0, sw, sh))

	switch im := src.(type) {
	case *image.RGBA:
		for y := 0; y < sh; y++ {
			srcOff := im.PixOffset(sb.Min.X, sb.Min.Y+y)
			dstOff := y * out.Stride
			for x := 0; x < sw; x++ {
				sp := im.Pix[srcOff : srcOff+4]
				dp := out.Pix[dstOff : dstOff+4]
				a := uint32(sp[3])
				switch a {
				case 255:
					dp[0], dp[1], dp[2], dp[3] = sp[0], sp[1], sp[2], 255
				case 0:
					dp[0], dp[1], dp[2], dp[3] = 255, 255, 255, 255
				default:
					inv := 255 - a
					dp[0] = uint8(min(255, uint32(sp[0])+inv))
					dp[1] = uint8(min(255, uint32(sp[1])+inv))
					dp[2] = uint8(min(255, uint32(sp[2])+inv))
					dp[3] = 255
				}
				srcOff += 4
				dstOff += 4
			}
		}
		return out
	case *image.NRGBA:
		for y := 0; y < sh; y++ {
			srcOff := im.PixOffset(sb.Min.X, sb.Min.Y+y)
			dstOff := y * out.Stride
			for x := 0; x < sw; x++ {
				sp := im.Pix[srcOff : srcOff+4]
				dp := out.Pix[dstOff : dstOff+4]
				a := uint32(sp[3])
				switch a {
				case 255:
					dp[0], dp[1], dp[2], dp[3] = sp[0], sp[1], sp[2], 255
				case 0:
					dp[0], dp[1], dp[2], dp[3] = 255, 255, 255, 255
				default:
					inv := 255 - a
					dp[0] = uint8((uint32(sp[0])*a + 255*inv + 127) / 255)
					dp[1] = uint8((uint32(sp[1])*a + 255*inv + 127) / 255)
					dp[2] = uint8((uint32(sp[2])*a + 255*inv + 127) / 255)
					dp[3] = 255
				}
				srcOff += 4
				dstOff += 4
			}
		}
		return out
	}

	for y := 0; y < sh; y++ {
		dstOff := y * out.Stride
		for x := 0; x < sw; x++ {
			c := color.RGBAModel.Convert(src.At(sb.Min.X+x, sb.Min.Y+y)).(color.RGBA)
			inv := uint32(255 - c.A)
			out.Pix[dstOff] = uint8(min(255, uint32(c.R)+inv))
			out.Pix[dstOff+1] = uint8(min(255, uint32(c.G)+inv))
			out.Pix[dstOff+2] = uint8(min(255, uint32(c.B)+inv))
			out.Pix[dstOff+3] = 255
			dstOff += 4
		}
	}
	return out
}

func areaResize(src *image.RGBA, sw, sh int, dst *image.RGBA, dstW, dstH int) {
	scaleX := float64(sw) / float64(dstW)
	scaleY := float64(sh) / float64(dstH)
	for dy := 0; dy < dstH; dy++ {
		sy0 := max(0, int(math.Floor(float64(dy)*scaleY)))
		sy1 := min(sh, max(sy0+1, int(math.Ceil(float64(dy+1)*scaleY))))
		dstOff := dy * dst.Stride
		for dx := 0; dx < dstW; dx++ {
			sx0 := max(0, int(math.Floor(float64(dx)*scaleX)))
			sx1 := min(sw, max(sx0+1, int(math.Ceil(float64(dx+1)*scaleX))))
			var rSum, gSum, bSum uint64
			count := uint64((sy1 - sy0) * (sx1 - sx0))
			for sy := sy0; sy < sy1; sy++ {
				rowOff := sy*src.Stride + sx0*4
				for sx := sx0; sx < sx1; sx++ {
					rSum += uint64(src.Pix[rowOff])
					gSum += uint64(src.Pix[rowOff+1])
					bSum += uint64(src.Pix[rowOff+2])
					rowOff += 4
				}
			}
			half := count / 2
			dst.Pix[dstOff] = uint8((rSum + half) / count)
			dst.Pix[dstOff+1] = uint8((gSum + half) / count)
			dst.Pix[dstOff+2] = uint8((bSum + half) / count)
			dst.Pix[dstOff+3] = 255
			dstOff += 4
		}
	}
}

func bilinearResize(src *image.RGBA, sw, sh int, dst *image.RGBA, dstW, dstH int) {
	scaleX := float64(sw) / float64(dstW)
	scaleY := float64(sh) / float64(dstH)
	for dy := 0; dy < dstH; dy++ {
		fy := (float64(dy)+0.5)*scaleY - 0.5
		y0 := max(0, min(sh-1, int(math.Floor(fy))))
		y1 := min(sh-1, y0+1)
		wy := max(0, min(1, fy-float64(y0)))
		wy0 := 1 - wy

		row0 := y0 * src.Stride
		row1 := y1 * src.Stride
		dstOff := dy * dst.Stride

		for dx := 0; dx < dstW; dx++ {
			fx := (float64(dx)+0.5)*scaleX - 0.5
			x0 := max(0, min(sw-1, int(math.Floor(fx))))
			x1 := min(sw-1, x0+1)
			wx := max(0, min(1, fx-float64(x0)))
			wx0 := 1 - wx

			w00 := wx0 * wy0
			w10 := wx * wy0
			w01 := wx0 * wy
			w11 := wx * wy

			p00 := row0 + x0*4
			p10 := row0 + x1*4
			p01 := row1 + x0*4
			p11 := row1 + x1*4

			for c := range 3 {
				v := float64(src.Pix[p00+c])*w00 +
					float64(src.Pix[p10+c])*w10 +
					float64(src.Pix[p01+c])*w01 +
					float64(src.Pix[p11+c])*w11
				dst.Pix[dstOff+c] = uint8(min(255, max(0, int(v+0.5))))
			}
			dst.Pix[dstOff+3] = 255
			dstOff += 4
		}
	}
}
