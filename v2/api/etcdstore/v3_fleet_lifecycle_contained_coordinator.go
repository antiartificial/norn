package etcdstore

import (
	"context"
	"path/filepath"
	"time"

	"github.com/jackc/pgx/v5"
	"norn/v2/api/internal/containedinspector"
	"norn/v2/api/internal/containedreview"
	"norn/v2/api/store"
)

// CoordinateLocalStart is installed only by the local contained
// installer. The two connections are preconnected, role-separated handles to
// the same private database; operation data can never select either endpoint.
// A returned history is evidence only and neither authorizes an apply nor
// releases a fence.
func (s *V3OperationStore) CoordinateLocalStart(ctx context.Context, attempt ContainedAttempt, inspector, starter *pgx.Conn) (ContainedHistory, error) {
	var zero ContainedHistory
	grantHash, grantErr := attempt.grantDigest()
	if grantErr != nil || !attempt.ValidLocalGrant(grantHash, time.Now()) {
		return zero, ErrLifecycleReservationConflict
	}
	if s == nil || !containedreview.ValidPin(s.containedReviewPin) || !validContainedCoordinatorConnections(inspector, starter) {
		return zero, containedinspector.ErrUnavailable
	}
	inspectorDatabase, err := verifyContainedCoordinatorRole(ctx, inspector, "inspector")
	if err != nil {
		return zero, containedinspector.ErrUnavailable
	}
	starterDatabase, err := verifyContainedCoordinatorRole(ctx, starter, "starter")
	if err != nil || starterDatabase != inspectorDatabase {
		return zero, containedinspector.ErrUnavailable
	}

	id := attempt.Binding.OperationID
	binding, err := s.readContainedLifecycleBinding(ctx, id)
	if err != nil || binding != attempt.Binding {
		return zero, ErrLifecycleReservationConflict
	}
	inspection := localContainedInspection(inspector, attempt.ExecutorID, attempt.PreflightSHA256)
	admission, err := s.recordContainedPhase(ctx, id, containedAdmissionSchema, attempt, inspection)
	if err != nil {
		return zero, err
	}
	start, err := s.recordContainedPhase(ctx, id, containedStartSchema, attempt, inspection)
	if err != nil {
		return zero, err
	}

	// Read the signed receipts again immediately before the one-shot effect.
	// Neither a caller-supplied receipt nor supplemental local evidence can
	// substitute for these store-authenticated records.
	verifiedAdmission, err := s.readContainedPhase(ctx, id, containedAdmissionSchema)
	if err != nil || verifiedAdmission != admission {
		return zero, ErrLifecycleReservationConflict
	}
	verifiedStart, err := s.readContainedPhase(ctx, id, containedStartSchema)
	if err != nil || verifiedStart != start || verifiedStart.Attempt != attempt || !time.Now().Before(attempt.ExpiresAt) {
		return zero, ErrLifecycleReservationConflict
	}
	binding, err = s.readContainedLifecycleBinding(ctx, id)
	if err != nil || binding != attempt.Binding {
		return zero, ErrLifecycleReservationConflict
	}

	grant := attempt.inspectorGrant(start.GrantSHA256)
	if !time.Now().Before(attempt.ExpiresAt) {
		return zero, ErrLifecycleReservationConflict
	}
	writeCtx, cancel := context.WithDeadline(ctx, attempt.ExpiresAt)
	defer cancel()
	// Reject a late start, including one delayed on the control row lock.
	// A lost commit acknowledgement is never retried.
	err = pgx.BeginTxFunc(writeCtx, starter, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		tag, execErr := tx.Exec(writeCtx, "SELECT contained_start.record($1::uuid,$2,$3,$4,$5,0) WHERE clock_timestamp() < $6::timestamptz", grant.OperationID, grant.TargetID, grant.Generation, grant.Holder, grant.SHA256, attempt.ExpiresAt)
		if execErr != nil {
			return execErr
		}
		if tag.RowsAffected() != 1 {
			return ErrLifecycleReservationConflict
		}
		var timely bool
		if e := tx.QueryRow(writeCtx, "SELECT clock_timestamp() < $1::timestamptz", attempt.ExpiresAt).Scan(&timely); e != nil {
			return e
		}
		if !timely || !time.Now().Before(attempt.ExpiresAt) {
			return ErrLifecycleReservationConflict
		}
		return nil
	})
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	actual, err := containedinspector.Read(ctx, inspector, grant, true)
	if err != nil || actual.StartedAt.Before(start.RecordedAt) || !actual.StartedAt.Before(attempt.ExpiresAt) || actual.AdmittedAt != start.Gateway.AdmittedAt || actual.ExpiresAt != start.Gateway.ExpiresAt {
		return zero, &store.AcceptanceIndeterminateError{Err: ErrLifecycleReservationConflict}
	}
	observed, err := s.recordContainedPhase(ctx, id, containedObservedSchema, attempt, inspection)
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	history, err := s.ReadContainedHistory(ctx, id)
	if err != nil || observed.Gateway.StartedAt != actual.StartedAt || history.Start == nil || history.Observed == nil || *history.Start != start || *history.Observed != observed {
		if err == nil {
			err = ErrLifecycleReservationConflict
		}
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	return history, nil
}

func verifyContainedCoordinatorRole(ctx context.Context, conn *pgx.Conn, role string) (string, error) {
	var database string
	var exact, private bool
	err := conn.QueryRow(ctx, `SELECT session_user=$1 AND current_user=$1 AND current_role=$1,current_database(),inet_server_addr() IS NULL`, role).
		Scan(&exact, &database, &private)
	if err != nil || !exact || !private || database == "" {
		return "", containedinspector.ErrUnavailable
	}
	return database, nil
}

func validContainedCoordinatorConnections(inspector, starter *pgx.Conn) bool {
	if inspector == nil || starter == nil || inspector == starter || inspector.IsClosed() || starter.IsClosed() ||
		inspector.PgConn() == starter.PgConn() || inspector.PgConn().TxStatus() != 'I' || starter.PgConn().TxStatus() != 'I' {
		return false
	}
	i, st := inspector.Config(), starter.Config()
	if i.User != "inspector" || st.User != "starter" || i.Database == "" || i.Database != st.Database || i.Port != st.Port ||
		!filepath.IsAbs(i.Host) || !filepath.IsAbs(st.Host) || filepath.Clean(i.Host) != filepath.Clean(st.Host) {
		return false
	}
	if inspector.PgConn().Conn() == nil || starter.PgConn().Conn() == nil ||
		inspector.PgConn().Conn().RemoteAddr() == nil || starter.PgConn().Conn().RemoteAddr() == nil {
		return false
	}
	return inspector.PgConn().Conn().RemoteAddr().String() == starter.PgConn().Conn().RemoteAddr().String() && inspector.PgConn().Conn().RemoteAddr().Network() == "unix" && starter.PgConn().Conn().RemoteAddr().Network() == "unix"
}

// ValidLocalGrant checks the canonical preflight and short-lived grant.
// The authenticated binding and live SQL witness are checked independently.
func (a ContainedAttempt) ValidLocalGrant(grant string, now time.Time) bool {
	digest, err := a.preflightDigest()
	if err != nil || a.PreflightSHA256 != digest || a.ExpiresAt.Location() != time.UTC || a.ExpiresAt.Nanosecond()%1000 != 0 {
		return false
	}
	expected, err := a.grantDigest()
	if err != nil || grant != expected {
		return false
	}
	binding, err := a.Binding.Digest()
	phase := ContainedPhase{GrantSHA256: grant, SchemaVersion: containedAdmissionSchema, Attempt: a, BindingSHA256: binding, RecordedAt: now}
	return err == nil && phase.validAttempt(a.Binding.OperationID, containedAdmissionSchema)
}
