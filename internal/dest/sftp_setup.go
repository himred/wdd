package dest

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path"
	"strings"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// Setting up an SFTP destination: the server key is shown to the admin
// before any credential is sent, then wdd logs in and writes a test file.

// HostKeyError: the server presented a key that is not one of the accepted.
type HostKeyError struct {
	Fingerprint string
}

func (e *HostKeyError) Error() string { return "sftp: unknown host key " + e.Fingerprint }

// errProbe ends a handshake once the server key is known.
var errProbe = errors.New("probe")

// SFTPHostKey connects to the server of c and returns the fingerprint of its
// key, without logging in.
func SFTPHostKey(ctx context.Context, c SFTPConfig) (string, error) {
	if c.Host == "" {
		return "", errors.New("sftp: host missing")
	}
	sc, err := handshake(ctx, c.addr(), "probe", nil, nil)
	if sc != nil {
		sc.Close()
	}
	var he *HostKeyError
	if errors.As(err, &he) {
		return he.Fingerprint, nil
	}
	if err == nil {
		err = errProbe
	}
	return "", err
}

// SFTPCheck logs in with c and makes sure its directory takes files: it is
// created if missing, then a test file is written and removed.
func SFTPCheck(ctx context.Context, c SFTPConfig) error {
	if err := c.check(); err != nil {
		return err
	}
	s := &SFTP{cfg: c}
	sc, cl, err := s.dial(ctx)
	if err != nil {
		return err
	}
	defer sc.Close()
	defer cl.Close()
	return checkDir(cl, c.Dir)
}

func checkDir(cl *sftp.Client, dir string) error {
	if err := cl.MkdirAll(dir); err != nil {
		return fmt.Errorf("sftp mkdir %s: %w", dir, err)
	}
	fi, err := cl.Stat(dir)
	if err != nil {
		return fmt.Errorf("sftp stat %s: %w", dir, err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("sftp: %s is not a directory", dir)
	}
	b := make([]byte, 6)
	rand.Read(b)
	test := path.Join(dir, ".wdd-test-"+hex.EncodeToString(b))
	f, err := cl.OpenFile(test, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
	if err != nil {
		return fmt.Errorf("sftp: cannot write in %s: %w", dir, err)
	}
	_, werr := f.Write([]byte("wdd"))
	f.Close()
	cl.Remove(test)
	if werr != nil {
		return fmt.Errorf("sftp: cannot write in %s: %w", dir, werr)
	}
	return nil
}

// NewSSHKey makes an ed25519 key: the private key (PEM) and its line for
// authorized_keys.
func NewSSHKey(comment string) (private, public string, err error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", "", err
	}
	blk, err := ssh.MarshalPrivateKey(priv, comment)
	if err != nil {
		return "", "", err
	}
	sp, err := ssh.NewPublicKey(pub)
	if err != nil {
		return "", "", err
	}
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sp))) + " " + comment
	return string(pem.EncodeToMemory(blk)), line, nil
}

// Public is the config without its secrets, for the pages: the key made by
// wdd is given as its line for authorized_keys.
func (c SFTPConfig) Public() map[string]any {
	out := map[string]any{"host": c.Host, "user": c.User, "dir": c.Dir, "host_keys": c.HostKeys}
	if c.Port != 0 {
		out["port"] = c.Port
	}
	if c.Password != "" {
		out["auth"] = "password"
	} else {
		out["auth"] = "key"
	}
	if c.PrivateKey != "" {
		if signer, err := ssh.ParsePrivateKey([]byte(c.PrivateKey)); err == nil {
			out["public_key"] = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
		}
	}
	return out
}
