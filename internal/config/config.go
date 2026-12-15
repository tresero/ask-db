// Package config reads ask-db's settings file (JSON). Unknown settings are refused, so a misspelt setting stops the
// service instead of being ignored.
package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
)

// Config is the whole settings file.
type Config struct {
	Listen    string              `json:"listen"`     // default 127.0.0.1:3010
	LogDir    string              `json:"log_dir"`    // default /var/log/ask-db; "-" logs nothing
	LogMonths int                 `json:"log_months"` // months of questions kept, default 12
	Providers map[string]Provider `json:"providers"`  // by kind: "openrouter"
	Apps      map[string]*App     `json:"apps"`       // by name, sent by the web server as X-Ask-App
}

// Provider is a model provider's account.
type Provider struct {
	// KeyFile is the API key: an absolute path, or a systemd credential name (LoadCredential=).
	KeyFile string `json:"key_file"`
	Key     string `json:"-"`
}

// App is one app's settings.
type App struct {
	API           string `json:"api"`            // its PostgREST, e.g. http://127.0.0.1:3003
	Provider      string `json:"provider"`       // a key of Providers
	Model         string `json:"model"`          // the provider's model id
	NotesFile     string `json:"notes_file"`     // what the model should know about the app (Markdown)
	ShareResults  bool   `json:"share_results"`  // may the model see result rows? default false
	ZeroRetention *bool  `json:"zero_retention"` // only zero-data-retention endpoints; default true
	// AllowTraining lets a question use a model whose every host may keep and train on what it's sent. A model with
	// any host that doesn't is still only sent there. Default false; needs zero_retention false.
	AllowTraining bool `json:"allow_training"`
	MaxSteps      int  `json:"max_steps"`     // model turns per question, default 6
	RowsToModel   int  `json:"rows_to_model"` // rows the model sees when sharing, default 50

	Name  string `json:"-"`
	Notes string `json:"-"`
}

// ZDR says whether the app is limited to zero-data-retention endpoints.
func (a *App) ZDR() bool { return a.ZeroRetention == nil || *a.ZeroRetention }

// Kinds are the providers ask-db can talk to.
var Kinds = map[string]bool{"openrouter": true}

var appName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

// Load reads and checks the settings, the API keys and the notes files. credDir is $CREDENTIALS_DIRECTORY.
func Load(path string, readFile func(string) ([]byte, error), credDir string) (*Config, error) {
	b, err := readFile(path)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var c Config
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if c.Listen == "" {
		c.Listen = "127.0.0.1:3010"
	}
	switch c.LogDir {
	case "":
		c.LogDir = "/var/log/ask-db"
	case "-":
		c.LogDir = ""
	}
	if c.LogMonths == 0 {
		c.LogMonths = 12
	}
	if c.LogMonths < 1 {
		return nil, fmt.Errorf("%s: log_months must be 1 or more", path)
	}
	if len(c.Apps) == 0 {
		return nil, fmt.Errorf("%s: no apps", path)
	}
	for kind, p := range c.Providers {
		if !Kinds[kind] {
			return nil, fmt.Errorf("%s: unknown provider %q", path, kind)
		}
		keyPath := p.KeyFile
		if keyPath == "" {
			return nil, fmt.Errorf("%s: provider %s has no key_file", path, kind)
		}
		if !filepath.IsAbs(keyPath) {
			if credDir == "" {
				return nil, fmt.Errorf("%s: provider %s: key_file %q isn't a path and there's no systemd credential directory", path, kind, keyPath)
			}
			keyPath = filepath.Join(credDir, keyPath)
		}
		k, err := readFile(keyPath)
		if err != nil {
			return nil, fmt.Errorf("provider %s key: %w", kind, err)
		}
		if p.Key = strings.TrimSpace(string(k)); p.Key == "" {
			return nil, fmt.Errorf("provider %s: the key file is empty", kind)
		}
		c.Providers[kind] = p
	}
	for name, a := range c.Apps {
		if a == nil {
			return nil, fmt.Errorf("%s: app %q is empty", path, name)
		}
		if !appName.MatchString(name) {
			return nil, fmt.Errorf("%s: app name %q: use lowercase letters, digits and dashes", path, name)
		}
		a.Name = name
		u, err := url.Parse(a.API)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, fmt.Errorf("%s: app %s: api %q isn't an http(s) address", path, name, a.API)
		}
		a.API = strings.TrimRight(a.API, "/")
		if _, ok := c.Providers[a.Provider]; !ok {
			return nil, fmt.Errorf("%s: app %s: provider %q isn't set up", path, name, a.Provider)
		}
		if strings.TrimSpace(a.Model) == "" {
			return nil, fmt.Errorf("%s: app %s: no model", path, name)
		}
		if a.AllowTraining && a.ZDR() {
			return nil, fmt.Errorf("%s: app %s: allow_training needs \"zero_retention\": false", path, name)
		}
		if a.MaxSteps == 0 {
			a.MaxSteps = 6
		}
		if a.RowsToModel == 0 {
			a.RowsToModel = 50
		}
		if a.MaxSteps < 1 || a.MaxSteps > 20 || a.RowsToModel < 1 || a.RowsToModel > 1000 {
			return nil, fmt.Errorf("%s: app %s: max_steps is 1 to 20, rows_to_model 1 to 1000", path, name)
		}
		if a.NotesFile != "" {
			n, err := readFile(a.NotesFile)
			if err != nil {
				return nil, fmt.Errorf("app %s notes: %w", name, err)
			}
			a.Notes = string(n)
		}
	}
	return &c, nil
}
