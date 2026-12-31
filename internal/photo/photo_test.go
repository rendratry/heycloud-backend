package photo

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"
)

func encoded(t *testing.T, width, height int, c color.Color, asPNG bool) []byte {
	t.Helper()
	m := image.NewNRGBA(image.Rect(0, 0, width, height))
	for i := range width * height {
		m.Set(i%width, i/width, c)
	}
	var b bytes.Buffer
	var err error
	if asPNG {
		err = png.Encode(&b, m)
	} else {
		err = jpeg.Encode(&b, m, nil)
	}
	if err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestEncode(t *testing.T) {
	red, glass := color.NRGBA{200, 0, 0, 255}, color.NRGBA{200, 0, 0, 90}
	for name, c := range map[string]struct {
		raw           []byte
		kind          string
		width, height int
	}{
		"large photo":   {encoded(t, 3000, 1500, red, false), "jpg", 2000, 1000},
		"small photo":   {encoded(t, 300, 200, red, false), "jpg", 300, 200},
		"opaque PNG":    {encoded(t, 300, 200, red, true), "jpg", 300, 200},
		"logo":          {encoded(t, 300, 200, glass, true), "png", 300, 200},
		"large logo":    {encoded(t, 1500, 3000, glass, true), "png", 600, 1200},
		"extreme shape": {encoded(t, 4000, 1, red, true), "jpg", 2000, 1},
	} {
		// Metadata after the picture must not survive.
		out, kind, err := Encode(append(c.raw, "GPS -6.2, 106.8"...))
		if err != nil || kind != c.kind || bytes.Contains(out, []byte("GPS")) {
			t.Errorf("%s: got %s, %v", name, kind, err)
			continue
		}
		config, format, err := image.DecodeConfig(bytes.NewReader(out))
		if err != nil || config.Width != c.width || config.Height != c.height || (format == "png") != (kind == "png") {
			t.Errorf("%s: got %dx%d %s, %v", name, config.Width, config.Height, format, err)
		}
	}
	if _, _, err := Encode(encoded(t, 5000, 4000, red, true)); !errors.Is(err, ErrTooLarge) {
		t.Errorf("got %v", err)
	}
	if _, _, err := Encode([]byte("<svg onload=alert(1)>")); err == nil {
		t.Error("only pictures are accepted")
	}
}
