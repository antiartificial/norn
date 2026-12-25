package launchqueue

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"norn/v2/api/store"
)

func TestQualificationConcurrentSameKeyDuplicateAcceptance(t *testing.T) {
	dir := t.TempDir()
	review := demoReview(t)
	receipt := demoReceipt(review)
	artifact := "sha256:" + strings.Repeat("1", 64)
	ctx := t.Context()

	type result struct {
		operationID       string
		requestIdentityID string
		intentID          string
		replayed          bool
		err               error
	}
	const callers = 16
	start := make(chan struct{})
	results := make(chan result, callers)
	for range callers {
		go func() {
			<-start
			accepted, err := Queue(ctx, dir, review, receipt, artifact, "qualification-concurrent")
			results <- result{
				operationID:       accepted.Operation.ID,
				requestIdentityID: accepted.RequestIdentityID,
				intentID:          accepted.AcceptanceIntentID,
				replayed:          accepted.Replayed,
				err:               err,
			}
		}()
	}
	close(start)

	var first result
	newAcceptances := 0
	for i := 0; i < callers; i++ {
		got := <-results
		if got.err != nil {
			t.Fatal(got.err)
		}
		if got.operationID == "" || got.requestIdentityID == "" || got.intentID == "" {
			t.Fatalf("acceptance omitted durable identity: %+v", got)
		}
		if i == 0 {
			first = got
		} else if got.operationID != first.operationID || got.requestIdentityID != first.requestIdentityID || got.intentID != first.intentID {
			t.Fatalf("same-key callers received different acceptances: first=%+v got=%+v", first, got)
		}
		if !got.replayed {
			newAcceptances++
		}
	}
	if newAcceptances != 1 {
		t.Fatalf("new acceptances = %d, want 1", newAcceptances)
	}
	if got := operationRecordNames(t, dir); len(got) != 1 {
		t.Fatalf("durable operation records = %v, want one", got)
	}
}

func TestQualificationRestartFailsClosedWithoutDurableIntegrity(t *testing.T) {
	tests := map[string]func(*testing.T, string, string){
		"corrupted acceptance": func(t *testing.T, _ string, recordPath string) {
			encoded, err := os.ReadFile(recordPath)
			if err != nil {
				t.Fatal(err)
			}
			var record diskRecord
			if err := json.Unmarshal(encoded, &record); err != nil {
				t.Fatal(err)
			}
			record.Accepted.Intent.CanonicalDigest = strings.Repeat("0", 64)
			encoded, err = json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(recordPath, encoded, 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"missing integrity key": func(t *testing.T, dir, _ string) {
			if err := os.Remove(filepath.Join(dir, keyFile)); err != nil {
				t.Fatal(err)
			}
		},
	}

	for name, breakIntegrity := range tests {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			review := demoReview(t)
			receipt := demoReceipt(review)
			artifact := "sha256:" + strings.Repeat("2", 64)
			accepted, err := Queue(t.Context(), dir, review, receipt, artifact, "qualification-restart")
			if err != nil {
				t.Fatal(err)
			}
			before := operationRecordNames(t, dir)
			if len(before) != 1 {
				t.Fatalf("durable operation records = %v, want one", before)
			}
			recordPath := filepath.Join(dir, operationDir, before[0])
			breakIntegrity(t, dir, recordPath)

			if _, err := Queue(t.Context(), dir, review, receipt, artifact, "qualification-restart"); err == nil {
				t.Fatal("restart accepted a duplicate without establishing durable integrity")
			}
			if _, err := Queue(t.Context(), dir, review, receipt, artifact, "qualification-replacement"); err == nil {
				t.Fatal("restart created a replacement operation without establishing durable integrity")
			}
			if after := operationRecordNames(t, dir); !reflect.DeepEqual(after, before) {
				t.Fatalf("failed integrity check changed operation records: before=%v after=%v", before, after)
			}
			if _, err := Load(dir, accepted.Operation.ID); err == nil {
				t.Fatal("Load accepted an operation whose durable integrity cannot be established")
			}
		})
	}
}

func TestQualificationArtifactDigestChangeFailsClosedUnderSameKey(t *testing.T) {
	dir := t.TempDir()
	review := demoReview(t)
	receipt := demoReceipt(review)
	firstArtifact := "sha256:" + strings.Repeat("3", 64)
	changedArtifact := "sha256:" + strings.Repeat("4", 64)

	accepted, err := Queue(t.Context(), dir, review, receipt, firstArtifact, "qualification-artifact")
	if err != nil {
		t.Fatal(err)
	}
	before := operationRecordNames(t, dir)
	if _, err := Queue(t.Context(), dir, review, receipt, changedArtifact, "qualification-artifact"); !errors.Is(err, store.ErrAcceptanceConflict) {
		t.Fatalf("changed artifact error = %v, want acceptance conflict", err)
	}
	if after := operationRecordNames(t, dir); !reflect.DeepEqual(after, before) {
		t.Fatalf("artifact conflict changed operation records: before=%v after=%v", before, after)
	}
	loaded, err := Load(dir, accepted.Operation.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Deployment == nil || loaded.Deployment.ImageTag != firstArtifact || loaded.Operation.ID != accepted.Operation.ID {
		t.Fatalf("artifact conflict replaced original acceptance: accepted=%+v loaded=%+v", accepted, loaded)
	}
}

func operationRecordNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(dir, operationDir))
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() && filepath.Ext(entry.Name()) == ".json" {
			names = append(names, entry.Name())
		}
	}
	return names
}
