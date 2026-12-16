// Package pgrest calls an app's ask_schema, ask_notes and ask_run functions through its PostgREST API, with the
// token of the person asking. ask-db holds no database credentials: what they can see is the app's decision.
package pgrest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
)

// Client is one app's PostgREST API.
type Client struct {
	Base string // e.g. http://127.0.0.1:3003
	HTTP *http.Client
}

// Error is PostgREST's error reply. Code is a Postgres SQLSTATE or a PGRST code.
type Error struct {
	Status  int    `json:"-"`
	Code    string `json:"code"`
	Message string `json:"message"`
	Details string `json:"details"`
	Hint    string `json:"hint"`
}

func (e *Error) Error() string {
	s := e.Message
	if e.Details != "" {
		s += " (" + e.Details + ")"
	}
	if e.Hint != "" {
		s += " Hint: " + e.Hint
	}
	return s
}

// SignIn is true when PostgREST refused the token itself.
func (e *Error) SignIn() bool { return e.Status == http.StatusUnauthorized }

// Column is one column of a table or view.
type Column struct {
	Name    string `json:"name"`
	Type    string `json:"type"`
	Comment string `json:"comment"`
}

// Table is a table or view the person can read.
type Table struct {
	Name    string   `json:"name"`
	Kind    string   `json:"kind"`
	Comment string   `json:"comment"`
	Columns []Column `json:"columns"`
}

// Result is a query's rows, each cell as JSON.
type Result struct {
	Columns   []string            `json:"columns"`
	Rows      [][]json.RawMessage `json:"rows"`
	Truncated bool                `json:"truncated"`
}

// Schema returns the tables and views the token's holder can read.
func (c *Client) Schema(ctx context.Context, token string) ([]Table, error) {
	var out []Table
	return out, c.call(ctx, token, "ask_schema", struct{}{}, &out)
}

// Notes returns the corrections the app's people wrote for the model (ask_notes), oldest first. An app without
// ask_notes has none.
func (c *Client) Notes(ctx context.Context, token string) ([]string, error) {
	var out []string
	err := c.call(ctx, token, "ask_notes", struct{}{}, &out)
	var e *Error
	if errors.As(err, &e) && e.Status == http.StatusNotFound {
		return nil, nil
	}
	return out, err
}

// Run runs one read-only query, with values for its {{name}} placeholders.
func (c *Client) Run(ctx context.Context, token, query string, settings map[string]any) (*Result, error) {
	if settings == nil {
		settings = map[string]any{}
	}
	var out Result
	if err := c.call(ctx, token, "ask_run", map[string]any{"query": query, "settings": settings}, &out); err != nil {
		return nil, err
	}
	if out.Columns == nil {
		out.Columns = []string{}
	}
	if out.Rows == nil {
		out.Rows = [][]json.RawMessage{}
	}
	return &out, nil
}

func (c *Client) call(ctx context.Context, token, fn string, args, out any) error {
	body, err := json.Marshal(args)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Base+"/rpc/"+fn, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	client := c.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		e := &Error{Status: resp.StatusCode}
		if json.Unmarshal(raw, e) != nil || e.Message == "" {
			e.Message = http.StatusText(resp.StatusCode)
		}
		return e
	}
	return json.Unmarshal(raw, out)
}
