// Package torrent reads magnet links and .torrent files, and picks the files
// of a torrent worth downloading.
//
// wdd does not download torrents itself: a debrid service does, then gives
// direct links. A .torrent file is turned into a magnet link (info hash, name,
// trackers), the one form every debrid service takes.
package torrent

import (
	"crypto/sha1"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
)

// Magnet is a parsed magnet link.
type Magnet struct {
	Hash     string   // info hash, 40 lower case hex digits
	Name     string   // display name (dn), may be empty
	Trackers []string // announce URLs (tr)
}

// maxTrackers bounds the trackers kept in a magnet link.
const maxTrackers = 30

// IsMagnet tells whether a link looks like a magnet link.
func IsMagnet(s string) bool {
	return len(s) > 8 && strings.EqualFold(s[:8], "magnet:?")
}

var errMagnet = errors.New("not a BitTorrent magnet link (xt=urn:btih:...)")

// ParseMagnet reads a magnet link. The info hash may be in hex or base32.
func ParseMagnet(s string) (*Magnet, error) {
	if !IsMagnet(s) {
		return nil, errMagnet
	}
	q, err := url.ParseQuery(s[8:])
	if err != nil {
		return nil, errMagnet
	}
	m := &Magnet{Name: strings.TrimSpace(q.Get("dn"))}
	for _, xt := range q["xt"] {
		if len(xt) > 9 && strings.EqualFold(xt[:9], "urn:btih:") {
			if h, ok := hashHex(xt[9:]); ok {
				m.Hash = h
				break
			}
		}
	}
	if m.Hash == "" {
		return nil, errMagnet
	}
	for _, tr := range q["tr"] {
		m.addTracker(tr)
	}
	return m, nil
}

func hashHex(s string) (string, bool) {
	switch len(s) {
	case 40:
		if _, err := hex.DecodeString(s); err == nil {
			return strings.ToLower(s), true
		}
	case 32:
		if b, err := base32.StdEncoding.DecodeString(strings.ToUpper(s)); err == nil {
			return hex.EncodeToString(b), true
		}
	}
	return "", false
}

func (m *Magnet) addTracker(tr string) {
	tr = strings.TrimSpace(tr)
	u, err := url.Parse(tr)
	if err != nil || u.Host == "" || len(m.Trackers) >= maxTrackers || slices.Contains(m.Trackers, tr) {
		return
	}
	switch u.Scheme {
	case "http", "https", "udp", "ws", "wss":
		m.Trackers = append(m.Trackers, tr)
	}
}

// String writes the magnet link back, in a canonical form.
func (m *Magnet) String() string {
	var b strings.Builder
	b.WriteString("magnet:?xt=urn:btih:")
	b.WriteString(m.Hash)
	if m.Name != "" {
		b.WriteString("&dn=")
		b.WriteString(url.QueryEscape(m.Name))
	}
	for _, tr := range m.Trackers {
		b.WriteString("&tr=")
		b.WriteString(url.QueryEscape(tr))
	}
	return b.String()
}

// MaxFile bounds the size of a .torrent file.
const MaxFile = 4 << 20

// FromFile reads a .torrent file and returns its magnet link.
func FromFile(data []byte) (*Magnet, error) {
	if len(data) > MaxFile {
		return nil, errors.New("torrent file too large")
	}
	d := &decoder{b: data}
	v, err := d.value(0)
	if err != nil {
		return nil, err
	}
	if d.pos != len(data) {
		return nil, errors.New("torrent file: data after the end")
	}
	top, _ := v.(map[string]any)
	info, ok := top["info"].(map[string]any)
	if !ok || d.info == nil {
		return nil, errors.New("torrent file: no info dictionary")
	}
	sum := sha1.Sum(d.info)
	m := &Magnet{Hash: hex.EncodeToString(sum[:])}
	if n, ok := info["name.utf-8"].(string); ok {
		m.Name = n
	} else if n, ok := info["name"].(string); ok {
		m.Name = n
	}
	m.Name = strings.TrimSpace(strings.ToValidUTF8(m.Name, ""))
	if a, ok := top["announce"].(string); ok {
		m.addTracker(a)
	}
	if tiers, ok := top["announce-list"].([]any); ok {
		for _, t := range tiers {
			if l, ok := t.([]any); ok {
				for _, a := range l {
					if s, ok := a.(string); ok {
						m.addTracker(s)
					}
				}
			}
		}
	}
	return m, nil
}

// decoder reads bencode. It keeps the raw bytes of the info dictionary of
// the top level, whose SHA-1 is the info hash.
type decoder struct {
	b    []byte
	pos  int
	info []byte
}

var errBencode = errors.New("torrent file: invalid bencode")

const maxDepth = 64

func (d *decoder) value(depth int) (any, error) {
	if d.pos >= len(d.b) || depth > maxDepth {
		return nil, errBencode
	}
	switch c := d.b[d.pos]; {
	case c == 'i':
		end := d.find('e', d.pos+1)
		if end < 0 {
			return nil, errBencode
		}
		n, ok := atoi(d.b[d.pos+1 : end])
		if !ok {
			return nil, errBencode
		}
		d.pos = end + 1
		return n, nil
	case c == 'l':
		d.pos++
		var l []any
		for d.pos < len(d.b) && d.b[d.pos] != 'e' {
			v, err := d.value(depth + 1)
			if err != nil {
				return nil, err
			}
			l = append(l, v)
		}
		if d.pos >= len(d.b) {
			return nil, errBencode
		}
		d.pos++
		return l, nil
	case c == 'd':
		d.pos++
		m := map[string]any{}
		for d.pos < len(d.b) && d.b[d.pos] != 'e' {
			k, err := d.str()
			if err != nil {
				return nil, err
			}
			start := d.pos
			v, err := d.value(depth + 1)
			if err != nil {
				return nil, err
			}
			if depth == 0 && k == "info" {
				d.info = d.b[start:d.pos]
			}
			m[k] = v
		}
		if d.pos >= len(d.b) {
			return nil, errBencode
		}
		d.pos++
		return m, nil
	case c >= '0' && c <= '9':
		return d.str()
	}
	return nil, errBencode
}

func (d *decoder) str() (string, error) {
	colon := d.find(':', d.pos)
	if colon < 0 {
		return "", errBencode
	}
	n, ok := atoi(d.b[d.pos:colon])
	if !ok || n < 0 || int64(len(d.b)-colon-1) < n {
		return "", errBencode
	}
	s := string(d.b[colon+1 : colon+1+int(n)])
	d.pos = colon + 1 + int(n)
	return s, nil
}

func (d *decoder) find(c byte, from int) int {
	for i := from; i < len(d.b) && i < from+32; i++ {
		if d.b[i] == c {
			return i
		}
	}
	return -1
}

func atoi(b []byte) (int64, bool) {
	if len(b) == 0 || len(b) > 19 {
		return 0, false
	}
	neg := b[0] == '-'
	if neg {
		b = b[1:]
		if len(b) == 0 {
			return 0, false
		}
	}
	var n int64
	for _, c := range b {
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + int64(c-'0')
	}
	if neg {
		n = -n
	}
	return n, true
}

// File is a file of a torrent, as a debrid service lists it.
type File struct {
	ID   string
	Path string
	Size int64
}

// DefaultExtensions are the files of a torrent downloaded by default:
// videos, music, books, archives and subtitles. No nfo, text, images or
// adverts.
var DefaultExtensions = []string{"mkv", "mp4", "avi", "m4v", "mov", "ts", "webm", "ogv", "wmv", "mpg", "mpeg",
	"mp3", "flac", "m4a", "ogg", "opus", "epub", "pdf", "cbz", "cbr", "zip", "rar", "7z", "iso",
	"srt", "ass", "ssa"}

// Subtitles are kept whatever their size.
var Subtitles = []string{"srt", "ass", "ssa", "sub", "idx", "vtt"}

// MinSize is the size under which a file is not worth it (samples, extras),
// subtitles aside.
const MinSize = 1 << 20

// MaxExtensions bounds the list of extensions.
const MaxExtensions = 100

var extRe = regexp.MustCompile(`^[a-z0-9]{1,10}$`)

// Extensions reads a list of extensions written by hand: separated by spaces,
// commas or semicolons, with or without their dot, in any case. It returns
// them lower case, without dot, once each, and the first invalid one.
func Extensions(s string) ([]string, string) {
	out := []string{}
	for _, e := range strings.FieldsFunc(s, func(r rune) bool {
		return r == ' ' || r == ',' || r == ';' || r == '\n' || r == '\r' || r == '\t'
	}) {
		e = strings.ToLower(strings.TrimLeft(e, "*."))
		if !extRe.MatchString(e) {
			return nil, e
		}
		if !slices.Contains(out, e) {
			out = append(out, e)
		}
	}
	return out, ""
}

// Pick chooses the files to download: those of an extension of exts, of
// MinSize at least unless subtitles, nothing whose path holds "sample".
// Without any, the biggest file.
func Pick(files []File, exts []string) []File {
	var out []File
	for _, f := range files {
		p := strings.ToLower(f.Path)
		if strings.Contains(p, "sample") {
			continue
		}
		ext := strings.TrimPrefix(path.Ext(strings.ReplaceAll(p, "\\", "/")), ".")
		if slices.Contains(exts, ext) && (f.Size >= MinSize || slices.Contains(Subtitles, ext)) {
			out = append(out, f)
		}
	}
	if len(out) == 0 && len(files) > 0 {
		big := files[0]
		for _, f := range files[1:] {
			if f.Size > big.Size {
				big = f
			}
		}
		out = []File{big}
	}
	return out
}
