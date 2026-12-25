package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"regexp"

	"github.com/go-chi/chi/v5"
	"norn/v2/api/handler"
	"norn/v2/api/internal/launchapproval"
	"norn/v2/api/internal/launchpolicy"
	"norn/v2/api/internal/launchpreflight"
	"norn/v2/api/internal/launchreview"
	"norn/v2/api/internal/launchservice"
)

type launchAPI struct {
	cfg                            launchservice.Config
	reviews, approvals, operations string
}

var launchID = regexp.MustCompile("^[a-f0-9]{32}$")
var operatorID = regexp.MustCompile("^[a-z0-9][a-z0-9_-]{0,62}$")

// Bind multiple credentials for one human to the same configured operator.
// A token's subject is a display label and cannot authorize a decision.
func (a launchAPI) actor(r *http.Request) (string, bool, error) {
	identity, err := launchScope(r)
	if err != nil {
		return "", false, err
	}
	principal, _ := handler.AccessPrincipalFromRequest(r)
	actor := a.cfg.Operators[identity]
	if !operatorID.MatchString(actor) {
		return "", false, errors.New("operator unavailable")
	}
	return actor, principal.Allows(handler.ScopeAdmin), nil
}
func (a launchAPI) reviewScope(r *http.Request) (string, error) {
	actor, admin, err := a.actor(r)
	if err != nil {
		return "", err
	}
	if id := chi.URLParam(r, "id"); admin && r.Method == "GET" && launchID.MatchString(id) {
		if rec, e := launchapproval.Load(a.approvals, id); e == nil {
			return rec.Requester, nil
		}
	}
	return actor, nil
}
func writeLaunchReceipt(w http.ResponseWriter, rec launchapproval.Receipt) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(rec)
}
func (a launchAPI) status(w http.ResponseWriter, r *http.Request) {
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
	receipt, err := launchapproval.Load(a.approvals, id)
	if err != nil && !errors.Is(err, launchapproval.ErrNotFound) {
		http.Error(w, "approval state unavailable", http.StatusServiceUnavailable)
		return
	}
	if err != nil || (!admin && receipt.Requester != actor) {
		http.NotFound(w, r)
		return
	}
	writeLaunchReceipt(w, receipt)
}
func (a launchAPI) action(w http.ResponseWriter, r *http.Request) {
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
	key := r.Header.Get("Idempotency-Key")
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if media != "application/json" || len(key) == 0 || len(key) > 200 {
		http.Error(w, "JSON and Idempotency-Key required", 400)
		return
	}
	var body struct {
		Action string `json:"action"`
		Digest string `json:"digest"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	if dec.Decode(&body) != nil || dec.Decode(&struct{}{}) != io.EOF {
		http.Error(w, "invalid launch action", 400)
		return
	}
	owner := actor
	switch body.Action {
	case "request", "submit", "cancel":
	case "approve", "reject":
		if !admin {
			http.Error(w, "admin required", 403)
			return
		}
		existing, e := launchapproval.Load(a.approvals, id)
		if e != nil {
			http.NotFound(w, r)
			return
		}
		owner = existing.Requester
		if owner == actor {
			http.Error(w, "separate decision required", 403)
			return
		}
	default:
		http.Error(w, "unknown action", 400)
		return
	}
	review, req, err := launchreview.Load(a.reviews, owner, id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if review.Digest != body.Digest || review.Scenario.Plan.Intent.Environment != "local" {
		http.Error(w, "requires matching local review", 409)
		return
	}
	validate := func(ctx context.Context) error { return launchpolicy.Recheck(ctx, review, req, a.cfg.Plan) }
	run := func(ctx context.Context) (string, error) {
		return launchpreflight.Rehearse(ctx, a.operations, review, actor)
	}
	receipt, err := launchapproval.Apply(r.Context(), a.approvals, launchapproval.Input{ReviewID: id, Digest: body.Digest, Action: body.Action, Actor: actor, Key: key, Admin: admin}, validate, run)
	if err != nil {
		http.Error(w, "action unavailable; refresh the review and approval status", 409)
		return
	}
	writeLaunchReceipt(w, receipt)
}
