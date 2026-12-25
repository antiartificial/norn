package main

import (
	"encoding/json"
	"net/http"

	"norn/v2/api/internal/launchapproval"
	"norn/v2/api/internal/launchreview"
)

func (a launchAPI) inbox(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor, admin, err := a.actor(r)
	if err != nil {
		http.Error(w, "operator required", http.StatusForbidden)
		return
	}
	if !admin {
		http.Error(w, "admin required", http.StatusForbidden)
		return
	}
	owners := make(map[string]struct{}, len(a.cfg.Operators))
	for _, owner := range a.cfg.Operators {
		if operatorID.MatchString(owner) {
			owners[owner] = struct{}{}
		}
	}
	receipts, err := launchapproval.ListPending(r.Context(), a.approvals, owners, actor)
	if err != nil {
		http.Error(w, "launch inbox unavailable", http.StatusServiceUnavailable)
		return
	}
	rows := make([]launchSummary, 0, len(receipts))
	for _, receipt := range receipts {
		if r.Context().Err() != nil {
			return
		}
		review, _, err := launchreview.Load(a.reviews, receipt.Requester, receipt.ReviewID)
		if err != nil || review.ID != receipt.ReviewID || review.Digest != receipt.Digest {
			continue
		}
		intent := review.Scenario.Plan.Intent
		if intent.Environment != "local" {
			continue
		}
		rows = append(rows, launchSummary{

			ReviewID:    review.ID,
			App:         intent.Name,
			Environment: intent.Environment,
			Revision:    intent.Revision,
			Status:      receipt.Status,
			UpdatedAt:   receipt.UpdatedAt,
			Requester:   receipt.Requester,
		})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"reviews": rows})
}
