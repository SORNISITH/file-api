package fileapi

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	authapi "github.com/SORNISITH/auth-api"
	"github.com/gin-gonic/gin"
	_ "modernc.org/sqlite"
)

type headerAuth struct{}

func (headerAuth) CurrentUser(c *gin.Context) (authapi.User, bool) {
	id := c.GetHeader("X-User")
	return authapi.User{ID: id}, id != ""
}
func (headerAuth) InjectUser() gin.HandlerFunc { return func(*gin.Context) {} }
func (a headerAuth) RequireAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		if _, ok := a.CurrentUser(c); !ok {
			c.AbortWithStatus(http.StatusUnauthorized)
		}
	}
}

const pngHead = "\x89PNG\r\n\x1a\n"

type app struct {
	router *gin.Engine
	dir    string
}

func newApp(t *testing.T) app {
	t.Helper()
	gin.SetMode(gin.TestMode)
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "files.db")+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	a := app{gin.New(), filepath.Join(dir, "uploads")}
	if err := New(Config{Router: a.router, Auth: headerAuth{}, DB: db, Store: Disk{Dir: a.dir}, MaxSize: 1000, MaxFiles: 2}).Init(); err != nil {
		t.Fatal(err)
	}
	return a
}

func (a app) do(method, path, user string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, nil)
	r.Header.Set("X-User", user)
	w := httptest.NewRecorder()
	a.router.ServeHTTP(w, r)
	return w
}

func (a app) upload(user, query, name, content string) (int, File) {
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, _ := form.CreateFormFile("file", name)
	part.Write([]byte(content))
	form.Close()
	r := httptest.NewRequest("POST", "/api/files"+query, &body)
	r.Header.Set("Content-Type", form.FormDataContentType())
	r.Header.Set("X-User", user)
	w := httptest.NewRecorder()
	a.router.ServeHTTP(w, r)
	var file File
	_ = json.Unmarshal(w.Body.Bytes(), &file)
	return w.Code, file
}

func (a app) saved(t *testing.T) int {
	t.Helper()
	entries, err := os.ReadDir(a.dir)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return len(entries)
}

func TestOnlyTheOwnerUsesAPrivateFile(t *testing.T) {
	a := newApp(t)
	code, file := a.upload("ann", "", "../../me \"1\".png", pngHead+"data")
	if code != 201 || file.Type != "image/png" || file.Size != int64(len(pngHead)+4) || strings.Contains(file.Name, "/") {
		t.Fatalf("%d %+v", code, file)
	}
	w := a.do("GET", file.URL, "ann")
	if w.Code != 200 || w.Body.String() != pngHead+"data" || w.Header().Get("X-Content-Type-Options") != "nosniff" || !strings.HasPrefix(w.Header().Get("Content-Disposition"), "inline") {
		t.Fatalf("%d %v", w.Code, w.Header())
	}
	for _, user := range []string{"", "bob"} {
		if w := a.do("GET", file.URL, user); w.Code != 404 {
			t.Errorf("%q reads a private file: %d", user, w.Code)
		}
	}
	if w := a.do("DELETE", file.URL, "bob"); w.Code != 404 {
		t.Errorf("bob deletes: %d", w.Code)
	}
	if w := a.do("GET", "/api/files", "bob"); strings.TrimSpace(w.Body.String()) != "[]" {
		t.Errorf("bob lists %s", w.Body)
	}
	if w := a.do("DELETE", file.URL, "ann"); w.Code != 204 || a.saved(t) != 0 {
		t.Errorf("delete = %d, files left %d", w.Code, a.saved(t))
	}
}

func TestPublicFile(t *testing.T) {
	a := newApp(t)
	_, file := a.upload("ann", "?public=1", "me.png", pngHead)
	if w := a.do("GET", file.URL, ""); w.Code != 200 {
		t.Errorf("public file = %d", w.Code)
	}
	if w := a.do("DELETE", file.URL, "bob"); w.Code != 404 {
		t.Errorf("bob deletes a public file: %d", w.Code)
	}
}

func TestRefusedUploadsLeaveNothing(t *testing.T) {
	a := newApp(t)
	for name, c := range map[string]struct {
		content string
		want    int
	}{
		"page named png": {"<html><script>alert(1)</script>", 415},
		"empty":          {"", 400},
		"one byte over":  {pngHead + strings.Repeat("a", 1001-len(pngHead)), 413},
		"far over":       {pngHead + strings.Repeat("a", 3<<20), 413},
	} {
		if code, _ := a.upload("ann", "", "a.png", c.content); code != c.want {
			t.Errorf("%s = %d, want %d", name, code, c.want)
		}
	}
	if code, _ := a.upload("", "", "a.png", pngHead); code != 401 {
		t.Errorf("signed out = %d", code)
	}
	if a.saved(t) != 0 {
		t.Errorf("%d files left", a.saved(t))
	}
	if code, _ := a.upload("ann", "", "a.png", pngHead+strings.Repeat("a", 1000-len(pngHead))); code != 201 {
		t.Errorf("exact limit = %d", code)
	}
	a.upload("ann", "", "b.png", pngHead)
	if code, _ := a.upload("ann", "", "c.png", pngHead); code != 409 {
		t.Errorf("third file = %d, want 409", code)
	}
}

func TestLimitHoldsForParallelUploads(t *testing.T) {
	a := newApp(t)
	var wg sync.WaitGroup
	for range 30 {
		wg.Go(func() { a.upload("ann", "", "a.png", pngHead) })
	}
	wg.Wait()
	if n := a.saved(t); n > 2 {
		t.Fatalf("saved %d files, the limit is 2", n)
	}
}

type ownUI struct{}

func (ownUI) Mount(router gin.IRouter, config FrontendConfig) error {
	router.GET("/mine", func(c *gin.Context) { c.String(200, "own "+config.API) })
	return nil
}

func TestUI(t *testing.T) {
	get := func(ui Frontend, off bool, path string) (int, string) {
		r := gin.New()
		db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "ui.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if err := New(Config{Router: r, Auth: headerAuth{}, DB: db, MaxSize: 77, UI: ui, DisableUI: off}).Init(); err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		return w.Code, w.Body.String()
	}
	if code, page := get(nil, false, "/api/files/ui"); code != 200 || !strings.Contains(page, `data-max="77"`) || !strings.Contains(page, `data-api="/api/files"`) {
		t.Error("default page", code, page)
	}
	if _, page := get(ownUI{}, false, "/mine"); page != "own /api/files" {
		t.Error("own page", page)
	}
	if code, page := get(nil, true, "/api/files/ui"); strings.Contains(page, "<html") || code != 404 {
		t.Error("the page is not off", code)
	}
}

func TestUIInGroup(t *testing.T) {
	r := gin.New()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "group.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := New(Config{Router: r.Group("/v1"), Auth: headerAuth{}, DB: db, Prefix: "/x/"}).Init(); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{"/v1/x/ui": `data-api="/v1/x"`, "/v1/x/ui/page.js": "fetch"} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 || !strings.Contains(w.Body.String(), want) || strings.HasSuffix(path, "/ui") && !strings.Contains(w.Body.String(), `src="/v1/x/ui/page.js"`) {
			t.Error(path, w.Code, w.Body)
		}
	}
}

func TestFilesOf(t *testing.T) {
	m := New(Config{MaxFiles: 2, FilesOf: func(_ context.Context, id string) int { return map[string]int{"designer": 9}[id] }})
	if m.limit(t.Context(), "designer") != 9 || m.limit(t.Context(), "ann") != 2 {
		t.Error("wrong limit")
	}
}

func TestSongWithoutTag(t *testing.T) {
	a := newApp(t)
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "songs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	a.router = gin.New()
	if err := New(Config{Router: a.router, Auth: headerAuth{}, DB: db, Store: Disk{Dir: a.dir}, Types: []string{"audio/mpeg"}}).Init(); err != nil {
		t.Fatal(err)
	}
	for content, want := range map[string]int{"\xff\xfb\x90\x64\x00\x00": 201, "ID3\x04\x00": 201, "\xff\xf1\x50\x80\x00": 415, "\xff\xd8\xff\xe0": 415, "\xff": 415} {
		if code, file := a.upload("a", "", "song.mp3", content); code != want || code == 201 && file.Type != "audio/mpeg" {
			t.Errorf("%q: %d %s", content, code, file.Type)
		}
	}
}

func TestClean(t *testing.T) {
	a := newApp(t)
	db, err := sql.Open("sqlite", filepath.Join(filepath.Dir(a.dir), "files.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, body := a.upload("ann", "", "a.png", pngHead)
	_, image := a.upload("ann", "", "b.png", pngHead)
	_, lost := a.upload("bob", "", "c.png", pngHead)
	m := New(Config{DB: db, Store: Disk{Dir: a.dir}})
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE TABLE posts (body TEXT, image TEXT)")
	exec("INSERT INTO posts VALUES (?, NULL), ('', ?)", "text ![a](/api/files/"+body.ID+"?w=800) text", image.URL)
	const posts = "SELECT body, image FROM posts"
	clean := func(want int, queries ...string) error {
		t.Helper()
		n, err := m.Clean(t.Context(), 48*time.Hour, queries...)
		if n != want {
			t.Fatal(n, err)
		}
		return err
	}
	clean(0, posts) // all are new
	exec("UPDATE nz_files SET created_at = 1")
	if clean(0) == nil || clean(0, posts, "SELECT x FROM missing") == nil {
		t.Error("cleans without knowing every place")
	}
	m.config.Pages, m.config.Keep = fstest.MapFS{"web/about.md": {Data: []byte("![me](/api/files/" + lost.ID + ")")}}, "body{background:url(/api/files/"+image.ID+")}"
	clean(0, "SELECT body FROM posts")
	m.config.Pages, m.config.Keep = nil, ""
	if err := clean(1, posts); err != nil || a.saved(t) != 2 {
		t.Error(err, a.saved(t))
	}
	if w := a.do("GET", lost.URL, "bob"); w.Code != 404 {
		t.Error(w.Code)
	}
	if err := m.DeleteUser(t.Context(), "ann"); err != nil || a.saved(t) != 0 {
		t.Error(err, a.saved(t))
	}
}

func TestCopy(t *testing.T) {
	a := newApp(t)
	db, err := sql.Open("sqlite", filepath.Join(filepath.Dir(a.dir), "files.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, one := a.upload("ann", "", "a.png", pngHead)
	_, two := a.upload("ann", "", "b.png", pngHead)
	m, dir := New(Config{DB: db, Store: Disk{Dir: a.dir}}), filepath.Join(t.TempDir(), "copy")
	names := func(keep time.Duration) string {
		t.Helper()
		if err := m.Copy(t.Context(), dir, keep); err != nil {
			t.Fatal(err)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, e := range entries {
			out = append(out, strings.NewReplacer(one.ID, "one", two.ID, "two").Replace(e.Name()))
		}
		slices.Sort(out)
		return strings.Join(out, " ")
	}
	if got := names(time.Hour); got != "one two" {
		t.Error(got)
	}
	if err := m.Delete(t.Context(), two.ID); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if got := names(time.Hour); got != "one two.gone" {
			t.Error(got)
		}
	}
	if got := names(0); got != "one" {
		t.Error(got)
	}
	if err := (Disk{Dir: a.dir}).Save(t.Context(), "print-A", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	if err := m.Copy(t.Context(), dir, time.Hour, "print-A"); err != nil {
		t.Fatal(err)
	}
	if m.Copy(t.Context(), dir, time.Hour, "print-B") == nil {
		t.Error("no error for a file that cannot be copied")
	}
	if got := names(time.Hour); got != "one print-A.gone" {
		t.Error(got)
	}
	in, err := Disk{Dir: dir}.Open(t.Context(), one.ID)
	if err != nil {
		t.Fatal(err)
	}
	in.Close()
}

func TestSaveFromCode(t *testing.T) {
	r := gin.New()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	m := New(Config{Router: r, Auth: headerAuth{}, DB: db, Store: Disk{Dir: t.TempDir()}, DisableUI: true})
	if err := m.Init(); err != nil {
		t.Fatal(err)
	}
	picture := func() io.Reader { return strings.NewReader(pngHead + "data") }
	file, err := m.Save(t.Context(), File{ID: strings.Repeat("A", 26), OwnerID: "ann", Name: "a.png", Public: true}, picture())
	if err != nil || file.URL != "/api/files/"+strings.Repeat("A", 26) || file.Type != "image/png" {
		t.Fatal(file, err)
	}
	w := httptest.NewRecorder()
	if r.ServeHTTP(w, httptest.NewRequest("GET", file.URL, nil)); w.Code != 200 || w.Body.String() != pngHead+"data" {
		t.Fatal(w.Code)
	}
	for _, id := range []string{strings.Repeat("A", 26), "../x", "old-1"} {
		if _, err := m.Save(t.Context(), File{ID: id, Name: "b.png"}, picture()); err == nil {
			t.Error("saved ", id)
		}
	}
	if _, err := m.Save(t.Context(), File{Name: "b.html"}, strings.NewReader("<html><script>")); err == nil {
		t.Error("saved a web page")
	}
}
