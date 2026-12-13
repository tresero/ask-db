// Package model talks to the language models that write ask-db's queries. A conversation is kept in one neutral
// form (Message); each provider turns it into its own API's form.
package model

import (
	"context"
	"encoding/json"
	"fmt"
)

// Message is one turn of a conversation.
type Message struct {
	Role   string // "user", "assistant" or "tool"
	Text   string
	Calls  []Call // assistant: the tools it asked to run
	CallID string // tool: the call this answers
}

// Call is the model asking to run a tool.
type Call struct {
	ID   string
	Name string
	Args json.RawMessage
}

// Tool is a tool the model may call, with a JSON Schema for its arguments.
type Tool struct {
	Name        string
	Description string
	Schema      json.RawMessage
}

// Usage is what one reply cost.
type Usage struct {
	InTokens  int
	OutTokens int
	Cost      float64 // US dollars, as the provider reports it
}

// Reply is the model's turn: text, tool calls, or both.
type Reply struct {
	Text  string
	Calls []Call
	Usage Usage
}

// Model is a provider with a model chosen.
type Model interface {
	Reply(ctx context.Context, system string, msgs []Message, tools []Tool) (Reply, error)
}

// Error is a provider's failure or refusal. Message is safe to show to the person asking.
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string {
	if e.Status == 0 {
		return e.Message
	}
	return fmt.Sprintf("%s (HTTP %d)", e.Message, e.Status)
}
