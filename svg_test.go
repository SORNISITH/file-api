package fileapi

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCheckSVG(t *testing.T) {
	const open = `<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink">`
	for _, good := range []string{
		`<?xml version="1.0" encoding="UTF-8"?><!DOCTYPE svg PUBLIC "-//W3C//DTD SVG 1.1//EN" "http://www.w3.org/Graphics/SVG/1.1/DTD/svg11.dtd"><svg><path d="M0 0"/></svg>`,
		open + `<style>@keyframes a{to{opacity:0}}.b{fill:url(#g);animation:a 2s}</style><use xlink:href="#b"/><image href="data:image/png;base64,AA"/><animate attributeName="opacity" to="0"/></svg>`,
	} {
		if err := checkSVG([]byte(good)); err != nil {
			t.Error(good, err)
		}
	}
	for _, bad := range []string{
		``, `<html/>`, `<svg>`, open + `<script>alert(1)</script></svg>`, open + `<SCRIPT/></svg>`, open + `<x:script xmlns:x="http://www.w3.org/2000/svg"/></svg>`,
		`<svg onload="alert(1)"/>`, `<svg OnLoad="alert(1)"/>`, open + `<a xlink:href="javascript:alert(1)"/></svg>`, open + `<a href="&#106;avascript:alert(1)"/></svg>`, open + `<foreignObject/></svg>`,
		open + `<image href="https://evil.example.com/a.png"/></svg>`, open + `<use href="data:image/svg+xml,x"/></svg>`, open + `<b xmlns="http://www.w3.org/1999/xhtml"/></svg>`,
		`<!DOCTYPE svg [<!ENTITY a "b">]><svg/>`, `<?xml-stylesheet href="a.css"?><svg/>`, open + `<style>@import "a.css"</style></svg>`, open + `<style>a{fill:url( "https://e.example.com")}</style></svg>`,
		open + `<style>@\69mport "a"</style></svg>`, open + `<path style="fill:url(//e.example.com)"/></svg>`, open + `<set attributeName="xlink:href" to="x"/></svg>`, open + strings.Repeat(" ", maxSVG) + `</svg>`,
	} {
		if checkSVG([]byte(bad)) == nil {
			t.Error("accepted: ", bad[:min(len(bad), 200)])
		}
	}
}

func TestS3Range(t *testing.T) {
	var asked []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.Header.Get("Range"))
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader("0123456789"))
	}))
	defer server.Close()
	content, err := S3{Endpoint: server.URL, Bucket: "b", AccessKey: "a", SecretKey: "s"}.Open(t.Context(), "x")
	if err != nil {
		t.Fatal(err)
	}
	defer content.Close()
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("Range", "bytes=4-6")
	w := httptest.NewRecorder()
	w.Header().Set("Content-Type", "video/mp4")
	http.ServeContent(w, r, "", time.Time{}, content.(io.ReadSeeker))
	if w.Code != 206 || w.Body.String() != "456" || w.Header().Get("Content-Range") != "bytes 4-6/10" || strings.Join(asked, ",") != ",bytes=4-" {
		t.Error(w.Code, w.Body, w.Header(), asked)
	}
	again, _ := S3{Endpoint: server.URL, Bucket: "b", AccessKey: "a", SecretKey: "s"}.Open(t.Context(), "x")
	if all, err := io.ReadAll(again); !bytes.Equal(all, []byte("0123456789")) || err != nil {
		t.Error(string(all), err)
	}
}
