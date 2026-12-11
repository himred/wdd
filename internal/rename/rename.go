// Package rename asks an AI model, through an OpenAI compatible API, for a
// clean name of a downloaded file. A failure or an implausible answer keeps
// the original name: the renaming degrades, it never breaks a download.
package rename

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Config is the setting of the renaming, made by the admin.
type Config struct {
	Enabled bool   `json:"enabled"`
	URL     string `json:"url"`   // base of the API (.../v1) or its /chat/completions
	Model   string `json:"model"` // e.g. openai/gpt-oss-20b
	Key     string `json:"-"`     // API key, kept encrypted
	Prompt  string `json:"prompt"`
}

// Ready tells whether the renaming is on and fully set.
func (c Config) Ready() bool {
	return c.Enabled && c.Missing() == ""
}

// Missing names the first empty field, "" when all are set.
func (c Config) Missing() string {
	switch {
	case strings.TrimSpace(c.URL) == "":
		return "url"
	case strings.TrimSpace(c.Model) == "":
		return "model"
	case c.Key == "":
		return "key"
	case strings.TrimSpace(c.Prompt) == "":
		return "prompt"
	}
	return ""
}

// Endpoint is the chat completions address of the API.
func (c Config) Endpoint() (string, error) {
	u, err := url.Parse(strings.TrimSpace(c.URL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", errors.New("the API address must be an http(s) URL")
	}
	p := strings.TrimRight(u.Path, "/")
	if !strings.HasSuffix(p, "/chat/completions") {
		p += "/chat/completions"
	}
	u.Path = p
	return u.String(), nil
}

// DefaultPrompt is the prompt of a renaming never set. The rules must be
// explicit, or the model decides alone what is "useful"; the examples weigh
// more than the rules.
const DefaultPrompt = `Tu renommes des fichiers video. Tu reponds UNIQUEMENT le nouveau nom de fichier,
sans commentaire, sans guillemets, sans explication.

A GARDER : le titre, l'annee si presente, la saison et l'episode au format SxxExx,
la langue (VF, VFF, VFQ, VOSTFR, MULTI), la resolution (480p, 720p, 1080p, 2160p),
et l'extension d'origine.

A SUPPRIMER : le nom du groupe de release, le nom du site (wawacity, zone-telechargement,
et tout nom de domaine), la source (WEBRip, WEB-DL, BluRay, HDLight, DVDRip),
les codecs video (x264, x265, H264, HEVC, AVC), les codecs et canaux audio
(AC3, E-AC-3, DTS, AAC, 5.1, 7.1), et toute mention promotionnelle.

FORMAT : mots separes par des points, aucun espace, aucun tiret de separation.

INTERDIT : aucun espace, et aucun caractere special du shell Unix, notamment
* ? " ' ` + "`" + ` \ / | & ; < > ( ) [ ] { } $ ! # ~ ^ : et la virgule.
Seuls les lettres non accentuees, les chiffres, le point, le tiret et le souligne
sont autorises. Remplace tout separateur indesirable par un point, et remplace
les lettres accentuees par leur equivalent sans accent.

Exemples :
The.Ipcress.File.S01E02.VOSTFR.1080p.WEBRip.E-AC-3.5.1.x264-LOLOPC-Wawacity.estate.mkv
-> The.Ipcress.File.S01E02.VOSTFR.1080p.mkv
Spider-Man No Way Home (2021) MULTi 2160p BluRay x265-POPCORN.mkv
-> Spider-Man.No.Way.Home.2021.MULTI.2160p.mkv
Kaamelott.Livre.I.Tome.1.FRENCH.DVDRip.XviD-ZeKtOr.avi
-> Kaamelott.Livre.I.Tome.1.FRENCH.avi
L'Armee des 12 singes (1995) VF 1080p BluRay x264 [www.un-site.com].mkv
-> L.Armee.des.12.Singes.1995.VF.1080p.mkv`

// Timeout bounds one question to the model.
const Timeout = 30 * time.Second

// Renamer asks the model and remembers its answers: a retried download keeps
// its name and costs no new question.
type Renamer struct {
	Client *http.Client

	mu    sync.Mutex
	cache map[string]string
}

// New makes a renamer.
func New() *Renamer {
	return &Renamer{Client: &http.Client{Timeout: Timeout}, cache: map[string]string{}}
}

const maxCache = 1000

// Rename returns the new name of name, or name itself when the model fails
// or answers something that does not look like a file name.
func (r *Renamer) Rename(ctx context.Context, c Config, name string) (string, error) {
	k := cacheKey(c, name)
	r.mu.Lock()
	got, ok := r.cache[k]
	r.mu.Unlock()
	if ok {
		return got, nil
	}
	answer, err := r.Ask(ctx, c, name)
	if err == nil {
		err = Check(answer, name)
	}
	if err != nil {
		return name, err
	}
	r.mu.Lock()
	if len(r.cache) >= maxCache {
		clear(r.cache)
	}
	r.cache[k] = answer
	r.mu.Unlock()
	return answer, nil
}

func cacheKey(c Config, name string) string {
	h := sha256.Sum256([]byte(c.URL + "\x00" + c.Model + "\x00" + c.Prompt + "\x00" + name))
	return string(h[:])
}

// Ask sends name to the model and returns its answer, cleaned of a reasoning
// block, of quotes and of spaces around.
func (r *Renamer) Ask(ctx context.Context, c Config, name string) (string, error) {
	if m := c.Missing(); m != "" {
		return "", fmt.Errorf("%s not set", m)
	}
	endpoint, err := c.Endpoint()
	if err != nil {
		return "", err
	}
	body, _ := json.Marshal(map[string]any{
		"model": strings.TrimSpace(c.Model),
		"messages": []map[string]string{
			{"role": "system", "content": c.Prompt},
			{"role": "user", "content": name},
		},
		"temperature": 0,
	})
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.Key)
	resp, err := r.Client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	jerr := json.Unmarshal(raw, &out)
	if resp.StatusCode/100 != 2 {
		msg := strings.TrimSpace(string(raw))
		if jerr == nil && out.Error != nil && out.Error.Message != "" {
			msg = out.Error.Message
		}
		if len(msg) > 300 {
			msg = msg[:300] + "..."
		}
		return "", fmt.Errorf("HTTP %d: %s", resp.StatusCode, msg)
	}
	if jerr != nil {
		return "", fmt.Errorf("answer not understood: %v", jerr)
	}
	if len(out.Choices) == 0 {
		return "", errors.New("empty answer")
	}
	answer := clean(out.Choices[0].Message.Content)
	if answer == "" {
		return "", fmt.Errorf("empty answer (finish_reason: %s)", out.Choices[0].FinishReason)
	}
	return answer, nil
}

var thinking = regexp.MustCompile(`(?s)<think>.*?</think>`)

func clean(s string) string {
	s = strings.TrimSpace(thinking.ReplaceAllString(s, ""))
	return strings.TrimSpace(strings.Trim(s, "\"'`"))
}

var shortExt = regexp.MustCompile(`^\.[A-Za-z0-9]{2,5}$`)

// Check tells whether answer looks like a new name of name: one line, not
// too long, and the extension of name kept.
func Check(answer, name string) error {
	switch {
	case answer == "":
		return errors.New("empty answer")
	case strings.ContainsAny(answer, "\r\n"):
		return errors.New("the answer is not a file name (several lines)")
	case len(answer) > 255:
		return errors.New("the answer is not a file name (too long)")
	}
	if ext := path.Ext(name); shortExt.MatchString(ext) && !strings.EqualFold(path.Ext(answer), ext) {
		return fmt.Errorf("the extension %s is lost", ext)
	}
	return nil
}
