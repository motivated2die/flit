package ui

import (
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"math/bits"
)

var errUnsupportedDIB = errors.New("ui: unsupported DIB image format")

// ImageToBGRA converts any image.Image into tightly-packed premultiplied BGRA
// pixels matching dxgiFormatB8G8R8A8UNorm (top-down row order).
func ImageToBGRA(img image.Image) (pix []byte, w, h int) {
	if img == nil {
		return nil, 0, 0
	}
	b := img.Bounds()
	w, h = b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil, 0, 0
	}
	pix = make([]byte, 4*w*h)

	switch im := img.(type) {
	case *image.YCbCr:
		for y := 0; y < h; y++ {
			row := y * w * 4
			sy := b.Min.Y + y
			for x := 0; x < w; x++ {
				sx := b.Min.X + x
				yi := im.YOffset(sx, sy)
				ci := im.COffset(sx, sy)
				r, g, bl := color.YCbCrToRGB(im.Y[yi], im.Cb[ci], im.Cr[ci])
				off := row + x*4
				pix[off] = bl
				pix[off+1] = g
				pix[off+2] = r
				pix[off+3] = 255
			}
		}
		return pix, w, h
	case *image.RGBA:
		for y := 0; y < h; y++ {
			srcOff := im.PixOffset(b.Min.X, b.Min.Y+y)
			dstOff := y * w * 4
			for x := 0; x < w; x++ {
				pix[dstOff] = im.Pix[srcOff+2]
				pix[dstOff+1] = im.Pix[srcOff+1]
				pix[dstOff+2] = im.Pix[srcOff]
				pix[dstOff+3] = im.Pix[srcOff+3]
				srcOff += 4
				dstOff += 4
			}
		}
		return pix, w, h
	case *image.NRGBA:
		for y := 0; y < h; y++ {
			srcOff := im.PixOffset(b.Min.X, b.Min.Y+y)
			dstOff := y * w * 4
			for x := 0; x < w; x++ {
				a := uint32(im.Pix[srcOff+3])
				r := (uint32(im.Pix[srcOff])*a + 127) / 255
				g := (uint32(im.Pix[srcOff+1])*a + 127) / 255
				bl := (uint32(im.Pix[srcOff+2])*a + 127) / 255
				pix[dstOff] = uint8(bl)
				pix[dstOff+1] = uint8(g)
				pix[dstOff+2] = uint8(r)
				pix[dstOff+3] = uint8(a)
				srcOff += 4
				dstOff += 4
			}
		}
		return pix, w, h
	}

	for y := 0; y < h; y++ {
		dstOff := y * w * 4
		for x := 0; x < w; x++ {
			pr, pg, pb, pa := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
			pix[dstOff] = uint8(pb >> 8)
			pix[dstOff+1] = uint8(pg >> 8)
			pix[dstOff+2] = uint8(pr >> 8)
			pix[dstOff+3] = uint8(pa >> 8)
			dstOff += 4
		}
	}
	return pix, w, h
}

// DecodeBMP decodes a Windows BMP file payload ("BM" 14-byte header + DIB).
func DecodeBMP(bmp []byte) (image.Image, error) {
	if len(bmp) < 14+40 || bmp[0] != 'B' || bmp[1] != 'M' {
		return nil, errUnsupportedDIB
	}
	pixOff := int(binary.LittleEndian.Uint32(bmp[10:14]))
	if pixOff > 14 && pixOff <= len(bmp) {
		hdrLen := int(binary.LittleEndian.Uint32(bmp[14:18]))
		if 14+hdrLen <= pixOff {
			// Pass contiguous header + pixel bytes when GAP/color-table sits cleanly before pixOff,
			// otherwise DecodeDIB handles standard packed DIBs starting at byte 14.
			_ = hdrLen
		}
	}
	return DecodeDIB(bmp[14:])
}

// DecodeDIB decodes a Windows CF_DIB or CF_DIBV5 memory block into an RGBA image.
// Supports 24-bpp and 32-bpp BI_RGB / BI_BITFIELDS bitmaps (top-down or bottom-up)
// and treats all-zero alpha channels on 32-bpp GDI screenshots as opaque.
func DecodeDIB(dib []byte) (image.Image, error) {
	if len(dib) < 40 {
		return nil, errUnsupportedDIB
	}
	hdrSize := int(binary.LittleEndian.Uint32(dib[0:4]))
	if hdrSize < 40 || hdrSize > len(dib) {
		return nil, errUnsupportedDIB
	}
	w := int(int32(binary.LittleEndian.Uint32(dib[4:8])))
	rawH := int(int32(binary.LittleEndian.Uint32(dib[8:12])))
	topDown := rawH < 0
	h := rawH
	if h < 0 {
		h = -h
	}
	if w <= 0 || h <= 0 || w > 16384 || h > 16384 {
		return nil, errUnsupportedDIB
	}
	planes := binary.LittleEndian.Uint16(dib[12:14])
	bpp := binary.LittleEndian.Uint16(dib[14:16])
	comp := binary.LittleEndian.Uint32(dib[16:20])
	clrUsed := int(binary.LittleEndian.Uint32(dib[32:36]))
	if planes != 1 || (bpp != 24 && bpp != 32) {
		return nil, errUnsupportedDIB
	}

	const (
		biRGB       = 0
		biBitfields = 3
	)
	var rMask, gMask, bMask, aMask uint32
	pixOff := hdrSize
	switch comp {
	case biRGB:
		rMask, gMask, bMask = 0x00FF0000, 0x0000FF00, 0x000000FF
		if clrUsed > 0 && bpp <= 8 {
			pixOff += clrUsed * 4
		}
	case biBitfields:
		if bpp != 32 {
			return nil, errUnsupportedDIB
		}
		if hdrSize >= 56 {
			rMask = binary.LittleEndian.Uint32(dib[40:44])
			gMask = binary.LittleEndian.Uint32(dib[44:48])
			bMask = binary.LittleEndian.Uint32(dib[48:52])
			aMask = binary.LittleEndian.Uint32(dib[52:56])
		} else {
			if hdrSize == 40 {
				if len(dib) < hdrSize+12 {
					return nil, errUnsupportedDIB
				}
				rMask = binary.LittleEndian.Uint32(dib[40:44])
				gMask = binary.LittleEndian.Uint32(dib[44:48])
				bMask = binary.LittleEndian.Uint32(dib[48:52])
				pixOff += 12
			} else if hdrSize >= 52 {
				rMask = binary.LittleEndian.Uint32(dib[40:44])
				gMask = binary.LittleEndian.Uint32(dib[44:48])
				bMask = binary.LittleEndian.Uint32(dib[48:52])
			} else {
				return nil, errUnsupportedDIB
			}
		}
	default:
		return nil, errUnsupportedDIB
	}

	stride := ((w*int(bpp) + 31) / 32) * 4
	need := pixOff + stride*h
	if need > len(dib) {
		return nil, errUnsupportedDIB
	}

	out := image.NewNRGBA(image.Rect(0, 0, w, h))
	pix := dib[pixOff:]

	if bpp == 24 {
		for y := 0; y < h; y++ {
			srcY := h - 1 - y
			if topDown {
				srcY = y
			}
			srcRow := pix[srcY*stride : srcY*stride+w*3]
			dstRow := out.Pix[y*out.Stride:]
			for x := 0; x < w; x++ {
				so, do := x*3, x*4
				dstRow[do] = srcRow[so+2]
				dstRow[do+1] = srcRow[so+1]
				dstRow[do+2] = srcRow[so]
				dstRow[do+3] = 255
			}
		}
		return out, nil
	}

	hasNonZeroAlpha := false
	for y := 0; y < h; y++ {
		srcY := h - 1 - y
		if topDown {
			srcY = y
		}
		srcRow := pix[srcY*stride : srcY*stride+w*4]
		dstRow := out.Pix[y*out.Stride:]
		for x := 0; x < w; x++ {
			px := binary.LittleEndian.Uint32(srcRow[x*4 : x*4+4])
			r := extractMask8(px, rMask)
			g := extractMask8(px, gMask)
			b := extractMask8(px, bMask)
			var a uint8
			if aMask != 0 {
				a = extractMask8(px, aMask)
			} else if comp == biRGB {
				a = uint8(px >> 24)
			} else {
				a = 255
			}
			if a != 0 {
				hasNonZeroAlpha = true
			}
			do := x * 4
			dstRow[do] = r
			dstRow[do+1] = g
			dstRow[do+2] = b
			dstRow[do+3] = a
		}
	}

	// Many Windows GDI capture tools leave the 4th byte of 32-bpp DIBs as 0.
	if !hasNonZeroAlpha {
		for y := 0; y < h; y++ {
			dstRow := out.Pix[y*out.Stride:]
			for x := 0; x < w; x++ {
				dstRow[x*4+3] = 255
			}
		}
	}
	return out, nil
}

// EncodeDIB encodes img as a standard 24-bpp bottom-up BI_RGB Windows CF_DIB
// payload (40-byte BITMAPINFOHEADER followed by BGR rows padded to 4 bytes).
func EncodeDIB(img image.Image) ([]byte, error) {
	if img == nil {
		return nil, errUnsupportedDIB
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 || w > 16384 || h > 16384 {
		return nil, errUnsupportedDIB
	}
	stride := ((w*24 + 31) / 32) * 4
	pixSize := stride * h
	out := make([]byte, 40+pixSize)
	binary.LittleEndian.PutUint32(out[0:4], 40)
	binary.LittleEndian.PutUint32(out[4:8], uint32(int32(w)))
	binary.LittleEndian.PutUint32(out[8:12], uint32(int32(h)))
	binary.LittleEndian.PutUint16(out[12:14], 1)
	binary.LittleEndian.PutUint16(out[14:16], 24)
	binary.LittleEndian.PutUint32(out[20:24], uint32(pixSize))

	pix := out[40:]
	for y := 0; y < h; y++ {
		dstRow := pix[(h-1-y)*stride:]
		sy := b.Min.Y + y
		for x := 0; x < w; x++ {
			pr, pg, pb, pa := img.At(b.Min.X+x, sy).RGBA()
			// Image.At returns premultiplied 16-bit channels; composite over white.
			invA := 0xFFFF - pa
			r := (pr + invA) >> 8
			g := (pg + invA) >> 8
			bl := (pb + invA) >> 8
			do := x * 3
			dstRow[do] = uint8(min(255, bl))
			dstRow[do+1] = uint8(min(255, g))
			dstRow[do+2] = uint8(min(255, r))
		}
	}
	return out, nil
}

func extractMask8(v, mask uint32) uint8 {
	if mask == 0 {
		return 0
	}
	shift := bits.TrailingZeros32(mask)
	val := (v & mask) >> shift
	width := bits.OnesCount32(mask)
	if width == 8 {
		return uint8(val)
	}
	if width == 0 {
		return 0
	}
	maxV := uint32((1 << width) - 1)
	return uint8((val*255 + maxV/2) / maxV)
}
