// Package ask answers one question: it gives the model the app's tables and its people's corrections, runs the queries it writes through the
// app's API as the person asking, and returns the last query that worked with its rows.
//
//	POST /ask         X-Ask-App: <app> (set by the web server)   Authorization: Bearer <the person's token>
//	                  {"question": "...", "model": "<optional: an id from /ask/models>"}
//	GET  /ask/models  X-Ask-App: <app>: the models a question can use, and the default
//	GET  /health
package ask

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/tresero/ask-db/internal/costlog"
	"github.com/tresero/ask-db/internal/model"
	"github.com/tresero/ask-db/internal/pgrest"
)

const (
	maxQuestion = 2000
	maxBody     = 16 << 10
	askTimeout  = 3 * time.Minute
)

// App is one app ask-db serves.
type App struct {
	Name string
	// Model gives the model with this id; DefaultModel is used when a question names none.
	Model        func(id string) model.Model
	DefaultModel string
	// Models lists the models a question may name (for this app: zero-retention ones when it asks for that).
	// Nil allows only the default.
	Models       func(ctx context.Context) ([]model.Info, error)
	API          *pgrest.Client
	Notes        string
	ShareResults bool
	MaxSteps     int
	RowsToModel  int
}

// Service answers questions for its apps.
type Service struct {
	Apps map[string]*App
	Log  *costlog.Log
}

// Answer is what the Ask page gets.
type Answer struct {
	Answer    string              `json:"answer"`
	Query     string              `json:"query"`
	Settings  map[string]any      `json:"settings"`
	Columns   []string            `json:"columns"`
	Rows      [][]json.RawMessage `json:"rows"`
	Truncated bool                `json:"truncated"`
	Cost      float64             `json:"cost"`
	Model     string              `json:"model"`
}

// Spend is what a question cost.
type Spend struct {
	InTokens, OutTokens, Queries int
	Cost                         float64
}

func (s *Spend) add(u model.Usage) {
	s.InTokens += u.InTokens
	s.OutTokens += u.OutTokens
	s.Cost += u.Cost
}

// ErrSignIn means the app refused the person's token.
var ErrSignIn = errors.New("sign in again")

// NoAnswer means the model found no query that worked; Text is what it said.
type NoAnswer struct{ Text string }

func (e *NoAnswer) Error() string { return "no query worked" }

// Ask answers one question with the model given by its id.
func (s *Service) Ask(ctx context.Context, app *App, modelID, token, question string) (*Answer, Spend, error) {
	m := app.Model(modelID)
	var sp Spend
	tables, err := app.API.Schema(ctx, token)
	if err != nil {
		var pe *pgrest.Error
		if errors.As(err, &pe) && pe.SignIn() {
			return nil, sp, ErrSignIn
		}
		return nil, sp, fmt.Errorf("the database isn't ready for questions: %w", err)
	}
	notes, err := app.API.Notes(ctx, token)
	if err != nil {
		log.Printf("corrections for %s: %v", app.Name, err)
		notes = nil
	}
	system := systemPrompt(app, tables, notes)
	msgs := []model.Message{{Role: "user", Text: question}}
	var last *Answer
	text := ""
	for range app.MaxSteps {
		r, err := m.Reply(ctx, system, msgs, []model.Tool{runQuery})
		sp.add(r.Usage)
		if err != nil {
			return nil, sp, err
		}
		text = r.Text
		if len(r.Calls) == 0 {
			break
		}
		msgs = append(msgs, model.Message{Role: "assistant", Text: r.Text, Calls: r.Calls})
		for _, c := range r.Calls {
			out, ans, err := s.run(ctx, app, token, c, &sp)
			if err != nil {
				return nil, sp, err
			}
			if ans != nil {
				last = ans
			}
			msgs = append(msgs, model.Message{Role: "tool", CallID: c.ID, Text: out})
		}
		text = ""
	}
	if last == nil {
		return nil, sp, &NoAnswer{Text: strings.TrimSpace(text)}
	}
	last.Answer = strings.TrimSpace(text)
	last.Cost = sp.Cost
	last.Model = modelID
	return last, sp, nil
}

// run runs one tool call. It returns what the model sees, and the answer when the query worked.
func (s *Service) run(ctx context.Context, app *App, token string, c model.Call, sp *Spend) (string, *Answer, error) {
	if c.Name != runQuery.Name {
		return toolError("There's no tool called " + c.Name + "."), nil, nil
	}
	var args struct {
		SQL      string         `json:"sql"`
		Settings map[string]any `json:"settings"`
	}
	if err := json.Unmarshal(c.Args, &args); err != nil || strings.TrimSpace(args.SQL) == "" {
		return toolError(`run_query needs {"sql": "..."}.`), nil, nil
	}
	sp.Queries++
	res, err := app.API.Run(ctx, token, args.SQL, args.Settings)
	if err != nil {
		var pe *pgrest.Error
		if !errors.As(err, &pe) {
			return "", nil, fmt.Errorf("the database didn't answer: %w", err)
		}
		if pe.SignIn() {
			return "", nil, ErrSignIn
		}
		return toolError(queryError(pe, app.ShareResults)), nil, nil
	}
	if args.Settings == nil {
		args.Settings = map[string]any{}
	}
	return toolResult(res, app), &Answer{Query: args.SQL, Settings: args.Settings, Columns: res.Columns,
		Rows: res.Rows, Truncated: res.Truncated}, nil
}

// Handler serves /ask and /health.
func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	mux.HandleFunc("POST /ask", s.handleAsk)
	mux.HandleFunc("GET /ask/models", s.handleModels)
	return mux
}

func (s *Service) handleAsk(w http.ResponseWriter, r *http.Request) {
	app := s.Apps[r.Header.Get("X-Ask-App")]
	if app == nil {
		reply(w, http.StatusNotFound, map[string]any{"error": "ask-db isn't set up for this site."})
		return
	}
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || strings.TrimSpace(token) == "" {
		reply(w, http.StatusUnauthorized, map[string]any{"error": "Sign in first."})
		return
	}
	var in struct {
		Question string `json:"question"`
		Model    string `json:"model"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&in); err != nil {
		reply(w, http.StatusBadRequest, map[string]any{"error": `Send {"question": "..."}.`})
		return
	}
	q := strings.TrimSpace(in.Question)
	if q == "" || utf8.RuneCountInString(q) > maxQuestion {
		reply(w, http.StatusBadRequest, map[string]any{"error": fmt.Sprintf("Ask a question of up to %d characters.", maxQuestion)})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), askTimeout)
	defer cancel()
	modelID := strings.TrimSpace(in.Model)
	if modelID == "" {
		modelID = app.DefaultModel
	}
	if modelID != app.DefaultModel {
		if app.Models == nil {
			reply(w, http.StatusBadRequest, map[string]any{"error": "This site uses one model only."})
			return
		}
		list, err := app.Models(ctx)
		if err != nil {
			log.Printf("models for %s: %v", app.Name, err)
			reply(w, http.StatusBadGateway, map[string]any{"error": "Can't get the list of models right now: try the default."})
			return
		}
		if !listed(list, modelID) {
			reply(w, http.StatusBadRequest, map[string]any{"error": "That model can't answer questions here: pick one from the list."})
			return
		}
	}
	ans, sp, err := s.Ask(ctx, app, modelID, token, q)
	if !errors.Is(err, ErrSignIn) {
		entry := costlog.Entry{App: app.Name, User: tokenUser(token), Question: q, Model: modelID,
			Queries: sp.Queries, InTokens: sp.InTokens, OutTokens: sp.OutTokens, Cost: sp.Cost, OK: err == nil}
		if err != nil {
			entry.Error = err.Error()
		}
		if lerr := s.Log.Write(entry); lerr != nil {
			log.Printf("cost log: %v", lerr)
		}
	}
	var noAnswer *NoAnswer
	var modelErr *model.Error
	switch {
	case err == nil:
		reply(w, http.StatusOK, ans)
	case errors.Is(err, ErrSignIn):
		reply(w, http.StatusUnauthorized, map[string]any{"error": "Your sign-in has run out: sign in again."})
	case errors.As(err, &noAnswer):
		reply(w, http.StatusUnprocessableEntity, map[string]any{
			"error": "No answer: the AI didn't find a query that works.", "answer": noAnswer.Text, "cost": sp.Cost})
	case errors.Is(err, context.DeadlineExceeded):
		reply(w, http.StatusGatewayTimeout, map[string]any{"error": "That took too long. Try a simpler question."})
	case errors.As(err, &modelErr):
		reply(w, http.StatusBadGateway, map[string]any{"error": "The AI service failed: " + modelErr.Message})
	default:
		log.Printf("ask %s: %v", app.Name, err)
		reply(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
	}
}

// handleModels lists the models a question can name. They come from OpenRouter's public lists, so no sign-in is
// needed to see them.
func (s *Service) handleModels(w http.ResponseWriter, r *http.Request) {
	app := s.Apps[r.Header.Get("X-Ask-App")]
	if app == nil {
		reply(w, http.StatusNotFound, map[string]any{"error": "ask-db isn't set up for this site."})
		return
	}
	list := []model.Info{}
	if app.Models != nil {
		var err error
		if list, err = app.Models(r.Context()); err != nil {
			log.Printf("models for %s: %v", app.Name, err)
			reply(w, http.StatusBadGateway, map[string]any{"error": "Can't get the list of models right now.",
				"default": app.DefaultModel})
			return
		}
	}
	reply(w, http.StatusOK, map[string]any{"default": app.DefaultModel, "models": list})
}

func listed(list []model.Info, id string) bool {
	for _, m := range list {
		if m.ID == id {
			return true
		}
	}
	return false
}

func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// tokenUser reads who asked from the token, for the log. The app's API has already checked the token by the time
// anything is logged.
func tokenUser(token string) string {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var c struct {
		Email string `json:"email"`
		Sub   string `json:"sub"`
	}
	if json.Unmarshal(payload, &c) != nil {
		return ""
	}
	if c.Email != "" {
		return c.Email
	}
	return c.Sub
}
