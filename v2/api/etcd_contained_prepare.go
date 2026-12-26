package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/etcdstore"
)

const localReserveArgument = "--norn-local-review-reserve"
const reservePinKey = "/qualification/reserver-cert"

var errLocalReserve = errors.New("local reservation unconfirmed: inspect held state, never resubmit")

type localReserveInput struct{ id, plan string }

func readLocalPlan(in io.Reader, id string) (*localReserveInput, error) {
	if !validHeldID(id) {
		return nil, errLocalReserve
	}
	const max = 64 << 20
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(in, max+1))
	if err != nil || n <= 0 || n > max {
		return nil, errLocalReserve
	}
	return &localReserveInput{id, hex.EncodeToString(h.Sum(nil))}, nil
}

func reservePinComparison(prefix string, rev int64) clientv3.Cmp {
	return clientv3.Compare(clientv3.ModRevision(prefix+reservePinKey), "=", rev)
}

func runInstalledReservation(s *etcdstore.V3OperationStore, guard func(context.Context) bool, request localReserveInput) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if guard == nil || !guard(ctx) {
		return errLocalReserve
	}
	a, grant, reservation, err := s.PrepareLocalAttempt(ctx, request.id, request.plan)
	if err != nil || reservation.OperationID != request.id || reservation.PlanDigest != request.plan || reservation.AuthorizesApply || !a.ValidLocalGrant(grant, time.Now()) || !guard(ctx) {
		return errLocalReserve
	}
	return json.NewEncoder(os.Stdout).Encode(struct {
		Envelope    localStartInput                        `json:"envelope"`
		Reservation etcdstore.ReviewedLifecycleReservation `json:"reservation"`
	}{localStartInput{a, grant}, reservation})
}
