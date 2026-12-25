package fileapi

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"slices"
	"strings"
)

const (
	svgType = "image/svg+xml"
	maxSVG  = 3 << 20
)

var (
	errSVG     = errors.New("this SVG has scripts, links or hidden parts; in Illustrator use File > Export > Export As > SVG, without \"Preserve Illustrator Editing Capabilities\" and with embedded pictures")
	errSVGSize = errors.New("the SVG is over 3 MB")
)

// checkSVG [Private]: accepts drawings and animations, refuses scripts, web pages and links to other addresses.
func checkSVG(content []byte) error {
	if len(content) > maxSVG {
		return errSVGSize
	}
	d := xml.NewDecoder(bytes.NewReader(content))
	first, style := true, false
	for {
		token, err := d.Token()
		if err == io.EOF && !first {
			return nil
		}
		if err != nil {
			return errSVG
		}
		switch t := token.(type) {
		case xml.Directive: // <!DOCTYPE svg ... [ own parts ]>
			if !bytes.HasPrefix(bytes.ToUpper(t), []byte("DOCTYPE")) || bytes.ContainsRune(t, '[') {
				return errSVG
			}
		case xml.ProcInst:
			if t.Target != "xml" {
				return errSVG
			}
		case xml.StartElement:
			name := strings.ToLower(t.Name.Local)
			if first && name != "svg" || strings.Contains(strings.ToLower(t.Name.Space), "xhtml") ||
				slices.Contains([]string{"script", "foreignobject", "handler", "listener", "iframe", "embed", "object", "audio", "video"}, name) {
				return errSVG
			}
			first, style = false, name == "style"
			for _, a := range t.Attr {
				if !safeAttribute(strings.ToLower(a.Name.Local), a.Value) {
					return errSVG
				}
			}
		case xml.EndElement:
			style = false
		case xml.CharData:
			if style && !safeStyle(string(t)) {
				return errSVG
			}
		}
	}
}

// safeAttribute [Private]: checks one attribute of an SVG.
func safeAttribute(name, value string) bool {
	text := strings.ToLower(strings.TrimSpace(value))
	switch {
	case strings.HasPrefix(name, "on"):
		return false
	case name == "href" || name == "src":
		if text == "" || text[0] == '#' {
			return true
		}
		return slices.ContainsFunc([]string{"png", "jpeg", "jpg", "gif", "webp"}, func(kind string) bool { return strings.HasPrefix(text, "data:image/"+kind) })
	case name == "attributename": // an animation can change other attributes
		return !strings.Contains(text, "href") && !strings.HasPrefix(text, "on")
	}
	return safeStyle(value)
}

// safeStyle [Private]: allows url(#name) only; a backslash can hide a word.
func safeStyle(style string) bool {
	style = strings.Join(strings.Fields(strings.ToLower(style)), "")
	if strings.Contains(style, "@import") || strings.Contains(style, "javascript:") || strings.Contains(style, "image-set(") {
		return false
	}
	links := strings.Split(style, "url(")
	for _, link := range links[1:] {
		if !strings.HasPrefix(strings.TrimLeft(link, `"'`), "#") {
			return false
		}
	}
	return !strings.Contains(style, `\`)
}
