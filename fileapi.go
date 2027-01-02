// Package fileapi:
//
//	files := fileapi.New(fileapi.Config{Router: r, Auth: auth, DB: db.DB, Dialect: string(db.Dialect)})
//	err := files.Init()
//
// Routes: POST GET /api/files  GET DELETE /api/files/:id
// Small images: GET /api/files/:id?w=400
// Move and zoom before the upload: import { crop } from "/api/files/crop.js"
// Custom: Config{Store: fileapi.S3FromEnv(), MaxSize: 50 << 20}
package fileapi

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	authapi "github.com/SORNISITH/auth-api"
	fileui "github.com/SORNISITH/file-ui"
	"github.com/gin-gonic/gin"
)

//go:embed web/crop.js
var cropScript []byte

// Store [Interface]: saves the content of files.
type Store interface {
	Save(ctx context.Context, id string, content io.Reader) error
	Open(ctx context.Context, id string) (io.ReadCloser, error)
	Delete(ctx context.Context, id string) error
}

// Config [Public]: settings and dependencies.
type Config struct {
	Router    gin.IRouter                                  // required
	Auth      authapi.Authenticator                        // required
	DB        *sql.DB                                      // required
	Dialect   string                                       // "sqlite" (default) | "postgres" | "mysql"
	Table     string                                       // "nz_files" (default)
	Prefix    string                                       // "/api/files" (default)
	Store     Store                                        // fileapi.Disk{Dir: "./uploads"} (default) | fileapi.S3FromEnv()
	MaxSize   int64                                        // 10 << 20 (default), bytes of one file
	MaxFiles  int                                          // 100 (default), files of one user
	FilesOf   func(ctx context.Context, userID string) int // own limit for some users, 0 -> MaxFiles
	Types     []string                                     // []string{"image/jpeg", "image/png", "image/gif", "image/webp", "application/pdf"} (default), also "image/svg+xml", "video/mp4", "video/webm", "audio/mpeg"
	Sizes     []int                                        // []int{200, 400, 800, 1600} (default), widths for ?w=
	Logger    *slog.Logger                                 // slog.Default() (default)
	UI        Frontend                                     // fileui.New(fileui.Config{Prefix: "/files"}) (default file-ui on {Prefix}/ui)
	DisableUI bool                                         // true -> no page
	Pages     fs.FS                                        // webFS or os.DirFS("web"): Clean keeps files that these pages show
	Keep      string                                       // os.Getenv("SITE_CSS"): Clean keeps files named in this text
}

// File [Public]: one uploaded file.
type File struct {
	ID        string    `json:"id"`
	OwnerID   string    `json:"-"`
	Name      string    `json:"name"`
	Type      string    `json:"type"`
	Size      int64     `json:"size"`
	Public    bool      `json:"public"`
	URL       string    `json:"url"`
	CreatedAt time.Time `json:"created_at"`
}

// FrontendConfig [Public]: settings passed to a Frontend.
type FrontendConfig = fileui.Host

// Frontend [Interface]: mounts the page.
type Frontend interface {
	Mount(router gin.IRouter, config FrontendConfig) error
}

// Module [Public]: uploads and serves files.
type Module struct {
	config Config
	resize chan struct{} // two images at a time, a big one needs much memory
	path   string        // full address of the routes
}

// ErrNotFound [Public]: the file does not exist.
var ErrNotFound = errors.New("file-api: file not found")

// An own ID looks like rand.Text, so Clean finds it.
var ownID = regexp.MustCompile(`^[A-Z2-7]{26}$`)

var tableName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,50}$`)

// New [Public]: creates the module.
func New(config Config) *Module {
	if config.Dialect == "" {
		config.Dialect = "sqlite"
	}
	if config.Table == "" {
		config.Table = "nz_files"
	}
	if config.Prefix == "" {
		config.Prefix = "/api/files"
	}
	config.Prefix = strings.TrimRight(config.Prefix, "/")
	if config.Store == nil {
		config.Store = Disk{Dir: "./uploads"}
	}
	if config.MaxSize <= 0 {
		config.MaxSize = 10 << 20
	}
	if config.MaxFiles <= 0 {
		config.MaxFiles = 100
	}
	if len(config.Types) == 0 {
		config.Types = []string{"image/jpeg", "image/png", "image/gif", "image/webp", "application/pdf"}
	}
	if config.Logger == nil {
		config.Logger = slog.Default()
	}
	if len(config.Sizes) == 0 {
		config.Sizes = []int{200, 400, 800, 1600}
	}
	return &Module{config: config, resize: make(chan struct{}, 2), path: basePath(config.Router) + config.Prefix}
}

// Init [Public]: creates the table and mounts the routes.
func (m *Module) Init() error {
	c := m.config
	if c.Router == nil || c.Auth == nil || c.DB == nil {
		return errors.New("file-api: Router, Auth and DB are required")
	}
	if check, ok := c.Store.(interface{ Check() error }); ok {
		if err := check.Check(); err != nil {
			return err
		}
	}
	if !tableName.MatchString(c.Table) {
		return fmt.Errorf("file-api: wrong Table %q", c.Table)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// Owner first in the key, so the list of one user is fast.
	_, err := c.DB.ExecContext(ctx, m.sql("CREATE TABLE IF NOT EXISTS {t} (id VARCHAR(40) NOT NULL UNIQUE, owner_id VARCHAR(191) NOT NULL, name VARCHAR(255) NOT NULL, type VARCHAR(100) NOT NULL, size BIGINT NOT NULL, public INTEGER NOT NULL, created_at BIGINT NOT NULL, PRIMARY KEY (owner_id, id))"))
	if err != nil {
		return fmt.Errorf("file-api: create table: %w", err)
	}
	group := c.Router.Group(c.Prefix)
	group.POST("", c.Auth.RequireAuth(), m.handleUpload)
	group.GET("", c.Auth.RequireAuth(), m.handleList)
	group.GET("/crop.js", func(c *gin.Context) {
		c.Header("Cache-Control", "no-cache")
		c.Header("X-Content-Type-Options", "nosniff")
		c.Data(http.StatusOK, "text/javascript; charset=utf-8", cropScript)
	})
	group.GET("/:id", m.handleGet)
	group.DELETE("/:id", c.Auth.RequireAuth(), m.handleDelete)
	if c.DisableUI {
		return nil
	}
	host := FrontendConfig{Prefix: c.Prefix + "/ui", API: m.path, MaxSize: c.MaxSize, Types: c.Types}
	if auth, ok := c.Auth.(*authapi.Module); ok {
		host.LoginURL = auth.Routes.LoginPage
	}
	ui := c.UI
	if ui == nil {
		ui = fileui.New(fileui.Config{})
	}
	return ui.Mount(c.Router, host)
}

// Find [Public]: returns one file.
func (m *Module) Find(ctx context.Context, id string) (File, error) {
	files, err := m.query(ctx, "WHERE id = ?", id)
	if err != nil {
		return File{}, err
	}
	if len(files) == 0 {
		return File{}, ErrNotFound
	}
	return files[0], nil
}

// List [Public]: returns the files of one user, newest first.
func (m *Module) List(ctx context.Context, ownerID string) ([]File, error) {
	return m.query(ctx, "WHERE owner_id = ? ORDER BY created_at DESC, id", ownerID)
}

// Delete [Public]: deletes a file.
func (m *Module) Delete(ctx context.Context, id string) error {
	if _, err := m.config.DB.ExecContext(ctx, m.sql("DELETE FROM {t} WHERE id = ?"), id); err != nil {
		return err
	}
	err := m.config.Store.Delete(ctx, id)
	for _, width := range m.config.Sizes {
		// The second name is from versions before v0.6.1.
		err = errors.Join(err, m.config.Store.Delete(ctx, sizedID(id, width)), m.config.Store.Delete(ctx, fmt.Sprintf("%s_w%d", id, width)))
	}
	return err
}

// DeleteUser [Public]: deletes all files of a user, for authapi.Config{OnDelete}.
func (m *Module) DeleteUser(ctx context.Context, userID string) error {
	files, err := m.List(ctx, userID)
	for _, file := range files {
		err = errors.Join(err, m.Delete(ctx, file.ID))
	}
	return err
}

var fileID = regexp.MustCompile(`[A-Z2-7]{26}`)

// Clean [Public]: deletes files older than age that no text of the queries names; files.Clean(ctx, 48*time.Hour, "SELECT body, image FROM posts").
func (m *Module) Clean(ctx context.Context, age time.Duration, queries ...string) (int, error) {
	if len(queries) == 0 || age < time.Hour {
		return 0, errors.New("file-api: Clean needs an age of an hour or more, and a query for every place with files")
	}
	// Read first: a file that is uploaded and used later is too young to go.
	old, err := m.query(ctx, "WHERE created_at < ?", time.Now().Add(-age).UnixMilli())
	if err != nil {
		return 0, err
	}
	used := map[string]bool{}
	for _, query := range queries {
		if err := m.named(ctx, query, used); err != nil {
			return 0, fmt.Errorf("file-api: clean: %w", err)
		}
	}
	if err := m.shown(used); err != nil {
		return 0, fmt.Errorf("file-api: clean: %w", err)
	}
	deleted := 0
	for _, file := range old {
		if used[file.ID] {
			continue
		}
		if err := m.Delete(ctx, file.ID); err != nil {
			return deleted, err
		}
		deleted++
	}
	return deleted, nil
}

// shown [Private]: adds the files that Config.Pages and Config.Keep name.
func (m *Module) shown(used map[string]bool) error {
	for _, id := range fileID.FindAllString(m.config.Keep, -1) {
		used[id] = true
	}
	if m.config.Pages == nil {
		return nil
	}
	return fs.WalkDir(m.config.Pages, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		text, err := fs.ReadFile(m.config.Pages, name)
		for _, id := range fileID.FindAllString(string(text), -1) {
			used[id] = true
		}
		return err
	})
}

// named [Private]: collects the file IDs in every column of a query.
func (m *Module) named(ctx context.Context, query string, used map[string]bool) error {
	rows, err := m.config.DB.QueryContext(ctx, query)
	if err != nil {
		return err
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return err
	}
	values, fields := make([]sql.NullString, len(columns)), make([]any, len(columns))
	for i := range values {
		fields[i] = &values[i]
	}
	for rows.Next() {
		if err := rows.Scan(fields...); err != nil {
			return err
		}
		for _, value := range values {
			for _, id := range fileID.FindAllString(value.String, -1) {
				used[id] = true
			}
		}
	}
	return rows.Err()
}

// handleUpload [Route]: POST /api/files
func (m *Module) handleUpload(c *gin.Context) {
	user, ok := m.config.Auth.CurrentUser(c)
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"authenticated": false})
		return
	}
	ctx := c.Request.Context()
	count, err := m.count(ctx, user.ID)
	if err != nil {
		m.fail(c, "count files", err)
		return
	}
	most := m.limit(ctx, user.ID)
	if count >= most {
		m.full(c, most)
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, m.config.MaxSize+1<<20)
	form, err := c.Request.MultipartReader()
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "send a form with a file field"})
		return
	}
	for {
		part, err := form.NextPart()
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "send a form with a file field"})
			return
		}
		if part.FormName() == "file" && part.FileName() != "" {
			m.save(c, user.ID, part.FileName(), part, most)
			return
		}
	}
}

// refused [Private]: a file that is not saved, with the HTTP status and the reason.
type refused struct {
	status  int
	message string
}

// Error [Public]: returns the reason.
func (r *refused) Error() string { return r.message }

// Save [Public]: saves a file from your own code: File{OwnerID: id, Name: "a.jpg", Public: true}; ID "" = a new one.
func (m *Module) Save(ctx context.Context, file File, content io.Reader) (File, error) {
	// Reads the type from the content, the browser can lie about it.
	start := bufio.NewReaderSize(content, 512)
	head, err := start.Peek(512)
	if err != nil && !errors.Is(err, io.EOF) {
		return file, &refused{http.StatusBadRequest, "the upload stopped"}
	}
	if len(head) == 0 {
		return file, &refused{http.StatusBadRequest, "the file is empty"}
	}
	kind, _, _ := strings.Cut(http.DetectContentType(head), ";")
	// Many songs have no ID3 tag, then an MPEG layer 3 frame is at the start.
	if kind == "application/octet-stream" && len(head) > 2 && head[0] == 0xFF && head[1]&0xE6 == 0xE2 && head[2]&0xF0 != 0xF0 {
		kind = "audio/mpeg"
	}
	if strings.HasPrefix(kind, "text/") && strings.EqualFold(filepath.Ext(file.Name), ".svg") && slices.Contains(m.config.Types, svgType) {
		picture, err := io.ReadAll(io.LimitReader(start, maxSVG+1))
		if err == nil {
			err = checkSVG(picture)
		}
		if err != nil {
			return file, &refused{http.StatusUnsupportedMediaType, err.Error()}
		}
		kind, start = svgType, bufio.NewReader(bytes.NewReader(picture))
	}
	if !slices.Contains(m.config.Types, kind) {
		return file, &refused{http.StatusUnsupportedMediaType, "allowed types: " + strings.Join(m.config.Types, ", ")}
	}
	if file.ID == "" {
		file.ID = rand.Text()
	} else if _, err := m.Find(ctx, file.ID); err == nil {
		return file, &refused{http.StatusConflict, "a file with this ID exists"}
	} else if !ownID.MatchString(file.ID) || !errors.Is(err, ErrNotFound) {
		return file, fmt.Errorf("file-api: ID %q: %w", file.ID, err)
	}
	file.Name, file.Type, file.CreatedAt, file.URL = cleanName(file.Name), kind, time.Now().UTC().Truncate(time.Millisecond), m.path+"/"+file.ID
	limited := &limitReader{reader: start, left: m.config.MaxSize}
	if err := m.config.Store.Save(ctx, file.ID, limited); err != nil {
		m.remove(file.ID)
		if limited.tooBig {
			return file, &refused{http.StatusRequestEntityTooLarge, fmt.Sprintf("the file is over %d bytes", m.config.MaxSize)}
		}
		if limited.err != nil {
			return file, &refused{http.StatusBadRequest, "the upload stopped"}
		}
		return file, err
	}
	file.Size = m.config.MaxSize - limited.left
	public := 0
	if file.Public {
		public = 1
	}
	if _, err := m.config.DB.ExecContext(ctx, m.sql("INSERT INTO {t} (id, owner_id, name, type, size, public, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)"),
		file.ID, file.OwnerID, file.Name, file.Type, file.Size, public, file.CreatedAt.UnixMilli()); err != nil {
		m.remove(file.ID)
		return file, err
	}
	return file, nil
}

// save [Private]: saves an upload and answers.
func (m *Module) save(c *gin.Context, ownerID, name string, content io.Reader, most int) {
	ctx := c.Request.Context()
	file, err := m.Save(ctx, File{OwnerID: ownerID, Name: name, Public: c.Query("public") == "1"}, content)
	var no *refused
	if errors.As(err, &no) {
		c.JSON(no.status, gin.H{"error": no.message})
		return
	}
	if err != nil {
		m.fail(c, "save file", err)
		return
	}
	// Counts again, because uploads at the same time all pass the first check.
	if count, err := m.count(ctx, ownerID); err != nil || count > most {
		if err := m.Delete(context.WithoutCancel(ctx), file.ID); err != nil {
			m.config.Logger.Error("file-api: delete extra file", "id", file.ID, "error", err)
		}
		if err != nil {
			m.fail(c, "count files", err)
			return
		}
		m.full(c, most)
		return
	}
	c.JSON(http.StatusCreated, file)
}

// count [Private]: returns the number of files of a user.
func (m *Module) count(ctx context.Context, ownerID string) (count int, err error) {
	err = m.config.DB.QueryRowContext(ctx, m.sql("SELECT COUNT(*) FROM {t} WHERE owner_id = ?"), ownerID).Scan(&count)
	return count, err
}

// limit [Private]: returns the number of files a user may have.
func (m *Module) limit(ctx context.Context, userID string) int {
	if m.config.FilesOf != nil {
		if n := m.config.FilesOf(ctx, userID); n > 0 {
			return n
		}
	}
	return m.config.MaxFiles
}

// full [Private]: answers 409 when the user has too many files.
func (m *Module) full(c *gin.Context, most int) {
	c.JSON(http.StatusConflict, gin.H{"error": fmt.Sprintf("the limit is %d files, delete one first", most)})
}

// remove [Private]: deletes the content of a failed upload.
func (m *Module) remove(id string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := m.config.Store.Delete(ctx, id); err != nil {
		m.config.Logger.Error("file-api: delete failed upload", "id", id, "error", err)
	}
}

// handleList [Route]: GET /api/files
func (m *Module) handleList(c *gin.Context) {
	user, ok := m.config.Auth.CurrentUser(c)
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"authenticated": false})
		return
	}
	files, err := m.List(c.Request.Context(), user.ID)
	if err != nil {
		m.fail(c, "list files", err)
		return
	}
	c.JSON(http.StatusOK, files)
}

// handleGet [Route]: GET /api/files/:id
func (m *Module) handleGet(c *gin.Context) {
	file, ok := m.allowed(c, true)
	if !ok {
		return
	}
	if c.Query("w") != "" {
		m.handleSized(c, file)
		return
	}
	m.serve(c, file)
}

// serve [Private]: sends the file as it was uploaded.
func (m *Module) serve(c *gin.Context, file File) {
	content, err := m.config.Store.Open(c.Request.Context(), file.ID)
	if err != nil {
		m.fail(c, "open file", err)
		return
	}
	defer content.Close()
	show := "attachment"
	if file.Type == "application/pdf" || (strings.HasPrefix(file.Type, "image/") && file.Type != svgType) {
		show = "inline"
	}
	header := c.Writer.Header()
	header.Set("Content-Type", file.Type)
	header.Set("X-Content-Type-Options", "nosniff")
	if file.Type == svgType {
		header.Set("Content-Security-Policy", "default-src 'none'; img-src data:; style-src 'unsafe-inline'; sandbox")
	}
	header.Set("Content-Disposition", mime.FormatMediaType(show, map[string]string{"filename": file.Name}))
	header.Set("Cache-Control", "private, no-cache")
	if file.Public {
		header.Set("Cache-Control", "public, max-age=3600")
	}
	if seeker, ok := content.(io.ReadSeeker); ok {
		http.ServeContent(c.Writer, c.Request, "", file.CreatedAt, seeker)
		return
	}
	header.Set("Content-Length", strconv.FormatInt(file.Size, 10))
	c.Status(http.StatusOK)
	_, _ = io.Copy(c.Writer, content)
}

// handleDelete [Route]: DELETE /api/files/:id
func (m *Module) handleDelete(c *gin.Context) {
	file, ok := m.allowed(c, false)
	if !ok {
		return
	}
	if err := m.Delete(c.Request.Context(), file.ID); err != nil {
		m.fail(c, "delete file", err)
		return
	}
	c.Status(http.StatusNoContent)
}

// allowed [Private]: finds the file, answers 404 when the user may not use it.
func (m *Module) allowed(c *gin.Context, read bool) (File, bool) {
	file, err := m.Find(c.Request.Context(), c.Param("id"))
	if err != nil && !errors.Is(err, ErrNotFound) {
		m.fail(c, "find file", err)
		return File{}, false
	}
	if err == nil && read && file.Public {
		return file, true
	}
	if user, ok := m.config.Auth.CurrentUser(c); err == nil && ok && user.ID == file.OwnerID {
		return file, true
	}
	c.JSON(http.StatusNotFound, gin.H{"error": "file not found"})
	return File{}, false
}

// fail [Private]: logs the error and answers 500.
func (m *Module) fail(c *gin.Context, action string, err error) {
	m.config.Logger.Error("file-api: "+action, "error", err)
	c.JSON(http.StatusInternalServerError, gin.H{"error": "could not " + action})
}

// query [Private]: reads files.
func (m *Module) query(ctx context.Context, where string, args ...any) ([]File, error) {
	rows, err := m.config.DB.QueryContext(ctx, m.sql("SELECT id, owner_id, name, type, size, public, created_at FROM {t} "+where), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	files := []File{}
	for rows.Next() {
		var file File
		var public int
		var created int64
		if err := rows.Scan(&file.ID, &file.OwnerID, &file.Name, &file.Type, &file.Size, &public, &created); err != nil {
			return nil, err
		}
		file.Public, file.CreatedAt, file.URL = public == 1, time.UnixMilli(created).UTC(), m.path+"/"+file.ID
		files = append(files, file)
	}
	return files, rows.Err()
}

// sql [Private]: sets the table name and the placeholders of the database.
func (m *Module) sql(query string) string {
	query = strings.ReplaceAll(query, "{t}", m.config.Table)
	if m.config.Dialect != "postgres" {
		return query
	}
	for n := 1; strings.Contains(query, "?"); n++ {
		query = strings.Replace(query, "?", "$"+strconv.Itoa(n), 1)
	}
	return query
}

// cleanName [Private]: keeps a short file name without control characters.
func cleanName(name string) string {
	name = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return -1
		}
		return r
	}, strings.ToValidUTF8(name, ""))
	if runes := []rune(name); len(runes) > 200 {
		name = string(runes[len(runes)-200:])
	}
	if name == "" {
		return "file"
	}
	return name
}

// limitReader [Private]: fails when the content is over the limit.
type limitReader struct {
	reader io.Reader
	left   int64
	tooBig bool
	err    error
}

// Read [Public]: reads and counts bytes.
func (l *limitReader) Read(p []byte) (int, error) {
	n, err := l.reader.Read(p)
	if int64(n) > l.left {
		l.tooBig = true
		return 0, errors.New("file-api: file is too big")
	}
	l.left -= int64(n)
	if err != nil && !errors.Is(err, io.EOF) {
		l.err = err
	}
	return n, err
}

// Disk [Public]: saves files in a folder.
type Disk struct {
	Dir string // "./uploads"
}

// Save [Public]: writes a new file.
func (d Disk) Save(_ context.Context, id string, content io.Reader) error {
	if err := os.MkdirAll(d.Dir, 0o700); err != nil {
		return err
	}
	// Another name first, so nobody opens a half written file.
	file, err := os.CreateTemp(d.Dir, ".part-*")
	if err != nil {
		return err
	}
	_, err = io.Copy(file, content)
	if err = errors.Join(err, file.Close()); err == nil {
		err = os.Rename(file.Name(), filepath.Join(d.Dir, id))
	}
	if err != nil {
		err = errors.Join(err, os.Remove(file.Name()))
	}
	return err
}

// Open [Public]: opens a file.
func (d Disk) Open(_ context.Context, id string) (io.ReadCloser, error) {
	return os.Open(filepath.Join(d.Dir, id))
}

// Delete [Public]: deletes a file, a missing file is fine.
func (d Disk) Delete(_ context.Context, id string) error {
	if err := os.Remove(filepath.Join(d.Dir, id)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// basePath [Private]: returns the address of a router group, "" for the main router.
func basePath(router gin.IRouter) string {
	if group, ok := router.(interface{ BasePath() string }); ok {
		return strings.TrimRight(group.BasePath(), "/")
	}
	return ""
}
