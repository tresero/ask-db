// ask-db: plain-English questions to apps' databases. The logic is in internal/ask; this wires up the settings,
// the models and the listener.
package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/tresero/ask-db/internal/ask"
	"github.com/tresero/ask-db/internal/config"
	"github.com/tresero/ask-db/internal/costlog"
	"github.com/tresero/ask-db/internal/model"
	"github.com/tresero/ask-db/internal/pgrest"
)

func main() {
	log.SetFlags(0)
	path := flag.String("config", "/etc/ask-db/config.json", "settings file")
	flag.Parse()
	cfg, err := config.Load(*path, os.ReadFile, os.Getenv("CREDENTIALS_DIRECTORY"))
	if err != nil {
		log.Fatal(err)
	}

	modelHTTP := &http.Client{Timeout: 150 * time.Second}
	apiHTTP := &http.Client{Timeout: 60 * time.Second}
	svc := &ask.Service{Apps: map[string]*ask.App{}, Log: &costlog.Log{Dir: cfg.LogDir, Months: cfg.LogMonths}}
	// The OpenRouter key lets the catalog find the models that only have hosts that train (none run, no cost).
	catalog := &model.Catalog{HTTP: &http.Client{Timeout: 30 * time.Second}, Key: cfg.Providers["openrouter"].Key}
	for name, a := range cfg.Apps {
		app := &ask.App{Name: name, DefaultModel: a.Model, API: &pgrest.Client{Base: a.API, HTTP: apiHTTP},
			Notes: a.Notes, ShareResults: a.ShareResults, MaxSteps: a.MaxSteps, RowsToModel: a.RowsToModel}
		switch a.Provider {
		case "openrouter":
			key, zdr, training := cfg.Providers[a.Provider].Key, a.ZDR(), a.AllowTraining
			app.Model = func(id string) model.Model {
				return &model.OpenRouter{Key: key, Model: id, ZeroRetention: zdr, AllowTraining: training, HTTP: modelHTTP}
			}
			// The models this app can use: with zero retention, those with such an endpoint; without training,
			// not those whose every host trains (OpenRouter would refuse them).
			app.Models = func(ctx context.Context) ([]model.Info, error) {
				all, err := catalog.Models(ctx)
				if err != nil {
					return nil, err
				}
				list := []model.Info{}
				for _, m := range all {
					if (!zdr || m.ZDR) && (training || !m.Trains) {
						list = append(list, m)
					}
				}
				return list, nil
			}
		default:
			log.Fatalf("app %s: provider %s isn't supported", name, a.Provider)
		}
		svc.Apps[name] = app
		results := "stay on the server"
		if a.ShareResults {
			results = "shared with the model"
		}
		log.Printf("app %s: %s via %s (zero retention %v, training allowed %v), results %s", name, a.Model,
			a.Provider, a.ZDR(), a.AllowTraining, results)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go catalog.WatchTraining(ctx)
	srv := &http.Server{Addr: cfg.Listen, Handler: svc.Handler(), ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: 30 * time.Second, WriteTimeout: 4 * time.Minute, IdleTimeout: 60 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	log.Printf("ask-db listening on %s", cfg.Listen)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}
