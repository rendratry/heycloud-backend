package avatar

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"
)

func pngOf(w, h int, at func(x, y int) color.Color) []byte {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, at(x, y))
		}
	}
	var out bytes.Buffer
	png.Encode(&out, img) //nolint:errcheck
	return out.Bytes()
}

func TestEncodeCropsTheMiddle(t *testing.T) {
	raw := pngOf(300, 100, func(x, _ int) color.Color {
		if x < 100 || x >= 200 {
			return color.NRGBA{255, 0, 0, 255}
		}
		return color.NRGBA{0, 0, 255, 255}
	})
	out, err := Encode(append(raw, "<script>alert(1)</script>"...))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out, []byte("<script>")) {
		t.Fatal("bytes of the upload must not survive")
	}
	img, err := jpeg.Decode(bytes.NewReader(out))
	if err != nil || img.Bounds() != image.Rect(0, 0, Size, Size) {
		t.Fatal(err, img)
	}
	for _, x := range []int{4, Size / 2, Size - 5} {
		if r, _, b, _ := img.At(x, 50).RGBA(); r > 0x2000 || b < 0xe000 {
			t.Fatalf("x=%d is not from the middle", x)
		}
	}
}

func TestEncodeFillsTransparency(t *testing.T) {
	out, err := Encode(pngOf(10, 10, func(int, int) color.Color { return color.Transparent }))
	if err != nil {
		t.Fatal(err)
	}
	img, _ := jpeg.Decode(bytes.NewReader(out))
	if r, g, b, _ := img.At(5, 5).RGBA(); min(r, g, b) < 0xf000 {
		t.Fatal("want white")
	}
}

func TestEncodeRefuses(t *testing.T) {
	// Claims to be huge without holding any pixels.
	bomb := pngOf(1, 1, func(int, int) color.Color { return color.White })
	binary.BigEndian.PutUint32(bomb[16:], 60000)
	binary.BigEndian.PutUint32(bomb[20:], 60000)
	binary.BigEndian.PutUint32(bomb[29:], crc32.ChecksumIEEE(bomb[12:29]))
	if _, err := Encode(bomb); !errors.Is(err, ErrTooLarge) {
		t.Fatal(err)
	}
	whole := pngOf(50, 50, func(x, y int) color.Color { return color.Gray{uint8(x * y)} })
	for name, raw := range map[string][]byte{"empty": nil, "svg": []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`),
		"gif": []byte("GIF89a\x01\x00\x01\x00\x00\x00\x00;"), "cut off": whole[:len(whole)/2]} {
		if _, err := Encode(raw); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}
