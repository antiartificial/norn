package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

type targetRegistrationCustody struct {
	SchemaVersion  string `json:"schemaVersion"`
	Authority      string `json:"authority"`
	Account        string `json:"account"`
	Backend        string `json:"backend"`
	Alias          string `json:"alias"`
	IdempotencyKey string `json:"idempotencyKey"`
	ActorSHA256    string `json:"actorSha256"`
}

func (v targetRegistrationCustody) valid() bool {
	authority, err := url.Parse(v.Authority)
	if err != nil || (authority.Scheme != "http" && authority.Scheme != "https") || authority.Host == "" || authority.User != nil || authority.RawQuery != "" || authority.ForceQuery || authority.Fragment != "" {
		return false
	}
	backend, err := url.Parse(strings.TrimSpace(v.Backend))
	if err != nil || !strings.EqualFold(backend.Scheme, "s3") || backend.Host == "" || backend.User != nil || backend.RawQuery != "" || backend.ForceQuery || backend.Fragment != "" {
		return false
	}
	alias := strings.TrimSpace(v.Alias)
	return v.SchemaVersion == "norn.cli-target-registration/v1" && strings.TrimSpace(v.Account) != "" && (strings.HasPrefix(alias, "cluster:") && len(alias) > len("cluster:") || strings.HasPrefix(alias, "environment:") && len(alias) > len("environment:")) && v.IdempotencyKey != "" && len(v.IdempotencyKey) <= 200 && strings.TrimSpace(v.IdempotencyKey) == v.IdempotencyKey && len(v.ActorSHA256) == 64 && strings.Trim(v.ActorSHA256, "0123456789abcdef") == ""
}

func readTargetRegistrationCustody(path string) (targetRegistrationCustody, error) {
	var value targetRegistrationCustody
	raw, err := readPrivateRetryFile(path)
	if err != nil {
		return value, err
	}
	if err := json.Unmarshal(raw, &value); err != nil || !value.valid() {
		return value, fmt.Errorf("retry file is invalid")
	}
	canonical, err := json.Marshal(value)
	if err != nil || !bytes.Equal(raw, append(canonical, '\n')) {
		return value, fmt.Errorf("retry file is not canonical")
	}
	return value, nil
}
