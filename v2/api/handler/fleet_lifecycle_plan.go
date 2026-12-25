package handler

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"norn/v2/api/etcdstore"
	"norn/v2/api/fleet/operator"
)

type LifecyclePlanVerifierStore interface {
	RecordVerifiedLifecyclePlan(context.Context, string, uint64, operator.Plan, operator.LifecyclePlanReview) (operator.Operation, error)
	ReadLifecyclePlanReview(context.Context, string) (operator.LifecyclePlanReview, error)
	GetFleetLifecycleIntent(context.Context, string) (operator.Operation, error)
	ReadLifecyclePlanVerification(context.Context, string) (etcdstore.LifecyclePlanVerificationView, error)
}

func lifecyclePlanVerifier(r *http.Request) bool {
	p, ok := AccessPrincipalFromRequest(r)
	return ok && p.Source == AccessPrincipalSourceManagedToken && !p.Legacy && p.CI == nil && p.DeviceID == "" &&
		p.Subject == "fleet-lifecycle-plan-verifier:work-staging" && p.TokenID != "" && len(p.Scopes) == 1 &&
		p.Scopes[0] == ScopeFleetLifecyclePlanVerify && !p.ExpiresAt.IsZero() && time.Now().Before(p.ExpiresAt)
}

// LifecyclePlan accepts independently verified plan material as an inert,
// signed review. Neither method records approval or authorizes execution.
func LifecyclePlan(state LifecyclePlanVerifierStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !lifecyclePlanVerifier(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "fleet_lifecycle_plan_verifier_required", "a dedicated lifecycle plan verifier credential is required")
			return
		}
		id := chi.URLParam(r, "operationID")
		if uuid.Validate(id) != nil || len(r.URL.Query()) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_fleet_lifecycle_plan", "an exact operation ID is required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_lifecycle_unavailable", "plan authority unavailable")
			return
		}
		if r.Method == http.MethodGet {
			if r.ContentLength != 0 {
				WriteControlProblem(w, r, http.StatusBadRequest, "invalid_fleet_lifecycle_plan", "readback has no body")
				return
			}
			op, err := state.GetFleetLifecycleIntent(r.Context(), id)
			if errors.Is(err, etcdstore.ErrNotFound) {
				WriteControlProblem(w, r, http.StatusNotFound, "fleet_lifecycle_plan_not_found", "operation not found")
				return
			}
			if err != nil {
				WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_lifecycle_unavailable", "operation could not be verified")
				return
			}
			if op.Action == operator.ReconcileExternal || op.Phase != operator.Planned || op.Plan == nil {
				WriteControlProblem(w, r, http.StatusNotFound, "fleet_lifecycle_plan_not_found", "no lifecycle review is recorded")
				return
			}
			review, err := state.ReadLifecyclePlanReview(r.Context(), id)
			if err != nil {
				WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_lifecycle_unavailable", "review could not be verified")
				return
			}
			preventSensitiveResponseCaching(w)
			writeJSON(w, map[string]any{"operation": op, "review": review, "authorizesApply": false, "independentApprovalRequired": true})
			return
		}
		var input struct {
			ExpectedRevision uint64                        `json:"expectedRevision"`
			Plan             operator.Plan                 `json:"plan"`
			Review           *operator.LifecyclePlanReview `json:"review"`
		}
		if err := decodeControlJSON(w, r, &input); err != nil || input.ExpectedRevision == 0 || input.Review == nil {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_fleet_lifecycle_plan", "exact plan, review and revision are required")
			return
		}
		verification, err := state.ReadLifecyclePlanVerification(r.Context(), id)
		principal, _ := AccessPrincipalFromRequest(r)
		if err != nil || verification.Status != "dispatch_unconfirmed" || verification.Claim == nil || verification.Claim.ClaimedBy != principal.TokenID || verification.Claim.AttemptID != input.Review.VerificationAttemptID || verification.Request.PlanRunID != input.Review.PlanRunID {
			WriteControlProblem(w, r, http.StatusConflict, "fleet_lifecycle_plan_claim_required", "a matching verifier claim is required; inspect the operation")
			return
		}
		op, err := state.RecordVerifiedLifecyclePlan(r.Context(), id, input.ExpectedRevision, input.Plan, *input.Review)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_fleet_lifecycle_plan", "plan or review is invalid")
			return
		}
		if errors.Is(err, etcdstore.ErrNotFound) {
			WriteControlProblem(w, r, http.StatusNotFound, "fleet_lifecycle_plan_not_found", "operation not found")
			return
		}
		if errors.Is(err, etcdstore.ErrLifecycleIntentConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "fleet_lifecycle_plan_conflict", "operation, revision or account differs")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_lifecycle_plan_unconfirmed", "plan may be recorded; inspect readback")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSONStatus(w, http.StatusCreated, map[string]any{"operation": op, "review": *input.Review, "authorizesApply": false, "independentApprovalRequired": true})
	}
}
