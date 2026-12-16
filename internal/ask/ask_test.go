package ask

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tresero/ask-db/internal/costlog"
	"github.com/tresero/ask-db/internal/model"
	"github.com/tresero/ask-db/internal/pgrest"
)

// fakeModel plays back replies and keeps what it was sent.
type fakeModel struct {
	replies []model.Reply
	system  string
	seen    [][]model.Message
	ids     []string // the model ids asked for
}

func (f *fakeModel) Reply(_ context.Context, system string, msgs []model.Message, _ []model.Tool) (model.Reply, error) {
	f.system = system
	f.seen = append(f.seen, append([]model.Message(nil), msgs...))
	if len(f.replies) == 0 {
		return model.Reply{Text: "out of replies"}, nil
	}
	r := f.replies[0]
	f.replies = f.replies[1:]
	return r, nil
}

// toolText is every tool result the model was sent, joined.
func (f *fakeModel) toolText() string {
	var b strings.Builder
	for _, m := range f.seen[len(f.seen)-1] {
		if m.Role == "tool" {
			b.WriteString(m.Text + "\n")
		}
	}
	return b.String()
}

func call(sql string) model.Reply {
	args, _ := json.Marshal(map[string]any{"sql": sql, "settings": map[string]any{"months": 6}})
	return model.Reply{Calls: []model.Call{{ID: "c-" + sql, Name: "run_query", Args: args}}, Usage: model.Usage{InTokens: 10, Cost: 0.01}}
}

func done(text string) model.Reply {
	return model.Reply{Text: text, Usage: model.Usage{OutTokens: 5, Cost: 0.002}}
}

// fakeAPI is PostgREST: token "expired" is refused; queries containing "bad" or "data" fail.
func fakeAPI(t *testing.T) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") == "Bearer expired" {
			w.WriteHeader(401)
			_, _ = w.Write([]byte(`{"code":"PGRST303","message":"JWT expired"}`))
			return
		}
		switch r.URL.Path {
		case "/rpc/ask_schema":
			_, _ = w.Write([]byte(`[{"name":"book","kind":"view","comment":"One row per book.",
				"columns":[{"name":"title","type":"text","comment":"The title."},{"name":"id","type":"bigint","comment":null}]}]`))
		case "/rpc/ask_notes":
			_, _ = w.Write([]byte(`["Refunds are negative.", " ", "A client is a customer.\nNot a contact."]`))
		case "/rpc/ask_run":
			var in struct {
				Query    string         `json:"query"`
				Settings map[string]any `json:"settings"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			switch {
			case strings.Contains(in.Query, "bad"):
				w.WriteHeader(400)
				_, _ = w.Write([]byte(`{"code":"42703","message":"column \"bad\" does not exist"}`))
			case strings.Contains(in.Query, "data"):
				w.WriteHeader(400)
				_, _ = w.Write([]byte(`{"code":"22P02","message":"invalid input syntax for type integer: \"Jane Secret\""}`))
			default:
				_, _ = w.Write([]byte(`{"columns":["Book","Income"],"rows":[["Jane Secret",12.5],["Other",3]],"truncated":false}`))
			}
		default:
			w.WriteHeader(404)
		}
	}))
}

func newApp(t *testing.T, m *fakeModel, share bool) (*Service, *App, func()) {
	api := fakeAPI(t)
	app := &App{Name: "books", Model: func(id string) model.Model { m.ids = append(m.ids, id); return m },
		DefaultModel: "some/model", API: &pgrest.Client{Base: api.URL},
		Models: func(context.Context) ([]model.Info, error) {
			return []model.Info{{ID: "some/model"}, {ID: "free/one:free", Name: "Free one"}}, nil
		},
		Notes: "Money is in USD.", ShareResults: share, MaxSteps: 4, RowsToModel: 50}
	return &Service{Apps: map[string]*App{"books": app}}, app, api.Close
}

func TestAskSharedResults(t *testing.T) {
	m := &fakeModel{replies: []model.Reply{call("select good"), done("Two books earned money.")}}
	svc, app, stop := newApp(t, m, true)
	defer stop()
	ans, sp, err := svc.Ask(context.Background(), app, "some/model", "tok", "Which books earned money?")
	if err != nil {
		t.Fatal(err)
	}
	if ans.Answer != "Two books earned money." || ans.Query != "select good" || len(ans.Rows) != 2 ||
		ans.Columns[0] != "Book" || ans.Settings["months"] != float64(6) {
		t.Errorf("answer %+v", ans)
	}
	if sp.Queries != 1 || sp.InTokens != 10 || sp.OutTokens != 5 || math.Abs(ans.Cost-0.012) > 1e-9 {
		t.Errorf("spend %+v cost %v", sp, ans.Cost)
	}
	for _, want := range []string{"Money is in USD.", "## book (view)", "One row per book.", "- title (text): The title.",
		"- id (bigint)\n", "up to 50 rows", "# Corrections", "- Refunds are negative.\n- A client is a customer.\n  Not a contact."} {
		if !strings.Contains(m.system, want) {
			t.Errorf("system prompt lacks %q", want)
		}
	}
	if !strings.Contains(m.toolText(), "Jane Secret") {
		t.Errorf("shared results not sent: %s", m.toolText())
	}
}

func TestAskResultsStayHome(t *testing.T) {
	m := &fakeModel{replies: []model.Reply{call("select data"), call("select bad"), call("select good"), done("The table lists books.")}}
	svc, app, stop := newApp(t, m, false)
	defer stop()
	ans, _, err := svc.Ask(context.Background(), app, "some/model", "tok", "Who?")
	if err != nil {
		t.Fatal(err)
	}
	if len(ans.Rows) != 2 {
		t.Errorf("the person still gets the rows: %+v", ans)
	}
	sent := m.toolText()
	if strings.Contains(sent, "Jane") || strings.Contains(sent, "12.5") {
		t.Errorf("data reached the model: %s", sent)
	}
	if !strings.Contains(sent, `column \"bad\" does not exist`) || !strings.Contains(sent, "SQLSTATE 22P02") ||
		!strings.Contains(sent, `"row_count":2`) {
		t.Errorf("tool results: %s", sent)
	}
	if !strings.Contains(m.system, "You never see the rows") {
		t.Error("system prompt doesn't say rows stay home")
	}
}

func TestAskNoWorkingQuery(t *testing.T) {
	m := &fakeModel{replies: []model.Reply{call("select bad"), call("select bad"), call("select bad"), call("select bad")}}
	svc, app, stop := newApp(t, m, true)
	defer stop()
	if _, _, err := svc.Ask(context.Background(), app, "some/model", "tok", "q"); err == nil {
		t.Fatal("answered")
	} else if _, ok := err.(*NoAnswer); !ok {
		t.Fatalf("error %v", err)
	}
}

func token(email string) string {
	enc := base64.RawURLEncoding.EncodeToString
	return enc([]byte(`{"alg":"HS256"}`)) + "." + enc([]byte(`{"email":"`+email+`"}`)) + ".sig"
}

func post(svc *Service, app, auth, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/ask", strings.NewReader(body))
	if app != "" {
		req.Header.Set("X-Ask-App", app)
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	rec := httptest.NewRecorder()
	svc.Handler().ServeHTTP(rec, req)
	return rec
}

func TestHandler(t *testing.T) {
	m := &fakeModel{replies: []model.Reply{call("select good"), done("Done.")}}
	svc, _, stop := newApp(t, m, true)
	defer stop()
	dir := t.TempDir()
	svc.Log = &costlog.Log{Dir: dir, Months: 12}

	for name, tc := range map[string]struct {
		app, auth, body string
		want            int
	}{
		"unknown app": {"music", "Bearer tok", `{"question":"q"}`, 404},
		"no app":      {"", "Bearer tok", `{"question":"q"}`, 404},
		"no token":    {"books", "", `{"question":"q"}`, 401},
		"not json":    {"books", "Bearer tok", `question`, 400},
		"empty":       {"books", "Bearer tok", `{"question":"  "}`, 400},
		"too long":    {"books", "Bearer tok", `{"question":"` + strings.Repeat("x", 2001) + `"}`, 400},
		"expired":     {"books", "Bearer expired", `{"question":"q"}`, 401},
	} {
		if rec := post(svc, tc.app, tc.auth, tc.body); rec.Code != tc.want {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("refused requests were logged: %v", entries)
	}

	rec := post(svc, "books", "Bearer "+token("ann@example.org"), `{"question":"Which books?"}`)
	if rec.Code != 200 {
		t.Fatalf("ok: %d %s", rec.Code, rec.Body)
	}
	var ans Answer
	if err := json.Unmarshal(rec.Body.Bytes(), &ans); err != nil || ans.Answer != "Done." || len(ans.Rows) != 2 {
		t.Errorf("reply %s", rec.Body)
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if len(files) != 1 {
		t.Fatalf("log files %v", files)
	}
	b, _ := os.ReadFile(files[0])
	var e costlog.Entry
	if err := json.Unmarshal(b, &e); err != nil || e.User != "ann@example.org" || e.Question != "Which books?" ||
		e.Queries != 1 || !e.OK || e.Model != "some/model" {
		t.Errorf("log %s", b)
	}

	m.replies = []model.Reply{call("select good"), done("Done.")}
	rec = post(svc, "books", "Bearer "+token("ann@example.org"), `{"question":"Which books?","model":"free/one:free"}`)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"model":"free/one:free"`) || m.ids[len(m.ids)-1] != "free/one:free" {
		t.Errorf("picked model: %d %s %v", rec.Code, rec.Body, m.ids)
	}
	b, _ = os.ReadFile(files[0])
	if !strings.Contains(string(b), `"model":"free/one:free"`) {
		t.Errorf("log doesn't name the picked model: %s", b)
	}
	if rec = post(svc, "books", "Bearer tok", `{"question":"q","model":"trains/on-data"}`); rec.Code != 400 {
		t.Errorf("unlisted model: %d %s", rec.Code, rec.Body)
	}

	req := httptest.NewRequest(http.MethodGet, "/ask/models", nil)
	req.Header.Set("X-Ask-App", "books")
	mrec := httptest.NewRecorder()
	svc.Handler().ServeHTTP(mrec, req)
	if mrec.Code != 200 || !strings.Contains(mrec.Body.String(), `"default":"some/model"`) ||
		!strings.Contains(mrec.Body.String(), `"free/one:free"`) {
		t.Errorf("models: %d %s", mrec.Code, mrec.Body)
	}

	m.replies = []model.Reply{done("Those tables don't hold that.")}
	rec = post(svc, "books", "Bearer tok", `{"question":"Weather?"}`)
	if rec.Code != 422 || !strings.Contains(rec.Body.String(), "don't hold that") {
		t.Errorf("no answer: %d %s", rec.Code, rec.Body)
	}
}

func TestCorrectionsKeepTheNewest(t *testing.T) {
	old := strings.Repeat("o", maxCorrections-10)
	got := corrections([]string{old, "  ", "first new", "second new"})
	if len(got) != 2 || got[0] != "first new" || got[1] != "second new" {
		t.Errorf("kept %q", got)
	}
	if got := corrections([]string{"a", "b"}); len(got) != 2 || got[0] != "a" {
		t.Errorf("kept %q", got)
	}
	if got := corrections(nil); got != nil {
		t.Errorf("none: %q", got)
	}
}
