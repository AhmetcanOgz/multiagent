// Package web orchestrator'ın durumunu tarayıcıda canlı bir "ofis" olarak gösterir (salt okunur).
package web

import (
	_ "embed"
	"encoding/json"
	"net/http"

	"github.com/AhmetcanOgz/multiagent/internal/orchestrator"
)

//go:embed office.html
var page []byte

// State sayfanın periyodik olarak çektiği anlık durum.
type State struct {
	orchestrator.Snapshot
	WorkDir string
	Log     []orchestrator.LogEntry
}

func Handler(o *orchestrator.Orchestrator, workDir string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/state", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(State{Snapshot: o.Snapshot(), WorkDir: workDir, Log: o.Log.Tail(60)})
	})
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(page)
	})
	return mux
}
