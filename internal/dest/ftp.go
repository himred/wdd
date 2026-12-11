package dest

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/textproto"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jlaffaye/ftp"
)

// KindFTP is an FTP server, in FTPS (TLS) by default: a box, an old NAS, a
// seedbox. The upload resumes (REST + STOR); FTP gives no free space.
const KindFTP = "ftp"

// FTPConfig is the JSON config of an FTP destination.
type FTPConfig struct {
	Host string `json:"host"`
	Port int    `json:"port,omitempty"` // default 21, 990 in implicit TLS
	// TLS: "explicit" (AUTH TLS, the default), "implicit" (FTPS on 990) or
	// "none" (plain FTP: the password goes in clear)
	TLS  string `json:"tls,omitempty"`
	User string `json:"user"`
	// Password is a secret: sealed in the database, never sent to the pages
	Password string `json:"password,omitempty"`
	// Dir is the directory, relative to the login directory or absolute
	Dir string `json:"dir,omitempty"`
	// TLSFingerprint pins a certificate the system does not trust
	TLSFingerprint string `json:"tls_fingerprint,omitempty"`
}

// Clean gives the config as stored.
func (c FTPConfig) Clean() FTPConfig {
	c.Host = strings.TrimSpace(c.Host)
	switch c.TLS {
	case "implicit", "none":
	default:
		c.TLS = "explicit"
	}
	abs := strings.HasPrefix(strings.TrimSpace(c.Dir), "/")
	if r := rel(c.Dir); r != "." {
		c.Dir = r
		if abs {
			c.Dir = "/" + r
		}
	} else if abs {
		c.Dir = "/"
	} else {
		c.Dir = ""
	}
	if c.User == "" {
		c.User = "anonymous"
	}
	c.TLSFingerprint = strings.ToLower(strings.ReplaceAll(strings.TrimSpace(c.TLSFingerprint), ":", ""))
	return c
}

func (c *FTPConfig) check() error {
	if c.Host == "" {
		return errors.New("ftp: host missing")
	}
	return nil
}

func (c *FTPConfig) addr() string {
	port := c.Port
	if port == 0 {
		port = 21
		if c.TLS == "implicit" {
			port = 990
		}
	}
	return net.JoinHostPort(c.Host, strconv.Itoa(port))
}

// Public is the config without its password, for the pages.
func (c FTPConfig) Public() FTPConfig {
	c.Password = ""
	return c
}

// FTP writes in a directory of an FTP server.
type FTP struct{ cfg FTPConfig }

func newFTP(c FTPConfig) (*FTP, error) {
	c = c.Clean()
	if err := c.check(); err != nil {
		return nil, err
	}
	return &FTP{cfg: c}, nil
}

// Place is where the files go.
func (f *FTP) Place() string {
	scheme := "ftps"
	if f.cfg.TLS == "none" {
		scheme = "ftp"
	}
	d := f.cfg.Dir
	if d != "" && !strings.HasPrefix(d, "/") {
		d = "/~/" + d
	}
	return scheme + "://" + f.cfg.addr() + strings.TrimSuffix(d, "/")
}

// at is the path of name on the server.
func (f *FTP) at(name string) string {
	r := rel(name)
	switch {
	case f.cfg.Dir == "" && r == ".":
		return "."
	case f.cfg.Dir == "":
		return r
	case r == ".":
		return f.cfg.Dir
	}
	return path.Join(f.cfg.Dir, r)
}

func (f *FTP) tlsConfig() *tls.Config {
	tc := &tls.Config{
		ServerName: f.cfg.Host,
		// servers that want the data connections to resume the TLS session
		// of the control one (vsftpd require_ssl_reuse)
		ClientSessionCache: tls.NewLRUClientSessionCache(8),
		MinVersion:         tls.VersionTLS12,
		// TLS 1.3 breaks the uploads past 1 MiB on vsftpd ("426 Failure
		// reading network stream"); every FTPS server has TLS 1.2
		MaxVersion: tls.VersionTLS12,
	}
	if pin := f.cfg.TLSFingerprint; pin != "" {
		tc.InsecureSkipVerify = true
		tc.VerifyPeerCertificate = func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) > 0 && certFingerprint(raw[0]) == pin {
				return nil
			}
			fp := ""
			if len(raw) > 0 {
				fp = certFingerprint(raw[0])
			}
			return &CertError{Fingerprint: fp}
		}
	}
	return tc
}

// ftpConns keeps the sockets of a session, control and data, to close
// them all at once: the library gives no way to stop a transfer stuck on
// a dead network.
type ftpConns struct {
	mu     sync.Mutex
	conns  []net.Conn
	closed bool
}

func (k *ftpConns) add(c net.Conn) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.closed {
		c.Close()
		return net.ErrClosed
	}
	k.conns = append(k.conns, c)
	return nil
}

func (k *ftpConns) closeAll() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.closed = true
	for _, c := range k.conns {
		c.Close()
	}
	k.conns = nil
}

// open connects and logs in. kill closes every socket of the session, which
// stops a transfer in progress; it is called when ctx ends. done quits.
func (f *FTP) open(ctx context.Context) (c *ftp.ServerConn, done, kill func(), err error) {
	k := &ftpConns{}
	tc := f.tlsConfig()
	first := true
	dial := func(network, addr string) (net.Conn, error) {
		raw, err := (&net.Dialer{Timeout: 20 * time.Second, KeepAlive: 30 * time.Second}).DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		if err := k.add(raw); err != nil {
			return nil, err
		}
		control := first
		first = false
		switch {
		case f.cfg.TLS == "none", control && f.cfg.TLS == "explicit":
			// plain, or upgraded by AUTH TLS
			return raw, nil
		case control:
			tl := tls.Client(raw, tc)
			hctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			if err := tl.HandshakeContext(hctx); err != nil {
				raw.Close()
				return nil, err
			}
			return tl, nil
		}
		// data: the handshake comes with the first read or write, as the
		// library does (some servers hang otherwise)
		return tls.Client(raw, tc), nil
	}
	opts := []ftp.DialOption{ftp.DialWithDialFunc(dial)}
	switch f.cfg.TLS {
	case "explicit":
		opts = append(opts, ftp.DialWithExplicitTLS(tc))
	case "implicit":
		opts = append(opts, ftp.DialWithTLS(tc))
	}
	stop := context.AfterFunc(ctx, k.closeAll)
	fail := func(what string, err error) (*ftp.ServerConn, func(), func(), error) {
		stop()
		k.closeAll()
		if ce := certErr(err); ce != nil {
			return nil, nil, nil, ce
		}
		return nil, nil, nil, fmt.Errorf("ftp %s: %w", what, err)
	}
	c, err = ftp.Dial(f.cfg.addr(), opts...)
	if err != nil {
		return fail("connect", err)
	}
	if err := c.Login(f.cfg.User, f.cfg.Password); err != nil {
		return fail("login", err)
	}
	kill = func() { stop(); k.closeAll() }
	done = func() {
		stop()
		c.Quit()
		k.closeAll()
	}
	return c, done, kill, nil
}

// certErr gives a certificate the system refuses as a CertError, nil for
// another error.
func certErr(err error) *CertError {
	var ce *CertError
	if errors.As(err, &ce) {
		return ce
	}
	var cv *tls.CertificateVerificationError
	if errors.As(err, &cv) && len(cv.UnverifiedCertificates) > 0 {
		return &CertError{Fingerprint: certFingerprint(cv.UnverifiedCertificates[0].Raw), Err: err}
	}
	return nil
}

// ftpErr gives the answers of the server meaning "no such file" as
// fs.ErrNotExist.
func ftpErr(err error) error {
	var te *textproto.Error
	if errors.As(err, &te) && te.Code == ftp.StatusFileUnavailable {
		return fmt.Errorf("%w: %v", fs.ErrNotExist, err)
	}
	return err
}

// mkdirAll creates dir and its parents.
func mkdirAllFTP(c *ftp.ServerConn, dir string) error {
	if dir == "" || dir == "." || dir == "/" {
		return nil
	}
	cur := ""
	if strings.HasPrefix(dir, "/") {
		cur = "/"
	}
	for _, seg := range strings.Split(strings.Trim(dir, "/"), "/") {
		cur = path.Join(cur, seg)
		if err := c.MakeDir(cur); err != nil {
			// already there?
			if _, lerr := c.List(cur); lerr != nil {
				return fmt.Errorf("ftp mkdir %s: %w", cur, err)
			}
		}
	}
	return nil
}

// statFTP describes p by listing its directory: MLST is not everywhere.
func statFTP(c *ftp.ServerConn, p string) (Entry, error) {
	dir, base := path.Split(p)
	if dir == "" {
		dir = "."
	}
	ents, err := c.List(dir)
	if err != nil {
		return Entry{}, ftpErr(err)
	}
	for _, e := range ents {
		if e.Name == base {
			return ftpEntry(e), nil
		}
	}
	return Entry{}, fs.ErrNotExist
}

func ftpEntry(e *ftp.Entry) Entry {
	return Entry{Name: e.Name, Size: int64(e.Size), Dir: e.Type == ftp.EntryTypeFolder, Mtime: e.Time.Unix()}
}

func (f *FTP) Status(ctx context.Context) Status {
	c, done, _, err := f.open(ctx)
	if err != nil {
		return Status{Error: err.Error()}
	}
	defer done()
	if err := mkdirAllFTP(c, f.cfg.Dir); err != nil {
		return Status{Error: err.Error()}
	}
	// FTP gives no free space
	return Status{Online: true}
}

func (f *FTP) Stat(ctx context.Context, name string) (Entry, error) {
	c, done, _, err := f.open(ctx)
	if err != nil {
		return Entry{}, err
	}
	defer done()
	return statFTP(c, f.at(name))
}

func (f *FTP) List(ctx context.Context, dir string) ([]Entry, error) {
	t, err := f.OpenTree(ctx)
	if err != nil {
		return nil, err
	}
	defer t.Close()
	return t.List(dir)
}

func (f *FTP) Remove(ctx context.Context, name string) error {
	t, err := f.OpenTree(ctx)
	if err != nil {
		return err
	}
	defer t.Close()
	return t.Remove(name)
}

func (f *FTP) OpenTree(ctx context.Context) (Tree, error) {
	c, done, _, err := f.open(ctx)
	if err != nil {
		return nil, err
	}
	if err := mkdirAllFTP(c, f.cfg.Dir); err != nil {
		done()
		return nil, err
	}
	return &ftpTree{f: f, c: c, done: done}, nil
}

type ftpTree struct {
	f    *FTP
	c    *ftp.ServerConn
	done func()
}

func (t *ftpTree) List(dir string) ([]Entry, error) {
	ents, err := t.c.List(t.f.at(dir))
	if err != nil {
		return nil, ftpErr(err)
	}
	out := make([]Entry, 0, len(ents))
	for _, e := range ents {
		if e.Name == "." || e.Name == ".." || e.Type == ftp.EntryTypeLink {
			continue
		}
		out = append(out, ftpEntry(e))
	}
	return out, nil
}

func (t *ftpTree) Remove(name string) error {
	if rel(name) == "." {
		return ErrRoot
	}
	p := t.f.at(name)
	e, err := statFTP(t.c, p)
	if err != nil {
		return err
	}
	if e.Dir {
		return ftpErr(t.c.RemoveDirRecur(p))
	}
	return ftpErr(t.c.Delete(p))
}

func (t *ftpTree) Move(from, to string) error {
	if rel(from) == "." || rel(to) == "." {
		return ErrRoot
	}
	// a rename may replace: look first
	if _, err := statFTP(t.c, t.f.at(to)); err == nil {
		return fs.ErrExist
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return ftpErr(t.c.Rename(t.f.at(from), t.f.at(to)))
}

func (t *ftpTree) MkdirAll(dir string) error { return mkdirAllFTP(t.c, t.f.at(dir)) }

func (t *ftpTree) Close() error { t.done(); return nil }

/* -- Uploads ------------------------------------------------------------------- */

func (f *FTP) Begin(ctx context.Context, name, tmp string) (Upload, error) {
	c, done, kill, err := f.open(ctx)
	if err != nil {
		return nil, err
	}
	if err := mkdirAllFTP(c, f.cfg.Dir); err != nil {
		done()
		return nil, err
	}
	u := &ftpUpload{f: f, c: c, done: done, kill: kill, name: rel(name), part: f.at(tmp)}
	// resume one block before the end: the last block may have holes
	if n, err := c.FileSize(u.part); err == nil && n > BlockSize {
		u.offset = n - BlockSize
	}
	u.written = u.offset
	return u, nil
}

type ftpUpload struct {
	f       *FTP
	c       *ftp.ServerConn
	done    func()
	kill    func()
	name    string
	part    string
	offset  int64
	written int64
	pw      *io.PipeWriter
	res     chan error
}

func (u *ftpUpload) Offset() int64 { return u.offset }

// WriteAt takes the data in order: the data connection streams.
func (u *ftpUpload) WriteAt(p []byte, off int64) (int, error) {
	if off != u.written {
		return 0, fmt.Errorf("ftp: write at %d, expected %d", off, u.written)
	}
	if u.pw == nil {
		pr, pw := io.Pipe()
		u.pw, u.res = pw, make(chan error, 1)
		from := u.written
		go func() {
			// REST from the offset, or a plain STOR that empties the file
			err := u.c.StorFrom(u.part, pr, uint64(from))
			pr.CloseWithError(errOr(err, io.ErrClosedPipe))
			u.res <- err
		}()
	}
	n, err := u.pw.Write(p)
	u.written += int64(n)
	if err != nil {
		u.stop()
		// a server that refuses the resume: the next attempt starts again
		if u.offset > 0 && u.written == u.offset+int64(n) {
			u.c.Delete(u.part)
		}
		return n, fmt.Errorf("ftp stor: %w", err)
	}
	return n, nil
}

func errOr(err, def error) error {
	if err != nil {
		return err
	}
	return def
}

// stop ends the transfer in progress.
func (u *ftpUpload) stop() {
	if u.pw == nil {
		return
	}
	u.pw.CloseWithError(errors.New("upload stopped"))
	<-u.res
	u.pw = nil
}

// end closes the data and waits for the answer of the server.
func (u *ftpUpload) end() error {
	if u.pw == nil {
		return nil
	}
	u.pw.Close()
	err := <-u.res
	u.pw = nil
	return err
}

func (u *ftpUpload) Truncate(size int64) error {
	if size != 0 {
		return errors.New("ftp: cannot truncate")
	}
	u.stop()
	u.offset, u.written = 0, 0
	return nil
}

func (u *ftpUpload) Finish(ctx context.Context, overwrite bool) (string, error) {
	defer u.done()
	if u.written == 0 && u.pw == nil {
		// an empty file
		if err := u.c.Stor(u.part, strings.NewReader("")); err != nil {
			return "", fmt.Errorf("ftp stor: %w", err)
		}
	}
	if err := u.end(); err != nil {
		return "", fmt.Errorf("ftp stor: %w", err)
	}
	f := u.f
	if overwrite {
		final := f.at(u.name)
		e, err := statFTP(u.c, final)
		switch {
		case err == nil && e.Dir:
			return "", fmt.Errorf("ftp: %s is a directory", u.name)
		case err == nil:
			// some servers do not rename onto a file
			if err := u.c.Delete(final); err != nil {
				return "", fmt.Errorf("ftp delete %s: %w", u.name, err)
			}
		case !errors.Is(err, fs.ErrNotExist):
			return "", err
		}
		if err := u.c.Rename(u.part, final); err != nil {
			return "", fmt.Errorf("ftp rename: %w", err)
		}
		return f.Place() + "/" + u.name, nil
	}
	for _, n := range candidates(u.name, 100) {
		_, err := statFTP(u.c, f.at(n))
		if err == nil {
			continue
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		if err := u.c.Rename(u.part, f.at(n)); err != nil {
			return "", fmt.Errorf("ftp rename: %w", err)
		}
		return f.Place() + "/" + n, nil
	}
	return "", fmt.Errorf("ftp: no free name for %s", u.name)
}

// Abort drops the session: closing its sockets ends a transfer at once,
// even on a dead network.
func (u *ftpUpload) Abort() error {
	if u.pw != nil {
		u.pw.CloseWithError(errors.New("upload stopped"))
	}
	u.kill()
	if u.pw != nil {
		<-u.res
		u.pw = nil
	}
	return nil
}

func (u *ftpUpload) Remove() error {
	u.Abort()
	// the job may be canceled already: a connection of its own
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	c, done, _, err := u.f.open(ctx)
	if err != nil {
		return err
	}
	defer done()
	return ftpErr(c.Delete(u.part))
}

// FTPCheck logs in with c and makes sure its directory takes files: it is
// created if missing, then a test file is written and removed. A
// certificate the system does not trust answers a CertError.
func FTPCheck(ctx context.Context, c FTPConfig) error {
	f, err := newFTP(c)
	if err != nil {
		return err
	}
	conn, done, _, err := f.open(ctx)
	if err != nil {
		return err
	}
	defer done()
	if err := mkdirAllFTP(conn, f.cfg.Dir); err != nil {
		return err
	}
	test := f.at(".wdd-test-" + strconv.FormatInt(time.Now().UnixNano(), 36))
	if err := conn.Stor(test, strings.NewReader("wdd")); err != nil {
		if ce := certErr(err); ce != nil {
			return ce
		}
		return fmt.Errorf("ftp: cannot write in %s: %w", f.Place(), err)
	}
	if err := conn.Delete(test); err != nil {
		return fmt.Errorf("ftp: cannot delete in %s: %w", f.Place(), err)
	}
	return nil
}
