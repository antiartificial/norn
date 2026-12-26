package handler

import (
	"context"
	"net/http"
	"time"

	"norn/v2/api/etcdstore"
)

// Distinct verifier identities cannot select their own review or observe
// the other queue. Only the managed operator may select a decision run.
type reviewAccess struct {
	verify func(*http.Request) bool
	target func(http.ResponseWriter, *http.Request, any, string) bool
}

var providerReviewAccess = reviewAccess{lifecycleApprovalReviewVerifier, requireGenericLifecycleReviewTarget}

func containedReviewVerifier(r *http.Request) bool {
	p, ok := AccessPrincipalFromRequest(r)
	return ok && p.Source == AccessPrincipalSourceManagedToken && !p.Legacy && p.CI == nil && p.DeviceID == "" &&
		p.Subject == "fleet-contained-review-verifier:qualification" && p.TokenID != "" && len(p.Scopes) == 1 &&
		p.Scopes[0] == ScopeFleetContainedReviewVerify && time.Now().Before(p.ExpiresAt)
}

func requireContainedTarget(w http.ResponseWriter, r *http.Request, state any, id string) bool {
	s, ok := state.(*etcdstore.V3OperationStore)
	if !ok || s == nil || s.CheckContainedReviewScope(r.Context(), id) != nil {
		WriteControlProblem(w, r, http.StatusForbidden, "contained_review_target_forbidden", "verified isolated review scope required")
		return false
	}
	return true
}

var containedReviewAccess = reviewAccess{containedReviewVerifier, requireContainedTarget}

func FleetContainedApprovalReview(s *etcdstore.V3OperationStore) http.HandlerFunc {
	return withContainedAttestation(lifecycleApprovalReview(s, containedReviewAccess))
}
func FleetContainedApprovalDenial(s *etcdstore.V3OperationStore) http.HandlerFunc {
	return withContainedAttestation(lifecycleApprovalDenial(s, containedReviewAccess))
}

type reviewPage func(context.Context, string) ([]etcdstore.LifecycleApprovalReviewSelection, string, error)

func FleetContainedReviewQueue(s *etcdstore.V3OperationStore) http.HandlerFunc {
	var page reviewPage
	if s != nil {
		page = s.ListContainedReviewSelections
	}
	return lifecycleReviewQueue(page, containedReviewVerifier, "norn.contained-lifecycle-review-queue/v1")
}

type containedSelector struct{ *etcdstore.V3OperationStore }

func (s containedSelector) SelectLifecycleApprovalReview(ctx context.Context, id string, run, replaces uint64, actor string) (etcdstore.LifecycleApprovalReviewSelection, bool, error) {
	return s.SelectContainedReview(ctx, id, run, replaces, actor)
}

func FleetContainedReviewSelection(s *etcdstore.V3OperationStore) http.HandlerFunc {
	return FleetLifecycleApprovalReviewSelection(containedSelector{s})
}

func withContainedAttestation(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			values := r.Header.Values("X-Norn-Contained-Review")
			if len(values) == 1 && len(values[0]) <= 220 {
				r = r.WithContext(etcdstore.WithContainedReviewAttestation(r.Context(), values[0]))
			}
		}
		next(w, r)
	}
}
