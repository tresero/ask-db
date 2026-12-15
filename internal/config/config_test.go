package config

import (
	"errors"
	"strings"
	"testing"
)

func files(m map[string]string) func(string) ([]byte, error) {
	return func(p string) ([]byte, error) {
		if v, ok := m[p]; ok {
			return []byte(v), nil
		}
		return nil, errors.New("no file " + p)
	}
}

const good = `{
  "providers": {"openrouter": {"key_file": "openrouter.key"}},
  "apps": {"books": {"api": "http://127.0.0.1:3003/", "provider": "openrouter", "model": "some/model",
                     "notes_file": "/etc/ask-db/books.md", "share_results": true}}
}`

func TestLoad(t *testing.T) {
	c, err := Load("/c.json", files(map[string]string{"/c.json": good, "/creds/openrouter.key": " sk-or-x\n",
		"/etc/ask-db/books.md": "Notes."}), "/creds")
	if err != nil {
		t.Fatal(err)
	}
	a := c.Apps["books"]
	if c.Listen != "127.0.0.1:3010" || c.LogDir != "/var/log/ask-db" || c.LogMonths != 12 {
		t.Errorf("defaults %+v", c)
	}
	if c.Providers["openrouter"].Key != "sk-or-x" || a.API != "http://127.0.0.1:3003" || a.Notes != "Notes." ||
		!a.ZDR() || a.MaxSteps != 6 || a.RowsToModel != 50 || !a.ShareResults || a.Name != "books" {
		t.Errorf("app %+v", a)
	}
}

func TestLoadAllowTraining(t *testing.T) {
	j := strings.Replace(good, `"share_results": true`, `"zero_retention": false, "allow_training": true`, 1)
	c, err := Load("/c.json", files(map[string]string{"/c.json": j, "/creds/openrouter.key": "k",
		"/etc/ask-db/books.md": ""}), "/creds")
	if err != nil {
		t.Fatal(err)
	}
	if a := c.Apps["books"]; !a.AllowTraining || a.ZDR() {
		t.Errorf("app %+v", a)
	}
	c, _ = Load("/c.json", files(map[string]string{"/c.json": good, "/creds/openrouter.key": "k",
		"/etc/ask-db/books.md": ""}), "/creds")
	if c.Apps["books"].AllowTraining {
		t.Error("allow_training is on by default")
	}
}

func TestLoadRefuses(t *testing.T) {
	base := map[string]string{"/creds/openrouter.key": "k", "/etc/ask-db/books.md": ""}
	for name, tc := range map[string]struct{ json, want string }{
		"unknown setting":  {strings.Replace(good, `"share_results": true`, `"allow_trainng": true`, 1), "allow_trainng"},
		"training and zdr": {strings.Replace(good, `"share_results": true`, `"allow_training": true`, 1), "allow_training needs"},
		"unknown provider": {strings.Replace(good, `"openrouter": {`, `"other": {`, 1), "unknown provider"},
		"no model":         {strings.Replace(good, `"some/model"`, `""`, 1), "no model"},
		"bad api":          {strings.Replace(good, `http://127.0.0.1:3003/`, `127.0.0.1:3003`, 1), "api"},
		"bad name":         {strings.Replace(good, `"books": {`, `"Books!": {`, 1), "app name"},
		"no apps":          {`{"providers": {}, "apps": {}}`, "no apps"},
		"provider not set": {strings.Replace(good, `"provider": "openrouter"`, `"provider": "anthropic"`, 1), "isn't set up"},
	} {
		m := map[string]string{"/c.json": tc.json}
		for k, v := range base {
			m[k] = v
		}
		if _, err := Load("/c.json", files(m), "/creds"); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := Load("/c.json", files(map[string]string{"/c.json": good, "/creds/openrouter.key": "  ",
		"/etc/ask-db/books.md": ""}), "/creds"); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Errorf("empty key: %v", err)
	}
}
