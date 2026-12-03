package media

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"testing"
)

func testImage() image.Image {
	img := image.NewRGBA(image.Rect(0, 0, 16, 9))
	for x := 0; x < 16; x++ {
		img.Set(x, 4, color.RGBA{254, 119, 0, 255})
	}
	return img
}

func TestRefusesNonImages(t *testing.T) {
	for name, data := range map[string][]byte{
		"svg":         []byte(`<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"></svg>`),
		"html":        []byte(`<!doctype html><script>alert(1)</script>`),
		"empty":       {},
		"png header":  []byte("\x89PNG\r\n\x1a\n garbage that is not a png"),
		"jpeg header": []byte("\xff\xd8\xff\xe0 not really a jpeg"),
	} {
		if _, err := Process(data); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestPNG(t *testing.T) {
	var b bytes.Buffer
	png.Encode(&b, testImage())
	img, err := Process(b.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if img.MIME != "image/png" || img.Width != 16 || img.Height != 9 || img.Ext != ".png" {
		t.Fatalf("%+v", img)
	}
}

func TestJPEGLosesEXIF(t *testing.T) {
	var b bytes.Buffer
	jpeg.Encode(&b, testImage(), nil)
	raw := b.Bytes()
	exif := []byte("Exif\x00\x00GPSLatitude 38.7")
	seg := []byte{0xFF, 0xE1, 0, 0}
	binary.BigEndian.PutUint16(seg[2:], uint16(len(exif)+2))
	withExif := append(append(append([]byte{}, raw[:2]...), append(seg, exif...)...), raw[2:]...)
	img, err := Process(withExif)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(img.Data, []byte("GPSLatitude")) {
		t.Fatal("EXIF survived")
	}
}

func TestWebPLosesEXIF(t *testing.T) {
	tiny, err := os.ReadFile("testdata/tiny.webp") // 8x8 lossless, made with ImageMagick
	if err != nil {
		t.Fatal(err)
	}
	vp8l := tiny[12:]
	chunk := func(id string, body []byte) []byte {
		h := make([]byte, 8)
		copy(h, id)
		binary.LittleEndian.PutUint32(h[4:], uint32(len(body)))
		out := append(h, body...)
		if len(body)%2 == 1 {
			out = append(out, 0)
		}
		return out
	}
	vp8x := make([]byte, 10)
	vp8x[0] = 0x08 // EXIF present
	vp8x[4], vp8x[7] = 7, 7
	var f bytes.Buffer
	f.WriteString("RIFF\x00\x00\x00\x00WEBP")
	f.Write(chunk("VP8X", vp8x))
	f.Write(vp8l)
	f.Write(chunk("EXIF", []byte("GPSLatitude 38.7")))
	data := f.Bytes()
	binary.LittleEndian.PutUint32(data[4:], uint32(len(data)-8))

	img, err := Process(data)
	if err != nil {
		t.Fatal(err)
	}
	if img.Width != 8 || bytes.Contains(img.Data, []byte("GPSLatitude")) || img.Data[20]&0x08 != 0 {
		t.Fatalf("EXIF survived or wrong size: %+v", img.Width)
	}
}

func TestTooManyPixels(t *testing.T) {
	// A PNG header claiming 20000x20000 pixels.
	var b bytes.Buffer
	png.Encode(&b, image.NewGray(image.Rect(0, 0, 1, 1)))
	data := b.Bytes()
	binary.BigEndian.PutUint32(data[16:], 20000)
	binary.BigEndian.PutUint32(data[20:], 20000)
	binary.BigEndian.PutUint32(data[29:], crc32.ChecksumIEEE(data[12:29])) // IHDR's checksum
	if _, err := Process(data); err == nil || errors.Is(err, ErrType) {
		t.Fatalf("huge image: %v", err)
	}
}
