// Package containedreview verifies the independent collector's signature.
// The publisher receives a completed proof, never the collector signing key.
package containedreview

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
)

func ValidPin(pin string) bool {
	raw, err := hex.DecodeString(pin)
	return err == nil && len(raw) == ed25519.PublicKeySize && hex.EncodeToString(raw) == pin && pin != strings.Repeat("0", 64)
}

// Message binds the decision and the selected review to a distinct bot
// request. Evidence is the typed, UTC-normalized Go evidence JSON.
func Message(operation, decision string, requestID, reviewID uint64, evidence []byte) []byte {
	digest := sha256.Sum256(evidence)
	return []byte(strings.Join([]string{
		"norn.contained-review-attestation/v1", operation, decision,
		"343804920", strconv.FormatUint(requestID, 10), "3674118", strconv.FormatUint(reviewID, 10),
		hex.EncodeToString(digest[:]),
	}, "\n"))
}

// CandidateMessage binds the automatic publication route and target in
// addition to the operator challenge and collector evidence.
func CandidateMessage(operation, target, decision string, requestID, reviewID uint64, evidence []byte) []byte {
	prefix := "norn.contained-candidate/v2\n" + target + "\npublish-" + decision + "\n"
	return append([]byte(prefix), Message(operation, decision, requestID, reviewID, evidence)...)
}

// Verify requires v1.<request-id>.<pinned-key-hex>.<signature-hex>.
// For a denial, the independently supplied request ID must also match
// the request ID in the typed evidence.
func Verify(pin, proof, operation, decision string, reviewID, deniedRequest uint64, evidence []byte) bool {
	return verify(pin, proof, operation, "", decision, reviewID, deniedRequest, evidence)
}

func VerifyCandidate(pin, proof, operation, target, decision string, reviewID, deniedRequest uint64, evidence []byte) bool {
	if target == "" || strings.ContainsAny(target, "\r\n") {
		return false
	}
	return verify(pin, proof, operation, target, decision, reviewID, deniedRequest, evidence)
}

func verify(pin, proof, operation, target, decision string, reviewID, deniedRequest uint64, evidence []byte) bool {
	version := "v1"
	if target != "" {
		version = "v2"
	}
	if len(proof) > 220 || !ValidPin(pin) || reviewID == 0 || reviewID >= 1<<53 || len(evidence) == 0 || operation == "" || strings.ContainsAny(operation, "\r\n") {
		return false
	}
	parts := strings.Split(proof, ".")
	if len(parts) != 4 || parts[0] != version || parts[2] != pin {
		return false
	}
	req, err := strconv.ParseUint(parts[1], 10, 53)
	if err != nil || req == 0 || req == reviewID || strconv.FormatUint(req, 10) != parts[1] || !((decision == "approve" && deniedRequest == 0) || (decision == "deny" && deniedRequest == req)) {
		return false
	}
	sig, err := hex.DecodeString(parts[3])
	if err != nil || hex.EncodeToString(sig) != parts[3] || len(sig) != ed25519.SignatureSize {
		return false
	}
	key, _ := hex.DecodeString(pin)
	msg := Message(operation, decision, req, reviewID, evidence)
	if target != "" {
		msg = CandidateMessage(operation, target, decision, req, reviewID, evidence)
	}
	return ed25519.Verify(ed25519.PublicKey(key), msg, sig)
}
