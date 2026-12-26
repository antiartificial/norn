package fleet

import (
	"bytes"
	"fmt"
	"reflect"
	"strconv"

	"gopkg.in/yaml.v3"
)

// PoolProposal is a local, non-authorizing edit to one existing node pool.
// A caller must independently bind the source bytes to a target and commit.
type PoolProposal struct {
	Pool    string  `json:"pool"`
	Size    *string `json:"size,omitempty"`
	Min     *int    `json:"min,omitempty"`
	Desired *int    `json:"desired,omitempty"`
	Max     *int    `json:"max,omitempty"`
}

type PoolFieldChange struct {
	Field  string `json:"field"`
	Before any    `json:"before"`
	After  any    `json:"after"`
}

type PoolProposalResult struct {
	SourceDigest    string
	ResultDigest    string
	Document        []byte
	Validation      *ValidationReport
	Changes         []PoolFieldChange
	AuthorizesApply bool
}

// ProposePoolEdit verifies the exact source, changes only explicitly selected
// fields, and revalidates the result. It neither writes nor authorizes a plan.
func ProposePoolEdit(source []byte, expectedDigest string, change PoolProposal) (*PoolProposalResult, error) {
	if len(source) == 0 || len(source) > 1024*1024 || expectedDigest != Digest(source) {
		return nil, fmt.Errorf("source document or digest differs")
	}
	original, report := ParseAndValidate(source)
	if original == nil || !report.Valid {
		return nil, fmt.Errorf("source fleet document is invalid")
	}
	pool, ok := original.NodePools[change.Pool]
	if !ok || change.Pool == "" || (change.Size == nil && change.Min == nil && change.Desired == nil && change.Max == nil) {
		return nil, fmt.Errorf("existing pool and explicit change required")
	}
	var root yaml.Node
	if err := yaml.Unmarshal(source, &root); err != nil || unsafeYAML(&root) {
		return nil, fmt.Errorf("source YAML contains unsupported structure")
	}
	if len(root.Content) != 1 {
		return nil, fmt.Errorf("source YAML document differs")
	}
	pools := yamlMappingValue(root.Content[0], "nodePools")
	poolNode := yamlMappingValue(pools, change.Pool)
	if poolNode == nil || poolNode.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("pool YAML mapping differs")
	}
	set := func(key, value, tag string) error {
		node := yamlMappingValue(poolNode, key)
		if node == nil || node.Kind != yaml.ScalarNode {
			return fmt.Errorf("explicit pool field %s required", key)
		}
		node.Value, node.Tag, node.Style = value, tag, 0
		return nil
	}
	var changes []PoolFieldChange
	if change.Size != nil && *change.Size != pool.Size {
		if err := set("size", *change.Size, "!!str"); err != nil {
			return nil, err
		}
		changes = append(changes, PoolFieldChange{Field: "size", Before: pool.Size, After: *change.Size})
		pool.Size = *change.Size
	}
	if change.Min != nil && *change.Min != pool.Min {
		if err := set("min", strconv.Itoa(*change.Min), "!!int"); err != nil {
			return nil, err
		}
		changes = append(changes, PoolFieldChange{Field: "min", Before: pool.Min, After: *change.Min})
		pool.Min = *change.Min
	}
	if change.Desired != nil && *change.Desired != pool.Desired {
		if err := set("desired", strconv.Itoa(*change.Desired), "!!int"); err != nil {
			return nil, err
		}
		changes = append(changes, PoolFieldChange{Field: "desired", Before: pool.Desired, After: *change.Desired})
		pool.Desired = *change.Desired
	}
	if change.Max != nil && *change.Max != pool.Max {
		if err := set("max", strconv.Itoa(*change.Max), "!!int"); err != nil {
			return nil, err
		}
		changes = append(changes, PoolFieldChange{Field: "max", Before: pool.Max, After: *change.Max})
		pool.Max = *change.Max
	}
	if len(changes) == 0 {
		return nil, fmt.Errorf("proposal makes no change")
	}
	original.NodePools[change.Pool] = pool
	var output bytes.Buffer
	encoder := yaml.NewEncoder(&output)
	encoder.SetIndent(2)
	if err := encoder.Encode(&root); err != nil {
		return nil, fmt.Errorf("encode proposal: %w", err)
	}
	if err := encoder.Close(); err != nil {
		return nil, fmt.Errorf("finish proposal: %w", err)
	}
	proposed, validation := ParseAndValidate(output.Bytes())
	if proposed == nil || !validation.Valid || !reflect.DeepEqual(proposed, original) {
		return nil, fmt.Errorf("proposal is invalid or changes unselected fields")
	}
	return &PoolProposalResult{SourceDigest: expectedDigest, ResultDigest: Digest(output.Bytes()), Document: append([]byte(nil), output.Bytes()...), Validation: validation, Changes: changes, AuthorizesApply: false}, nil
}

func yamlMappingValue(node *yaml.Node, key string) *yaml.Node {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Kind == yaml.ScalarNode && node.Content[i].Value == key {
			return node.Content[i+1]
		}
	}
	return nil
}

// Anchors, aliases, and merge keys can cause one apparent field edit to affect
// another field. Reject them instead of changing their semantics on export.
func unsafeYAML(node *yaml.Node) bool {
	if node == nil || node.Anchor != "" || node.Kind == yaml.AliasNode || node.Tag == "!!merge" {
		return true
	}
	for _, child := range node.Content {
		if unsafeYAML(child) {
			return true
		}
	}
	return false
}
