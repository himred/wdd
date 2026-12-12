package dest

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
)

// KindLocal is the destination "Disque local": the files are written in a
// directory of the server itself, under LocalRoot (/downloads in the
// container, where the admin binds a directory of the host). No client, no
// connection: plain files.
const KindLocal = "local"

// LocalRoot is the directory of the local destinations.
var LocalRoot = "/downloads"

// ErrNoLocalRoot: no directory is bound on LocalRoot.
var ErrNoLocalRoot = errors.New("no directory bound on /downloads")

// LocalConfig is the JSON config of a local destination.
type LocalConfig struct {
	// Dir is a sub-directory of LocalRoot, "" for LocalRoot itself.
	Dir string `json:"dir,omitempty"`
}

// Local writes in LocalRoot/Dir. Every access goes through an os.Root:
// nothing above the directory can be reached, not even by a symbolic link.
type Local struct{ dir string }

// Clean gives Dir as stored: relative, without "." nor "..".
func (c LocalConfig) Clean() LocalConfig {
	if r := rel(c.Dir); r != "." {
		return LocalConfig{Dir: r}
	}
	return LocalConfig{}
}

func newLocal(c LocalConfig) (*Local, error) {
	return &Local{dir: filepath.Join(LocalRoot, filepath.FromSlash(c.Clean().Dir))}, nil
}

// Dir is the directory the files go to.
func (l *Local) Dir() string { return l.dir }

// root opens the directory, created when missing (a sub-directory: the
// root itself must be there, bound by the admin).
func (l *Local) root() (*os.Root, error) {
	if fi, err := os.Stat(LocalRoot); err != nil || !fi.IsDir() {
		return nil, ErrNoLocalRoot
	}
	if err := os.MkdirAll(l.dir, 0o755); err != nil {
		return nil, fmt.Errorf("local disk: %w", err)
	}
	r, err := os.OpenRoot(l.dir)
	if err != nil {
		return nil, fmt.Errorf("local disk: %w", err)
	}
	return r, nil
}

// OpenRoot opens the directory, as every access does; the caller closes it.
func (l *Local) OpenRoot() (*os.Root, error) { return l.root() }

// rel is name relative to the directory, "." for the directory itself.
func rel(name string) string {
	r := path.Clean("/" + filepath.ToSlash(name))
	if r == "/" {
		return "."
	}
	return r[1:]
}

func (l *Local) Begin(ctx context.Context, name, tmp string) (Upload, error) {
	r, err := l.root()
	if err != nil {
		return nil, err
	}
	u := &localUpload{root: r, dir: l.dir, name: rel(name), part: rel(tmp)}
	f, err := r.OpenFile(u.part, os.O_WRONLY|os.O_CREATE, 0o644)
	if err != nil {
		r.Close()
		return nil, fmt.Errorf("local open %s: %w", u.part, err)
	}
	u.f = f
	st, err := f.Stat()
	if err != nil {
		u.close()
		return nil, fmt.Errorf("local stat: %w", err)
	}
	// resume one block before the end: the last block may have holes
	if st.Size() > BlockSize {
		u.offset = st.Size() - BlockSize
	}
	if st.Size() != u.offset {
		if err := f.Truncate(u.offset); err != nil {
			u.close()
			return nil, fmt.Errorf("local truncate: %w", err)
		}
	}
	return u, nil
}

func (l *Local) Status(ctx context.Context) Status {
	r, err := l.root()
	if err != nil {
		return Status{Error: err.Error()}
	}
	r.Close()
	st := Status{Online: true}
	free, total, err := diskSpace(l.dir)
	if err != nil {
		st.Error = "free space unknown: " + err.Error()
		return st
	}
	st.Free, st.Total = free, total
	return st
}

func (l *Local) List(ctx context.Context, dir string) ([]Entry, error) {
	t, err := l.OpenTree(ctx)
	if err != nil {
		return nil, err
	}
	defer t.Close()
	return t.List(dir)
}

func (l *Local) Remove(ctx context.Context, name string) error {
	t, err := l.OpenTree(ctx)
	if err != nil {
		return err
	}
	defer t.Close()
	return t.Remove(name)
}

func (l *Local) Stat(ctx context.Context, name string) (Entry, error) {
	r, err := l.root()
	if err != nil {
		return Entry{}, err
	}
	defer r.Close()
	fi, err := r.Lstat(rel(name))
	if err != nil {
		return Entry{}, err
	}
	return entry(fi), nil
}

func entry(fi fs.FileInfo) Entry {
	return Entry{Name: fi.Name(), Size: fi.Size(), Dir: fi.IsDir(), Mtime: fi.ModTime().Unix()}
}

func (l *Local) OpenTree(ctx context.Context) (Tree, error) {
	r, err := l.root()
	if err != nil {
		return nil, err
	}
	return &localTree{r}, nil
}

type localTree struct{ r *os.Root }

func (t *localTree) List(dir string) ([]Entry, error) {
	fsys := t.r.FS()
	des, err := fs.ReadDir(fsys, rel(dir))
	if err != nil {
		return nil, err
	}
	out := make([]Entry, 0, len(des))
	for _, de := range des {
		fi, err := de.Info()
		if err != nil {
			continue // gone meanwhile
		}
		out = append(out, entry(fi))
	}
	return out, nil
}

func (t *localTree) Remove(name string) error {
	p := rel(name)
	if p == "." {
		return ErrRoot
	}
	if _, err := t.r.Lstat(p); err != nil {
		return err
	}
	return t.r.RemoveAll(p)
}

func (t *localTree) Move(from, to string) error {
	src, dst := rel(from), rel(to)
	if src == "." || dst == "." {
		return ErrRoot
	}
	// rename replaces: look first
	if _, err := t.r.Lstat(dst); err == nil {
		return os.ErrExist
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return t.r.Rename(src, dst)
}

func (t *localTree) MkdirAll(dir string) error { return t.r.MkdirAll(rel(dir), 0o755) }

func (t *localTree) Close() error { return t.r.Close() }

type localUpload struct {
	root   *os.Root
	f      *os.File
	dir    string
	name   string
	part   string
	offset int64
}

func (u *localUpload) Offset() int64 { return u.offset }

func (u *localUpload) WriteAt(p []byte, off int64) (int, error) { return u.f.WriteAt(p, off) }

func (u *localUpload) Truncate(size int64) error { return u.f.Truncate(size) }

func (u *localUpload) close() error {
	var err error
	if u.f != nil {
		err = u.f.Close()
		u.f = nil
	}
	if u.root != nil {
		u.root.Close()
		u.root = nil
	}
	return err
}

func (u *localUpload) Finish(ctx context.Context, overwrite bool) (string, error) {
	defer u.close()
	if err := u.f.Close(); err != nil {
		return "", fmt.Errorf("local close: %w", err)
	}
	u.f = nil
	if overwrite {
		if fi, err := u.root.Lstat(u.name); err == nil && fi.IsDir() {
			return "", fmt.Errorf("local: %s is a directory", u.name)
		}
		// rename replaces a file of that name
		if err := u.root.Rename(u.part, u.name); err != nil {
			return "", fmt.Errorf("local rename: %w", err)
		}
		return filepath.Join(u.dir, u.name), nil
	}
	for _, n := range candidates(u.name, 100) {
		// a link, not a rename: it fails when the name is taken, so that
		// nothing is ever replaced, even by a file that appears meanwhile
		err := u.root.Link(u.part, n)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("local link: %w", err)
		}
		u.root.Remove(u.part)
		return filepath.Join(u.dir, n), nil
	}
	return "", fmt.Errorf("local: no free name for %s", u.name)
}

func (u *localUpload) Abort() error { return u.close() }

func (u *localUpload) Remove() error {
	if u.f != nil {
		u.f.Close()
		u.f = nil
	}
	err := u.root.Remove(u.part)
	u.close()
	return err
}
