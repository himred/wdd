package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/dop251/goja"
)

// maxBody caps the response body a plugin can read (API answers, not files).
const maxBody = 8 << 20

var httpClient = &http.Client{Timeout: 60 * time.Second}

// userAgent is sent on every plugin request unless the plugin sets its own,
// and when downloading a direct link: the debrid services see it.
var userAgent atomic.Pointer[string]

// SetUserAgent changes the User-Agent; the requests on their way keep theirs.
func SetUserAgent(ua string) { userAgent.Store(&ua) }

// UserAgent is the User-Agent of the requests to the debrid services.
func UserAgent() string {
	if p := userAgent.Load(); p != nil {
		return *p
	}
	return "wdd"
}

// httpOpts are the options a plugin passes as the last argument:
// { token, headers, timeout (seconds), json (send body as JSON), query }.
type httpOpts struct {
	token   string
	headers map[string]string
	timeout time.Duration
	asJSON  bool
	query   map[string]string
}

func parseOpts(v goja.Value) httpOpts {
	o := httpOpts{}
	m, ok := exportMap(v)
	if !ok {
		return o
	}
	o.token = str(m["token"])
	if t := num(m["timeout"]); t > 0 {
		o.timeout = time.Duration(t * float64(time.Second))
	}
	if b, ok := m["json"].(bool); ok {
		o.asJSON = b
	}
	if h, ok := m["headers"].(map[string]any); ok {
		o.headers = make(map[string]string, len(h))
		for k, v := range h {
			o.headers[k] = str(v)
		}
	}
	if q, ok := m["query"].(map[string]any); ok {
		o.query = make(map[string]string, len(q))
		for k, v := range q {
			o.query[k] = str(v)
		}
	}
	return o
}

// installHTTP defines the `http` object of a plugin runtime:
//
//	http.get(url, opts)
//	http.post(url, body, opts)    body: object (form, or JSON with opts.json) or string
//	http.request(method, url, body, opts)
//
// Each returns { status, headers, body, json } (json is null when the body is
// not JSON). Network failures throw err.temporary.
func (p *Plugin) installHTTP() error {
	h := p.vm.NewObject()
	if err := h.Set("get", func(c goja.FunctionCall) goja.Value {
		return p.doHTTP("GET", c.Argument(0).String(), goja.Undefined(), c.Argument(1))
	}); err != nil {
		return err
	}
	if err := h.Set("post", func(c goja.FunctionCall) goja.Value {
		return p.doHTTP("POST", c.Argument(0).String(), c.Argument(1), c.Argument(2))
	}); err != nil {
		return err
	}
	if err := h.Set("request", func(c goja.FunctionCall) goja.Value {
		return p.doHTTP(strings.ToUpper(c.Argument(0).String()), c.Argument(1).String(), c.Argument(2), c.Argument(3))
	}); err != nil {
		return err
	}
	return p.vm.Set("http", h)
}

// throwTemporary raises err.temporary(msg) in the running script.
func (p *Plugin) throwTemporary(msg string) {
	mk, _ := goja.AssertFunction(p.vm.Get("err").ToObject(p.vm).Get("temporary"))
	v, err := mk(goja.Undefined(), p.vm.ToValue(msg))
	if err != nil {
		panic(p.vm.NewGoError(fmt.Errorf("%s", msg)))
	}
	panic(v)
}

// maxSleep bounds one sleep() of a plugin: the plugin is busy meanwhile.
// A variable for the tests.
var maxSleep = 10 * time.Second

// sleep(seconds) waits, at most maxSleep, and less when the call ends.
func (p *Plugin) sleep(c goja.FunctionCall) goja.Value {
	d := time.Duration(c.Argument(0).ToFloat() * float64(time.Second))
	d = min(max(d, 0), maxSleep)
	ctx := p.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
		p.throwTemporary("interrupted")
	}
	return goja.Undefined()
}

func (p *Plugin) doHTTP(method, rawURL string, body, optsV goja.Value) goja.Value {
	o := parseOpts(optsV)

	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		panic(p.vm.NewTypeError("http: invalid url %q", rawURL))
	}
	if len(o.query) > 0 {
		q := u.Query()
		for k, v := range o.query {
			q.Set(k, v)
		}
		u.RawQuery = q.Encode()
	}

	var rd io.Reader
	ctype := ""
	if body != nil && !goja.IsUndefined(body) && !goja.IsNull(body) {
		if m, ok := exportMap(body); ok {
			if o.asJSON {
				b, err := json.Marshal(m)
				if err != nil {
					panic(p.vm.NewTypeError("http: body: %v", err))
				}
				rd, ctype = bytes.NewReader(b), "application/json"
			} else {
				f := url.Values{}
				for k, v := range m {
					// an array repeats the field (ids[]=1&ids[]=2)
					if l, ok := v.([]any); ok {
						for _, x := range l {
							f.Add(k, str(x))
						}
						continue
					}
					f.Set(k, str(v))
				}
				rd, ctype = strings.NewReader(f.Encode()), "application/x-www-form-urlencoded"
			}
		} else {
			rd, ctype = strings.NewReader(body.String()), "text/plain; charset=utf-8"
		}
	}

	ctx := p.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	if o.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, o.timeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), rd)
	if err != nil {
		panic(p.vm.NewTypeError("http: %v", err))
	}
	req.Header.Set("User-Agent", UserAgent())
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	if o.token != "" {
		req.Header.Set("Authorization", "Bearer "+o.token)
	}
	for k, v := range o.headers {
		req.Header.Set(k, v)
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		p.throwTemporary(fmt.Sprintf("http %s %s: %v", method, u.Host, err))
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		p.throwTemporary(fmt.Sprintf("http %s %s: read: %v", method, u.Host, err))
	}

	hdr := make(map[string]string, len(resp.Header))
	for k, v := range resp.Header {
		hdr[strings.ToLower(k)] = strings.Join(v, ", ")
	}
	res := p.vm.NewObject()
	_ = res.Set("status", resp.StatusCode)
	_ = res.Set("headers", hdr)
	_ = res.Set("body", string(raw))
	var js goja.Value = goja.Null()
	if t := bytes.TrimSpace(raw); len(t) > 0 && (t[0] == '{' || t[0] == '[') {
		// JSON.parse of the runtime gives real JS objects and arrays
		if parse, ok := goja.AssertFunction(p.vm.Get("JSON").ToObject(p.vm).Get("parse")); ok {
			if v, err := parse(goja.Undefined(), p.vm.ToValue(string(t))); err == nil {
				js = v
			}
		}
	}
	_ = res.Set("json", js)
	return res
}
