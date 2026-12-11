package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestPublicIP(t *testing.T) {
	answer := "203.0.113.7\n"
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Write([]byte(answer))
	}))
	defer srv.Close()
	old := publicIPURL
	publicIPURL = srv.URL
	defer func() { publicIPURL = old; publicIP.last = publicIPView{} }()
	publicIP.last = publicIPView{}

	get := func() publicIPView {
		rec := httptest.NewRecorder()
		(&app{}).handlePublicIP(rec, httptest.NewRequest("GET", "/api/publicip", nil))
		var v publicIPView
		if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if v := get(); v.IP != "203.0.113.7" || v.Error != "" {
		t.Fatalf("got %+v", v)
	}
	// kept for a minute
	get()
	if calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
	// an answer that is not an address
	answer = "<html>"
	publicIP.last.At = time.Now().Add(-2 * publicIPFresh)
	if v := get(); v.IP != "" || v.Error == "" {
		t.Fatalf("got %+v", v)
	}
}
