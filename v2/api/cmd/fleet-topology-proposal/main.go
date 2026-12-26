// fleet-topology-proposal transforms supplied source bytes only. It has no
// network, repository-write or authority capabilities.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"norn/v2/api/fleet"
)

type request struct {
	Source       []byte  `json:"source"`
	SourceDigest string  `json:"sourceDigest"`
	Pool         string  `json:"pool"`
	Size         *string `json:"size,omitempty"`
	Min          *int    `json:"min,omitempty"`
	Desired      *int    `json:"desired,omitempty"`
	Max          *int    `json:"max,omitempty"`
}

type response struct {
	SchemaVersion   string                  `json:"schemaVersion"`
	SourceDigest    string                  `json:"sourceDigest"`
	ResultDigest    string                  `json:"resultDigest"`
	Document        []byte                  `json:"document"`
	Changes         []fleet.PoolFieldChange `json:"changes"`
	AuthorizesApply bool                    `json:"authorizesApply"`
	AuthorizesPlan  bool                    `json:"authorizesPlan"`
}

func run(in io.Reader, out io.Writer) error {
	raw, err := io.ReadAll(io.LimitReader(in, 2*1024*1024+1))
	if err != nil || len(raw) > 2*1024*1024 {
		return fmt.Errorf("proposal input too large or unavailable")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var input request
	if err := decoder.Decode(&input); err != nil {
		return fmt.Errorf("invalid proposal request")
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		return fmt.Errorf("trailing proposal input")
	}
	result, err := fleet.ProposePoolEdit(input.Source, input.SourceDigest, fleet.PoolProposal{Pool: input.Pool, Size: input.Size, Min: input.Min, Desired: input.Desired, Max: input.Max})
	if err != nil {
		return fmt.Errorf("proposal rejected: %w", err)
	}
	return json.NewEncoder(out).Encode(response{SchemaVersion: "norn.fleet-topology-proposal/v1", SourceDigest: result.SourceDigest, ResultDigest: result.ResultDigest, Document: result.Document, Changes: result.Changes, AuthorizesApply: false, AuthorizesPlan: false})
}

func main() {
	if err := run(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
