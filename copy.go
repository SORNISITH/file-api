package fileapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"
	"time"
)

const gone = ".gone" // a file that is not in the app any more

// Copy [Public]: copies new files from the Store to a folder that works as Disk{Dir: dir}; a deleted file stays there for the keep time; more = IDs that other modules saved in the Store.
func (m *Module) Copy(ctx context.Context, dir string, keep time.Duration, more ...string) error {
	files, err := m.query(ctx, "")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	used := map[string]bool{}
	var problems error
	ids := slices.Clone(more)
	for _, file := range files {
		ids = append(ids, file.ID)
	}
	for i, id := range ids {
		used[id] = true
		if _, err := root.Stat(id); errors.Is(err, fs.ErrNotExist) {
			err = m.copyOne(ctx, root, id, i >= len(more))
			if err != nil { // the next files can still work
				problems = errors.Join(problems, fmt.Errorf("file-api: copy %s: %w", id, err))
			}
		} else if err != nil {
			return errors.Join(problems, err)
		}
		if ctx.Err() != nil {
			return errors.Join(problems, ctx.Err())
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return errors.Join(problems, err)
	}
	now := time.Now()
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || used[name] {
			continue
		}
		if !strings.HasSuffix(name, gone) {
			problems = errors.Join(problems, root.Rename(name, name+gone), root.Chtimes(name+gone, now, now))
		} else if info, err := entry.Info(); err == nil && now.Sub(info.ModTime()) > keep {
			problems = errors.Join(problems, root.Remove(name))
		}
	}
	return problems
}

// copyOne [Private]: copies one file, half copies never get the real name; ours = the file is in our table.
func (m *Module) copyOne(ctx context.Context, root *os.Root, id string, ours bool) error {
	in, err := m.config.Store.Open(ctx, id)
	if err != nil {
		// Deleted while we copy?
		if left, look := m.query(ctx, "WHERE id = ?", id); ours && look == nil && len(left) == 0 {
			return nil
		}
		return err
	}
	defer in.Close()
	part := id + ".part" + gone
	out, err := root.OpenFile(part, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err = errors.Join(err, out.Close()); err != nil {
		return errors.Join(err, root.Remove(part))
	}
	return root.Rename(part, id)
}
