package unpack

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// -- Extraction --------------------------------------------------------------

// unpack extracts an archive next to it and removes it; it returns what
// it made, a file or a folder. running is called once the archive is
// known complete and fits on the disk.
func (u *Unpacker) unpack(first string, stop <-chan struct{}, running func()) (string, error) {
	r := u.root
	_, kind, ok := archiveOf(first)
	if !ok {
		return "", errors.New("not an archive")
	}
	if _, err := r.Lstat(first); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", errIncomplete
		}
		return "", err
	}
	a, err := openArchive(r, first, kind)
	if err != nil {
		return "", err
	}
	defer a.close()

	var files []entry
	var size int64
	for _, e := range a.entries {
		if !e.dir && !e.link && e.name != "" {
			files = append(files, e)
			size += e.size
		}
	}
	if len(files) == 0 {
		return "", errors.New("nothing to extract")
	}
	u.mu.Lock()
	if u.current != nil {
		u.current.Size = size
	}
	u.mu.Unlock()
	dir := path.Dir(first)
	if free, err := freeSpace(filepath.Join(u.dir, filepath.FromSlash(dir))); err == nil && free < size+margin {
		return "", fmt.Errorf("not enough space: %d MB needed, %d MB free", (size+margin)>>20, free>>20)
	}
	if running != nil {
		running()
	}

	var rnd [6]byte
	rand.Read(rnd[:])
	tmp := path.Join(dir, Prefix+hex.EncodeToString(rnd[:]))
	if err := r.Mkdir(tmp, 0o755); err != nil {
		return "", err
	}
	u.mu.Lock()
	u.partial = tmp
	u.save()
	u.mu.Unlock()
	single := len(files) == 1
	err = a.extract(func(e entry, src io.Reader) error {
		select {
		case <-stop:
			return errStopped
		default:
		}
		if e.link || e.name == "" || (e.dir && single) {
			return nil
		}
		if e.dir {
			return r.MkdirAll(path.Join(tmp, e.name), 0o755)
		}
		to := path.Join(tmp, "file")
		if !single {
			to = path.Join(tmp, e.name)
			if err := r.MkdirAll(path.Dir(to), 0o755); err != nil {
				return err
			}
		}
		return u.write(to, src, stop)
	})
	if err != nil {
		r.RemoveAll(tmp)
		return "", err
	}

	var final string
	if single {
		if final, err = FreeName(r, dir, path.Base(files[0].name)); err == nil {
			if err = r.Rename(path.Join(tmp, "file"), final); err == nil {
				r.Remove(tmp)
			}
		}
	} else if final, err = FreeName(r, dir, archiveName(first)); err == nil {
		err = r.Rename(tmp, final)
	}
	if err != nil {
		r.RemoveAll(tmp)
		return "", err
	}
	for _, v := range a.volumes() {
		if err := r.Remove(v); err != nil && !errors.Is(err, fs.ErrNotExist) {
			log.Printf("unpack: %s extracted, but %s not removed: %v", first, v, err)
		}
	}
	return final, nil
}

// write copies one file of an archive.
func (u *Unpacker) write(to string, src io.Reader, stop <-chan struct{}) error {
	dst, err := u.root.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	buf := make([]byte, copyBufSize)
	for {
		select {
		case <-stop:
			dst.Close()
			return errStopped
		default:
		}
		n, rerr := src.Read(buf)
		if n > 0 {
			if _, err := dst.Write(buf[:n]); err != nil {
				dst.Close()
				return err
			}
			u.extracted.Add(int64(n))
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			dst.Close()
			return rerr
		}
	}
	return dst.Close()
}

// FreeName is dir/name, or dir/name_1.ext and so on when the name is taken.
func FreeName(r *os.Root, dir, name string) (string, error) {
	ext := path.Ext(name)
	base := strings.TrimSuffix(name, ext)
	if base == "" {
		base, ext = name, ""
	}
	for i := 0; i <= 999; i++ {
		n := name
		if i > 0 {
			n = fmt.Sprintf("%s_%d%s", base, i, ext)
		}
		p := path.Join(dir, n)
		if _, err := r.Lstat(p); errors.Is(err, fs.ErrNotExist) {
			return p, nil
		}
	}
	return "", fmt.Errorf("no free name for %s in %s", name, dir)
}
