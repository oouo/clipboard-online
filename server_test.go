package main

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"github.com/gen2brain/h265/heic"
)

func useTempDir(t *testing.T, reserveHistory bool) string {
	t.Helper()
	dir := t.TempDir()
	previous := app
	app = &Application{config: &Config{TempDir: dir, ReserveHistory: reserveHistory}}
	t.Cleanup(func() { app = previous })
	return dir
}

func heicSample(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 64, 96))
	for y := 0; y < 96; y++ {
		for x := 0; x < 64; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: uint8(x * 3), B: uint8(y * 2), A: 255})
		}
	}
	var data bytes.Buffer
	if err := heic.Encode(&data, img, heic.EncodeOptions{Lossless: true}); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}

func TestPrepareHEICScreenshot(t *testing.T) {
	dir := useTempDir(t, false)
	original := heicSample(t)
	existing := filepath.Join(dir, "截图.png")
	if err := os.WriteFile(existing, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	paths, bitmap := prepareClipboardFiles([]File{
		{Name: "-", Base64: "-"},
		{Name: "截图.HEIC", Base64: base64.StdEncoding.EncodeToString(original)},
	})
	if len(paths) != 1 || paths[0] != filepath.Join(dir, "截图(1).png") || bitmap == nil {
		t.Fatalf("paths = %v, bitmap = %T", paths, bitmap)
	}
	pngData, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(pngData))
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds() != image.Rect(0, 0, 64, 96) || img.Bounds() != bitmap.Bounds() ||
		color.NRGBAModel.Convert(img.At(15, 80)) != color.NRGBAModel.Convert(bitmap.At(15, 80)) {
		t.Fatal("PNG and clipboard bitmap differ")
	}
	heicPath := filepath.Join(dir, "截图.HEIC")
	if data, err := os.ReadFile(heicPath); err != nil || !bytes.Equal(data, original) {
		t.Fatalf("original HEIC was not preserved: %v", err)
	}
	prepareClipboardFiles([]File{{Name: "bad.heic", Base64: "!"}})
	if _, err := os.Stat(paths[0]); err != nil {
		t.Fatalf("invalid upload broke the previous clipboard: %v", err)
	}
	cleanTempFiles()
	if _, err := os.Stat(heicPath); !os.IsNotExist(err) {
		t.Fatal("original HEIC was not cleaned up")
	}
	if _, err := os.Stat(paths[0]); !os.IsNotExist(err) {
		t.Fatal("converted PNG was not cleaned up")
	}
	if data, err := os.ReadFile(existing); err != nil || string(data) != "keep" {
		t.Fatal("unrelated file was changed")
	}
}

func TestPrepareClipboardFiles(t *testing.T) {
	heicData := base64.StdEncoding.EncodeToString(heicSample(t))
	for _, tc := range []struct {
		name   string
		files  []File
		want   []string
		bitmap bool
	}{
		{"heif", []File{{Name: "photo.heif", Base64: heicData}}, []string{"photo.png"}, true},
		{"no extension", []File{{Name: "screen", Base64: heicData}}, []string{"screen.png"}, true},
		{"damaged", []File{{Name: "bad.heic", Base64: "YWJj"}}, []string{"bad.heic"}, false},
		{"invalid base64", []File{{Name: "bad.heic", Base64: "!"}}, nil, false},
		{"ordinary", []File{{Name: "a.txt", Base64: "YWJj"}}, []string{"a.txt"}, false},
		{"multiple", []File{{Name: "a.heic", Base64: heicData}, {Name: "b.txt", Base64: "YWJj"}}, []string{"a.heic", "b.txt"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := useTempDir(t, true)
			paths, bitmap := prepareClipboardFiles(tc.files)
			if len(paths) != len(tc.want) || (bitmap != nil) != tc.bitmap {
				t.Fatalf("paths = %v, bitmap = %T", paths, bitmap)
			}
			cleanTempFiles()
			for i, name := range tc.want {
				if paths[i] != filepath.Join(dir, name) {
					t.Fatalf("path = %q, want %q", paths[i], name)
				}
				if _, err := os.Stat(paths[i]); err != nil {
					t.Fatal(err)
				}
				f := tc.files[i]
				want, _ := f.Bytes()
				if data, err := os.ReadFile(filepath.Join(dir, f.Name)); err != nil || !bytes.Equal(data, want) {
					t.Fatalf("file %q changed: %v", f.Name, err)
				}
			}
		})
	}
}
