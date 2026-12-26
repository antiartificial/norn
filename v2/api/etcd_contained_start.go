package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"norn/v2/api/etcdstore"
	"os"
	"time"
)

const containedStartArgument = "--norn-local-review-start"

var errPrivateStart = errors.New("local start unconfirmed: inspect signed history and database under hold, never resubmit")

type localStartInput struct {
	Attempt etcdstore.ContainedAttempt `json:"attempt"`
	Grant   string                     `json:"grantSha256"`
}

// Only an installed supervisor supplies the pinned envelope and socket
// credentials. No path, endpoint or credential is taken from the operation.
func readLocalStart(in io.Reader, pin string) (localStartInput, error) {
	var empty, request localStartInput
	raw, err := io.ReadAll(io.LimitReader(in, 8193))
	sum := sha256.Sum256(raw)
	if err != nil || len(raw) > 8192 || pin != hex.EncodeToString(sum[:]) || json.Unmarshal(raw, &request) != nil {
		return empty, errPrivateStart
	}
	canonical, err := json.Marshal(request)
	if err != nil || !bytes.Equal(raw, canonical) || !request.Attempt.ValidLocalGrant(request.Grant, time.Now()) {
		return empty, errPrivateStart
	}
	return request, nil
}

func runInstalledStart(s *etcdstore.V3OperationStore, guard func(context.Context) bool, request localStartInput) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if s == nil || guard == nil || !guard(ctx) || !request.Attempt.ValidLocalGrant(request.Grant, time.Now()) {
		return errPrivateStart
	}
	inspector, starter, err := openContainedStarter(ctx, os.Getenv("NORN_LOCAL_START_CREDENTIALS"))
	if err != nil {
		return errPrivateStart
	}
	defer inspector.Close(ctx)
	defer starter.Close(ctx)
	history, err := s.CoordinateLocalStart(ctx, request.Attempt, inspector, starter)
	if err != nil || history.Observed == nil || history.Observed.GrantSHA256 != request.Grant || history.Observed.Attempt != request.Attempt || history.AuthorizesApply || history.ReleasesFence || !guard(ctx) {
		return errPrivateStart
	}
	if json.NewEncoder(os.Stdout).Encode(history) != nil {
		return errPrivateStart
	}
	return nil
}
