// Package containedinspector observes a dedicated local gateway. A snapshot
// is historical evidence only. The starter still has to lock the same grant.
package containedinspector

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"github.com/jackc/pgx/v5"
)

type Grant struct {
	TargetID    string `json:"targetId"`
	OperationID string `json:"operationId"`
	Generation  int64  `json:"generation"`
	Holder      string `json:"holder"`
	SHA256      string `json:"grantSha256"`
}

type Snapshot struct {
	Grant      Grant     `json:"grant"`
	Revision   int64     `json:"revision"`
	AdmittedAt time.Time `json:"admittedAt"`
	ExpiresAt  time.Time `json:"expiresAt"`
	ObservedAt time.Time `json:"observedAt"`
	StartedAt  time.Time `json:"startedAt"`
}

var ErrUnavailable = errors.New("independent empty gateway snapshot unavailable")

// Read requires a dedicated, preconnected inspector from the installer.
// The operation never supplies a connection string, role or database.
func Read(ctx context.Context, conn *pgx.Conn, grant Grant, started bool) (Snapshot, error) {
	var zero Snapshot
	if conn == nil || conn.IsClosed() || conn.PgConn().TxStatus() != 'I' {
		return zero, ErrUnavailable
	}
	cfg := conn.Config()
	if cfg.User != "inspector" || !filepath.IsAbs(cfg.Host) || conn.PgConn().Conn().RemoteAddr().Network() != "unix" {
		return zero, ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadOnly})
	if err != nil {
		return zero, ErrUnavailable
	}
	defer tx.Rollback(ctx)
	source := "NULL::timestamptz FROM contained_start.empty_state"
	if started {
		source = "started_at FROM contained_start.started_empty_state"
	}
	rows, err := tx.Query(ctx, `SELECT target,op::text,generation,holder,binding,revision,admitted_at,expires_at,observed_at,`+source+
		` WHERE session_user='inspector' AND current_user='inspector' AND current_role='inspector'
 AND current_setting('transaction_read_only')='on' AND inet_server_addr() IS NULL
 AND target=$1 AND op=$2::uuid AND generation=$3 AND holder=$4 AND binding=$5 LIMIT 2`,
		grant.TargetID, grant.OperationID, grant.Generation, grant.Holder, grant.SHA256)
	if err != nil {
		return zero, ErrUnavailable
	}
	var s Snapshot
	var start *time.Time
	g := &s.Grant
	if !rows.Next() || rows.Scan(&g.TargetID, &g.OperationID, &g.Generation, &g.Holder, &g.SHA256, &s.Revision, &s.AdmittedAt, &s.ExpiresAt, &s.ObservedAt, &start) != nil || rows.Next() || rows.Err() != nil {
		rows.Close()
		return zero, ErrUnavailable
	}
	if tx.Commit(ctx) != nil {
		return zero, ErrUnavailable
	}
	s.ObservedAt = s.ObservedAt.UTC()
	s.AdmittedAt = s.AdmittedAt.UTC()
	s.ExpiresAt = s.ExpiresAt.UTC()
	if start != nil {
		s.StartedAt = start.UTC()
	}
	if !s.Valid(grant, started, time.Now()) {
		return zero, ErrUnavailable
	}
	return s, nil
}

// Valid checks freshness relative to receipt time, including on historical
// signed readback. It does not grant permission to start or retry.
func (s Snapshot) Valid(g Grant, started bool, at time.Time) bool {
	return s.Grant == g && g.Generation > 0 && s.Revision == 0 && !s.AdmittedAt.IsZero() &&
		!s.AdmittedAt.After(s.ObservedAt) && !s.ObservedAt.After(at) && at.Sub(s.ObservedAt) <= 2*time.Second && at.Before(s.ExpiresAt) &&
		((!started && s.StartedAt.IsZero()) || (started && !s.StartedAt.Before(s.AdmittedAt) && !s.StartedAt.After(s.ObservedAt) && at.Sub(s.StartedAt) <= 2*time.Second))
}
