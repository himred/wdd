package main

import (
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/himred/wdd/internal/unpack"
	"github.com/pkg/sftp"
)

// fsys serves SFTP requests inside one directory. os.Root refuses any path
// leaving it, symbolic links included.
type fsys struct {
	root   *os.Root
	dir    string
	hidden string // state directory of the client, relative, never served
	// written is told of each file the server has finished writing: renamed
	// from its temporary name
	written func(rel string)
}

func (f *fsys) handlers() sftp.Handlers {
	return sftp.Handlers{FileGet: f, FilePut: f, FileCmd: f, FileList: f}
}

// rel turns an SFTP path into a path relative to the root.
func (f *fsys) rel(p string) (string, error) {
	r := strings.TrimPrefix(path.Clean("/"+p), "/")
	if r == "" {
		return ".", nil
	}
	if f.hidden != "" && (r == f.hidden || strings.HasPrefix(r, f.hidden+"/")) {
		return "", os.ErrPermission
	}
	return r, nil
}

func (f *fsys) Fileread(r *sftp.Request) (io.ReaderAt, error) {
	rel, err := f.rel(r.Filepath)
	if err != nil {
		return nil, err
	}
	return f.root.Open(rel)
}

func (f *fsys) Filewrite(r *sftp.Request) (io.WriterAt, error) { return f.open(r) }

func (f *fsys) OpenFile(r *sftp.Request) (sftp.WriterAtReaderAt, error) { return f.open(r) }

func (f *fsys) open(r *sftp.Request) (*os.File, error) {
	rel, err := f.rel(r.Filepath)
	if err != nil {
		return nil, err
	}
	pf := r.Pflags()
	flag := os.O_WRONLY
	if pf.Read {
		flag = os.O_RDWR
	}
	if pf.Creat {
		flag |= os.O_CREATE
	}
	if pf.Trunc {
		flag |= os.O_TRUNC
	}
	if pf.Excl {
		flag |= os.O_EXCL
	}
	return f.root.OpenFile(rel, flag, 0o644)
}

func (f *fsys) Filecmd(r *sftp.Request) error {
	rel, err := f.rel(r.Filepath)
	if err != nil {
		return err
	}
	switch r.Method {
	case "Setstat":
		return f.setstat(rel, r)
	case "Rename":
		// SFTP rename never replaces an existing file
		target, err := f.rel(r.Target)
		if err != nil {
			return err
		}
		if _, err := f.root.Lstat(target); err == nil {
			return os.ErrExist
		}
		return f.rename(rel, target)
	case "PosixRename":
		target, err := f.rel(r.Target)
		if err != nil {
			return err
		}
		return f.rename(rel, target)
	case "Remove", "Rmdir":
		return f.root.Remove(rel)
	case "Mkdir":
		return f.root.Mkdir(rel, 0o755)
	}
	return sftp.ErrSSHFxOpUnsupported
}

func (f *fsys) rename(from, to string) error {
	if err := f.root.Rename(from, to); err != nil {
		return err
	}
	if f.written != nil && strings.HasPrefix(path.Base(from), tempPrefix) {
		f.written(to)
	}
	return nil
}

func (f *fsys) setstat(rel string, r *sftp.Request) error {
	flags, a := r.AttrFlags(), r.Attributes()
	if flags.Size {
		fh, err := f.root.OpenFile(rel, os.O_WRONLY, 0)
		if err != nil {
			return err
		}
		err = fh.Truncate(int64(a.Size))
		fh.Close()
		if err != nil {
			return err
		}
	}
	if flags.Permissions {
		if err := f.root.Chmod(rel, a.FileMode().Perm()); err != nil {
			return err
		}
	}
	if flags.Acmodtime {
		if err := f.root.Chtimes(rel, a.AccessTime(), a.ModTime()); err != nil {
			return err
		}
	}
	return nil
}

// StatVFS gives the free space of the directory, or of the disk of an
// archive when asked for a folder at its top mounted from elsewhere.
func (f *fsys) StatVFS(r *sftp.Request) (*sftp.StatVFS, error) {
	rel, err := f.rel(r.Filepath)
	if err != nil {
		return nil, err
	}
	top, _, _ := strings.Cut(rel, "/")
	if top != "." {
		// a folder of its own, not a link that would lead elsewhere
		if fi, err := f.root.Lstat(top); err == nil && fi.IsDir() && mounted(filepath.Join(f.dir, top), f.dir) {
			return statvfs(filepath.Join(f.dir, top))
		}
	}
	return statvfs(f.dir)
}

func (f *fsys) Filelist(r *sftp.Request) (sftp.ListerAt, error) {
	rel, err := f.rel(r.Filepath)
	if err != nil {
		return nil, err
	}
	switch r.Method {
	case "List":
		d, err := f.root.Open(rel)
		if err != nil {
			return nil, err
		}
		defer d.Close()
		ents, err := d.ReadDir(-1)
		if err != nil {
			return nil, err
		}
		out := make(listerAt, 0, len(ents))
		for _, e := range ents {
			if f.hidden != "" && path.Join(rel, e.Name()) == f.hidden {
				continue
			}
			// an extraction in progress shows once complete
			if strings.HasPrefix(e.Name(), unpack.Prefix) {
				continue
			}
			if fi, err := e.Info(); err == nil {
				out = append(out, fi)
			}
		}
		return out, nil
	case "Stat":
		fi, err := f.root.Stat(rel)
		if err != nil {
			return nil, err
		}
		return listerAt{fi}, nil
	}
	return nil, sftp.ErrSSHFxOpUnsupported
}

func (f *fsys) Lstat(r *sftp.Request) (sftp.ListerAt, error) {
	rel, err := f.rel(r.Filepath)
	if err != nil {
		return nil, err
	}
	fi, err := f.root.Lstat(rel)
	if err != nil {
		return nil, err
	}
	return listerAt{fi}, nil
}

type listerAt []os.FileInfo

func (l listerAt) ListAt(out []os.FileInfo, off int64) (int, error) {
	if off >= int64(len(l)) {
		return 0, io.EOF
	}
	n := copy(out, l[off:])
	if off+int64(n) >= int64(len(l)) {
		return n, io.EOF
	}
	return n, nil
}
