package dest

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/hirochachacha/go-smb2"
)

// KindSMB is a share of a NAS or a Windows machine, reached by SMB 2/3:
// for a wdd running on the same network.
const KindSMB = "smb"

// SMBConfig is the JSON config of an SMB destination.
type SMBConfig struct {
	Host   string `json:"host"`
	Port   int    `json:"port,omitempty"` // default 445
	Share  string `json:"share"`
	User   string `json:"user"`
	Domain string `json:"domain,omitempty"`
	// Password is a secret: sealed in the database, never sent to the pages
	Password string `json:"password,omitempty"`
	// Dir is a directory of the share, "" for the share itself
	Dir string `json:"dir,omitempty"`
}

// Clean gives the config as stored: the share without slashes, Dir relative.
func (c SMBConfig) Clean() SMBConfig {
	c.Host = strings.TrimSpace(c.Host)
	c.Share = strings.Trim(strings.TrimSpace(strings.ReplaceAll(c.Share, `\`, "/")), "/")
	if r := rel(strings.ReplaceAll(c.Dir, `\`, "/")); r != "." {
		c.Dir = r
	} else {
		c.Dir = ""
	}
	return c
}

func (c *SMBConfig) check() error {
	switch {
	case c.Host == "":
		return errors.New("smb: host missing")
	case c.Share == "" || strings.ContainsAny(c.Share, `/\`):
		return errors.New("smb: share missing")
	case c.User == "":
		return errors.New("smb: user missing")
	}
	return nil
}

func (c *SMBConfig) addr() string {
	port := c.Port
	if port == 0 {
		port = 445
	}
	return net.JoinHostPort(c.Host, strconv.Itoa(port))
}

// Public is the config without its password, for the pages.
func (c SMBConfig) Public() SMBConfig {
	c.Password = ""
	return c
}

// SMB writes in a directory of a share.
type SMB struct{ cfg SMBConfig }

func newSMB(c SMBConfig) (*SMB, error) {
	c = c.Clean()
	if err := c.check(); err != nil {
		return nil, err
	}
	return &SMB{cfg: c}, nil
}

// Place is where the files go, //host/share/dir.
func (s *SMB) Place() string {
	p := "//" + s.cfg.Host + "/" + s.cfg.Share
	if s.cfg.Dir != "" {
		p += "/" + s.cfg.Dir
	}
	return p
}

// smbConn is a session on the share; ops are relative to the directory.
type smbConn struct {
	nc  net.Conn
	ses *smb2.Session
	sh  *smb2.Share
	dir string
}

// open logs in and mounts the share. ctx bounds the whole connection: an
// upload passes the context of its job.
func (s *SMB) open(ctx context.Context) (*smbConn, error) {
	d := net.Dialer{Timeout: 20 * time.Second}
	nc, err := d.DialContext(ctx, "tcp", s.cfg.addr())
	if err != nil {
		return nil, fmt.Errorf("smb connect: %w", err)
	}
	dl := &smb2.Dialer{Initiator: &smb2.NTLMInitiator{User: s.cfg.User, Password: s.cfg.Password, Domain: s.cfg.Domain}}
	hctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	ses, err := dl.DialContext(hctx, nc)
	if err != nil {
		nc.Close()
		return nil, fmt.Errorf("smb login: %w", err)
	}
	sh, err := ses.WithContext(hctx).Mount(s.cfg.Share)
	if err != nil {
		ses.Logoff()
		nc.Close()
		return nil, fmt.Errorf("smb share %s: %w", s.cfg.Share, err)
	}
	return &smbConn{nc: nc, ses: ses, sh: sh.WithContext(ctx), dir: s.cfg.Dir}, nil
}

func (c *smbConn) close() {
	c.sh.Umount()
	c.ses.Logoff()
	c.nc.Close()
}

// p is name relative to the directory, as the share sees it.
func (c *smbConn) p(name string) string {
	r := rel(name)
	if c.dir == "" {
		if r == "." {
			return ""
		}
		return r
	}
	if r == "." {
		return c.dir
	}
	return path.Join(c.dir, r)
}

// mkdir creates the directory of the destination when missing.
func (c *smbConn) mkdir() error {
	if c.dir == "" {
		return nil
	}
	if err := c.sh.MkdirAll(c.dir, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("smb mkdir %s: %w", c.dir, err)
	}
	return nil
}

func (s *SMB) Begin(ctx context.Context, name, tmp string) (Upload, error) {
	c, err := s.open(ctx)
	if err != nil {
		return nil, err
	}
	if err := c.mkdir(); err != nil {
		c.close()
		return nil, err
	}
	u := &smbUpload{c: c, place: s.Place(), name: rel(name), part: rel(tmp)}
	// read access too: SMB refuses to describe a file opened write only
	f, err := c.sh.OpenFile(c.p(u.part), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		c.close()
		return nil, fmt.Errorf("smb open %s: %w", u.part, err)
	}
	u.f = f
	st, err := f.Stat()
	if err != nil {
		u.close()
		return nil, fmt.Errorf("smb stat: %w", err)
	}
	// resume one block before the end: the last block may have holes
	if st.Size() > BlockSize {
		u.offset = st.Size() - BlockSize
	}
	if st.Size() != u.offset {
		if err := f.Truncate(u.offset); err != nil {
			u.close()
			return nil, fmt.Errorf("smb truncate: %w", err)
		}
	}
	return u, nil
}

func (s *SMB) Status(ctx context.Context) Status {
	c, err := s.open(ctx)
	if err != nil {
		return Status{Error: err.Error()}
	}
	defer c.close()
	if err := c.mkdir(); err != nil {
		return Status{Error: err.Error()}
	}
	st := Status{Online: true}
	fi, err := c.sh.Statfs(c.p("."))
	if err != nil {
		st.Error = "free space unknown: " + err.Error()
		return st
	}
	unit := int64(fi.BlockSize() * fi.FragmentSize())
	st.Free = int64(fi.AvailableBlockCount()) * unit
	st.Total = int64(fi.TotalBlockCount()) * unit
	return st
}

func (s *SMB) List(ctx context.Context, dir string) ([]Entry, error) {
	t, err := s.OpenTree(ctx)
	if err != nil {
		return nil, err
	}
	defer t.Close()
	return t.List(dir)
}

func (s *SMB) Remove(ctx context.Context, name string) error {
	t, err := s.OpenTree(ctx)
	if err != nil {
		return err
	}
	defer t.Close()
	return t.Remove(name)
}

func (s *SMB) Stat(ctx context.Context, name string) (Entry, error) {
	c, err := s.open(ctx)
	if err != nil {
		return Entry{}, err
	}
	defer c.close()
	fi, err := c.sh.Lstat(c.p(name))
	if err != nil {
		return Entry{}, err
	}
	return entry(fi), nil
}

func (s *SMB) OpenTree(ctx context.Context) (Tree, error) {
	c, err := s.open(ctx)
	if err != nil {
		return nil, err
	}
	if err := c.mkdir(); err != nil {
		c.close()
		return nil, err
	}
	return &smbTree{c}, nil
}

type smbTree struct{ c *smbConn }

func (t *smbTree) List(dir string) ([]Entry, error) {
	fis, err := t.c.sh.ReadDir(t.c.p(dir))
	if err != nil {
		return nil, err
	}
	out := make([]Entry, 0, len(fis))
	for _, fi := range fis {
		out = append(out, entry(fi))
	}
	return out, nil
}

func (t *smbTree) Remove(name string) error {
	if rel(name) == "." {
		return ErrRoot
	}
	p := t.c.p(name)
	if _, err := t.c.sh.Lstat(p); err != nil {
		return err
	}
	return t.c.sh.RemoveAll(p)
}

func (t *smbTree) Move(from, to string) error {
	if rel(from) == "." || rel(to) == "." {
		return ErrRoot
	}
	// an SMB rename never replaces: a name taken answers os.ErrExist
	return t.c.sh.Rename(t.c.p(from), t.c.p(to))
}

func (t *smbTree) MkdirAll(dir string) error {
	if err := t.c.sh.MkdirAll(t.c.p(dir), 0o755); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return nil
}

func (t *smbTree) Close() error { t.c.close(); return nil }

type smbUpload struct {
	c      *smbConn
	f      *smb2.File
	place  string
	name   string
	part   string
	offset int64
}

func (u *smbUpload) Offset() int64 { return u.offset }

func (u *smbUpload) WriteAt(p []byte, off int64) (int, error) { return u.f.WriteAt(p, off) }

func (u *smbUpload) Truncate(size int64) error { return u.f.Truncate(size) }

func (u *smbUpload) close() error {
	var err error
	if u.f != nil {
		err = u.f.Close()
		u.f = nil
	}
	if u.c != nil {
		u.c.close()
		u.c = nil
	}
	return err
}

func (u *smbUpload) Finish(ctx context.Context, overwrite bool) (string, error) {
	defer u.close()
	if err := u.f.Close(); err != nil {
		return "", fmt.Errorf("smb close: %w", err)
	}
	u.f = nil
	sh := u.c.sh.WithContext(ctx)
	part := u.c.p(u.part)
	if overwrite {
		final := u.c.p(u.name)
		fi, err := sh.Lstat(final)
		switch {
		case err == nil && fi.IsDir():
			return "", fmt.Errorf("smb: %s is a directory", u.name)
		case err == nil:
			if err := sh.Remove(final); err != nil {
				return "", fmt.Errorf("smb remove %s: %w", u.name, err)
			}
		case !errors.Is(err, fs.ErrNotExist):
			return "", fmt.Errorf("smb stat %s: %w", u.name, err)
		}
		if err := sh.Rename(part, final); err != nil {
			return "", fmt.Errorf("smb rename: %w", err)
		}
		return u.place + "/" + u.name, nil
	}
	for _, n := range candidates(u.name, 100) {
		// an SMB rename never replaces a file: a name taken meanwhile
		// answers os.ErrExist, the next one is tried
		err := sh.Rename(part, u.c.p(n))
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("smb rename: %w", err)
		}
		return u.place + "/" + n, nil
	}
	return "", fmt.Errorf("smb: no free name for %s", u.name)
}

func (u *smbUpload) Abort() error { return u.close() }

func (u *smbUpload) Remove() error {
	if u.f != nil {
		u.f.Close()
		u.f = nil
	}
	// the job may be canceled already: a context of its own
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	err := u.c.sh.WithContext(ctx).Remove(u.c.p(u.part))
	u.close()
	return err
}

// SMBCheck logs in with c and makes sure its directory takes files: it is
// created if missing, then a test file is written and removed.
func SMBCheck(ctx context.Context, c SMBConfig) error {
	s, err := newSMB(c)
	if err != nil {
		return err
	}
	conn, err := s.open(ctx)
	if err != nil {
		return err
	}
	defer conn.close()
	if err := conn.mkdir(); err != nil {
		return err
	}
	test := conn.p(".wdd-test-" + strconv.FormatInt(time.Now().UnixNano(), 36))
	f, err := conn.sh.OpenFile(test, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return fmt.Errorf("smb: cannot write in %s: %w", s.Place(), err)
	}
	_, werr := f.Write([]byte("wdd"))
	f.Close()
	conn.sh.Remove(test)
	if werr != nil {
		return fmt.Errorf("smb: cannot write in %s: %w", s.Place(), werr)
	}
	return nil
}
