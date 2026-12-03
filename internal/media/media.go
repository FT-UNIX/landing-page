// Package media checks uploaded images by their content and rewrites them without metadata
// (camera details, GPS position, comments). Only JPEG, PNG, GIF and WebP are accepted. SVG is
// refused because it can carry scripts.
package media

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"net/http"

	"golang.org/x/image/webp"
)

// MaxBytes is the largest upload accepted.
const MaxBytes = 5 << 20

// MaxPixels guards against images that are small files but huge once decoded.
const MaxPixels = 40_000_000

// ErrType is returned for anything that is not a JPEG, PNG, GIF or WebP image.
var ErrType = errors.New("is not a supported image. Use JPEG, PNG, WebP or GIF")

// Image is a checked, cleaned image.
type Image struct {
	Data   []byte
	MIME   string
	Ext    string
	Width  int
	Height int
}

// Process checks data and returns the cleaned image.
func Process(data []byte) (*Image, error) {
	mime := http.DetectContentType(data)
	var ext string
	switch mime {
	case "image/jpeg":
		ext = ".jpg"
	case "image/png":
		ext = ".png"
	case "image/gif":
		ext = ".gif"
	case "image/webp":
		ext = ".webp"
	default:
		return nil, ErrType
	}
	var cfg image.Config
	var err error
	if mime == "image/webp" {
		cfg, err = webp.DecodeConfig(bytes.NewReader(data))
	} else {
		cfg, _, err = image.DecodeConfig(bytes.NewReader(data))
	}
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return nil, ErrType
	}
	if cfg.Width*cfg.Height > MaxPixels || cfg.Width > 12000 || cfg.Height > 12000 {
		return nil, fmt.Errorf("is %dx%d pixels. The limit is 40 megapixels", cfg.Width, cfg.Height)
	}
	var out bytes.Buffer
	switch mime {
	case "image/jpeg":
		img, err := jpeg.Decode(bytes.NewReader(data))
		if err != nil {
			return nil, ErrType
		}
		err = jpeg.Encode(&out, img, &jpeg.Options{Quality: 88})
		if err != nil {
			return nil, err
		}
	case "image/png":
		img, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			return nil, ErrType
		}
		if err := (&png.Encoder{CompressionLevel: png.BestCompression}).Encode(&out, img); err != nil {
			return nil, err
		}
	case "image/gif":
		g, err := gif.DecodeAll(bytes.NewReader(data))
		if err != nil {
			return nil, ErrType
		}
		if len(g.Image)*cfg.Width*cfg.Height > 4*MaxPixels {
			return nil, errors.New("has too many frames for its size")
		}
		if err := gif.EncodeAll(&out, g); err != nil {
			return nil, err
		}
	case "image/webp":
		if _, err := webp.Decode(bytes.NewReader(data)); err != nil {
			return nil, ErrType
		}
		clean, err := stripWebP(data)
		if err != nil {
			return nil, ErrType
		}
		out.Write(clean)
	}
	return &Image{Data: out.Bytes(), MIME: mime, Ext: ext, Width: cfg.Width, Height: cfg.Height}, nil
}

// stripWebP removes the EXIF and XMP chunks from a WebP file and clears their flags. There is
// no WebP encoder in Go's standard library or x/image, so the file is kept and only its
// metadata chunks go. Animated WebP is kept as is (x/image cannot decode it, so Process has
// refused it already).
func stripWebP(b []byte) ([]byte, error) {
	if len(b) < 12 || string(b[0:4]) != "RIFF" || string(b[8:12]) != "WEBP" {
		return nil, errors.New("not webp")
	}
	var out bytes.Buffer
	out.Write([]byte("RIFF\x00\x00\x00\x00WEBP"))
	p := 12
	for p+8 <= len(b) {
		id := string(b[p : p+4])
		size := int(binary.LittleEndian.Uint32(b[p+4 : p+8]))
		end := p + 8 + size + size%2 // chunks are padded to an even size
		if size < 0 || p+8+size > len(b) {
			return nil, errors.New("truncated chunk")
		}
		if end > len(b) {
			end = len(b)
		}
		chunk := append([]byte(nil), b[p:end]...)
		switch id {
		case "EXIF", "XMP ":
			// dropped
		case "VP8X":
			if len(chunk) > 8 {
				chunk[8] &^= 0x08 | 0x04 // EXIF and XMP flags
			}
			out.Write(chunk)
		default:
			out.Write(chunk)
		}
		p = end
	}
	res := out.Bytes()
	binary.LittleEndian.PutUint32(res[4:8], uint32(len(res)-8))
	return res, nil
}
