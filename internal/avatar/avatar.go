// Package avatar turns an uploaded photo into a small square JPEG. Nothing of
// the original file survives: no metadata, such as the place it was taken, and
// nothing that hides in it.
package avatar

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	_ "image/png" // accepted next to JPEG

	"golang.org/x/image/draw"
)

const (
	// MaxUpload is plenty: the website shrinks photos before it sends them.
	MaxUpload = 5 << 20
	// Size is the width and height of the result.
	Size = 256

	// maxPixels keeps a small file from unpacking to gigabytes.
	maxPixels = 2048 * 2048
	quality   = 85
)

var ErrTooLarge = errors.New("avatar: too many pixels")

// Encode crops the middle of a JPEG or PNG.
func Encode(raw []byte) ([]byte, error) {
	config, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	if config.Width < 1 || config.Height < 1 {
		return nil, errors.New("avatar: empty image")
	}
	if int64(config.Width)*int64(config.Height) > maxPixels {
		return nil, ErrTooLarge
	}
	source, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	b := source.Bounds()
	side := min(b.Dx(), b.Dy())
	from := image.Pt(b.Min.X+(b.Dx()-side)/2, b.Min.Y+(b.Dy()-side)/2)
	target := image.NewRGBA(image.Rect(0, 0, Size, Size))
	// JPEG has no transparency.
	draw.Draw(target, target.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	draw.CatmullRom.Scale(target, target.Bounds(), source, image.Rectangle{Min: from, Max: from.Add(image.Pt(side, side))}, draw.Over, nil)
	var out bytes.Buffer
	err = jpeg.Encode(&out, target, &jpeg.Options{Quality: quality})
	return out.Bytes(), err
}
