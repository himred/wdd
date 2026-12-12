package unpack

import (
	"archive/zip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
	"strings"

	"github.com/bodgit/sevenzip"
	"github.com/nwaples/rardecode/v2"
)

// -- Archives and their volumes --------------------------------------------

var (
	rarPartRe  = regexp.MustCompile(`(?i)^(.+)\.part(\d+)\.rar$`)
	rarOldRe   = regexp.MustCompile(`(?i)^(.+)\.r(\d\d)$`)
	sevenVolRe = regexp.MustCompile(`(?i)^(.+)\.7z\.(\d{3,})$`)
)

// archiveOf tells whether a file is an archive or a volume of one, and
// gives the first volume and the kind: "zip", "rar" or "7z".
func archiveOf(rel string) (first, kind string, ok bool) {
	dir, base := path.Split(rel)
	if strings.HasPrefix(base, ".") {
		return "", "", false
	}
	lower := strings.ToLower(base)
	if m := rarPartRe.FindStringSubmatch(base); m != nil {
		return dir + base[:len(m[1])+len(".part")] + one(m[2]) + base[len(base)-len(".rar"):], "rar", true
	}
	if m := rarOldRe.FindStringSubmatch(base); m != nil {
		ext := ".rar"
		if base[len(base)-3] == 'R' {
			ext = ".RAR"
		}
		return dir + m[1] + ext, "rar", true
	}
	if m := sevenVolRe.FindStringSubmatch(base); m != nil {
		return dir + base[:len(base)-len(m[2])] + one(m[2]), "7z", true
	}
	switch {
	case strings.HasSuffix(lower, ".rar"):
		return rel, "rar", true
	case strings.HasSuffix(lower, ".7z"):
		return rel, "7z", true
	case strings.HasSuffix(lower, ".zip"):
		return rel, "zip", true
	}
	return "", "", false
}

// one is the number 1 written as wide as n.
func one(n string) string { return fmt.Sprintf("%0*d", len(n), 1) }

// archiveName is the name of the folder of an archive: its name without the
// extension and the volume number.
func archiveName(first string) string {
	base := path.Base(first)
	if m := rarPartRe.FindStringSubmatch(base); m != nil {
		return m[1]
	}
	if m := sevenVolRe.FindStringSubmatch(base); m != nil {
		return m[1]
	}
	if i := strings.LastIndex(base, "."); i > 0 {
		return base[:i]
	}
	return base
}

// entry is a file or folder of an archive.
type entry struct {
	name string // cleaned, relative, "" for a name to leave out
	dir  bool
	link bool // links are left out
	size int64
}

// opened is an archive ready to extract.
type opened struct {
	entries []entry
	// extract gives the contents of each entry, in their order
	extract func(put func(e entry, r io.Reader) error) error
	// volumes are the files of the archive, under the root; known once
	// extract is done
	volumes func() []string
	close   func()
}

// cleanEntry turns a name in an archive into a path that stays inside the
// folder of the extraction.
func cleanEntry(n string) string {
	n = strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(n, "\\", "/")), "/")
	if n == "." {
		return ""
	}
	return n
}

func openArchive(r *os.Root, first, kind string) (*opened, error) {
	switch kind {
	case "zip":
		return openZip(r, first)
	case "rar":
		return openRar(r, first)
	case "7z":
		return open7z(r, first)
	}
	return nil, fmt.Errorf("unknown archive kind %s", kind)
}

func openZip(r *os.Root, first string) (*opened, error) {
	// a zip in volumes ends in .zip, the others are .z01...
	if _, err := r.Lstat(strings.TrimSuffix(first, path.Ext(first)) + ".z01"); err == nil {
		return nil, errors.New("zip in volumes: not supported")
	}
	f, err := r.Open(first)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	zr, err := zip.NewReader(f, fi.Size())
	if err != nil {
		f.Close()
		return nil, err
	}
	o := &opened{close: func() { f.Close() }, volumes: func() []string { return []string{first} }}
	for _, zf := range zr.File {
		if zf.Flags&0x1 != 0 {
			f.Close()
			return nil, errPassword
		}
		m := zf.Mode()
		o.entries = append(o.entries, entry{name: cleanEntry(zf.Name), dir: m.IsDir() || strings.HasSuffix(zf.Name, "/"),
			link: m&fs.ModeSymlink != 0, size: int64(zf.UncompressedSize64)})
	}
	o.extract = func(put func(e entry, r io.Reader) error) error {
		for i, zf := range zr.File {
			e := o.entries[i]
			if e.dir || e.link || e.name == "" {
				if err := put(e, nil); err != nil {
					return err
				}
				continue
			}
			rc, err := zf.Open()
			if err != nil {
				return err
			}
			err = put(e, rc)
			rc.Close()
			if err != nil {
				return err
			}
		}
		return nil
	}
	return o, nil
}

func rarEntry(h *rardecode.FileHeader) entry {
	e := entry{name: cleanEntry(h.Name), dir: h.IsDir, link: h.LinkType != 0 || h.Mode()&fs.ModeSymlink != 0}
	if !h.UnKnownSize {
		e.size = h.UnPackedSize
	}
	return e
}

func openRar(r *os.Root, first string) (*opened, error) {
	opts := []rardecode.Option{rardecode.FileSystem(r.FS())}
	files, err := rardecode.List(first, opts...)
	if err != nil {
		return nil, rarError(err)
	}
	o := &opened{close: func() {}}
	for _, f := range files {
		if f.Encrypted || f.HeaderEncrypted {
			return nil, errPassword
		}
		o.entries = append(o.entries, rarEntry(&f.FileHeader))
	}
	var vols []string
	o.volumes = func() []string { return vols }
	o.extract = func(put func(e entry, r io.Reader) error) error {
		rc, err := rardecode.OpenReader(first, opts...)
		if err != nil {
			return rarError(err)
		}
		defer rc.Close()
		for {
			h, err := rc.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				return rarError(err)
			}
			if err := put(rarEntry(h), rc); err != nil {
				return rarError(err)
			}
		}
		dir := path.Dir(first)
		for _, v := range rc.Volumes() {
			vols = append(vols, path.Join(dir, v))
		}
		return nil
	}
	return o, nil
}

func rarError(err error) error {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return errIncomplete
	case errors.Is(err, rardecode.ErrArchiveEncrypted), errors.Is(err, rardecode.ErrArchivedFileEncrypted):
		return errPassword
	}
	return err
}

// readerAts reads volumes one after the other as one file.
type readerAts struct {
	files []*os.File
	sizes []int64
}

func (m *readerAts) ReadAt(p []byte, off int64) (int, error) {
	n := 0
	for i, f := range m.files {
		if off >= m.sizes[i] {
			off -= m.sizes[i]
			continue
		}
		for len(p) > 0 && off < m.sizes[i] {
			k, err := f.ReadAt(p[:min(int64(len(p)), m.sizes[i]-off)], off)
			n += k
			p, off = p[k:], off+int64(k)
			if err != nil && err != io.EOF {
				return n, err
			}
			if k == 0 {
				return n, io.ErrUnexpectedEOF
			}
		}
		if len(p) == 0 {
			return n, nil
		}
		off = 0
	}
	return n, io.EOF
}

func open7z(r *os.Root, first string) (*opened, error) {
	vols := []string{first}
	if m := sevenVolRe.FindStringSubmatch(path.Base(first)); m != nil {
		stem, width := strings.TrimSuffix(first, m[2]), len(m[2])
		for i := 2; ; i++ {
			v := fmt.Sprintf("%s%0*d", stem, width, i)
			if _, err := r.Lstat(v); err != nil {
				break
			}
			vols = append(vols, v)
		}
	}
	ra := &readerAts{}
	closeAll := func() {
		for _, f := range ra.files {
			f.Close()
		}
	}
	var total int64
	for _, v := range vols {
		f, err := r.Open(v)
		if err != nil {
			closeAll()
			if errors.Is(err, fs.ErrNotExist) {
				return nil, errIncomplete
			}
			return nil, err
		}
		fi, err := f.Stat()
		if err != nil {
			f.Close()
			closeAll()
			return nil, err
		}
		ra.files, ra.sizes = append(ra.files, f), append(ra.sizes, fi.Size())
		total += fi.Size()
	}
	// the start header gives the size of the archive: shorter, a volume is
	// missing
	var sh [32]byte
	if _, err := ra.ReadAt(sh[:], 0); err != nil || string(sh[:6]) != "7z\xbc\xaf\x27\x1c" {
		closeAll()
		return nil, errors.New("not a 7z archive")
	}
	need := 32 + int64(binary.LittleEndian.Uint64(sh[12:])) + int64(binary.LittleEndian.Uint64(sh[20:]))
	if total < need {
		closeAll()
		if len(vols) > 1 || sevenVolRe.MatchString(path.Base(first)) {
			return nil, errIncomplete
		}
		return nil, errors.New("archive truncated")
	}
	zr, err := sevenzip.NewReader(ra, total)
	if err != nil {
		closeAll()
		return nil, sevenError(err)
	}
	o := &opened{close: closeAll, volumes: func() []string { return vols }}
	for _, f := range zr.File {
		m := f.Mode()
		o.entries = append(o.entries, entry{name: cleanEntry(f.Name), dir: m.IsDir(), link: m&fs.ModeSymlink != 0,
			size: int64(f.UncompressedSize)})
	}
	o.extract = func(put func(e entry, r io.Reader) error) error {
		for i, f := range zr.File {
			e := o.entries[i]
			if e.dir || e.link || e.name == "" {
				if err := put(e, nil); err != nil {
					return err
				}
				continue
			}
			rc, err := f.Open()
			if err != nil {
				return sevenError(err)
			}
			err = put(e, rc)
			rc.Close()
			if err != nil {
				return sevenError(err)
			}
		}
		return nil
	}
	return o, nil
}

// sevenError: without the password, an encrypted 7z reads as garbage; the
// library says encryption was involved.
func sevenError(err error) error {
	var re *sevenzip.ReadError
	if errors.As(err, &re) && re.Encrypted {
		return errPassword
	}
	return err
}
