# file-api: File uploads for a Gin app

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
| `Store` | `fileapi.Store` | `fileapi.Disk{Dir: "./uploads"}` |
| `MaxSize` | `int64` | `10 << 20` bytes for one file |
| `MaxFiles` | `int` | `100` for one user |
| `Types` | `[]string` | JPEG, PNG, GIF, WebP, PDF; read from the content |
| `Logger` | `*slog.Logger` | `slog.Default()` |
| `UI` | `fileapi.Frontend` | `fileui.New(fileui.Config{...})` or your own (default: `file-ui` on `/api/files/ui`) |
| `DisableUI` | `bool` | `false`; `true` = no page |

## Custom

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
- `(m *Module) Find(ctx, id string) (File, error)`
- `(m *Module) List(ctx, ownerID string) ([]File, error)`
- `(m *Module) Delete(ctx, id string) error`
- `fileapi.Store` interface: `Save`, `Open`, `Delete`
- `fileapi.Frontend` interface: `Mount(router gin.IRouter, config FrontendConfig) error`

## Endpoints

| Method | Path | Returns |
| --- | --- | --- |
| `POST` | `/api/files` (`?public=1`: everyone can open it) | `201` file; `409` too many, `413` too big, `415` wrong type |
| `GET` | `/api/files` | own files |
| `GET` | `/api/files/:id` | content; `404` when not allowed |
| `DELETE` | `/api/files/:id` | `204` |
| `GET` | `/api/files/ui` | page from `file-ui` |

## Limits

- A body limit of your app must be bigger than `MaxSize` on this route.
- More than one server: use a shared folder or your own `Store`.
- Files are not checked for viruses.
- Deleting a user does not delete their files: use `List` and `Delete`.
