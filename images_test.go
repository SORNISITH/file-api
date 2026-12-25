package fileapi

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// photo makes a JPEG, red on the left and blue on the right, with an EXIF orientation.
func photo(w, h, turn int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{255, 0, 0, 255})
			if x >= w/2 {
				img.Set(x, y, color.RGBA{0, 0, 255, 255})
			}
		}
	}
	var out bytes.Buffer
	_ = jpeg.Encode(&out, img, nil)
	exif := append([]byte("\xff\xe1\x00\x22Exif\x00\x00MM\x00\x2a\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00"), byte(turn), 0, 0, 0, 0, 0, 0)
	return append(append([]byte("\xff\xd8"), exif...), out.Bytes()[2:]...)
}

func TestSmallImages(t *testing.T) {
	gin.SetMode(gin.TestMode)
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "files.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	a := app{gin.New(), filepath.Join(dir, "uploads")}
	if err := New(Config{Router: a.router, Auth: headerAuth{}, DB: db, Store: Disk{Dir: a.dir}, Sizes: []int{10, 40}}).Init(); err != nil {
		t.Fatal(err)
	}
	size := func(file File, query string) (image.Image, string) {
		t.Helper()
		w := a.do("GET", file.URL+query, "a")
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body)
		}
		img, kind, err := image.Decode(w.Body)
		if err != nil {
			t.Fatal(err)
		}
		return img, kind
	}
	_, file := a.upload("a", "", "photo.jpg", string(photo(80, 40, 6)))
	for range 2 { // made, then read from the storage
		img, kind := size(file, "?w=10")
		r, _, b, _ := img.At(5, 2).RGBA()
		if img.Bounds().Dx() != 10 || img.Bounds().Dy() != 20 || kind != "jpeg" || r < b {
			t.Fatal("not turned:", img.Bounds(), kind, r, b)
		}
	}
	if img, _ := size(file, "?w=40"); img.Bounds().Dx() != 80 { // 40 wide when upright: the original
		t.Error(img.Bounds())
	}
	if a.saved(t) != 2 {
		t.Error("files:", a.saved(t))
	}
	if w := a.do("GET", file.URL+"?w=10", "b"); w.Code != 404 {
		t.Error("another user sees a private image", w.Code)
	}
	if w := a.do("GET", file.URL+"?w=11", "a"); w.Code != 400 {
		t.Error(w.Code)
	}
	if w := a.do("DELETE", file.URL, "a"); w.Code != 204 || a.saved(t) != 0 {
		t.Error("small images stay", w.Code, a.saved(t))
	}

	var clear bytes.Buffer
	_ = png.Encode(&clear, image.NewNRGBA(image.Rect(0, 0, 30, 30)))
	_, file = a.upload("a", "", "clear.png", clear.String())
	if _, kind := size(file, "?w=10"); kind != "png" {
		t.Error("transparent image became", kind)
	}
	webp, _ := base64.StdEncoding.DecodeString("UklGRiQAAABXRUJQVlA4IBgAAAAwAQCdASoBAAEAAwA0JaQAA3AA/vuUAAA=")
	_, file = a.upload("a", "", "x.webp", string(webp))
	if _, kind := size(file, "?w=10"); kind != "webp" {
		t.Error(kind)
	}
	for name, content := range map[string]string{
		"bomb.png":  strings.Replace(clear.String(), "\x00\x00\x00\x1e\x00\x00\x00\x1e", "\x00\xff\xff\xff\x00\xff\xff\xff", 1),
		"short.png": clear.String()[:40],
	} {
		_, file := a.upload("a", "", name, content)
		if w := a.do("GET", file.URL+"?w=10", "a"); w.Code != 422 {
			t.Error(name, w.Code, w.Body)
		}
	}
	_, file = a.upload("a", "", "x.pdf", "%PDF-1.7 test")
	if w := a.do("GET", file.URL+"?w=10", "a"); w.Code != 415 {
		t.Error(w.Code)
	}
}

func TestOrientation(t *testing.T) {
	for turn := 1; turn <= 8; turn++ {
		source := photo(8, 4, turn)
		if got := orientation(source); got != turn {
			t.Errorf("%d: %d", turn, got)
		}
		for cut := range min(len(source), 60) {
			orientation(source[:cut]) // must not panic
		}
	}
	// The dot starts top left; where it must be on a 3x2 picture after each turn.
	for turn, want := range map[int]image.Point{1: {0, 0}, 2: {2, 0}, 3: {2, 1}, 4: {0, 1}, 5: {0, 0}, 6: {1, 0}, 7: {1, 2}, 8: {0, 2}} {
		in := image.NewRGBA(image.Rect(0, 0, 3, 2))
		in.Set(0, 0, color.White)
		if out := upright(in, turn); out.RGBAAt(want.X, want.Y).R != 255 {
			t.Errorf("turn %d is wrong", turn)
		}
	}
}

// Needs a real server: S3_ENDPOINT=http://127.0.0.1:9000 S3_BUCKET=... S3_ACCESS_KEY=... S3_SECRET_KEY=... go test -run S3Server
func TestS3Server(t *testing.T) {
	store := S3FromEnv()
	if store.Check() != nil {
		t.Skip("S3_* is not set")
	}
	store.Folder = "file-api-test"
	ctx := context.Background()
	for range 2 {
		if err := store.CreateBucket(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Save(ctx, "range", strings.NewReader("0123456789")); err != nil {
		t.Fatal(err)
	}
	part, err := store.Open(ctx, "range")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.(io.Seeker).Seek(6, io.SeekStart)
	if end, err := io.ReadAll(part); string(end) != "6789" || err != nil {
		t.Error(string(end), err)
	}
	part.Close()
	if err := store.Delete(ctx, "range"); err != nil {
		t.Error(err)
	}
	text := strings.Repeat("hello ខ្មែរ ", 1000)
	for _, content := range []string{text, ""} {
		if err := store.Save(ctx, "one_w200", strings.NewReader(content)); err != nil {
			t.Fatal(err)
		}
		file, err := store.Open(ctx, "one_w200")
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(file)
		file.Close()
		if err != nil || string(got) != content {
			t.Fatal(len(got), err)
		}
	}
	for range 2 {
		if err := store.Delete(ctx, "one_w200"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.Open(ctx, "one_w200"); !os.IsNotExist(err) && !strings.Contains(err.Error(), "not exist") {
		t.Error(err)
	}
	store.SecretKey = "wrong"
	if err := store.Save(ctx, "two", strings.NewReader("x")); err == nil {
		t.Error("a wrong key works")
	}
}
