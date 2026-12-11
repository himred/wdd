package dest

import (
	"context"
	"errors"
	"os"
	"path"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// Tree is an open session on the files of a destination, for the work on
// many files (the cleanup rules): one connection for them all. Paths are
// relative to the destination directory, never above it.
type Tree interface {
	List(dir string) ([]Entry, error)
	Remove(name string) error
	// Move renames a file; it fails with os.ErrExist when to exists.
	Move(from, to string) error
	// MkdirAll creates a directory and its parents.
	MkdirAll(dir string) error
	Close() error
}

// TreeOpener is a destination whose files can be worked on.
type TreeOpener interface {
	OpenTree(ctx context.Context) (Tree, error)
}

type sftpTree struct {
	ssh  *ssh.Client // nil when the connection is shared (agent)
	cl   *sftp.Client
	base string
}

func (t *sftpTree) abs(name string) string { return path.Join(t.base, path.Clean("/"+name)) }

func (t *sftpTree) List(dir string) ([]Entry, error) { return list(t.cl, t.base, dir) }

func (t *sftpTree) Remove(name string) error { return remove(t.cl, t.base, name) }

func (t *sftpTree) Move(from, to string) error {
	src, dst := t.abs(from), t.abs(to)
	if src == t.base || dst == t.base {
		return ErrRoot
	}
	// plain SFTP rename never replaces; some servers do: look first
	if _, err := t.cl.Lstat(dst); err == nil {
		return os.ErrExist
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return t.cl.Rename(src, dst)
}

func (t *sftpTree) MkdirAll(dir string) error { return t.cl.MkdirAll(t.abs(dir)) }

func (t *sftpTree) Close() error {
	err := t.cl.Close()
	if t.ssh != nil {
		t.ssh.Close()
	}
	return err
}

func (s *SFTP) OpenTree(ctx context.Context) (Tree, error) {
	sc, cl, err := s.dial(ctx)
	if err != nil {
		return nil, err
	}
	return &sftpTree{ssh: sc, cl: cl, base: s.cfg.Dir}, nil
}

func (a *Agent) OpenTree(ctx context.Context) (Tree, error) {
	cl, err := a.open()
	if err != nil {
		return nil, err
	}
	return &sftpTree{cl: cl, base: "/"}, nil
}
