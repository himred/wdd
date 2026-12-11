package dest

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// KindSFTP is a server reached by SFTP.
const KindSFTP = "sftp"

// SFTPConfig is the JSON config of an SFTP destination.
type SFTPConfig struct {
	Host string `json:"host"`
	Port int    `json:"port,omitempty"` // default 22
	User string `json:"user"`
	Key  string `json:"key,omitempty"` // private key file
	Dir  string `json:"dir"`           // remote directory
	// PrivateKey is a key made by wdd (PEM), Password a password: secrets,
	// sealed in the database and never sent to the pages
	PrivateKey string `json:"private_key,omitempty"`
	Password   string `json:"password,omitempty"`
	// HostKeys are the accepted server key fingerprints ("SHA256:...", as
	// printed by ssh-keygen -l). The server key is always checked.
	HostKeys []string `json:"host_keys"`
}

func (c *SFTPConfig) check() error {
	switch {
	case c.Host == "":
		return errors.New("sftp: host missing")
	case c.User == "":
		return errors.New("sftp: user missing")
	case c.Key == "" && c.PrivateKey == "" && c.Password == "":
		return errors.New("sftp: key or password missing")
	case c.Dir == "":
		return errors.New("sftp: dir missing")
	case len(c.HostKeys) == 0:
		return errors.New("sftp: host_keys missing (fingerprints of the server keys)")
	}
	return nil
}

type SFTP struct {
	cfg SFTPConfig
}

// auth lists the ways to log in given by the config.
func (c *SFTPConfig) auth() ([]ssh.AuthMethod, error) {
	var out []ssh.AuthMethod
	keyPEM := []byte(c.PrivateKey)
	if c.PrivateKey == "" && c.Key != "" {
		b, err := os.ReadFile(c.Key)
		if err != nil {
			return nil, fmt.Errorf("sftp key: %w", err)
		}
		keyPEM = b
	}
	if len(keyPEM) > 0 {
		signer, err := ssh.ParsePrivateKey(keyPEM)
		if err != nil {
			return nil, fmt.Errorf("sftp key: %w", err)
		}
		out = append(out, ssh.PublicKeys(signer))
	}
	if c.Password != "" {
		pw := c.Password
		out = append(out, ssh.Password(pw),
			// servers that ask the password as a question
			ssh.KeyboardInteractive(func(_, _ string, qs []string, _ []bool) ([]string, error) {
				ans := make([]string, len(qs))
				for i := range ans {
					ans[i] = pw
				}
				return ans, nil
			}))
	}
	return out, nil
}

func (c *SFTPConfig) addr() string {
	port := c.Port
	if port == 0 {
		port = 22
	}
	return net.JoinHostPort(c.Host, strconv.Itoa(port))
}

// handshake opens the SSH connection; the server key must be one of
// HostKeys, checked before any credential is sent.
func handshake(ctx context.Context, addr, user string, hostKeys []string, auth []ssh.AuthMethod) (*ssh.Client, error) {
	conf := &ssh.ClientConfig{
		User: user,
		Auth: auth,
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			fp := ssh.FingerprintSHA256(key)
			for _, want := range hostKeys {
				if strings.TrimSpace(want) == fp {
					return nil
				}
			}
			return &HostKeyError{Fingerprint: fp}
		},
		Timeout: 20 * time.Second,
	}
	d := net.Dialer{Timeout: 20 * time.Second}
	nc, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("sftp connect: %w", err)
	}
	// the handshake has no context: bound it with a deadline
	nc.SetDeadline(time.Now().Add(30 * time.Second))
	cc, chans, reqs, err := ssh.NewClientConn(nc, addr, conf)
	if err != nil {
		nc.Close()
		var he *HostKeyError
		if errors.As(err, &he) {
			return nil, he
		}
		return nil, fmt.Errorf("sftp ssh: %w", err)
	}
	nc.SetDeadline(time.Time{})
	return ssh.NewClient(cc, chans, reqs), nil
}

func (s *SFTP) dial(ctx context.Context) (*ssh.Client, *sftp.Client, error) {
	auth, err := s.cfg.auth()
	if err != nil {
		return nil, nil, err
	}
	sc, err := handshake(ctx, s.cfg.addr(), s.cfg.User, s.cfg.HostKeys, auth)
	if err != nil {
		return nil, nil, err
	}
	cl, err := sftp.NewClient(sc,
		sftp.UseConcurrentWrites(true),
		sftp.MaxConcurrentRequestsPerFile(64))
	if err != nil {
		sc.Close()
		return nil, nil, fmt.Errorf("sftp: %w", err)
	}
	return sc, cl, nil
}

func (s *SFTP) Begin(ctx context.Context, name, tmp string) (Upload, error) {
	sc, cl, err := s.dial(ctx)
	if err != nil {
		return nil, err
	}
	return begin(sc, cl, s.cfg.Dir, name, tmp)
}

func (s *SFTP) Stat(ctx context.Context, name string) (Entry, error) {
	sc, cl, err := s.dial(ctx)
	if err != nil {
		return Entry{}, err
	}
	defer sc.Close()
	defer cl.Close()
	return stat(cl, s.cfg.Dir, name)
}

func (s *SFTP) Status(ctx context.Context) Status {
	sc, cl, err := s.dial(ctx)
	if err != nil {
		return Status{Error: err.Error()}
	}
	defer sc.Close()
	defer cl.Close()
	return status(cl, s.cfg.Dir)
}

func (s *SFTP) List(ctx context.Context, dir string) ([]Entry, error) {
	sc, cl, err := s.dial(ctx)
	if err != nil {
		return nil, err
	}
	defer sc.Close()
	defer cl.Close()
	return list(cl, s.cfg.Dir, dir)
}

// begin opens the temporary file tmp in dir. sc, when not nil, is closed
// with the upload.
func begin(sc *ssh.Client, cl *sftp.Client, dir, name, tmp string) (Upload, error) {
	u := &sftpUpload{ssh: sc, cl: cl, dir: dir, name: name}
	u.part = path.Join(dir, path.Clean("/"+tmp))
	f, err := cl.OpenFile(u.part, os.O_WRONLY|os.O_CREATE)
	if err != nil {
		u.close()
		return nil, fmt.Errorf("sftp open %s: %w", u.part, err)
	}
	u.f = f
	st, err := f.Stat()
	if err != nil {
		u.close()
		return nil, fmt.Errorf("sftp stat: %w", err)
	}
	// resume one block before the end: the last block may have holes
	if st.Size() > BlockSize {
		u.offset = st.Size() - BlockSize
	}
	if st.Size() != u.offset {
		if err := f.Truncate(u.offset); err != nil {
			u.close()
			return nil, fmt.Errorf("sftp truncate: %w", err)
		}
	}
	return u, nil
}

// status reads the free space of the file system holding dir.
func status(cl *sftp.Client, dir string) Status {
	st := Status{Online: true}
	v, err := cl.StatVFS(dir)
	if err != nil {
		st.Error = "free space unknown: " + err.Error()
		return st
	}
	st.Free = int64(v.Bavail * v.Frsize)
	st.Total = int64(v.Blocks * v.Frsize)
	return st
}

func (s *SFTP) Remove(ctx context.Context, name string) error {
	sc, cl, err := s.dial(ctx)
	if err != nil {
		return err
	}
	defer sc.Close()
	defer cl.Close()
	return remove(cl, s.cfg.Dir, name)
}

// stat describes name, relative to base (never above it).
func stat(cl *sftp.Client, base, name string) (Entry, error) {
	fi, err := cl.Lstat(path.Join(base, path.Clean("/"+name)))
	if err != nil {
		return Entry{}, err
	}
	return Entry{Name: fi.Name(), Size: fi.Size(), Dir: fi.IsDir(), Mtime: fi.ModTime().Unix()}, nil
}

// remove deletes name, relative to base (never above it, never base).
func remove(cl *sftp.Client, base, name string) error {
	rel := path.Clean("/" + name)
	if rel == "/" {
		return ErrRoot
	}
	p := path.Join(base, rel)
	fi, err := cl.Lstat(p)
	if err != nil {
		return err
	}
	if fi.IsDir() {
		return cl.RemoveAll(p)
	}
	return cl.Remove(p)
}

// list reads sub, a directory relative to base (never above it).
func list(cl *sftp.Client, base, sub string) ([]Entry, error) {
	p := path.Join(base, path.Clean("/"+sub))
	fis, err := cl.ReadDir(p)
	if err != nil {
		return nil, err
	}
	out := make([]Entry, 0, len(fis))
	for _, fi := range fis {
		out = append(out, Entry{Name: fi.Name(), Size: fi.Size(), Dir: fi.IsDir(), Mtime: fi.ModTime().Unix()})
	}
	return out, nil
}

type sftpUpload struct {
	ssh    *ssh.Client
	cl     *sftp.Client
	f      *sftp.File
	dir    string
	name   string
	part   string
	offset int64
}

func (u *sftpUpload) Offset() int64 { return u.offset }

func (u *sftpUpload) WriteAt(p []byte, off int64) (int, error) { return u.f.WriteAt(p, off) }

func (u *sftpUpload) Truncate(size int64) error { return u.f.Truncate(size) }

func (u *sftpUpload) close() error {
	var err error
	if u.f != nil {
		err = u.f.Close()
		u.f = nil
	}
	if u.cl != nil {
		u.cl.Close()
	}
	if u.ssh != nil {
		u.ssh.Close()
	}
	return err
}

func (u *sftpUpload) Finish(ctx context.Context, overwrite bool) (string, error) {
	defer u.close()
	if err := u.f.Close(); err != nil {
		return "", fmt.Errorf("sftp close: %w", err)
	}
	u.f = nil
	if overwrite {
		final := path.Join(u.dir, u.name)
		fi, err := u.cl.Lstat(final)
		switch {
		case err == nil && fi.IsDir():
			return "", fmt.Errorf("sftp: %s is a directory", final)
		case err == nil:
			// plain SFTP rename never replaces: remove first
			if err := u.cl.Remove(final); err != nil {
				return "", fmt.Errorf("sftp remove %s: %w", final, err)
			}
		case !errors.Is(err, os.ErrNotExist):
			return "", fmt.Errorf("sftp stat %s: %w", final, err)
		}
		if err := u.cl.Rename(u.part, final); err != nil {
			return "", fmt.Errorf("sftp rename: %w", err)
		}
		return final, nil
	}
	for _, n := range candidates(u.name, 100) {
		final := path.Join(u.dir, n)
		if _, err := u.cl.Lstat(final); err == nil {
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("sftp stat %s: %w", final, err)
		}
		// plain SFTP rename fails if the target exists: never overwrites
		if err := u.cl.Rename(u.part, final); err != nil {
			return "", fmt.Errorf("sftp rename: %w", err)
		}
		return final, nil
	}
	return "", fmt.Errorf("sftp: no free name for %s", u.name)
}

func (u *sftpUpload) Abort() error { return u.close() }

func (u *sftpUpload) Remove() error {
	cl, part := u.cl, u.part
	if u.f != nil {
		u.f.Close()
		u.f = nil
	}
	err := cl.Remove(part)
	u.close()
	return err
}
