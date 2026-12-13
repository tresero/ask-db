package model

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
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
}

// Catalog lists the models that can answer questions: those that can call tools, without the batch variants
// (too slow to wait for) or OpenRouter's own routers (no fixed price). It's read from OpenRouter's public lists
// (no key) and kept an hour; when OpenRouter can't be reached, the last list stays in use.
//
// The list is for choosing. It isn't what keeps data safe: every request still carries data_collection "deny",
// and zdr when the app asks for it, so OpenRouter refuses any endpoint that doesn't meet them.
type Catalog struct {
	ModelsURL, ZDRURL string // OpenRouter's when empty
	HTTP              *http.Client
	MaxAge            time.Duration // an hour when 0
	Now               func() time.Time

	mu   sync.Mutex
	list []Info
	at   time.Time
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
	if c.list != nil && now().Sub(c.at) < maxAge {
		return c.list, nil
	}
	list, err := c.fetch(ctx)
	if err != nil {
		if c.list != nil {
			return c.list, nil
		}
		return nil, err
	}
	c.list, c.at = list, now()
	return list, nil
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

func (c *Catalog) fetch(ctx context.Context) ([]Info, error) {
	modelsURL, zdrURL := c.ModelsURL, c.ZDRURL
	if modelsURL == "" {
		modelsURL = OpenRouterModelsURL
	}
	if zdrURL == "" {
		zdrURL = OpenRouterZDRURL
	}
	var models struct{ Data []orModel }
	if err := c.get(ctx, modelsURL, &models); err != nil {
		return nil, err
	}
	var zdr struct{ Data []orEndpoint }
	if err := c.get(ctx, zdrURL, &zdr); err != nil {
		return nil, err
	}
	zdrTools := map[string]bool{}
	for _, e := range zdr.Data {
		if has(e.SupportedParameters, "tools") {
			zdrTools[e.ModelID] = true
		}
	}
	list := []Info{}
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
	}
	if len(list) == 0 {
		return nil, fmt.Errorf("OpenRouter listed no models that can run queries")
	}
	sort.Slice(list, func(i, j int) bool { return strings.ToLower(list[i].Name) < strings.ToLower(list[j].Name) })
	return list, nil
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
