package fileapi

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

const maxPixels = 40_000_000

var errImage = errors.New("this image cannot be made smaller")

// sizedID [Private]: returns the storage name of a small image.
func sizedID(id string, width int) string { return fmt.Sprintf("%s_v2w%d", id, width) }

// handleSized [Private]: sends a small image, made at the first request.
func (m *Module) handleSized(c *gin.Context, file File) {
	width, _ := strconv.Atoi(c.Query("w"))
	if !slices.Contains(m.config.Sizes, width) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "w must be one of " + strings.Trim(fmt.Sprint(m.config.Sizes), "[]")})
		return
	}
	if file.Type == svgType { // sharp in every size
		m.serve(c, file)
		return
	}
	if !strings.HasPrefix(file.Type, "image/") {
		c.JSON(http.StatusUnsupportedMediaType, gin.H{"error": "not an image"})
		return
	}
	content, err := m.sized(c.Request.Context(), file, width)
	switch {
	case errors.Is(err, errImage):
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": err.Error()})
	case err != nil:
		m.fail(c, "make a small image", err)
	case content == nil:
		m.serve(c, file)
	default:
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("Cache-Control", "private, no-cache")
		if file.Public {
			c.Header("Cache-Control", "public, max-age=3600")
		}
		c.Data(http.StatusOK, http.DetectContentType(content), content)
	}
}

// sized [Private]: reads or makes a small image, nil when the file is already small enough.
func (m *Module) sized(ctx context.Context, file File, width int) ([]byte, error) {
	name := sizedID(file.ID, width)
	if saved, err := m.config.Store.Open(ctx, name); err == nil {
		defer saved.Close()
		return io.ReadAll(saved)
	}
	select {
	case m.resize <- struct{}{}:
		defer func() { <-m.resize }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	original, err := m.config.Store.Open(ctx, file.ID)
	if err != nil {
		return nil, err
	}
	defer original.Close()
	source, err := io.ReadAll(original)
	if err != nil {
		return nil, err
	}
	small, err := shrink(source, width)
	if err != nil || small == nil {
		return nil, err
	}
	if err := m.config.Store.Save(ctx, name, bytes.NewReader(small)); err != nil {
		m.config.Logger.Warn("file-api: small image not saved", "id", name, "error", err)
	}
	return small, nil
}

// shrink [Private]: returns the image with this width, nil when it is not wider.
func shrink(source []byte, width int) ([]byte, error) {
	info, kind, err := image.DecodeConfig(bytes.NewReader(source))
	if err != nil || info.Width < 1 || info.Height < 1 || info.Width > maxPixels/info.Height {
		return nil, errImage
	}
	turn := 1
	if kind == "jpeg" {
		turn = orientation(source)
	}
	from := info.Width
	if turn >= 5 { // lies on its side
		from = info.Height
	}
	if from <= width {
		return nil, nil
	}
	picture, _, err := image.Decode(bytes.NewReader(source))
	if err != nil {
		return nil, errImage
	}
	if kind == "webp" {
		fullRange(picture)
	}
	w, h := max(1, info.Width*width/from), max(1, info.Height*width/from)
	small := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.BiLinear.Scale(small, small.Bounds(), picture, picture.Bounds(), draw.Src, nil)
	small = upright(small, turn)
	var out bytes.Buffer
	if small.Opaque() {
		err = jpeg.Encode(&out, small, &jpeg.Options{Quality: 82})
	} else {
		err = png.Encode(&out, small)
	}
	return out.Bytes(), err
}

// fullRange [Private]: WebP keeps brightness as 16 to 235, Go reads it as 0 to 255 and white gets grey.
func fullRange(picture image.Image) {
	var p *image.YCbCr
	switch v := picture.(type) {
	case *image.YCbCr:
		p = v
	case *image.NYCbCrA:
		p = &v.YCbCr
	default:
		return
	}
	var light, color [256]uint8
	for i := range 256 {
		light[i] = uint8(min(255, max(0, (i-16)*255/219)))
		color[i] = uint8(min(255, max(0, 128+(i-128)*255/224)))
	}
	for i, v := range p.Y {
		p.Y[i] = light[v]
	}
	for i := range p.Cb {
		p.Cb[i], p.Cr[i] = color[p.Cb[i]], color[p.Cr[i]]
	}
}

// upright [Private]: turns a photo the way the camera was held, 1 to 8 from EXIF.
func upright(in *image.RGBA, turn int) *image.RGBA {
	if turn < 2 || turn > 8 {
		return in
	}
	w, h := in.Rect.Dx(), in.Rect.Dy()
	out := image.NewRGBA(image.Rect(0, 0, w, h))
	if turn >= 5 {
		out = image.NewRGBA(image.Rect(0, 0, h, w))
	}
	for y := range h {
		for x := range w {
			to := [2]int{}
			switch turn {
			case 2:
				to = [2]int{w - 1 - x, y}
			case 3:
				to = [2]int{w - 1 - x, h - 1 - y}
			case 4:
				to = [2]int{x, h - 1 - y}
			case 5:
				to = [2]int{y, x}
			case 6:
				to = [2]int{h - 1 - y, x}
			case 7:
				to = [2]int{h - 1 - y, w - 1 - x}
			case 8:
				to = [2]int{y, w - 1 - x}
			}
			out.SetRGBA(to[0], to[1], in.RGBAAt(x, y))
		}
	}
	return out
}

// orientation [Private]: reads the EXIF orientation of a JPEG, 1 without one.
func orientation(source []byte) int {
	for at := 2; at+4 <= len(source) && source[at] == 0xFF && source[at+1] != 0xDA; {
		size := int(binary.BigEndian.Uint16(source[at+2:]))
		if size < 2 || at+2+size > len(source) {
			break
		}
		if data, ok := bytes.CutPrefix(source[at+4:at+2+size], []byte("Exif\x00\x00")); ok && source[at+1] == 0xE1 {
			return exifOrientation(data)
		}
		at += 2 + size
	}
	return 1
}

// exifOrientation [Private]: finds tag 0x0112 in the first list of EXIF data.
func exifOrientation(data []byte) int {
	if len(data) < 8 {
		return 1
	}
	var order binary.ByteOrder = binary.BigEndian
	if string(data[:2]) == "II" {
		order = binary.LittleEndian
	}
	start := int64(order.Uint32(data[4:]))
	if start+2 > int64(len(data)) {
		return 1
	}
	count := int(order.Uint16(data[start:]))
	for i := range count {
		entry := int(start) + 2 + i*12
		if entry+12 > len(data) {
			break
		}
		if order.Uint16(data[entry:]) == 0x0112 {
			return int(order.Uint16(data[entry+8:]))
		}
	}
	return 1
}
