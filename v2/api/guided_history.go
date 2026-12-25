package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"norn/v2/api/internal/launchrun"
	"path/filepath"

	"norn/v2/api/internal/launchapproval"
	"norn/v2/api/internal/launchreview"
)

// Only return summary fields. Source files and generated specs remain on the
// individual review endpoint, and administrators get no cross-owner listing.
type launchSummary struct {
	Requester       string `json:"requester,omitempty"`
	RehearsalStatus string `json:"rehearsalStatus,omitempty"`
	ActiveRevision  string `json:"activeRevision,omitempty"`
	ObservedAt      string `json:"observedAt,omitempty"`
	ReviewID        string `json:"reviewId"`
	App             string `json:"app"`
	Environment     string `json:"environment"`
	Revision        string `json:"revision"`
	Status          string `json:"status"`
	UpdatedAt       string `json:"updatedAt,omitempty"`
	OperationID     string `json:"operationId,omitempty"`
}

func (a launchAPI) history(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	owner, _, err := a.actor(r)
	if err != nil {
		http.Error(w, "operator required", 403)
		return
	}
	reviews, err := launchreview.List(a.reviews, owner)
	if err != nil {
		http.Error(w, "review history unavailable", 503)
		return
	}
	rows := make([]launchSummary, 0, len(reviews))
	for _, v := range reviews {
		if r.Context().Err() != nil {
			return
		}
		intent := v.Scenario.Plan.Intent
		row := launchSummary{ReviewID: v.ID, App: intent.Name, Environment: intent.Environment, Revision: intent.Revision, Status: "draft"}
		receipt, e := launchapproval.Load(a.approvals, v.ID)
		switch {
		case errors.Is(e, launchapproval.ErrNotFound):
		case e != nil || receipt.Requester != owner || receipt.Digest != v.Digest || receipt.ReviewID != v.ID:
			row.Status = "unavailable"
		default:
			row.Status = receipt.Status
			row.UpdatedAt = receipt.UpdatedAt
			row.OperationID = receipt.OperationID
			row.Requester = receipt.Requester
			if receipt.Status == "rehearsed" {
				lab := launchrun.Lab{Owner: owner, Operation: receipt.OperationID, Review: v, Dir: filepath.Join(a.cfg.StateDir, "journal")}
				result, err := lab.Latest()
				if err == nil {
					row.RehearsalStatus = result.Status
					row.ActiveRevision = result.ActiveRevision
					row.ObservedAt = result.UpdatedAt
				} else if !errors.Is(err, launchrun.ErrNoRehearsal) {
					row.Status = "unavailable"
				}
			}
		}
		rows = append(rows, row)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"reviews": rows})
}
