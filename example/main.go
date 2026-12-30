// Demo of file-api: go run ./example, then open http://127.0.0.1:8150
package main

import (
	"bytes"
	"context"
	"database/sql"
	_ "embed"
	"html/template"
	"log"
	"net/http"
	"os"

	authapi "github.com/SORNISITH/auth-api"
	fileapi "github.com/SORNISITH/file-api"
	themeui "github.com/SORNISITH/theme-ui"
	"github.com/gin-gonic/gin"
	_ "modernc.org/sqlite"
)

//go:embed index.html
var pageText string

var page = template.Must(template.New("page").Parse(pageText))

// demoAuth [Private]: everyone is the demo user, never use it in a real app.
type demoAuth struct{}

// CurrentUser [Private]: the demo user.
func (demoAuth) CurrentUser(*gin.Context) (authapi.User, bool) {
	return authapi.User{ID: "demo", Email: "demo@example.com"}, true
}

// InjectUser [Private]: does nothing.
func (demoAuth) InjectUser() gin.HandlerFunc { return func(*gin.Context) {} }

// RequireAuth [Private]: lets everyone pass.
func (demoAuth) RequireAuth() gin.HandlerFunc { return func(*gin.Context) {} }

// check [Private]: stops the demo on a setup error.
func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

func main() {
	db, err := sql.Open("sqlite", ":memory:")
	check(err)
	db.SetMaxOpenConns(1)
	dir, err := os.MkdirTemp("", "file-api-example-*")
	check(err)
	r := gin.New()
	check(themeui.New(themeui.Config{Router: r, Pick: func(c *gin.Context) themeui.Theme {
		name, _ := c.Cookie("theme")
		theme, _ := themeui.Find(name)
		return theme
	}}).Init())
	r.GET("/", func(c *gin.Context) {
		if name, set := c.GetQuery("theme"); set {
			if theme, ok := themeui.Find(name); ok {
				c.SetCookie("theme", theme.Name, 0, "/", "", false, true)
			} else {
				c.SetCookie("theme", "", -1, "/", "", false, true)
			}
			c.Redirect(http.StatusSeeOther, "/")
			return
		}
		name, _ := c.Cookie("theme")
		theme, _ := themeui.Find(name)
		c.Header("Content-Type", "text/html; charset=utf-8")
		if err := page.Execute(c.Writer, gin.H{"Themes": themeui.Themes, "Theme": theme}); err != nil {
			log.Print(err)
		}
	})
	files := fileapi.New(fileapi.Config{Router: r, Auth: demoAuth{}, DB: db, Dialect: "sqlite", Store: fileapi.Disk{Dir: dir}})
	check(files.Init())
	_, err = files.Save(context.Background(), fileapi.File{OwnerID: "demo", Name: "demo.pdf"}, bytes.NewReader([]byte("%PDF-1.4\n% demo file\n")))
	check(err)
	check(r.Run("127.0.0.1:8150"))
}
