package model

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestCatalog(t *testing.T) {
	hits, down := 0, false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if down {
			w.WriteHeader(500)
			return
		}
		switch r.URL.Path {
		case "/models":
			_, _ = w.Write([]byte(`{"data":[
 {"id":"b/paid","name":"Paid","context_length":1000,"supported_parameters":["tools","max_tokens"],"pricing":{"prompt":"0.000004","completion":"0.00002"}},
 {"id":"b/paid:batch","name":"Paid batch","supported_parameters":["tools"],"pricing":{"prompt":"0.000002","completion":"0.00001"}},
 {"id":"a/free:free","name":"A free","supported_parameters":["tools"],"pricing":{"prompt":"0","completion":"0"}},
 {"id":"c/chat","name":"No tools","supported_parameters":["max_tokens"],"pricing":{"prompt":"0","completion":"0"}},
 {"id":"openrouter/auto","name":"Auto","supported_parameters":["tools"],"pricing":{"prompt":"-1","completion":"-1"}},
 {"id":"d/odd","name":"Odd price","supported_parameters":["tools"],"pricing":{"prompt":"x","completion":"0"}}]}`))
		case "/zdr":
			_, _ = w.Write([]byte(`{"data":[{"model_id":"b/paid","supported_parameters":["tools"]},
 {"model_id":"a/free:free","supported_parameters":["max_tokens"]}]}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	c := &Catalog{ModelsURL: srv.URL + "/models", ZDRURL: srv.URL + "/zdr", Now: func() time.Time { return now }}

	list, err := c.Models(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].ID != "a/free:free" || list[1].ID != "b/paid" {
		t.Fatalf("list %+v", list)
	}
	if list[0].ZDR || !list[1].ZDR || list[1].In != 4 || list[1].Out != 20 || list[0].In != 0 {
		t.Errorf("details %+v", list)
	}
	if _, _ = c.Models(context.Background()); hits != 2 {
		t.Errorf("fetched again within the hour: %d", hits)
	}
	now = now.Add(2 * time.Hour)
	down = true
	if list, err = c.Models(context.Background()); err != nil || len(list) != 2 {
		t.Errorf("OpenRouter down: kept list %v, %v", list, err)
	}
	empty := &Catalog{ModelsURL: srv.URL + "/models", ZDRURL: srv.URL + "/zdr"}
	if _, err := empty.Models(context.Background()); err == nil {
		t.Error("no list and OpenRouter down: want an error")
	}
}
