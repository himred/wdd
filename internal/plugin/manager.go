package plugin

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/dop251/goja"
)

// prelude runs before each plugin: module objects and typed errors.
const prelude = `
var exports = {};
var module = { exports: exports };
class PluginError extends Error {
  constructor(kind, message) {
    super(message || kind);
    this.name = "PluginError";
    this.kind = kind;
  }
}
const err = Object.freeze({
  auth:        (m) => new PluginError("auth", m),
  quota:       (m) => new PluginError("quota", m),
  hostDown:    (m) => new PluginError("host_down", m),
  notFound:    (m) => new PluginError("not_found", m),
  unsupported: (m) => new PluginError("unsupported", m),
  temporary:   (m) => new PluginError("temporary", m),
  unknown:     (m) => new PluginError("unknown", m),
});
`

// Info describes a plugin file for the API, loaded or not.
type Info struct {
	ID         string    `json:"id"`
	Name       string    `json:"name,omitempty"`
	File       string    `json:"file"`
	LoadedAt   time.Time `json:"loaded_at,omitzero"`
	HasAccount bool      `json:"has_account"`
	Torrents   bool      `json:"torrents,omitempty"`
	Cleanup    bool      `json:"cleanup,omitempty"`
	Site       string    `json:"site,omitempty"`
	Fields     []Field   `json:"fields,omitempty"`
	Error      string    `json:"error,omitempty"`
}

// Manager loads the plugins of a directory and reloads them when they change.
type Manager struct {
	dir string

	mu      sync.RWMutex
	plugins map[string]*Plugin
	errs    map[string]string // id -> last load error
	seen    map[string]time.Time
}

func NewManager(dir string) *Manager {
	return &Manager{
		dir:     dir,
		plugins: map[string]*Plugin{},
		errs:    map[string]string{},
		seen:    map[string]time.Time{},
	}
}

// Get returns a loaded plugin by id.
func (m *Manager) Get(id string) *Plugin {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.plugins[id]
}

// List returns the loaded plugins, sorted by id.
func (m *Manager) List() []*Plugin {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*Plugin, 0, len(m.plugins))
	for _, p := range m.plugins {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Infos returns every plugin file with its state, for the API.
func (m *Manager) Infos() []Info {
	m.mu.RLock()
	defer m.mu.RUnlock()
	ids := map[string]bool{}
	for id := range m.plugins {
		ids[id] = true
	}
	for id := range m.errs {
		ids[id] = true
	}
	out := make([]Info, 0, len(ids))
	for id := range ids {
		in := Info{ID: id, File: id + ".js", Error: m.errs[id]}
		if p := m.plugins[id]; p != nil {
			in.Name, in.LoadedAt, in.HasAccount = p.Name, p.LoadedAt, p.HasAccount()
			in.Torrents, in.Cleanup = p.HasTorrents(), p.HasCleanup()
			in.Site, in.Fields = p.Site, p.Fields
		}
		out = append(out, in)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Reload loads new and modified plugins and drops deleted ones. A plugin that
// fails to load keeps its previous version, if any.
func (m *Manager) Reload() {
	files, err := filepath.Glob(filepath.Join(m.dir, "*.js"))
	if err != nil {
		log.Printf("plugins: %v", err)
		return
	}
	present := map[string]bool{}
	for _, f := range files {
		id := strings.TrimSuffix(filepath.Base(f), ".js")
		present[id] = true
		st, err := os.Stat(f)
		if err != nil {
			continue
		}
		m.mu.RLock()
		same := m.seen[id].Equal(st.ModTime())
		m.mu.RUnlock()
		if same {
			continue
		}
		p, err := load(id, f, st.ModTime())
		m.mu.Lock()
		m.seen[id] = st.ModTime()
		if err != nil {
			m.errs[id] = err.Error()
			log.Printf("plugin %s: load failed: %v", id, err)
		} else {
			delete(m.errs, id)
			m.plugins[id] = p
			log.Printf("plugin %s: loaded (%s)", id, p.Name)
		}
		m.mu.Unlock()
	}
	m.mu.Lock()
	for id := range m.seen {
		if !present[id] {
			delete(m.seen, id)
			delete(m.errs, id)
			if _, ok := m.plugins[id]; ok {
				delete(m.plugins, id)
				log.Printf("plugin %s: removed", id)
			}
		}
	}
	m.mu.Unlock()
}

// Watch reloads the directory every interval until ctx ends.
func (m *Manager) Watch(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.Reload()
		}
	}
}

// load builds a runtime, runs the prelude then the plugin file.
func load(id, file string, mod time.Time) (p *Plugin, err error) {
	src, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	p = &Plugin{ID: id, File: file, ModTime: mod, LoadedAt: time.Now(), vm: goja.New()}

	// a script with an endless loop at top level must not block the reload
	timer := time.AfterFunc(5*time.Second, func() { p.vm.Interrupt("load timeout") })
	defer timer.Stop()

	if _, err := p.vm.RunScript("prelude.js", prelude); err != nil {
		return nil, fmt.Errorf("prelude: %w", err)
	}
	if err := p.installHTTP(); err != nil {
		return nil, err
	}
	if err := p.vm.Set("log", func(c goja.FunctionCall) goja.Value {
		parts := make([]string, len(c.Arguments))
		for i, a := range c.Arguments {
			parts[i] = a.String()
		}
		log.Printf("plugin %s: %s", id, strings.Join(parts, " "))
		return goja.Undefined()
	}); err != nil {
		return nil, err
	}
	if err := p.vm.Set("sleep", p.sleep); err != nil {
		return nil, err
	}
	if _, err := p.vm.RunScript(filepath.Base(file), string(src)); err != nil {
		return nil, err
	}

	exp := p.vm.Get("module").ToObject(p.vm).Get("exports")
	if exp == nil || goja.IsUndefined(exp) || goja.IsNull(exp) {
		return nil, fmt.Errorf("module.exports is empty")
	}
	obj := exp.ToObject(p.vm)
	if v := obj.Get("name"); v != nil && !goja.IsUndefined(v) {
		p.Name = v.String()
	} else {
		p.Name = id
	}
	if v := obj.Get("site"); v != nil && !goja.IsUndefined(v) {
		p.Site = v.String()
	}
	if p.Fields, err = parseFields(obj.Get("fields")); err != nil {
		return nil, err
	}
	fn := func(name string, required bool) (goja.Callable, error) {
		v := obj.Get(name)
		if v == nil || goja.IsUndefined(v) {
			if required {
				return nil, fmt.Errorf("exports.%s is missing", name)
			}
			return nil, nil
		}
		c, ok := goja.AssertFunction(v)
		if !ok {
			return nil, fmt.Errorf("exports.%s is not a function", name)
		}
		return c, nil
	}
	if p.unrestrict, err = fn("unrestrict", true); err != nil {
		return nil, err
	}
	if p.supports, err = fn("supports", false); err != nil {
		return nil, err
	}
	if p.account, err = fn("account", false); err != nil {
		return nil, err
	}
	for _, f := range []struct {
		name string
		c    *goja.Callable
	}{{"torrentAdd", &p.torrentAdd}, {"torrentInfo", &p.torrentInfo},
		{"torrentSelect", &p.torrentSelect}, {"torrentDelete", &p.torrentDelete}, {"cleanup", &p.cleanup}} {
		if *f.c, err = fn(f.name, false); err != nil {
			return nil, err
		}
	}
	if (p.torrentAdd != nil || p.torrentInfo != nil || p.torrentSelect != nil) && !p.HasTorrents() {
		return nil, fmt.Errorf("torrentAdd and torrentInfo go together, torrentSelect needs them")
	}
	return p, nil
}

var (
	fieldKey = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	langCode = regexp.MustCompile(`^[a-z]{2,3}(-[a-z0-9]{2,8})?$`)
)

// parseFields reads exports.fields: [{key, label, help, url, placeholder,
// secret, optional, i18n: {code: {label, help, placeholder}}}].
func parseFields(v goja.Value) ([]Field, error) {
	if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return DefaultFields, nil
	}
	list, ok := v.Export().([]any)
	if !ok || len(list) == 0 {
		return nil, fmt.Errorf("exports.fields must be a non empty array")
	}
	out := make([]Field, 0, len(list))
	seen := map[string]bool{}
	for i, it := range list {
		m, ok := it.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("exports.fields[%d] is not an object", i)
		}
		f := Field{Key: str(m["key"]), Label: str(m["label"]), Help: str(m["help"]), URL: str(m["url"]),
			Placeholder: str(m["placeholder"]), Secret: m["secret"] == true, Optional: m["optional"] == true}
		if !fieldKey.MatchString(f.Key) || seen[f.Key] {
			return nil, fmt.Errorf("exports.fields[%d]: bad or duplicate key %q", i, f.Key)
		}
		seen[f.Key] = true
		if tr, ok := m["i18n"].(map[string]any); ok {
			for code, v := range tr {
				if t, ok := v.(map[string]any); ok && langCode.MatchString(code) {
					if f.I18n == nil {
						f.I18n = map[string]FieldText{}
					}
					f.I18n[code] = FieldText{Label: str(t["label"]), Help: str(t["help"]), Placeholder: str(t["placeholder"])}
				}
			}
		}
		if f.Label == "" {
			f.Label = f.Key
		}
		out = append(out, f)
	}
	return out, nil
}
