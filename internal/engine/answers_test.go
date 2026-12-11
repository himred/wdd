package engine

import (
	"bytes"
	"log"
	"os"
	"strings"
	"testing"

	"github.com/himred/wdd/internal/plugin"
	"github.com/himred/wdd/internal/store"
)

func TestLogAnswers(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	log.SetFlags(0)
	defer func() { log.SetOutput(os.Stderr); log.SetFlags(log.LstdFlags) }()

	j := &store.Job{ID: 7}
	rd := &store.Account{Plugin: "realdebrid", Label: "RD 2"}
	of := &store.Account{Plugin: "onefichier"}
	perrs := []*plugin.Error{{Plugin: "alldebrid", Kind: plugin.ErrUnsupported, Msg: "link not supported"}}
	logAnswers(j, of, &plugin.Link{Name: "a.mkv", Size: 100}, perrs, []*store.Account{rd})
	want := "job 7: alldebrid refused: unsupported: link not supported\n" +
		"job 7: realdebrid (RD 2) busy, at its limit of downloads\n" +
		"job 7: onefichier accepted: a.mkv (100 bytes)\n"
	if buf.String() != want {
		t.Fatalf("got\n%s", buf.String())
	}

	// still waiting for a busy account: nothing again
	buf.Reset()
	j.ErrorKind = errBusy
	logAnswers(j, nil, nil, perrs, []*store.Account{rd})
	if buf.Len() != 0 {
		t.Fatalf("waiting job logged: %s", buf.String())
	}
	logAnswers(j, rd, &plugin.Link{Name: "a.mkv", Size: 100}, nil, nil)
	if !strings.Contains(buf.String(), "realdebrid (RD 2) accepted") {
		t.Fatalf("accepted not logged: %s", buf.String())
	}
}
