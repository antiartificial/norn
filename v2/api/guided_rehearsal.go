package main

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"path/filepath"

	"github.com/go-chi/chi/v5"
	"norn/v2/api/internal/launchapproval"
	"norn/v2/api/internal/launchpreflight"
	"norn/v2/api/internal/launchreview"
	"norn/v2/api/internal/launchrun"
)

func (a launchAPI) rehearsal(w http.ResponseWriter, r *http.Request) {
	a.serveRehearsal(w, r, "result")
}

func (a launchAPI) timeline(w http.ResponseWriter, r *http.Request) {
	a.serveRehearsal(w, r, "history")
}

func (a launchAPI) diagnostics(w http.ResponseWriter, r *http.Request) {
	a.serveRehearsal(w, r, "diagnostics")
}
func (a launchAPI) serveRehearsal(w http.ResponseWriter, r *http.Request, view string) {
	w.Header().Set("Cache-Control", "no-store")
	actor, admin, err := a.actor(r)
	if err != nil {
		http.Error(w, "operator required", 403)
		return
	}
	id := chi.URLParam(r, "id")
	if !launchID.MatchString(id) {
		http.NotFound(w, r)
		return
	}
	rec, e := launchapproval.Load(a.approvals, id)
	if e != nil || rec.Status != "rehearsed" || rec.Requester != actor && !(admin && r.Method == "GET" && view != "diagnostics") {
		http.NotFound(w, r)
		return
	}
	load := func(op string) (launchreview.Review, error) { return launchpreflight.Load(a.operations, op) }
	review, e := load(rec.OperationID)
	if e != nil || review.ID != id || review.Digest != rec.Digest {
		http.Error(w, "invalid rehearsal checkpoint", 409)
		return
	}
	lab := launchrun.Lab{Owner: rec.Requester, Operation: rec.OperationID, Review: review, Dir: filepath.Join(a.cfg.StateDir, "journal"), Load: load}
	if view == "history" {
		results, err := lab.History(r.Context(), 100)
		if err != nil {
			http.Error(w, "rehearsal history unavailable", 503)
			return
		}
		if results == nil {
			results = []launchrun.Result{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
		return
	}
	var result launchrun.Result
	if r.Method == http.MethodGet {
		result, err = lab.Latest()
		if err != nil && !errors.Is(err, launchrun.ErrNoRehearsal) {
			http.Error(w, "rehearsal state unavailable", http.StatusServiceUnavailable)
			return
		}
		if err != nil {
			http.NotFound(w, r)
			return
		}
	} else {
		var input struct {
			OperationID string `json:"operationId"`
			Mode        string `json:"mode"`
		}
		media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		decoder.DisallowUnknownFields()
		if media != "application/json" || decoder.Decode(&input) != nil || decoder.Decode(&struct{}{}) != io.EOF || input.OperationID != rec.OperationID {
			http.Error(w, "matching operation required", 400)
			return
		}
		result, err = lab.Run(r.Context(), r.Header.Get("Idempotency-Key"), input.Mode)
		if err != nil {
			http.Error(w, "local rehearsal unavailable; check the mode, operation and retry key", 409)
			return
		}
	}
	if view == "diagnostics" {
		summary, e := launchrun.Diagnostics(result)
		if e != nil {
			http.Error(w, "unverified diagnostic evidence", 409)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(summary)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}
