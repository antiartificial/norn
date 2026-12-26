package handler

import (
	"testing"
	"time"
)

func TestLifecycleWorkloadVerifierScopeIsIndependentAndExclusive(t *testing.T) {
	now := time.Now()
	const subject = "fleet-lifecycle-workload-verifier:work-staging"
	record, err := NewManagedAccessTokenRecord(subject, []string{ScopeFleetLifecycleWorkloadVerify}, time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(record.Scopes) != 1 || record.Scopes[0] != ScopeFleetLifecycleWorkloadVerify {
		t.Fatalf("scopes=%v", record.Scopes)
	}
	for _, tc := range []struct {
		name, subject string
		scopes        []string
	}{
		{"wrong subject", "fleet-lifecycle-terminal-verifier:work-staging", []string{ScopeFleetLifecycleWorkloadVerify}},
		{"extra scope", subject, []string{ScopeFleetLifecycleWorkloadVerify, ScopeAPIRead}},
		{"wrong scope", subject, []string{ScopeFleetLifecycleTerminalVerify}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewManagedAccessTokenRecord(tc.subject, tc.scopes, time.Hour, now); err == nil {
				t.Fatalf("accepted subject=%q scopes=%v", tc.subject, tc.scopes)
			}
		})
	}
}
