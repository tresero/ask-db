package model

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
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

func TestCheckTraining(t *testing.T) {
	var mu sync.Mutex
	probes := map[string]map[string]any{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/models":
			_, _ = w.Write([]byte(`{"data":[
 {"id":"a/trains:free","name":"Trains","supported_parameters":["tools"],"pricing":{"prompt":"0","completion":"0"}},
 {"id":"b/safe","name":"Safe","supported_parameters":["tools","logprobs"],"pricing":{"prompt":"0.000001","completion":"0.000002"}},
 {"id":"c/busy","name":"Busy","supported_parameters":["tools"],"pricing":{"prompt":"0","completion":"0"}}]}`))
		case "/zdr":
			_, _ = w.Write([]byte(`{"data":[]}`))
		case "/chat":
			if r.Header.Get("Authorization") != "Bearer k" {
				t.Errorf("authorization %q", r.Header.Get("Authorization"))
			}
			var got map[string]any
			_ = json.NewDecoder(r.Body).Decode(&got)
			id := got["model"].(string)
			mu.Lock()
			probes[id] = got
			mu.Unlock()
			switch id {
			case "a/trains:free":
				w.WriteHeader(404)
				_, _ = w.Write([]byte(`{"error":{"code":404,"message":"x","metadata":{"failed_routing_step":"Filter by Data Policy"}}}`))
			case "b/safe":
				w.WriteHeader(404)
				_, _ = w.Write([]byte(`{"error":{"code":404,"message":"x","metadata":{"failed_routing_step":"Filter by Parameters"}}}`))
			default:
				w.WriteHeader(429)
				_, _ = w.Write([]byte(`{"error":{"code":429,"message":"busy"}}`))
			}
		}
	}))
	defer srv.Close()
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	c := &Catalog{ModelsURL: srv.URL + "/models", ZDRURL: srv.URL + "/zdr", ChatURL: srv.URL + "/chat", Key: "k",
		Now: func() time.Time { return now }}
	if err := c.CheckTraining(context.Background()); err != nil {
		t.Fatal(err)
	}
	list, _ := c.Models(context.Background())
	trains := map[string]bool{}
	for _, m := range list {
		trains[m.ID] = m.Trains
	}
	if !trains["a/trains:free"] || trains["b/safe"] || trains["c/busy"] {
		t.Errorf("trains %v", trains)
	}
	p := probes["a/trains:free"]
	if p["logprobs"] != true || p["max_tokens"].(float64) != 1 ||
		p["provider"].(map[string]any)["data_collection"] != "deny" || p["provider"].(map[string]any)["require_parameters"] != true {
		t.Errorf("probe %v", p)
	}
	if _, ok := probes["b/safe"]["logprobs"]; ok || probes["b/safe"]["top_logprobs"] == nil {
		t.Errorf("probe asked for a parameter the model takes: %v", probes["b/safe"])
	}

	// Within the day only the model that couldn't be checked is asked again.
	probes = map[string]map[string]any{}
	_ = c.CheckTraining(context.Background())
	if len(probes) != 1 || probes["c/busy"] == nil {
		t.Errorf("rechecked %v", probes)
	}
	now = now.Add(25 * time.Hour)
	probes = map[string]map[string]any{}
	_ = c.CheckTraining(context.Background())
	if len(probes) != 3 {
		t.Errorf("after a day rechecked %d", len(probes))
	}

	// No key: nothing is sent.
	none := &Catalog{ModelsURL: srv.URL + "/models", ZDRURL: srv.URL + "/zdr", ChatURL: srv.URL + "/chat"}
	probes = map[string]map[string]any{}
	if err := none.CheckTraining(context.Background()); err != nil || len(probes) != 0 {
		t.Errorf("no key: %v, %v", err, probes)
	}
}
