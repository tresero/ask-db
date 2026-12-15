package model

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// OpenRouter's public lists: every model, and the endpoints that keep no data (zero data retention).
const (
	OpenRouterModelsURL = "https://openrouter.ai/api/v1/models"
	OpenRouterZDRURL    = "https://openrouter.ai/api/v1/endpoints/zdr"
)

// Info is a model someone can pick for a question.
type Info struct {
	ID      string  `json:"id"`
	Name    string  `json:"name"`
	In      float64 `json:"in"`  // US dollars per million tokens sent
	Out     float64 `json:"out"` // US dollars per million tokens written
	Context int     `json:"context"`
	// ZDR: at least one endpoint keeps no data and can run tools.
	ZDR bool `json:"zdr"`
	// Trains: every host OpenRouter has for it may keep and train on what it's sent (see Catalog.CheckTraining).
	Trains bool `json:"trains"`
}

// Catalog lists the models that can answer questions: those that can call tools, without the batch variants
// (too slow to wait for) or OpenRouter's own routers (no fixed price). It's read from OpenRouter's public lists
// (no key) and kept an hour; when OpenRouter can't be reached, the last list stays in use.
//
// The list is for choosing. It isn't what keeps data safe: every request still carries data_collection "deny" (unless
// the app allows training and no host meets it), and zdr when the app asks for it, so OpenRouter refuses any
// endpoint that doesn't meet them.
type Catalog struct {
	ModelsURL, ZDRURL string // OpenRouter's when empty
	HTTP              *http.Client
	MaxAge            time.Duration // an hour when 0
	Now               func() time.Time

	// Key is an OpenRouter key, for CheckTraining; ChatURL is OpenRouterURL when empty.
	Key, ChatURL string

	mu     sync.Mutex
	list   []Info
	at     time.Time
	params map[string][]string   // each model's supported parameters, from the last list
	trains map[string]trainCheck // what CheckTraining found, by model id
}

type trainCheck struct {
	trains bool
	at     time.Time
}

// Models returns the list, fetching it when it's older than MaxAge.
func (c *Catalog) Models(ctx context.Context) ([]Info, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	maxAge := c.MaxAge
	if maxAge == 0 {
		maxAge = time.Hour
	}
	if c.list == nil || now().Sub(c.at) >= maxAge {
		list, params, err := c.fetch(ctx)
		if err != nil && c.list == nil {
			return nil, err
		}
		if err == nil {
			c.list, c.params, c.at = list, params, now()
		}
	}
	out := make([]Info, len(c.list))
	copy(out, c.list)
	for i := range out {
		out[i].Trains = c.trains[out[i].ID].trains
	}
	return out, nil
}

type orModel struct {
	ID                  string   `json:"id"`
	CanonicalSlug       string   `json:"canonical_slug"`
	Name                string   `json:"name"`
	ContextLength       int      `json:"context_length"`
	SupportedParameters []string `json:"supported_parameters"`
	Pricing             struct {
		Prompt     string `json:"prompt"`
		Completion string `json:"completion"`
	} `json:"pricing"`
}

type orEndpoint struct {
	ModelID             string   `json:"model_id"`
	SupportedParameters []string `json:"supported_parameters"`
}

func has(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func (c *Catalog) fetch(ctx context.Context) ([]Info, map[string][]string, error) {
	modelsURL, zdrURL := c.ModelsURL, c.ZDRURL
	if modelsURL == "" {
		modelsURL = OpenRouterModelsURL
	}
	if zdrURL == "" {
		zdrURL = OpenRouterZDRURL
	}
	var models struct{ Data []orModel }
	if err := c.get(ctx, modelsURL, &models); err != nil {
		return nil, nil, err
	}
	var zdr struct{ Data []orEndpoint }
	if err := c.get(ctx, zdrURL, &zdr); err != nil {
		return nil, nil, err
	}
	zdrTools := map[string]bool{}
	for _, e := range zdr.Data {
		if has(e.SupportedParameters, "tools") {
			zdrTools[e.ModelID] = true
		}
	}
	list, params := []Info{}, map[string][]string{}
	for _, m := range models.Data {
		if !has(m.SupportedParameters, "tools") || strings.HasSuffix(m.ID, ":batch") || strings.HasPrefix(m.ID, "openrouter/") {
			continue
		}
		in, err1 := strconv.ParseFloat(m.Pricing.Prompt, 64)
		out, err2 := strconv.ParseFloat(m.Pricing.Completion, 64)
		if err1 != nil || err2 != nil || in < 0 || out < 0 {
			continue
		}
		list = append(list, Info{ID: m.ID, Name: m.Name, In: in * 1e6, Out: out * 1e6, Context: m.ContextLength,
			ZDR: zdrTools[m.ID] || (m.CanonicalSlug != "" && zdrTools[m.CanonicalSlug])})
		params[m.ID] = m.SupportedParameters
	}
	if len(list) == 0 {
		return nil, nil, fmt.Errorf("OpenRouter listed no models that can run queries")
	}
	sort.Slice(list, func(i, j int) bool { return strings.ToLower(list[i].Name) < strings.ToLower(list[j].Name) })
	return list, params, nil
}

// unsupported are request parameters some models can't take, each with a value to send. CheckTraining asks for one
// the model doesn't list, so OpenRouter refuses the request before any model runs.
var unsupported = []struct {
	name  string
	value any
}{{"logprobs", true}, {"top_logprobs", 2}, {"min_p", 0.1}, {"top_a", 0.1}, {"logit_bias", map[string]int{"1": 1}},
	{"verbosity", "low"}, {"web_search_options", map[string]any{}}}

// TrainingRecheck is how long what CheckTraining found about a model is kept.
const TrainingRecheck = 24 * time.Hour

// CheckTraining finds the models whose every host may keep and train on what it's sent. OpenRouter's lists don't
// say, but its router does: a request that refuses such hosts (data_collection "deny") and asks for a parameter the
// model doesn't take is refused at "Filter by Data Policy" when no host is left, and at "Filter by Parameters" when
// one is. Either way no model runs, so it costs nothing. Each model is checked once a day; one that can't be checked
// (OpenRouter busy, say) is tried again next time. Needs Key.
func (c *Catalog) CheckTraining(ctx context.Context) error {
	if c.Key == "" {
		return nil
	}
	list, err := c.Models(ctx)
	if err != nil {
		return err
	}
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	c.mu.Lock()
	todo := map[string][]string{}
	for _, m := range list {
		if t, ok := c.trains[m.ID]; !ok || now().Sub(t.at) >= TrainingRecheck {
			todo[m.ID] = c.params[m.ID]
		}
	}
	c.mu.Unlock()

	ids := make(chan string)
	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for id := range ids {
				trains, ok := c.probe(ctx, id, todo[id])
				if !ok {
					continue
				}
				c.mu.Lock()
				if c.trains == nil {
					c.trains = map[string]trainCheck{}
				}
				c.trains[id] = trainCheck{trains: trains, at: now()}
				c.mu.Unlock()
			}
		}()
	}
	for id := range todo {
		select {
		case ids <- id:
		case <-ctx.Done():
		}
	}
	close(ids)
	wg.Wait()
	return ctx.Err()
}

// probe asks OpenRouter whether model id has a host that doesn't train. ok is false when the answer isn't clear.
func (c *Catalog) probe(ctx context.Context, id string, params []string) (trains, ok bool) {
	body := map[string]any{"model": id, "max_tokens": 1,
		"messages": []map[string]string{{"role": "user", "content": "x"}},
		"provider": map[string]any{"data_collection": "deny", "require_parameters": true}}
	found := false
	for _, u := range unsupported {
		if !has(params, u.name) {
			body[u.name], found = u.value, true
			break
		}
	}
	if !found {
		return false, false
	}
	b, err := json.Marshal(body)
	if err != nil {
		return false, false
	}
	url := c.ChatURL
	if url == "" {
		url = OpenRouterURL
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		return false, false
	}
	req.Header.Set("Authorization", "Bearer "+c.Key)
	req.Header.Set("Content-Type", "application/json")
	client := c.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return false, false
	}
	defer resp.Body.Close()
	var out struct{ Error *orError }
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out) != nil || out.Error == nil {
		return false, false
	}
	switch out.Error.Metadata.FailedRoutingStep {
	case DataPolicyStep:
		return true, true
	case "Filter by Parameters":
		return false, true
	}
	return false, false
}

// WatchTraining runs CheckTraining now and then every hour, until ctx ends.
func (c *Catalog) WatchTraining(ctx context.Context) {
	for {
		if err := c.CheckTraining(ctx); err != nil && ctx.Err() == nil {
			log.Printf("checking which models train: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Hour):
		}
	}
}

func (c *Catalog) get(ctx context.Context, url string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	client := c.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("can't reach OpenRouter's model list: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("OpenRouter's model list: %s", resp.Status)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(v); err != nil {
		return fmt.Errorf("OpenRouter's model list isn't JSON: %w", err)
	}
	return nil
}
