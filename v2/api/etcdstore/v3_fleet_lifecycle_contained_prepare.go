package etcdstore

import (
	"context"
	"time"

	"github.com/google/uuid"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/internal/containedreview"
	"norn/v2/api/store"
)

const containedGatewaySHA256 = "350a80ec0e7f94a8c3825bce3a2c7076b839b531e4724e57eb2847373182bfae"

// PrepareLocalAttempt reserves the contained lane once and returns an inert,
// provider-free grant. Any uncertainty after reservation requires observation,
// never a retry.
func (s *V3OperationStore) PrepareLocalAttempt(ctx context.Context, id, planSHA string) (ContainedAttempt, string, ReviewedLifecycleReservation, error) {
	var attempt ContainedAttempt
	var reservation ReviewedLifecycleReservation
	if s == nil || !canonicalContainedID(id) || !lifecycleSHA.MatchString(planSHA) ||
		!containedreview.ValidPin(s.containedReviewPin) {
		return attempt, "", reservation, operator.ErrInvalid
	}
	if err := s.CheckContainedReviewScope(ctx, id); err != nil {
		return attempt, "", reservation, err
	}
	op, err := s.GetFleetLifecycleIntent(ctx, id)
	if err != nil {
		return attempt, "", reservation, err
	}
	if op.Plan == nil || op.Plan.Digest != planSHA {
		return attempt, "", reservation, ErrLifecycleReservationConflict
	}

	reservation, err = s.reserveContainedFence(ctx, id)
	if err != nil {
		return attempt, "", ReviewedLifecycleReservation{}, err
	}
	fail := func(err error) (ContainedAttempt, string, ReviewedLifecycleReservation, error) {
		if err == nil {
			err = ErrLifecycleReservationConflict
		}
		return ContainedAttempt{}, "", ReviewedLifecycleReservation{}, &store.AcceptanceIndeterminateError{Err: err}
	}

	verified, err := s.ReadReviewedLifecycleReservation(ctx, id)
	if err != nil || verified != reservation || verified.PlanDigest != planSHA {
		return fail(err)
	}
	binding, err := s.readContainedLifecycleBinding(ctx, id)
	if err != nil || binding.PlanDigest != planSHA || binding.OperationID != id || binding.FenceGeneration != verified.FenceGeneration ||
		binding.AuthorityEpoch != verified.AuthorityEpoch {
		return fail(err)
	}

	attempt = ContainedAttempt{
		Binding:           binding,
		InvocationID:      uuid.NewString(),
		ExecutorID:        uuid.NewString(),
		GatewayGeneration: 1,
		GatewayHolder:     uuid.NewString(),
		GatewaySHA256:     containedGatewaySHA256,
		ExpiresAt:         time.Now().UTC().Truncate(time.Microsecond).Add(45 * time.Second),
	}
	attempt.PreflightSHA256, err = attempt.preflightDigest()
	if err != nil {
		return fail(err)
	}
	grant, err := attempt.grantDigest()
	if err != nil {
		return fail(err)
	}
	return attempt, grant, verified, nil
}
