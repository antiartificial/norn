package api

import (
	"encoding/json"
	"strings"
	"testing"
)

func denialOperationFixture() FleetLifecycleOperation {
	const challenge = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	return FleetLifecycleOperation{
		ID:           "01234567-89ab-4cde-8123-456789abcdef",
		TargetID:     "target",
		Action:       "refresh",
		SourceCommit: "source",
		Phase:        "planned",
		ApprovalChallenge: &FleetLifecycleApprovalChallenge{
			BindingSHA256: challenge,
		},
		ApprovalReviewSelection: &FleetLifecycleApprovalReviewSelection{
			ChallengeSHA256: challenge,
			ReviewRunID:     200,
		},
		ApprovalDenial: &LifecycleApprovalDenialObservation{
			SchemaVersion: "norn.fleet-lifecycle-approval-denial/v1",
			OperationID:   "01234567-89ab-4cde-8123-456789abcdef",
			TargetID:      "target",
			Evidence: LifecycleApprovalDenialEvidence{
				Decision:         "deny",
				ChallengeSHA256:  challenge,
				ReviewRunID:      200,
				RequestRunID:     100,
				RepositoryID:     1344250967,
				EnvironmentID:    24542354162,
				ReviewerID:       3674118,
				WorkflowSHA256:   "95971883e5e1904ae6ed00077b279d4e8c08a881a0fbfb785f9242fe45748ad7",
				TranscriptSHA256: strings.Repeat("b", 64),
				SourceCommit:     "source",
				ObservedAt:       "2026-12-26T12:00:00Z",
			},
			RecordedAt: "2026-12-26T12:00:01Z",
		},
	}
}

func TestLifecycleApprovalDenialRequiresExactNonAuthorizingEvidence(t *testing.T) {
	op := denialOperationFixture()
	if !validLifecycleApprovalDenial(op) {
		t.Fatal("valid denial was rejected")
	}
	raw, err := json.Marshal(op.ApprovalDenial)
	if err != nil || strings.Contains(string(raw), "containedAttestation") {
		t.Fatalf("generic denial changed: %s err=%v", raw, err)
	}

	checks := []struct {
		name   string
		mutate func(*FleetLifecycleOperation)
	}{
		{"decision", func(op *FleetLifecycleOperation) { op.ApprovalDenial.Evidence.Decision = "approve" }},
		{"challenge", func(op *FleetLifecycleOperation) {
			op.ApprovalDenial.Evidence.ChallengeSHA256 = strings.Repeat("c", 64)
		}},
		{"review run", func(op *FleetLifecycleOperation) { op.ApprovalDenial.Evidence.ReviewRunID++ }},
		{"request run", func(op *FleetLifecycleOperation) { op.ApprovalDenial.Evidence.RequestRunID = 200 }},
		{"repository", func(op *FleetLifecycleOperation) { op.ApprovalDenial.Evidence.RepositoryID++ }},
		{"environment", func(op *FleetLifecycleOperation) { op.ApprovalDenial.Evidence.EnvironmentID++ }},
		{"reviewer", func(op *FleetLifecycleOperation) { op.ApprovalDenial.Evidence.ReviewerID++ }},
		{"workflow", func(op *FleetLifecycleOperation) { op.ApprovalDenial.Evidence.WorkflowSHA256 = strings.Repeat("d", 64) }},
		{"transcript", func(op *FleetLifecycleOperation) { op.ApprovalDenial.Evidence.TranscriptSHA256 = "bad" }},
		{"source", func(op *FleetLifecycleOperation) { op.ApprovalDenial.Evidence.SourceCommit = "other" }},
		{"operation", func(op *FleetLifecycleOperation) { op.ApprovalDenial.OperationID = "other" }},
		{"target", func(op *FleetLifecycleOperation) { op.ApprovalDenial.TargetID = "other" }},
		{"phase", func(op *FleetLifecycleOperation) { op.Phase = "executing" }},
		{"approval", func(op *FleetLifecycleOperation) { op.ApprovalReview = &FleetLifecycleApprovalReview{} }},
		{"execution", func(op *FleetLifecycleOperation) { op.ExecutionRequest = &FleetLifecycleExecutionRequest{} }},
		{"timestamp", func(op *FleetLifecycleOperation) { op.ApprovalDenial.RecordedAt = "2026-12-26T12:03:00Z" }},
		{"apply", func(op *FleetLifecycleOperation) { op.ApprovalDenial.AuthorizesApply = true }},
		{"release", func(op *FleetLifecycleOperation) { op.ApprovalDenial.ReleasesFence = true }},
	}
	for _, check := range checks {
		t.Run(check.name, func(t *testing.T) {
			candidate := denialOperationFixture()
			check.mutate(&candidate)
			if validLifecycleApprovalDenial(candidate) {
				t.Fatal("invalid denial was accepted")
			}
		})
	}
}

func TestLifecycleApprovalDenialRejectsNullMalformedAndUnknownMembers(t *testing.T) {
	valid := `{"schemaVersion":"norn.fleet-lifecycle-approval-denial/v1","operationId":"op","targetId":"target","evidence":{"decision":"deny","challengeSha256":"` + strings.Repeat("a", 64) + `","reviewRunId":200,"requestRunId":100,"repositoryId":1344250967,"environmentId":24542354162,"reviewerId":3674118,"workflowSha256":"95971883e5e1904ae6ed00077b279d4e8c08a881a0fbfb785f9242fe45748ad7","transcriptSha256":"` + strings.Repeat("b", 64) + `","sourceCommit":"source","observedAt":"2026-12-26T12:00:00Z"},"recordedAt":"2026-12-26T12:00:01Z","authorizesApply":false,"releasesFence":false}`
	cases := map[string]string{
		"null":             `{"approvalDenial":null}`,
		"malformed":        `{"approvalDenial":"deny"}`,
		"unknown outer":    `{"approvalDenial":` + strings.TrimSuffix(valid, `}`) + `,"fresh":true}}`,
		"unknown evidence": `{"approvalDenial":` + strings.Replace(valid, `"observedAt":"2026-12-26T12:00:00Z"`, `"observedAt":"2026-12-26T12:00:00Z","fresh":true`, 1) + `}`,
		"missing evidence": `{"approvalDenial":` + strings.Replace(valid, `,"requestRunId":100`, ``, 1) + `}`,
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			var op FleetLifecycleOperation
			if err := json.Unmarshal([]byte(raw), &op); err == nil {
				t.Fatal("invalid denial JSON was accepted")
			}
		})
	}
}

func TestLifecycleApprovalDenialAcceptsVersionedContainedAttestationForProviderNoneQualification(t *testing.T) {
	op := denialOperationFixture()
	op.ApprovalChallenge.Binding.Target.Provider = "none"
	op.ApprovalChallenge.Binding.Target.ProviderAccount = "isolated-loopback"
	op.ApprovalChallenge.Binding.Target.StateBackend = "contained://qualification/11234567-89ab-4cde-8123-456789abcdef"
	op.ApprovalChallenge.Binding.TargetID = op.TargetID
	op.ApprovalChallenge.Binding.OperationID = op.ID
	op.ApprovalReviewSelection.TargetID = op.TargetID
	op.ApprovalReviewSelection.OperationID = op.ID
	for _, version := range []string{"v1", "v2"} {
		op.ApprovalDenial.ContainedAttestation = version + ".100." + strings.Repeat("1", 64) + "." + strings.Repeat("2", 128)
		if !validLifecycleApprovalDenial(op) {
			t.Fatal("versioned contained denial attestation was rejected")
		}

		raw, err := json.Marshal(op.ApprovalDenial)
		if err != nil {
			t.Fatal(err)
		}
		var decoded LifecycleApprovalDenialObservation
		if err := json.Unmarshal(raw, &decoded); err != nil || decoded.ContainedAttestation != op.ApprovalDenial.ContainedAttestation {
			t.Fatalf("strict contained denial readback failed: attestation=%q err=%v", decoded.ContainedAttestation, err)
		}
	}
	for name, mutate := range map[string]func(*FleetLifecycleOperation){
		"missing proof":   func(o *FleetLifecycleOperation) { o.ApprovalDenial.ContainedAttestation = "" },
		"wrong target":    func(o *FleetLifecycleOperation) { o.ApprovalChallenge.Binding.TargetID = "another" },
		"wrong selection": func(o *FleetLifecycleOperation) { o.ApprovalReviewSelection.TargetID = "another" },
		"wrong account":   func(o *FleetLifecycleOperation) { o.ApprovalChallenge.Binding.Target.ProviderAccount = "other" },
		"wrong provider":  func(o *FleetLifecycleOperation) { o.ApprovalChallenge.Binding.Target.Provider = "other" },
		"operation backend": func(o *FleetLifecycleOperation) {
			o.ApprovalChallenge.Binding.Target.StateBackend = "contained://qualification/" + o.ID
		},
		"wrong UUID version": func(o *FleetLifecycleOperation) {
			o.ApprovalChallenge.Binding.Target.StateBackend = "contained://qualification/11234567-89ab-1cde-8123-456789abcdef"
		},
		"wrong UUID variant": func(o *FleetLifecycleOperation) {
			o.ApprovalChallenge.Binding.Target.StateBackend = "contained://qualification/11234567-89ab-4cde-7123-456789abcdef"
		},
		"wrong backend": func(o *FleetLifecycleOperation) {
			o.ApprovalChallenge.Binding.Target.StateBackend = "contained://qualification/invalid"
		},
	} {
		t.Run(name, func(t *testing.T) {
			candidate := op
			challenge, selection, denial := *op.ApprovalChallenge, *op.ApprovalReviewSelection, *op.ApprovalDenial
			candidate.ApprovalChallenge, candidate.ApprovalReviewSelection, candidate.ApprovalDenial = &challenge, &selection, &denial
			mutate(&candidate)
			if validLifecycleApprovalDenial(candidate) {
				t.Fatal("invalid candidate accepted")
			}
		})
	}
}

func TestLifecycleApprovalDenialRejectsUnscopedOrMismatchedContainedAttestation(t *testing.T) {
	valid := "v1.100." + strings.Repeat("1", 64) + "." + strings.Repeat("2", 128)
	checks := []struct {
		name   string
		mutate func(*FleetLifecycleOperation)
	}{
		{"generic provider", func(op *FleetLifecycleOperation) { op.ApprovalDenial.ContainedAttestation = valid }},
		{"wrong request", func(op *FleetLifecycleOperation) {
			op.ApprovalChallenge.Binding.Target.Provider = "none"
			op.ApprovalChallenge.Binding.Target.ProviderAccount = "isolated-loopback"
			op.ApprovalChallenge.Binding.Target.StateBackend = "contained://qualification/11234567-89ab-4cde-8123-456789abcdef"
			op.ApprovalDenial.ContainedAttestation = "v1.101." + strings.Repeat("1", 64) + "." + strings.Repeat("2", 128)
		}},
		{"non qualification backend", func(op *FleetLifecycleOperation) {
			op.ApprovalChallenge.Binding.Target.Provider = "none"
			op.ApprovalChallenge.Binding.Target.ProviderAccount = "isolated-loopback"
			op.ApprovalChallenge.Binding.Target.StateBackend = "contained://qualification/not-a-uuid"
			op.ApprovalDenial.ContainedAttestation = valid
		}},
	}
	for _, check := range checks {
		t.Run(check.name, func(t *testing.T) {
			op := denialOperationFixture()
			check.mutate(&op)
			if validLifecycleApprovalDenial(op) {
				t.Fatal("unscoped or mismatched contained denial attestation was accepted")
			}
		})
	}

	denial := denialOperationFixture().ApprovalDenial
	raw, err := json.Marshal(denial)
	if err != nil {
		t.Fatal(err)
	}
	for name, replacement := range map[string]string{
		"empty":            `"containedAttestation":""`,
		"wrong version":    `"containedAttestation":"v3.100.` + strings.Repeat("1", 64) + `.` + strings.Repeat("2", 128) + `"`,
		"wrong v2 request": `"containedAttestation":"v2.101.` + strings.Repeat("1", 64) + `.` + strings.Repeat("2", 128) + `"`,
		"noncanonical v2":  `"containedAttestation":"v2.0100.` + strings.Repeat("1", 64) + `.` + strings.Repeat("2", 128) + `"`,
		"bad v2 signature": `"containedAttestation":"v2.100.` + strings.Repeat("1", 64) + `.` + strings.Repeat("G", 128) + `"`,
		"wrong request":    `"containedAttestation":"v1.101.` + strings.Repeat("1", 64) + `.` + strings.Repeat("2", 128) + `"`,
	} {
		t.Run(name, func(t *testing.T) {
			candidate := strings.Replace(string(raw), `"schemaVersion":`, replacement+`,"schemaVersion":`, 1)
			var decoded LifecycleApprovalDenialObservation
			if json.Unmarshal([]byte(candidate), &decoded) == nil {
				t.Fatal("invalid contained denial attestation was accepted")
			}
		})
	}
}
