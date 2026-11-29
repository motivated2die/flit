package ui

import (
	"encoding/binary"
	"image"
	"image/color"
	"testing"
)

func TestImageToBGRA(t *testing.T) {
	im := image.NewNRGBA(image.Rect(0, 0, 2, 1))
	im.SetNRGBA(0, 0, color.NRGBA{R: 200, G: 100, B: 40, A: 255})
	im.SetNRGBA(1, 0, color.NRGBA{R: 200, G: 0, B: 0, A: 128})
	pix, w, h := ImageToBGRA(im)
	if w != 2 || h != 1 || len(pix) != 8 {
		t.Fatalf("w=%d h=%d len=%d", w, h, len(pix))
	}
	if pix[0] != 40 || pix[1] != 100 || pix[2] != 200 || pix[3] != 255 {
		t.Fatalf("pixel 0 BGRA = %v", pix[:4])
	}
	// Alpha=128 premultiplied red (~100).
	if pix[6] < 99 || pix[6] > 101 || pix[7] != 128 {
		t.Fatalf("pixel 1 premul BGRA = %v", pix[4:8])
	}
}

func TestDecodeDIB24And32AndBMP(t *testing.T) {
	// 2x2 32-bpp bottom-up BI_RGB with all-zero alpha bytes (typical Windows screenshot DIB).
	dib32 := make([]byte, 40+2*2*4)
	binary.LittleEndian.PutUint32(dib32[0:4], 40)
	binary.LittleEndian.PutUint32(dib32[4:8], 2)
	binary.LittleEndian.PutUint32(dib32[8:12], 2)
	binary.LittleEndian.PutUint16(dib32[12:14], 1)
	binary.LittleEndian.PutUint16(dib32[14:16], 32)
	// Row 0 in bottom-up DIB is visual bottom row: BGRA (10, 20, 30, 0), (40, 50, 60, 0).
	copy(dib32[40:48], []byte{10, 20, 30, 0, 40, 50, 60, 0})
	// Row 1 in bottom-up DIB is visual top row: (200, 100, 50, 0), (1, 2, 3, 0).
	copy(dib32[48:56], []byte{200, 100, 50, 0, 1, 2, 3, 0})

	im, err := DecodeDIB(dib32)
	if err != nil {
		t.Fatalf("DecodeDIB 32: %v", err)
	}
	cTopLeft := color.NRGBAModel.Convert(im.At(0, 0)).(color.NRGBA)
	if cTopLeft.R != 50 || cTopLeft.G != 100 || cTopLeft.B != 200 || cTopLeft.A != 255 {
		t.Fatalf("top-left = %+v, want {50 100 200 255}", cTopLeft)
	}
	cBotLeft := color.NRGBAModel.Convert(im.At(0, 1)).(color.NRGBA)
	if cBotLeft.R != 30 || cBotLeft.G != 20 || cBotLeft.B != 10 || cBotLeft.A != 255 {
		t.Fatalf("bot-left = %+v, want {30 20 10 255}", cBotLeft)
	}

	// 1x1 24-bpp top-down BI_RGB + "BM" wrapper.
	dib24 := make([]byte, 40+4)
	binary.LittleEndian.PutUint32(dib24[0:4], 40)
	binary.LittleEndian.PutUint32(dib24[4:8], 1)
	negOne := -1
	binary.LittleEndian.PutUint32(dib24[8:12], uint32(negOne))
	binary.LittleEndian.PutUint16(dib24[12:14], 1)
	binary.LittleEndian.PutUint16(dib24[14:16], 24)
	copy(dib24[40:43], []byte{11, 22, 33})

	bmp := append([]byte{'B', 'M', 0, 0, 0, 0, 0, 0, 0, 0, 54, 0, 0, 0}, dib24...)
	im2, err := DecodeBMP(bmp)
	if err != nil {
		t.Fatalf("DecodeBMP: %v", err)
	}
	c := color.NRGBAModel.Convert(im2.At(0, 0)).(color.NRGBA)
	if c.R != 33 || c.G != 22 || c.B != 11 || c.A != 255 {
		t.Fatalf("bmp pixel = %+v", c)
	}
}

func TestEncodeDIBRoundTripAndAlpha(t *testing.T) {
	// Odd width (5x2) exercises 4-byte BGR row padding plus white-background alpha composite.
	src := image.NewNRGBA(image.Rect(0, 0, 5, 2))
	src.SetNRGBA(0, 0, color.NRGBA{R: 15, G: 85, B: 210, A: 255})
	src.SetNRGBA(4, 1, color.NRGBA{R: 255, G: 0, B: 0, A: 0}) // fully transparent -> white
	src.SetNRGBA(2, 1, color.NRGBA{R: 40, G: 160, B: 90, A: 255})

	dib, err := EncodeDIB(src)
	if err != nil {
		t.Fatalf("EncodeDIB: %v", err)
	}
	got, err := DecodeDIB(dib)
	if err != nil {
		t.Fatalf("DecodeDIB(EncodeDIB): %v", err)
	}
	if got.Bounds().Dx() != 5 || got.Bounds().Dy() != 2 {
		t.Fatalf("bounds = %v", got.Bounds())
	}
	p00 := color.NRGBAModel.Convert(got.At(0, 0)).(color.NRGBA)
	if p00.R != 15 || p00.G != 85 || p00.B != 210 || p00.A != 255 {
		t.Fatalf("top-left pixel = %+v, want {15 85 210 255}", p00)
	}
	p41 := color.NRGBAModel.Convert(got.At(4, 1)).(color.NRGBA)
	if p41.R != 255 || p41.G != 255 || p41.B != 255 {
		t.Fatalf("transparent pixel = %+v, want composited white {255 255 255}", p41)
	}
	p21 := color.NRGBAModel.Convert(got.At(2, 1)).(color.NRGBA)
	if p21.R != 40 || p21.G != 160 || p21.B != 90 {
		t.Fatalf("bottom-mid pixel = %+v, want {40 160 90}", p21)
	}
}
