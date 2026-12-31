// Package photo prepares pictures that clients upload for their landing page.
// Every picture is drawn again, so no metadata survives, such as the place it
// was taken, and nothing that hides in the file.
package photo

import (
	"bytes"
	"errors"
	"image"
	"image/jpeg"
	"image/png"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp" // accepted next to JPEG and PNG
)

const (
	// MaxUpload is plenty: the website shrinks photos before it sends them.
	MaxUpload = 15 << 20
	// MaxSide is sharp on a large screen.
	MaxSide = 2000
	// maxClearSide is for pictures with transparency, such as logos, which take
	// much more space.
	maxClearSide = 1200

	// maxPixels keeps a small file from unpacking to gigabytes.
	maxPixels = 16_000_000
	quality   = 82
)

var ErrTooLarge = errors.New("photo: too many pixels")

// Encode returns a JPEG, or a PNG when the picture has transparent parts, and
// the matching file extension.
func Encode(raw []byte) (out []byte, extension string, err error) {
	config, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, "", err
	}
	if config.Width < 1 || config.Height < 1 {
		return nil, "", errors.New("photo: empty image")
	}
	if int64(config.Width)*int64(config.Height) > maxPixels {
		return nil, "", ErrTooLarge
	}
	source, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, "", err
	}
	known, ok := source.(interface{ Opaque() bool })
	clear := !ok || !known.Opaque()
	side := MaxSide
	if clear {
		side = maxClearSide
	}
	b := source.Bounds()
	width, height := b.Dx(), b.Dy()
	if longest := max(width, height); longest > side {
		width, height = max(1, width*side/longest), max(1, height*side/longest)
	}
	target := image.NewNRGBA(image.Rect(0, 0, width, height))
	if width == b.Dx() && height == b.Dy() {
		draw.Draw(target, target.Bounds(), source, b.Min, draw.Src)
	} else {
		draw.CatmullRom.Scale(target, target.Bounds(), source, b, draw.Src, nil)
	}
	var buffer bytes.Buffer
	if clear {
		err = png.Encode(&buffer, target)
		return buffer.Bytes(), "png", err
	}
	err = jpeg.Encode(&buffer, target, &jpeg.Options{Quality: quality})
	return buffer.Bytes(), "jpg", err
}
