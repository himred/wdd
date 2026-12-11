package main

import (
	"context"

	"github.com/himred/wdd/internal/plugin"
	"github.com/himred/wdd/internal/store"
)

// debrid gives the engine the debrid accounts (owned by the admin) and their
// plugins, for the torrents.
type debrid struct{ a *app }

func (d debrid) Accounts(ctx context.Context, userID int64) ([]*store.Account, error) {
	return d.a.db.UsableAccounts(ctx, userID)
}

func (d debrid) Account(ctx context.Context, id int64) (*store.Account, error) {
	return d.a.db.Account(ctx, d.a.admin.ID, id)
}

func (d debrid) Plugin(id string) *plugin.Plugin { return d.a.plugins.Get(id) }
