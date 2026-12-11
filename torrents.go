package main

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"strings"

	"github.com/himred/wdd/internal/engine"
	"github.com/himred/wdd/internal/torrent"
)

// The torrents settings of the admin: on or off, the extensions of the files
// to download, and whether a torrent is removed from the debrid service once
// its files are downloaded. Setting "torrents" (JSON).

const torrentsSetting = "torrents"

type torrentsConfig struct {
	Enabled    bool     `json:"enabled"`
	Extensions []string `json:"extensions"`
	DeleteDone bool     `json:"delete_done"`
}

// torrentsConfig reads the setting; never set, the defaults (on).
func (a *app) torrentsConfig(ctx context.Context) (torrentsConfig, error) {
	d := engine.DefaultTorrentSettings()
	c := torrentsConfig{Enabled: d.Enabled, Extensions: d.Extensions, DeleteDone: d.DeleteDone}
	v, err := a.db.Setting(ctx, torrentsSetting)
	if err != nil || v == "" {
		return c, err
	}
	err = json.Unmarshal([]byte(v), &c)
	return c, err
}

// torrentSettings is the engine's view of the setting.
func (a *app) torrentSettings(ctx context.Context) engine.TorrentSettings {
	c, err := a.torrentsConfig(ctx)
	if err != nil {
		log.Printf("torrents: %v", err)
	}
	return engine.TorrentSettings{Enabled: c.Enabled, Extensions: c.Extensions, DeleteDone: c.DeleteDone}
}

// torrentsEnabled tells whether new torrents are accepted.
func (a *app) torrentsEnabled(ctx context.Context) bool {
	c, err := a.torrentsConfig(ctx)
	return err == nil && c.Enabled
}

type torrentsView struct {
	torrentsConfig
	DefaultExtensions []string `json:"default_extensions"`
}

func (a *app) handleTorrents(w http.ResponseWriter, r *http.Request) {
	c, err := a.torrentsConfig(r.Context())
	if err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, torrentsView{c, torrent.DefaultExtensions})
}

// handleUpdateTorrents saves {"enabled", "extensions" (text: separated by
// spaces or commas, with or without dots), "delete_done"}.
func (a *app) handleUpdateTorrents(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Enabled    bool   `json:"enabled"`
		Extensions string `json:"extensions"`
		DeleteDone bool   `json:"delete_done"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{`body must be {"enabled", "extensions", "delete_done"}`})
		return
	}
	exts, bad := torrent.Extensions(in.Extensions)
	switch {
	case bad != "":
		writeJSON(w, http.StatusBadRequest, apiError{"invalid extension: " + bad})
		return
	case len(exts) == 0:
		writeJSON(w, http.StatusBadRequest, apiError{"at least one extension"})
		return
	case len(exts) > torrent.MaxExtensions:
		writeJSON(w, http.StatusBadRequest, apiError{"too many extensions"})
		return
	}
	c := torrentsConfig{Enabled: in.Enabled, Extensions: exts, DeleteDone: in.DeleteDone}
	b, _ := json.Marshal(c)
	if err := a.db.SetSetting(r.Context(), torrentsSetting, string(b)); err != nil {
		serverError(w, err)
		return
	}
	log.Printf("torrents: settings saved (enabled %v, %s, delete when done %v)",
		c.Enabled, strings.Join(c.Extensions, " "), c.DeleteDone)
	writeJSON(w, http.StatusOK, torrentsView{c, torrent.DefaultExtensions})
}
