package dest

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// Archiving: a wdd-client sees as archives the folders at the top of its
// directory mounted from another disk. A move there is a copy, long for a
// big file: the client does it in the background; wdd asks and follows.

// ErrNoArchive: the client cannot archive (an older version).
var ErrNoArchive = errors.New("this client cannot archive")

// ArchiveItem is a file to archive: From under the directory of the client,
// To an archive.
type ArchiveItem struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// ArchiveStatus is the archiving work of a client.
type ArchiveStatus struct {
	Archives []string      `json:"archives"`
	Current  *ArchiveNow   `json:"current,omitempty"`
	Pending  []ArchiveItem `json:"pending"`
	Waiting  int           `json:"waiting"`
	Done     int           `json:"done"`
	Failed   []ArchiveFail `json:"failed"`
	// Unpack: the extraction of the archives received, absent from an
	// older client
	Unpack *UnpackStatus `json:"unpack,omitempty"`
}

// UnpackStatus is the extraction of the archives a client receives.
type UnpackStatus struct {
	Enabled bool         `json:"enabled"`
	Current *UnpackNow   `json:"current,omitempty"`
	Waiting int          `json:"waiting"`
	Done    int          `json:"done"`
	Failed  []UnpackFail `json:"failed"`
}

// UnpackNow is the archive being extracted: Size its files unpacked, Done
// what is written.
type UnpackNow struct {
	File string `json:"file"`
	Size int64  `json:"size"`
	Done int64  `json:"done"`
}

// UnpackFail is an archive that could not be extracted.
type UnpackFail struct {
	File  string    `json:"file"`
	Error string    `json:"error"`
	At    time.Time `json:"at"`
}

// ArchiveNow is the file being copied.
type ArchiveNow struct {
	ArchiveItem
	Size   int64 `json:"size"`
	Copied int64 `json:"copied"`
}

// ArchiveFail is a file that could not be archived.
type ArchiveFail struct {
	ArchiveItem
	Error string    `json:"error"`
	At    time.Time `json:"at"`
}

// Archiver is a destination whose client archives files.
type Archiver interface {
	ArchiveStatus(ctx context.Context) (*ArchiveStatus, error)
	// Archive queues files (paths under the destination) for an archive;
	// it answers how many were queued and what was refused.
	Archive(ctx context.Context, files []string, to string) (int, []string, error)
}

// requestTimeout bounds a request to a client.
const requestTimeout = 20 * time.Second

// request sends a global request to the client and decodes its answer.
func (a *Agent) request(ctx context.Context, kind string, in, out any) error {
	sc := a.hub.client(a.fp)
	if sc == nil {
		return ErrOffline
	}
	var payload []byte
	if in != nil {
		var err error
		if payload, err = json.Marshal(in); err != nil {
			return err
		}
	}
	type answer struct {
		ok    bool
		reply []byte
		err   error
	}
	res := make(chan answer, 1)
	go func() {
		ok, reply, err := sc.SendRequest(kind, true, payload)
		res <- answer{ok, reply, err}
	}()
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	select {
	case r := <-res:
		if r.err != nil {
			return r.err
		}
		if !r.ok {
			return ErrNoArchive
		}
		return json.Unmarshal(r.reply, out)
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

func (a *Agent) ArchiveStatus(ctx context.Context) (*ArchiveStatus, error) {
	var st ArchiveStatus
	if err := a.request(ctx, "archive-status@wdd", nil, &st); err != nil {
		return nil, err
	}
	if st.Archives == nil {
		st.Archives = []string{}
	}
	if st.Pending == nil {
		st.Pending = []ArchiveItem{}
	}
	if st.Failed == nil {
		st.Failed = []ArchiveFail{}
	}
	if st.Unpack != nil && st.Unpack.Failed == nil {
		st.Unpack.Failed = []UnpackFail{}
	}
	return &st, nil
}

// SetUnpack tells the client whether to extract the archives it receives;
// ErrNoArchive from a client too old for it.
func (a *Agent) SetUnpack(ctx context.Context, on bool) error {
	var out UnpackStatus
	return a.request(ctx, "unpack@wdd", map[string]bool{"enabled": on}, &out)
}

func (a *Agent) Archive(ctx context.Context, files []string, to string) (int, []string, error) {
	var out struct {
		Queued  int      `json:"queued"`
		Refused []string `json:"refused"`
	}
	in := map[string]any{"files": files, "to": to}
	if err := a.request(ctx, "archive@wdd", in, &out); err != nil {
		return 0, nil, err
	}
	if out.Refused == nil {
		out.Refused = []string{}
	}
	return out.Queued, out.Refused, nil
}
