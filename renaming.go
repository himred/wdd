package main

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/himred/wdd/internal/engine"
	"github.com/himred/wdd/internal/rename"
)

// The AI renaming: when the admin turns it on and fills it, the name of each
// downloaded file is sent to an OpenAI compatible API, which answers the new
// name. Settings "rename" (JSON) and "rename_key" (encrypted).

const (
	renameSetting    = "rename"
	renameKeySetting = "rename_key"
)

// renameConfig reads the setting; never set, it has the default prompt.
func (a *app) renameConfig(ctx context.Context) (rename.Config, error) {
	c := rename.Config{Prompt: rename.DefaultPrompt}
	v, err := a.db.Setting(ctx, renameSetting)
	if err != nil {
		return c, err
	}
	if v != "" {
		if err := json.Unmarshal([]byte(v), &c); err != nil {
			return c, err
		}
	}
	c.Key, err = a.db.SecretSetting(ctx, renameKeySetting)
	return c, err
}

// renameFile is the engine's renaming: the same name when the renaming is
// off, incomplete or fails. Its lines name the job, for the log of its
// destination.
func (a *app) renameFile(ctx context.Context, jobID int64, name string) string {
	c, err := a.renameConfig(ctx)
	if err != nil {
		log.Printf("job %d: AI rename failed: %v", jobID, err)
		return name
	}
	if !c.Ready() {
		return name
	}
	t0 := time.Now()
	n, err := a.renamer.Rename(ctx, c, name)
	if err != nil {
		log.Printf("job %d: AI rename failed for %s: %v", jobID, name, err)
		return name
	}
	if n != name {
		log.Printf("job %d: AI rename %s -> %s (%d ms)", jobID, name, n, time.Since(t0).Milliseconds())
	}
	return n
}

type renameView struct {
	rename.Config
	KeySet        bool   `json:"key_set"`
	Missing       string `json:"missing,omitempty"` // first empty field
	DefaultPrompt string `json:"default_prompt"`
}

func (a *app) handleRename(w http.ResponseWriter, r *http.Request) {
	c, err := a.renameConfig(r.Context())
	if err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, renameView{c, c.Key != "", c.Missing(), rename.DefaultPrompt})
}

// renameInput is the setting sent by the page; an absent or empty key keeps
// the one saved.
type renameInput struct {
	Enabled bool    `json:"enabled"`
	URL     string  `json:"url"`
	Model   string  `json:"model"`
	Prompt  string  `json:"prompt"`
	Key     *string `json:"key"`
	Name    string  `json:"name"` // test only: the file name to rename
}

// config merges the input with the saved key.
func (in *renameInput) config(saved rename.Config) (rename.Config, string) {
	c := rename.Config{
		Enabled: in.Enabled,
		URL:     strings.TrimSpace(in.URL),
		Model:   strings.TrimSpace(in.Model),
		Prompt:  strings.TrimSpace(in.Prompt),
		Key:     saved.Key,
	}
	if in.Key != nil && strings.TrimSpace(*in.Key) != "" {
		c.Key = strings.TrimSpace(*in.Key)
	}
	switch {
	case len(c.URL) > 500 || len(c.Model) > 200 || len(c.Key) > 500 || len(c.Prompt) > 20000:
		return c, "a field is too long"
	case c.URL != "":
		if _, err := c.Endpoint(); err != nil {
			return c, err.Error()
		}
	}
	return c, ""
}

func (a *app) readRenameInput(w http.ResponseWriter, r *http.Request) (*renameInput, rename.Config, bool) {
	var in renameInput
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{`body must be {"enabled", "url", "model", "prompt", "key"}`})
		return nil, rename.Config{}, false
	}
	saved, err := a.renameConfig(r.Context())
	if err != nil {
		serverError(w, err)
		return nil, rename.Config{}, false
	}
	c, bad := in.config(saved)
	if bad != "" {
		writeJSON(w, http.StatusBadRequest, apiError{bad})
		return nil, rename.Config{}, false
	}
	return &in, c, true
}

func (a *app) handleUpdateRename(w http.ResponseWriter, r *http.Request) {
	_, c, ok := a.readRenameInput(w, r)
	if !ok {
		return
	}
	b, _ := json.Marshal(c)
	if err := a.db.SetSetting(r.Context(), renameSetting, string(b)); err != nil {
		serverError(w, err)
		return
	}
	if err := a.db.SetSecretSetting(r.Context(), renameKeySetting, c.Key); err != nil {
		serverError(w, err)
		return
	}
	log.Printf("rename: settings saved (enabled %v, ready %v)", c.Enabled, c.Ready())
	writeJSON(w, http.StatusOK, renameView{c, c.Key != "", c.Missing(), rename.DefaultPrompt})
}

// handleTestRename renames one name with the settings of the form, saved or
// not, without the cache: {"name": answer kept, "answer", "error", "ms"}.
func (a *app) handleTestRename(w http.ResponseWriter, r *http.Request) {
	in, c, ok := a.readRenameInput(w, r)
	if !ok {
		return
	}
	name := strings.TrimSpace(in.Name)
	if name == "" || len(name) > 1000 {
		writeJSON(w, http.StatusBadRequest, apiError{"name is empty or too long"})
		return
	}
	t0 := time.Now()
	answer, err := a.renamer.Ask(r.Context(), c, name)
	if err == nil {
		err = rename.Check(answer, name)
	}
	out := map[string]any{"original": name, "answer": answer, "ms": time.Since(t0).Milliseconds()}
	if err != nil {
		out["error"] = err.Error()
		out["name"] = name
	} else {
		out["name"] = engine.SafeName(answer, "")
	}
	writeJSON(w, http.StatusOK, out)
}
