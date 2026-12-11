// Package dest writes downloaded files to their destination.
package dest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"

	"golang.org/x/crypto/ssh"
)

// BlockSize is the unit of writing. Blocks are written one after the other
// and each write completes before the next one starts, so after a crash only
// the last block can be incomplete: a resume restarts one block before the
// end of the partial file.
const BlockSize = 4 << 20

// Upload is a file being written. The data goes to a temporary file, renamed
// when the transfer is complete.
type Upload interface {
	// Offset is where writing resumes (0 for a new file).
	Offset() int64
	WriteAt(p []byte, off int64) (int, error)
	Truncate(size int64) error
	// Finish closes the file and gives it its final name. An existing file
	// of that name is replaced when overwrite is set, otherwise kept: the
	// new file takes a free name ("name_1.ext"...). It returns the final
	// path.
	Finish(ctx context.Context, overwrite bool) (string, error)
	// Abort closes the file and keeps the temporary file for a later resume.
	Abort() error
	// Remove closes the file and deletes the temporary file.
	Remove() error
}

// Destination opens uploads.
type Destination interface {
	// Begin opens the upload of file name through the temporary file tmp,
	// both in the destination directory. An existing tmp is resumed: tmp
	// must belong to this upload only.
	Begin(ctx context.Context, name, tmp string) (Upload, error)
}

// Status is the state of a destination: reachable, and its free space.
type Status struct {
	Online bool   `json:"online"`
	Free   int64  `json:"free,omitempty"`
	Total  int64  `json:"total,omitempty"`
	Error  string `json:"error,omitempty"`
}

// Entry is a file or directory at a destination.
type Entry struct {
	Name  string `json:"name"`
	Size  int64  `json:"size"`
	Dir   bool   `json:"dir,omitempty"`
	Mtime int64  `json:"mtime"`
}

// Browser is a destination that can report its state, list its files and
// delete them.
type Browser interface {
	Status(ctx context.Context) Status
	// List reads a directory, relative to the destination directory.
	List(ctx context.Context, dir string) ([]Entry, error)
	// Remove deletes a file, or a directory with its content, relative to
	// the destination directory (never the directory itself).
	Remove(ctx context.Context, name string) error
}

// Stater is a destination that can tell whether a file is already there.
type Stater interface {
	// Stat describes name, relative to the destination directory; the
	// error wraps os.ErrNotExist when there is no such file.
	Stat(ctx context.Context, name string) (Entry, error)
}

// Sizer is an upload told the size of the file before its data.
type Sizer interface {
	SetSize(n int64)
}

// ErrRoot refuses an operation on the destination directory itself.
var ErrRoot = errors.New("the destination directory itself cannot be removed")

// Checker is a destination that knows at once whether it can be written
// (a client connected or not).
type Checker interface {
	Ready() error
}

// New builds a destination from its kind and JSON config.
func New(kind string, config json.RawMessage) (Destination, error) {
	switch kind {
	case KindSFTP:
		var c SFTPConfig
		if err := json.Unmarshal(config, &c); err != nil {
			return nil, fmt.Errorf("sftp config: %w", err)
		}
		if err := c.check(); err != nil {
			return nil, err
		}
		return &SFTP{cfg: c}, nil
	case KindFTP:
		var c FTPConfig
		if err := json.Unmarshal(config, &c); err != nil {
			return nil, fmt.Errorf("ftp config: %w", err)
		}
		return newFTP(c)
	case KindWebDAV:
		var c WebDAVConfig
		if err := json.Unmarshal(config, &c); err != nil {
			return nil, fmt.Errorf("webdav config: %w", err)
		}
		return newWebDAV(c)
	case KindSMB:
		var c SMBConfig
		if err := json.Unmarshal(config, &c); err != nil {
			return nil, fmt.Errorf("smb config: %w", err)
		}
		return newSMB(c)
	case KindDirect:
		return &Direct{hub: Directs}, nil
	case KindLocal:
		var c LocalConfig
		if len(config) > 0 && string(config) != "null" {
			if err := json.Unmarshal(config, &c); err != nil {
				return nil, fmt.Errorf("local config: %w", err)
			}
		}
		return newLocal(c)
	case "agent":
		var c AgentConfig
		if err := json.Unmarshal(config, &c); err != nil {
			return nil, fmt.Errorf("agent config: %w", err)
		}
		key, err := c.PublicKey()
		if err != nil {
			return nil, err
		}
		return &Agent{fp: ssh.FingerprintSHA256(key), hub: Agents}, nil
	}
	return nil, fmt.Errorf("unknown destination kind %q", kind)
}

// candidates returns the names to try for the final file: name, then
// "base_1.ext" up to n.
func candidates(name string, n int) []string {
	ext := path.Ext(name)
	base := strings.TrimSuffix(name, ext)
	if base == "" {
		base, ext = name, ""
	}
	out := []string{name}
	for i := 1; i <= n; i++ {
		out = append(out, fmt.Sprintf("%s_%d%s", base, i, ext))
	}
	return out
}
