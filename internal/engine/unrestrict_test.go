package engine

import (
	"testing"

	"github.com/himred/wdd/internal/plugin"
)

func TestUnrestrictError(t *testing.T) {
	pe := func(k plugin.Kind) *plugin.Error { return &plugin.Error{Plugin: "p", Kind: k, Msg: "m"} }
	for _, c := range []struct {
		errs  []*plugin.Error
		kind  string
		retry bool
	}{
		// nobody takes it, one host down: final
		{[]*plugin.Error{pe(plugin.ErrUnsupported), pe(plugin.ErrHostDown), pe(plugin.ErrUnsupported)}, "unsupported", false},
		{[]*plugin.Error{pe(plugin.ErrUnsupported), pe(plugin.ErrNotFound), pe(plugin.ErrQuota)}, "not_found", false},
		{[]*plugin.Error{pe(plugin.ErrUnsupported), pe(plugin.ErrQuota)}, "quota", false},
		{[]*plugin.Error{pe(plugin.ErrQuota), pe(plugin.ErrTemporary)}, "quota", false},
		{[]*plugin.Error{pe(plugin.ErrTemporary)}, "temporary", true},
		{[]*plugin.Error{pe(plugin.ErrUnsupported), pe(plugin.ErrAuth)}, "unsupported", false},
		{[]*plugin.Error{pe(plugin.ErrAuth)}, "auth", false},
	} {
		je := unrestrictError(c.errs)
		if je.kind != c.kind || je.retry != c.retry {
			t.Errorf("%v: got %s retry %v, want %s retry %v", c.errs, je.kind, je.retry, c.kind, c.retry)
		}
	}
}
