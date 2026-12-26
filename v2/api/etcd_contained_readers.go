package main

import (
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"net/http"
	"norn/v2/api/etcdstore"
	"norn/v2/api/handler"
	"strings"
)

const (
	journalSubject   = "fleet-contained-review-journal:qualification"
	authoritySubject = "fleet-contained-review-authority:qualification"
	readerMarker     = "held-readers-v1\n"
)

func validReaderSet(ids map[string]string) bool {
	if len(ids) != 3 && len(ids) != 5 {
		return false
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id == "" || seen[id] {
			return false
		}
		seen[id] = true
	}
	for _, subject := range []string{"fleet-contained-review-verifier:qualification", "fleet-contained-review-operator:qualification", "fleet-contained-review-collector:qualification"} {
		if ids[subject] == "" {
			return false
		}
	}
	return len(ids) == 3 || (ids[journalSubject] != "" && ids[authoritySubject] != "" && ids[journalSubject] != ids[authoritySubject])
}

// Machine readers have no directory, issuer, review publication or mutation
// access. Both can check the exact operation and target, but only one reads
// the current nonce-bound reservation.
func allowedReaderRequest(r *http.Request, subject string) bool {
	if subject != journalSubject && subject != authoritySubject {
		return true
	}
	if r.Method != "GET" || r.URL.RawQuery != "" || r.URL.ForceQuery || r.URL.RawPath != "" || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
		return false
	}
	const prefix = "/api/v1/fleet/"
	path, ok := strings.CutPrefix(r.URL.Path, prefix+"lifecycle/contained/operations/")
	if !ok {
		return false
	}
	id, action, ok := strings.Cut(path, "/")
	return ok && validHeldID(id) && (action == "reader-operation" || action == "reader-target" || (action == "start-history" && subject == journalSubject) || ((action == "held-reservation" || action == "reader-window") && subject == authoritySubject))
}

func validHeldID(id string) bool {
	parsed, err := uuid.Parse(id)
	return err == nil && parsed.String() == id && parsed.Version() == 4 && parsed.Variant() == uuid.RFC4122
}

// The journal never receives the authority receipt. Neither role needs
// the full operation or any host, provider or actor metadata.
func heldProjection(reader *etcdstore.ContainedHeldReader) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		p, ok := handler.AccessPrincipalFromRequest(r)
		id := chi.URLParam(r, "operationID")
		if !ok || (p.Subject != journalSubject && p.Subject != authoritySubject) || !allowedReaderRequest(r, p.Subject) {
			handler.WriteControlProblem(w, r, 403, "contained_scope_required", "verified isolated reader required")
			return
		}
		if strings.HasSuffix(r.URL.Path, "/reader-window") {
			if p.Subject != authoritySubject || reader.ObservePending(r.Context(), id) != nil {
				handler.WriteControlProblem(w, r, 409, "reader_window_unavailable", "pending observation unavailable")
				return
			}
			writeEtcdSourceJSON(w, 200, map[string]any{"operationId": id, "authorizesApply": false, "releasesFence": false, "schemaVersion": "norn.contained-pending-observation/v1"})
			return
		}
		b, receipt, err := reader.Read(r.Context(), id)
		if err != nil {
			handler.WriteControlProblem(w, r, 409, "held_reservation_unconfirmed", "current held attempt unavailable")
			return
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/reader-operation"):
			writeEtcdSourceJSON(w, 200, map[string]any{"schemaVersion": "norn.fleet-lifecycle-operation/v1", "id": b.OperationID, "targetId": b.TargetID, "sourceCommit": b.SourceCommit, "plan": map[string]string{"digest": b.PlanDigest}, "approvalChallenge": map[string]string{"bindingSha256": b.ChallengeSHA256}})
		case strings.HasSuffix(r.URL.Path, "/reader-target"):
			writeEtcdSourceJSON(w, 200, map[string]string{"targetId": b.TargetID, "provider": "none", "providerAccount": "isolated-loopback", "stateBackend": b.StateBackend})
		case strings.HasSuffix(r.URL.Path, "/held-reservation") && p.Subject == authoritySubject:
			writeEtcdSourceJSON(w, 200, receipt)
		default:
			handler.WriteControlProblem(w, r, 403, "contained_scope_required", "verified isolated reader required")
		}
	}
}
