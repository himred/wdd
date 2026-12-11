package dest

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"time"

	"golang.org/x/crypto/ssh"
)

// ErrNoDiscard: the client cannot be tested without writing (an older
// version).
var ErrNoDiscard = errors.New("this client cannot be tested without writing")

// Discarder is a destination that can receive data without keeping it: a
// speed test of the link that spares the disks.
type Discarder interface {
	// Discard sends block again and again, for d and max bytes at most, and
	// returns how much the destination received.
	Discard(ctx context.Context, d time.Duration, max int64, block []byte) (int64, error)
}

// discardChannel is the channel the client reads and throws away.
const discardChannel = "discard@wdd"

func (a *Agent) Discard(ctx context.Context, d time.Duration, max int64, block []byte) (int64, error) {
	sc := a.hub.client(a.fp)
	if sc == nil {
		return 0, ErrOffline
	}
	ch, reqs, err := sc.OpenChannel(discardChannel, nil)
	var oe *ssh.OpenChannelError
	if errors.As(err, &oe) && oe.Reason == ssh.UnknownChannelType {
		return 0, ErrNoDiscard
	}
	if err != nil {
		return 0, err
	}
	go ssh.DiscardRequests(reqs)
	defer ch.Close()
	stop := context.AfterFunc(ctx, func() { ch.Close() })
	defer stop()

	var sent int64
	start := time.Now()
	for sent+int64(len(block)) <= max && time.Since(start) < d {
		n, err := ch.Write(block)
		sent += int64(n)
		if err != nil {
			return 0, err
		}
	}
	// the client answers once it has read everything
	if err := ch.CloseWrite(); err != nil {
		return 0, err
	}
	var b [8]byte
	if _, err := io.ReadFull(ch, b[:]); err != nil {
		return 0, errors.Join(errors.New("no answer of the client"), err)
	}
	return int64(binary.BigEndian.Uint64(b[:])), nil
}
