package fileapi

import (
	"bytes"
	"encoding/base64"
	"image"
	"testing"
)

func TestWebpWhiteStaysWhite(t *testing.T) {
	source, err := base64.StdEncoding.DecodeString("UklGRjIAAABXRUJQVlA4ICYAAABwAgCdASogABAALk02m02hJCQkBABMS0gAB7KAAP789Pf/oAcAAA==")
	if err != nil {
		t.Fatal(err)
	}
	small, err := shrink(source, 16)
	if err != nil {
		t.Fatal(err)
	}
	picture, _, err := image.Decode(bytes.NewReader(small))
	if err != nil {
		t.Fatal(err)
	}
	white, _, _, _ := picture.At(2, 4).RGBA()
	black, _, _, _ := picture.At(13, 4).RGBA()
	if white>>8 < 250 || black>>8 > 5 {
		t.Error(white>>8, black>>8)
	}
}
