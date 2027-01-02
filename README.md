# file-api: File uploads for a Gin app

**[Example](https://sornisith.github.io/example/file-api)**

Lets signed-in users upload, list, open and delete files. Files are private to their owner unless they are uploaded as public. They are saved in a folder or in your own storage.

## Configuration

```go
files := fileapi.New(fileapi.Config{Router: router, Auth: auth, DB: db.DB, Dialect: string(db.Dialect)})
if err := files.Init(); err != nil {
	log.Fatal(err)
}
```

Page to upload and manage files, on `/api/files/ui` or your own address:

```go
fileapi.Config{UI: fileui.New(fileui.Config{Prefix: "/files", Style: "grid"})} // list, grid, folder, film, split
```

Or your own form:

```html
<form method="post" action="/api/files?public=1" enctype="multipart/form-data">
  <input type="file" name="file"><button>Upload</button>
</form>
```

### Config

| Field | Type | Default |
| --- | --- | --- |
| `Router` | `gin.IRouter` | required |
| `Auth` | `authapi.Authenticator` | required |
| `DB` | `*sql.DB` | required |
| `Dialect` | `string` | `"sqlite"`, `"postgres"`, `"mysql"` |
| `Table` | `string` | `"nz_files"` |
| `Prefix` | `string` | `"/api/files"` |
| `Store` | `fileapi.Store` | `fileapi.Disk{Dir: "./uploads"}`, `fileapi.S3FromEnv()` |
| `MaxSize` | `int64` | `10 << 20` bytes for one file |
| `MaxFiles` | `int` | `100` for one user |
| `FilesOf` | `func(ctx, userID string) int` | none; own limit for some users, `0` = `MaxFiles` |
| `Types` | `[]string` | JPEG, PNG, GIF, WebP, PDF; read from the content |
| `Sizes` | `[]int` | `200, 400, 800, 1600`: widths for small images |
| `Logger` | `*slog.Logger` | `slog.Default()` |
| `UI` | `fileapi.Frontend` | `fileui.New(fileui.Config{...})` or your own (default: `file-ui` on `/api/files/ui`) |
| `DisableUI` | `bool` | `false`; `true` = no page |
| `Pages` | `fs.FS` | `nil`; `Clean` keeps files that these pages name, for example `webFS` |
| `Keep` | `string` | `""`; `Clean` keeps files named in this text, for example your CSS setting |

## Custom

Cloud storage (Amazon S3, Cloudflare R2, MinIO), settings from the `S3_*` lines in `config.example`:

```go
fileapi.Config{Store: fileapi.S3FromEnv()}
```

SVG, video and music:

```go
fileapi.Config{MaxSize: 20 << 20, Types: []string{"image/jpeg", "image/png", "image/webp", "image/svg+xml", "video/mp4", "video/webm", "audio/mpeg"}}
```

Small image, made once and saved next to the file:

```html
<img src="/api/files/ID?w=400">
```

```go
type MyStore struct{} // for example S3

func (MyStore) Save(ctx context.Context, id string, content io.Reader) error   { /* ... */ }
func (MyStore) Open(ctx context.Context, id string) (io.ReadCloser, error)     { /* ... */ }
func (MyStore) Delete(ctx context.Context, id string) error                    { /* ... */ }

fileapi.Config{Store: MyStore{}, MaxSize: 50 << 20}
```

## API

- `fileapi.New(config Config) *Module`
- `(m *Module) Init() error`
- `(m *Module) Save(ctx, file File, content io.Reader) (File, error)`: from your own code, `File{OwnerID: id, Name: "a.jpg", Public: true}`; `ID` "" = a new one, or 26 letters `A-Z2-7`
- `(m *Module) Find(ctx, id string) (File, error)`
- `(m *Module) List(ctx, ownerID string) ([]File, error)`
- `(m *Module) Delete(ctx, id string) error`
- `(m *Module) DeleteUser(ctx, userID string) error`: all files of a user, for `authapi.Config{OnDelete}`
- `(m *Module) Clean(ctx, age time.Duration, queries ...string) (int, error)`: deletes files older than `age` that no query names, for example `"SELECT image FROM products"`
- `(m *Module) Copy(ctx, dir string, keep time.Duration, more ...string) error`: copies S3 files to a folder, for the backup; `more` = IDs that other modules saved in the `Store`
- `fileapi.Disk{Dir}`, `fileapi.S3{Endpoint, Region, Bucket, Folder, AccessKey, SecretKey}`, `fileapi.S3FromEnv() S3`, `(S3) CreateBucket(ctx) error`, `(S3) List(ctx, each func(id string) error) error`
- `fileapi.Store` interface: `Save`, `Open`, `Delete`
- `fileapi.Frontend` interface: `Mount(router gin.IRouter, config FrontendConfig) error`

## Endpoints

| Method | Path | Returns |
| --- | --- | --- |
| `POST` | `/api/files` (`?public=1`: everyone can open it) | `201` file; `409` too many, `413` too big, `415` wrong type |
| `GET` | `/api/files` | own files |
| `GET` | `/api/files/:id` | content; `404` when not allowed |
| `GET` | `/api/files/:id?w=400` | small image without its photo data such as the place; `400` other width, `415` not an image |
| `DELETE` | `/api/files/:id` | `204` |
| `GET` | `/api/files/crop.js` | script: window to move, zoom and cut a picture |
| `GET` | `/api/files/ui` | page from `file-ui` |

## Limits

- Small images: 40 megapixels at most, a moving GIF becomes one picture.
- SVG: scripts, events, links to other addresses and web pages inside are refused with `415`; 3 MB at most. Show it with `<img>`.
- Video: `video/mp4` and `video/webm`, not `.mov` from an iPhone. Your own `Store` should return an `io.ReadSeeker`, iPhones ask for parts of a video.
- A body limit of your app must be bigger than `MaxSize` on this route.
- More than one server: use a shared folder or your own `Store`.
- Files are not checked for viruses.
- `Clean` deletes: give it a query for every table and text that names files, and `Config.Pages` / `Config.Keep` for your pages and CSS.
- Deleting a user does not delete their files: call `DeleteUser` in `authapi.Config{OnDelete}`.
