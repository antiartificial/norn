package launchqueue

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"syscall"
	"time"

	"github.com/google/uuid"

	"norn/v2/api/store"
)

const (
	recordSchema  = "norn.guided-launch-operation/v1"
	operationDir  = "operations"
	keyFile       = ".integrity-key"
	lockFile      = ".acceptance.lock"
	maxRecordSize = 2 << 20
)

var operationIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[1-5][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

type diskStore struct {
	dir string
}

type diskRecord struct {
	Schema     string                    `json:"schema"`
	Acceptance store.OperationAcceptance `json:"acceptance"`
	Accepted   store.AcceptedOperation   `json:"accepted"`
	Integrity  string                    `json:"integrity"`
}

func newDiskStore(dir string) (*diskStore, error) {
	clean, err := cleanDir(dir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(clean, 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(clean, 0o700); err != nil {
		return nil, err
	}
	return &diskStore{dir: clean}, nil
}

func (s *diskStore) Authority(context.Context) (string, error) { return localAuthority, nil }

func (s *diskStore) Accept(ctx context.Context, acceptance store.OperationAcceptance) (store.AcceptedOperation, error) {
	if err := ctx.Err(); err != nil {
		return store.AcceptedOperation{}, err
	}
	if err := s.validateAcceptance(acceptance); err != nil {
		return store.AcceptedOperation{}, err
	}
	lock, unlock, err := s.lock(ctx)
	if err != nil {
		return store.AcceptedOperation{}, err
	}
	defer func() {
		unlock()
		_ = lock.Close()
	}()
	key, err := s.integrityKey()
	if err != nil {
		return store.AcceptedOperation{}, err
	}
	records, err := s.records(ctx, key)
	if err != nil {
		return store.AcceptedOperation{}, err
	}
	for _, record := range records {
		if record.Acceptance.Identity != acceptance.Identity {
			continue
		}
		if record.Acceptance.Fingerprint != acceptance.Fingerprint {
			return store.AcceptedOperation{}, &store.AcceptanceConflictError{Identity: acceptance.Identity}
		}
		accepted := record.Accepted
		accepted.Replayed = true
		return accepted, nil
	}

	signer, err := store.NewHMACAcceptanceSigner(string(key))
	if err != nil {
		return store.AcceptedOperation{}, err
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	requestIdentityID, intentID := uuid.NewString(), uuid.NewString()
	intent, err := store.SealOperationAcceptance(ctx, signer, acceptance, requestIdentityID, intentID, now)
	if err != nil {
		return store.AcceptedOperation{}, err
	}
	accepted := store.AcceptedOperation{
		Operation:          acceptance.Operation,
		Deployment:         acceptance.Deployment,
		Regions:            acceptance.Regions,
		RequestIdentityID:  requestIdentityID,
		AcceptanceIntentID: intentID,
		Intent:             intent,
	}
	record := diskRecord{Schema: recordSchema, Acceptance: acceptance, Accepted: accepted}
	if err := s.writeRecord(key, record); err != nil {
		return store.AcceptedOperation{}, err
	}
	return accepted, nil
}

func (s *diskStore) Resolve(ctx context.Context, identity store.OperationRequestIdentity, fingerprint store.RequestFingerprint) (store.AcceptedOperation, error) {
	lock, unlock, err := s.lock(ctx)
	if err != nil {
		return store.AcceptedOperation{}, err
	}
	defer func() {
		unlock()
		_ = lock.Close()
	}()
	key, err := s.integrityKey()
	if err != nil {
		return store.AcceptedOperation{}, err
	}
	records, err := s.records(ctx, key)
	if err != nil {
		return store.AcceptedOperation{}, err
	}
	for _, record := range records {
		if record.Acceptance.Identity != identity {
			continue
		}
		if record.Acceptance.Fingerprint != fingerprint {
			return store.AcceptedOperation{}, &store.AcceptanceConflictError{Identity: identity}
		}
		accepted := record.Accepted
		accepted.Replayed = true
		return accepted, nil
	}
	return store.AcceptedOperation{}, &store.AcceptanceNotFoundError{Identity: identity}
}

func (s *diskStore) load(ctx context.Context, id string) (store.AcceptedOperation, error) {
	if !operationIDPattern.MatchString(id) {
		return store.AcceptedOperation{}, errors.New("guided launch operation ID is invalid")
	}
	lock, unlock, err := s.lock(ctx)
	if err != nil {
		return store.AcceptedOperation{}, err
	}
	defer func() {
		unlock()
		_ = lock.Close()
	}()
	key, err := s.integrityKey()
	if err != nil {
		return store.AcceptedOperation{}, err
	}
	record, err := s.readRecord(ctx, key, filepath.Join(s.dir, operationDir, id+".json"))
	if err != nil {
		return store.AcceptedOperation{}, err
	}
	return record.Accepted, nil
}

func (s *diskStore) validateAcceptance(acceptance store.OperationAcceptance) error {
	if acceptance.Identity.Authority != localAuthority || acceptance.Identity.Kind != "app.deploy" || acceptance.Identity.Resource != demoApp || acceptance.Identity.Key == "" || len(acceptance.Identity.Key) > maxKeyBytes {
		return &store.AcceptanceValidationError{Reason: "guided launch identity is invalid"}
	}
	if acceptance.Operation.Kind != "app.deploy" || acceptance.Operation.App != demoApp || acceptance.Deployment == nil || acceptance.Deployment.App != demoApp {
		return &store.AcceptanceValidationError{Reason: "guided launch operation is invalid"}
	}
	want, err := store.CanonicalOperationRequestFingerprint(acceptance)
	if err != nil {
		return err
	}
	if want != acceptance.Fingerprint {
		return &store.AcceptanceValidationError{Reason: "guided launch fingerprint is invalid"}
	}
	return nil
}

func (s *diskStore) records(ctx context.Context, key []byte) ([]diskRecord, error) {
	dir := filepath.Join(s.dir, operationDir)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	records := make([]diskRecord, 0, len(entries))
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		name := entry.Name()
		if entry.IsDir() || filepath.Ext(name) != ".json" {
			continue
		}
		record, err := s.readRecord(ctx, key, filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	return records, nil
}

func (s *diskStore) readRecord(ctx context.Context, key []byte, path string) (diskRecord, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return diskRecord{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxRecordSize {
		return diskRecord{}, errors.New("guided launch operation record is invalid")
	}
	decoder := json.NewDecoder(io.LimitReader(file, maxRecordSize+1))
	decoder.DisallowUnknownFields()
	var record diskRecord
	if err := decoder.Decode(&record); err != nil {
		return diskRecord{}, fmt.Errorf("decode guided launch operation: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return diskRecord{}, errors.New("guided launch operation has trailing data")
	}
	if err := s.verifyRecord(ctx, key, record); err != nil {
		return diskRecord{}, err
	}
	return record, nil
}

func (s *diskStore) verifyRecord(ctx context.Context, key []byte, record diskRecord) error {
	if record.Schema != recordSchema || !operationIDPattern.MatchString(record.Accepted.Operation.ID) || record.Accepted.Operation.ID != record.Acceptance.Operation.ID || record.Accepted.RequestIdentityID != record.Accepted.Intent.RequestIdentityID || record.Accepted.AcceptanceIntentID != record.Accepted.Intent.ID {
		return errors.New("guided launch operation record identity is invalid")
	}
	wantIntegrity, err := recordIntegrity(key, record)
	if err != nil || subtle.ConstantTimeCompare([]byte(wantIntegrity), []byte(record.Integrity)) != 1 {
		return errors.New("guided launch operation record failed integrity validation")
	}
	if err := s.validateAcceptance(record.Acceptance); err != nil {
		return fmt.Errorf("guided launch operation record failed request validation: %w", err)
	}
	digest := sha256.Sum256(record.Accepted.Intent.CanonicalBytes)
	if subtle.ConstantTimeCompare([]byte(hex.EncodeToString(digest[:])), []byte(record.Accepted.Intent.CanonicalDigest)) != 1 || record.Accepted.Intent.Fingerprint != record.Acceptance.Fingerprint || record.Accepted.Intent.OperationID != record.Accepted.Operation.ID {
		return errors.New("guided launch acceptance envelope failed integrity validation")
	}
	signer, err := store.NewHMACAcceptanceSigner(string(key))
	if err != nil {
		return err
	}
	if err := signer.Verify(ctx, record.Accepted.Intent.Signature, record.Accepted.Intent.CanonicalBytes); err != nil {
		return fmt.Errorf("guided launch acceptance signature: %w", err)
	}
	return nil
}

func (s *diskStore) writeRecord(key []byte, record diskRecord) error {
	integrity, err := recordIntegrity(key, record)
	if err != nil {
		return err
	}
	record.Integrity = integrity
	encoded, err := json.Marshal(record)
	if err != nil {
		return err
	}
	if len(encoded) > maxRecordSize {
		return errors.New("guided launch operation record is too large")
	}
	dir := filepath.Join(s.dir, operationDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(dir, record.Accepted.Operation.ID+".json")
	tmp, err := os.CreateTemp(dir, ".operation-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(encoded); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if _, err := os.Lstat(path); err == nil {
		return errors.New("guided launch operation ID already exists")
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	return syncDirectory(dir)
}

func recordIntegrity(key []byte, record diskRecord) (string, error) {
	record.Integrity = ""
	encoded, err := json.Marshal(record)
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(encoded)
	return hex.EncodeToString(mac.Sum(nil)), nil
}

func (s *diskStore) integrityKey() ([]byte, error) {
	path := filepath.Join(s.dir, keyFile)
	key, err := readIntegrityKey(path)
	if err == nil {
		return key, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	encoded := []byte(hex.EncodeToString(raw))
	tmp, err := os.CreateTemp(s.dir, ".integrity-key-*.tmp")
	if err != nil {
		return nil, err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return nil, err
	}
	if _, err := tmp.Write(encoded); err != nil {
		_ = tmp.Close()
		return nil, err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		return nil, err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return nil, err
	}
	if err := syncDirectory(s.dir); err != nil {
		return nil, err
	}
	return encoded, nil
}

func readIntegrityKey(path string) ([]byte, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() != 64 || info.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("guided launch integrity key is invalid")
	}
	encoded, err := io.ReadAll(io.LimitReader(file, 65))
	if err != nil || len(encoded) != 64 {
		return nil, errors.New("guided launch integrity key is invalid")
	}
	decoded, err := hex.DecodeString(string(encoded))
	if err != nil || len(decoded) != 32 {
		return nil, errors.New("guided launch integrity key is invalid")
	}
	return encoded, nil
}

func (s *diskStore) lock(ctx context.Context) (*os.File, func(), error) {
	file, err := os.OpenFile(filepath.Join(s.dir, lockFile), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, nil, err
	}
	for {
		if err := ctx.Err(); err != nil {
			_ = file.Close()
			return nil, nil, err
		}
		err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return file, func() { _ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN) }, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			_ = file.Close()
			return nil, nil, err
		}
		select {
		case <-ctx.Done():
			_ = file.Close()
			return nil, nil, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func syncDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
