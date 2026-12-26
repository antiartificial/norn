package handler

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// Consume one exact object. encoding/json normally accepts aliases and duplicate names.
func decodeLifecycleEvidenceFields(w http.ResponseWriter, r *http.Request, required map[string]bool) (map[string]json.RawMessage, error) {
	if r.Body == nil {
		return nil, io.EOF
	}
	controller := http.NewResponseController(w)
	if controller.SetReadDeadline(time.Now().Add(15*time.Second)) == nil {
		defer controller.SetReadDeadline(time.Time{})
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxControlJSONBody)
	decoder := json.NewDecoder(r.Body)
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return nil, fmt.Errorf("body must be one JSON object")
	}
	values := make(map[string]json.RawMessage, len(required))
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		name, ok := token.(string)
		if !ok {
			return nil, fmt.Errorf("object member name required")
		}
		seen, allowed := required[name]
		if !allowed || seen {
			return nil, fmt.Errorf("unknown, aliased or duplicate member %q", name)
		}
		required[name] = true
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			return nil, err
		}
		if string(raw) == "null" {
			return nil, fmt.Errorf("null member %q", name)
		}
		values[name] = raw
	}
	if end, err := decoder.Token(); err != nil || end != json.Delim('}') {
		return nil, fmt.Errorf("unterminated JSON object")
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, fmt.Errorf("body must contain one JSON object")
	}
	for name, present := range required {
		if !present {
			return nil, fmt.Errorf("missing member %q", name)
		}
	}
	return values, nil
}
