package etcdstore

// This validator is not an API or an execution grant. It checks whether a
// terminal verifier's optional contract disclosure opens the two digests in
// its existing terminal evidence. Provider and check facts still come from
// that independently credentialed verifier.
import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"regexp"

	"norn/v2/api/fleet/operator"
)

type ExternalRemovalContractDisclosure struct {
	ValidationJSON  string `json:"validationJson"`
	ObservationJSON string `json:"observationJson"`
}

// ExternalRemovalContractReport is a historical verifier report, not a
// capability or a current check of the infrastructure.
type ExternalRemovalContractReport struct {
	Status          string `json:"status"`
	PlanJSONSHA256  string `json:"planJsonSha256"`
	PostStateSHA256 string `json:"postStateSha256"`
	InstanceCount   int    `json:"instanceCount"`
}

// ContractReport checks the signed disclosure against the retained review
// before projecting its non-secret, non-authorizing summary.
func (e ExternalRemovalTerminalEvidence) ContractReport(planJSONSHA256 string) (*ExternalRemovalContractReport, error) {
	if e.ContractDisclosure == nil {
		return nil, nil
	}
	if err := validateExternalRemovalContractDisclosure(*e.ContractDisclosure, e, planJSONSHA256); err != nil {
		return nil, err
	}
	var observation externalRemovalContractObservation
	if err := json.Unmarshal([]byte(e.ContractDisclosure.ObservationJSON), &observation); err != nil {
		return nil, err
	}
	return &ExternalRemovalContractReport{Status: "reported_passed", PlanJSONSHA256: observation.PlanJSONSHA256,
		PostStateSHA256: observation.PostStateSHA256, InstanceCount: len(observation.Instances)}, nil
}

type externalRemovalContractValidation struct {
	SchemaVersion            string `json:"schemaVersion"`
	PostLineage              string `json:"postLineage"`
	PostSerial               uint64 `json:"postSerial"`
	PostVersion              int    `json:"postVersion"`
	PostBackendVersionID     string `json:"postBackendVersionId"`
	PostStateSHA256          string `json:"postStateSHA256"`
	FirstProviderZeroSHA256  string `json:"firstProviderZeroSHA256"`
	SecondProviderZeroSHA256 string `json:"secondProviderZeroSHA256"`
	ProtectedDestroy         bool   `json:"protectedDestroyPerformed"`
	AuthorizesApply          bool   `json:"authorizesApply"`
	FleetContractSHA256      string `json:"fleetContractSHA256"`
}

type externalRemovalContractObservation struct {
	SchemaVersion   string   `json:"schemaVersion"`
	PlanJSONSHA256  string   `json:"planJSONSHA256"`
	PostStateSHA256 string   `json:"postStateSHA256"`
	Instances       []string `json:"instances"`
	Status          string   `json:"status"`
	AuthorizesApply bool     `json:"authorizesApply"`
	ReleasesFence   bool     `json:"releasesFence"`
}

var fleetContractInstance = regexp.MustCompile(`^terraform_data[.]fleet_contract(\[(0|[1-9][0-9]*|"[A-Za-z0-9_-]+")\])?$`)

// exactDisclosureObject rejects duplicate, missing, unknown and null fields.
// Each nested value is decoded again into a fixed typed structure below.
func exactDisclosureObject(raw []byte, keys ...string) bool {
	return exactDisclosureObjectLimit(raw, 16384, keys...)
}

func exactDisclosureObjectLimit(raw []byte, limit int, keys ...string) bool {
	if len(raw) == 0 || len(raw) > limit {
		return false
	}
	remaining := make(map[string]bool, len(keys))
	for _, key := range keys {
		remaining[key] = true
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return false
	}
	for decoder.More() {
		keyToken, err := decoder.Token()
		key, ok := keyToken.(string)
		if err != nil || !ok || !remaining[key] {
			return false
		}
		delete(remaining, key)
		var value json.RawMessage
		if decoder.Decode(&value) != nil || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return false
		}
	}
	if token, err = decoder.Token(); err != nil || token != json.Delim('}') || len(remaining) != 0 {
		return false
	}
	_, err = decoder.Token()
	return err == io.EOF
}

func disclosureSHA(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func validateExternalRemovalContractDisclosure(d ExternalRemovalContractDisclosure, e ExternalRemovalTerminalEvidence, planJSONSHA256 string) error {
	validationRaw, observationRaw := []byte(d.ValidationJSON), []byte(d.ObservationJSON)
	if !exactDisclosureObject(validationRaw, "schemaVersion", "postLineage", "postSerial", "postVersion", "postBackendVersionId", "postStateSHA256", "firstProviderZeroSHA256", "secondProviderZeroSHA256", "protectedDestroyPerformed", "authorizesApply", "fleetContractSHA256") ||
		!exactDisclosureObject(observationRaw, "schemaVersion", "planJSONSHA256", "postStateSHA256", "instances", "status", "authorizesApply", "releasesFence") ||
		!lifecycleSHA.MatchString(planJSONSHA256) || disclosureSHA(d.ValidationJSON) != e.TerminalEvidenceSHA256 {
		return operator.ErrInvalid
	}
	var validation externalRemovalContractValidation
	var observation externalRemovalContractObservation
	if json.Unmarshal(validationRaw, &validation) != nil || json.Unmarshal(observationRaw, &observation) != nil ||
		validation.SchemaVersion != "norn.external-removal-terminal-validation/v1" || validation.ProtectedDestroy || validation.AuthorizesApply ||
		validation.PostLineage != e.PostLineage || validation.PostSerial != e.PostSerial || validation.PostVersion != e.PostVersion ||
		validation.PostBackendVersionID != e.PostBackendVersionID || validation.PostStateSHA256 != e.PostStateSHA256 ||
		validation.FirstProviderZeroSHA256 != e.FirstProviderZeroSHA256 || validation.SecondProviderZeroSHA256 != e.SecondProviderZeroSHA256 ||
		!lifecycleSHA.MatchString(validation.FleetContractSHA256) || disclosureSHA(d.ObservationJSON) != validation.FleetContractSHA256 ||
		observation.SchemaVersion != "norn.external-removal-fleet-contract-observation/v1" || observation.PlanJSONSHA256 != planJSONSHA256 ||
		observation.PostStateSHA256 != e.PostStateSHA256 || observation.Status != "passed" || observation.AuthorizesApply || observation.ReleasesFence ||
		len(observation.Instances) == 0 || len(observation.Instances) > 256 {
		return operator.ErrInvalid
	}
	for i, address := range observation.Instances {
		if len(address) > 512 || !fleetContractInstance.MatchString(address) || (i > 0 && observation.Instances[i-1] >= address) {
			return operator.ErrInvalid
		}
	}
	return nil
}
