package model

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestOpenRouterRequestAndReply(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer k" {
			t.Errorf("authorization %q", r.Header.Get("Authorization"))
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":null,"tool_calls":[
			{"id":"c1","type":"function","function":{"name":"run_query","arguments":"{\"sql\":\"select 1\"}"}}]}}],
			"usage":{"prompt_tokens":100,"completion_tokens":20,"cost":0.0123}}`))
	}))
	defer srv.Close()
	o := &OpenRouter{URL: srv.URL, Key: "k", Model: "m", ZeroRetention: true}
	r, err := o.Reply(context.Background(), "sys", []Message{
		{Role: "user", Text: "q"},
		{Role: "assistant", Calls: []Call{{ID: "c0", Name: "run_query", Args: json.RawMessage(`{"sql":"x"}`)}}},
		{Role: "tool", CallID: "c0", Text: "result"},
	}, []Tool{{Name: "run_query", Description: "d", Schema: json.RawMessage(`{"type":"object"}`)}})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Calls) != 1 || r.Calls[0].ID != "c1" || string(r.Calls[0].Args) != `{"sql":"select 1"}` {
		t.Errorf("calls %+v", r.Calls)
	}
	if r.Usage != (Usage{InTokens: 100, OutTokens: 20, Cost: 0.0123}) {
		t.Errorf("usage %+v", r.Usage)
	}
	p := got["provider"].(map[string]any)
	if p["data_collection"] != "deny" || p["zdr"] != true || p["require_parameters"] != true {
		t.Errorf("provider %v", p)
	}
	msgs := got["messages"].([]any)
	if len(msgs) != 4 || msgs[0].(map[string]any)["role"] != "system" {
		t.Fatalf("messages %v", msgs)
	}
	asst := msgs[2].(map[string]any)
	if asst["content"] != nil || len(asst["tool_calls"].([]any)) != 1 {
		t.Errorf("assistant %v", asst)
	}
	if msgs[3].(map[string]any)["tool_call_id"] != "c0" {
		t.Errorf("tool %v", msgs[3])
	}
	if got["tools"].([]any)[0].(map[string]any)["function"].(map[string]any)["name"] != "run_query" {
		t.Errorf("tools %v", got["tools"])
	}
}

func TestOpenRouterAlwaysDeniesDataCollection(t *testing.T) {
	o := &OpenRouter{ZeroRetention: false}
	r := o.Routing()
	if r["data_collection"] != "deny" {
		t.Errorf("routing %v", r)
	}
	if _, ok := r["zdr"]; ok {
		t.Errorf("zdr sent when off: %v", r)
	}
}

func TestOpenRouterErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
		want   int
	}{
		"no credits":       {402, `{"error":{"code":402,"message":"Insufficient credits"}}`, 402},
		"error in 200":     {200, `{"error":{"code":502,"message":"provider down"}}`, 502},
		"error on choice":  {200, `{"choices":[{"error":{"code":502,"message":"cut off"},"message":{"role":"assistant","content":""}}]}`, 502},
		"not json":         {200, `<html>`, 502},
		"no route":         {503, `{"error":{"code":503,"message":"No available model provider"}}`, 503},
		"empty error body": {500, ``, 500},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.body))
		}))
		_, err := (&OpenRouter{URL: srv.URL}).Reply(context.Background(), "s", nil, nil)
		srv.Close()
		var me *Error
		if !errors.As(err, &me) || me.Status != tc.want || me.Message == "" {
			t.Errorf("%s: %v", name, err)
		}
	}
}
