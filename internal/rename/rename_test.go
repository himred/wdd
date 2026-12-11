package rename

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestRename(t *testing.T) {
	var calls atomic.Int32
	answer := "<think>hmm</think>\n The.Show.S01E02.VOSTFR.1080p.mkv \n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer k" {
			http.Error(w, `{"error":{"message":"bad key"}}`, http.StatusUnauthorized)
			return
		}
		var in struct {
			Model    string `json:"model"`
			Messages []struct{ Role, Content string }
		}
		json.NewDecoder(r.Body).Decode(&in)
		if in.Model != "m" || len(in.Messages) != 2 || in.Messages[0].Content != "p" {
			t.Errorf("request %+v", in)
		}
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": answer}}}})
	}))
	defer srv.Close()
	ctx := context.Background()
	c := Config{Enabled: true, URL: srv.URL + "/v1/", Model: "m", Key: "k", Prompt: "p"}
	if !c.Ready() {
		t.Fatal("not ready")
	}
	r := New()
	const name = "The.Show.S01E02.VOSTFR.1080p.WEB.x264-GRP.mkv"
	for range 2 {
		got, err := r.Rename(ctx, c, name)
		if err != nil || got != "The.Show.S01E02.VOSTFR.1080p.mkv" {
			t.Fatalf("rename: %q %v", got, err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("%d calls, the second answer comes from the cache", calls.Load())
	}

	// an answer that loses the extension, or a sentence: the name stays
	answer = "The.Show.S01E02"
	if got, err := r.Rename(ctx, c, "other.mkv"); err == nil || got != "other.mkv" {
		t.Fatalf("bad extension: %q %v", got, err)
	}
	answer = "Voici le nom :\nThe.Show.mkv"
	if got, err := r.Rename(ctx, c, "third.mkv"); err == nil || got != "third.mkv" {
		t.Fatalf("sentence: %q %v", got, err)
	}

	// the API refuses: its message is told
	c.Key = "wrong"
	if _, err := r.Ask(ctx, c, name); err == nil || !strings.Contains(err.Error(), "bad key") {
		t.Fatalf("refused: %v", err)
	}
	c.Key = ""
	if c.Ready() || c.Missing() != "key" {
		t.Fatalf("missing key: %v %q", c.Ready(), c.Missing())
	}
}

func TestEndpoint(t *testing.T) {
	for in, want := range map[string]string{
		"https://api.groq.com/openai/v1":                   "https://api.groq.com/openai/v1/chat/completions",
		"https://api.groq.com/openai/v1/chat/completions/": "https://api.groq.com/openai/v1/chat/completions",
		"http://h:11434/v1/":                               "http://h:11434/v1/chat/completions",
	} {
		if got, err := (Config{URL: in}).Endpoint(); err != nil || got != want {
			t.Errorf("%s: %s %v", in, got, err)
		}
	}
	if _, err := (Config{URL: "ftp://x"}).Endpoint(); err == nil {
		t.Error("ftp accepted")
	}
}
