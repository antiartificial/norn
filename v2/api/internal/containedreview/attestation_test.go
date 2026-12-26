package containedreview

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"testing"
)

const (
	testOperation = "fleet.lifecycle.release"
	testRequestID = uint64(4101)
	testReviewID  = uint64(8202)
)

func TestContainedReceiptApproveAndDeny(t *testing.T) {
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate ephemeral signing key: %v", err)
	}
	pin := hex.EncodeToString(publicKey)
	evidence := []byte(`{"review":"contained","result":"verified"}`)

	for _, decision := range []string{"approve", "deny"} {
		t.Run(decision, func(t *testing.T) {
			proof := testContainedReceipt(privateKey, pin, testOperation, decision, testRequestID, testReviewID, evidence)
			deniedRequest := uint64(0)
			if decision == "deny" {
				deniedRequest = testRequestID
			}

			if !Verify(pin, proof, testOperation, decision, testReviewID, deniedRequest, evidence) {
				t.Fatalf("independently assembled %s receipt did not verify", decision)
			}
		})
	}
}

func TestContainedReceiptRejectsContractMismatches(t *testing.T) {
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate ephemeral signing key: %v", err)
	}
	otherPublicKey, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate alternate ephemeral key: %v", err)
	}
	pin := hex.EncodeToString(publicKey)
	evidence := []byte(`{"review":"contained","result":"verified"}`)
	proof := testContainedReceipt(privateKey, pin, testOperation, "approve", testRequestID, testReviewID, evidence)
	denyProof := testContainedReceipt(privateKey, pin, testOperation, "deny", testRequestID, testReviewID, evidence)
	wrongRequestProof := testProof(testRequestID+1, pin, ed25519.Sign(privateKey, testCanonicalV1Message(testOperation, "approve", testRequestID, testReviewID, evidence)))

	tests := []struct {
		name          string
		pin           string
		proof         string
		operation     string
		decision      string
		deniedRequest uint64
		evidence      []byte
	}{
		{name: "mismatched operation", pin: pin, proof: proof, operation: "fleet.lifecycle.refresh", decision: "approve", evidence: evidence},
		{name: "wrong human decision", pin: pin, proof: proof, operation: testOperation, decision: "deny", deniedRequest: testRequestID, evidence: evidence},
		{name: "wrong request in proof", pin: pin, proof: wrongRequestProof, operation: testOperation, decision: "approve", evidence: evidence},
		{name: "wrong denied request", pin: pin, proof: denyProof, operation: testOperation, decision: "deny", deniedRequest: testRequestID + 1, evidence: evidence},
		{name: "missing pin", proof: proof, operation: testOperation, decision: "approve", evidence: evidence},
		{name: "different pin", pin: hex.EncodeToString(otherPublicKey), proof: proof, operation: testOperation, decision: "approve", evidence: evidence},
		{name: "missing payload", pin: pin, proof: proof, operation: testOperation, decision: "approve"},
		{name: "different payload", pin: pin, proof: proof, operation: testOperation, decision: "approve", evidence: []byte(`{"review":"contained","result":"rejected"}`)},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if Verify(test.pin, test.proof, test.operation, test.decision, testReviewID, test.deniedRequest, test.evidence) {
				t.Fatal("receipt verified despite a contract mismatch")
			}
		})
	}
}

func testContainedReceipt(privateKey ed25519.PrivateKey, pin, operation, decision string, requestID, reviewID uint64, evidence []byte) string {
	signature := ed25519.Sign(privateKey, testCanonicalV1Message(operation, decision, requestID, reviewID, evidence))
	return testProof(requestID, pin, signature)
}

func testProof(requestID uint64, pin string, signature []byte) string {
	return strings.Join([]string{"v1", strconv.FormatUint(requestID, 10), pin, hex.EncodeToString(signature)}, ".")
}

func testCanonicalV1Message(operation, decision string, requestID, reviewID uint64, evidence []byte) []byte {
	digest := sha256.Sum256(evidence)
	return []byte(strings.Join([]string{
		"norn.contained-review-attestation/v1",
		operation,
		decision,
		"343804920",
		strconv.FormatUint(requestID, 10),
		"3674118",
		strconv.FormatUint(reviewID, 10),
		hex.EncodeToString(digest[:]),
	}, "\n"))
}
