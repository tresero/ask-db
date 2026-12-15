package model

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

// OpenRouterURL is OpenRouter's chat completions endpoint.
const OpenRouterURL = "https://openrouter.ai/api/v1/chat/completions"

// OpenRouter is a model reached through OpenRouter (https://openrouter.ai).
//
// Every request first refuses providers that collect or train on data (data_collection "deny"). Only when
// OpenRouter answers that no host of the model meets that, and AllowTraining is on, is it sent again allowing them:
// so a model with any host that doesn't train is never sent to one that does. ZeroRetention also limits routing to
// zero-data-retention endpoints.
type OpenRouter struct {
	URL           string // OpenRouterURL when empty (tests point it elsewhere)
	Key           string
	Model         string // an OpenRouter model id
	ZeroRetention bool
	AllowTraining bool
	HTTP          *http.Client
}

type orToolFunc struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

type orTool struct {
	Type     string     `json:"type"`
	Function orToolFunc `json:"function"`
}

type orCallFunc struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type orCall struct {
	ID       string     `json:"id"`
	Type     string     `json:"type"`
	Function orCallFunc `json:"function"`
}

type orMessage struct {
	Role       string   `json:"role"`
	Content    *string  `json:"content"`
	ToolCalls  []orCall `json:"tool_calls,omitempty"`
	ToolCallID string   `json:"tool_call_id,omitempty"`
}

type orError struct {
	Code     any    `json:"code"`
	Message  string `json:"message"`
	Metadata struct {
		// FailedRoutingStep names the filter that left no host, e.g. "Filter by Data Policy".
		FailedRoutingStep string `json:"failed_routing_step"`
		// Raw is the host's own error, when OpenRouter passes one on (a string, or sometimes an object).
		Raw json.RawMessage `json:"raw"`
	} `json:"metadata"`
}

// DataPolicyStep is OpenRouter's routing step that drops hosts that keep or train on data.
const DataPolicyStep = "Filter by Data Policy"

type orRequest struct {
	Model     string         `json:"model"`
	Messages  []orMessage    `json:"messages"`
	Tools     []orTool       `json:"tools,omitempty"`
	Provider  map[string]any `json:"provider"`
	MaxTokens int            `json:"max_tokens"`
}

type orResponse struct {
	Choices []struct {
		Message orMessage `json:"message"`
		Error   *orError  `json:"error"`
	} `json:"choices"`
	Usage struct {
		PromptTokens     int     `json:"prompt_tokens"`
		CompletionTokens int     `json:"completion_tokens"`
		Cost             float64 `json:"cost"`
	} `json:"usage"`
	Error *orError `json:"error"`
}

// Routing is the provider-routing object every request carries.
func (o *OpenRouter) Routing() map[string]any {
	r := map[string]any{"data_collection": "deny", "require_parameters": true}
	if o.ZeroRetention {
		r["zdr"] = true
	}
	return r
}

// Reply sends the conversation and returns the model's turn.
func (o *OpenRouter) Reply(ctx context.Context, system string, msgs []Message, tools []Tool) (Reply, error) {
	req := orRequest{Model: o.Model, Provider: o.Routing(), MaxTokens: 16000}
	req.Messages = append(req.Messages, orMessage{Role: "system", Content: &system})
	for _, m := range msgs {
		text := m.Text
		om := orMessage{Role: m.Role, Content: &text, ToolCallID: m.CallID}
		if m.Role == "assistant" && text == "" && len(m.Calls) > 0 {
			om.Content = nil
		}
		for _, c := range m.Calls {
			om.ToolCalls = append(om.ToolCalls, orCall{ID: c.ID, Type: "function",
				Function: orCallFunc{Name: c.Name, Arguments: string(c.Args)}})
		}
		req.Messages = append(req.Messages, om)
	}
	for _, t := range tools {
		req.Tools = append(req.Tools, orTool{Type: "function",
			Function: orToolFunc{Name: t.Name, Description: t.Description, Parameters: t.Schema}})
	}
	out, step, err := o.send(ctx, req)
	if err != nil && o.AllowTraining && step == DataPolicyStep {
		req.Provider["data_collection"] = "allow"
		out, _, err = o.send(ctx, req)
	}
	if err != nil {
		return Reply{}, err
	}
	msg := out.Choices[0].Message
	r := Reply{Usage: Usage{InTokens: out.Usage.PromptTokens, OutTokens: out.Usage.CompletionTokens, Cost: out.Usage.Cost}}
	if msg.Content != nil {
		r.Text = *msg.Content
	}
	for _, c := range msg.ToolCalls {
		r.Calls = append(r.Calls, Call{ID: c.ID, Name: c.Function.Name, Args: json.RawMessage(c.Function.Arguments)})
	}
	return r, nil
}

// send posts one request. On a refusal, step is OpenRouter's failed routing step, if it named one.
func (o *OpenRouter) send(ctx context.Context, req orRequest) (out orResponse, step string, err error) {
	body, err := json.Marshal(req)
	if err != nil {
		return out, "", err
	}
	url := o.URL
	if url == "" {
		url = OpenRouterURL
	}
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return out, "", err
	}
	hr.Header.Set("Authorization", "Bearer "+o.Key)
	hr.Header.Set("Content-Type", "application/json")
	client := o.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(hr)
	if err != nil {
		if ctx.Err() != nil {
			return out, "", ctx.Err()
		}
		return out, "", &Error{Message: "can't reach OpenRouter: " + err.Error()}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return out, "", &Error{Status: resp.StatusCode, Message: "OpenRouter's reply was cut off"}
	}
	jerr := json.Unmarshal(raw, &out)
	if resp.StatusCode != http.StatusOK {
		msg := http.StatusText(resp.StatusCode)
		if jerr == nil && out.Error != nil {
			step = out.Error.Metadata.FailedRoutingStep
			if out.Error.Message != "" {
				msg = out.Error.Message
			}
			// "Provider returned error" says nothing: the host's own words are in metadata.raw.
			var raw string
			if json.Unmarshal(out.Error.Metadata.Raw, &raw) == nil && strings.TrimSpace(raw) != "" {
				msg = strings.TrimSpace(raw)
			}
		}
		if resp.StatusCode == http.StatusTooManyRequests {
			msg = o.Model + " is busy at its host (rate-limited), which is common for free models: try again in a " +
				"minute, or pick another model. (" + msg + ")"
		}
		return out, step, &Error{Status: resp.StatusCode, Message: msg}
	}
	// Errors during generation can come back with HTTP 200, at the top or on the choice.
	switch {
	case jerr != nil:
		return out, "", &Error{Status: http.StatusBadGateway, Message: "OpenRouter's reply isn't JSON"}
	case out.Error != nil:
		return out, "", &Error{Status: http.StatusBadGateway, Message: out.Error.Message}
	case len(out.Choices) == 0:
		return out, "", &Error{Status: http.StatusBadGateway, Message: "OpenRouter sent no reply"}
	case out.Choices[0].Error != nil:
		return out, "", &Error{Status: http.StatusBadGateway, Message: out.Choices[0].Error.Message}
	}
	return out, "", nil
}
