package pgrest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestNotes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Header.Get("Authorization") {
		case "Bearer has":
			_, _ = w.Write([]byte(`["one", "two"]`))
		case "Bearer none":
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"code":"PGRST202","message":"Could not find the function api.ask_notes"}`))
		default:
			w.WriteHeader(500)
			_, _ = w.Write([]byte(`{"code":"XX000","message":"broken"}`))
		}
	}))
	defer srv.Close()
	c := &Client{Base: srv.URL}
	if n, err := c.Notes(context.Background(), "has"); err != nil || len(n) != 2 || n[1] != "two" {
		t.Errorf("has: %q %v", n, err)
	}
	if n, err := c.Notes(context.Background(), "none"); err != nil || n != nil {
		t.Errorf("an app without ask_notes: %q %v", n, err)
	}
	if _, err := c.Notes(context.Background(), "broken"); err == nil {
		t.Error("an error was taken for no corrections")
	}
}
