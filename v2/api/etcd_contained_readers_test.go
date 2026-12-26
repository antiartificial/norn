package main

import "testing"

func TestContainedReaderSeparation(t *testing.T) {
	subjects := []string{"fleet-contained-review-verifier:qualification", "fleet-contained-review-operator:qualification", "fleet-contained-review-collector:qualification", journalSubject, authoritySubject}
	ids := map[string]string{}
	for _, subject := range subjects {
		ids[subject] = subject
	}
	if !validReaderSet(ids) {
		t.Fatal("distinct set rejected")
	}
	for _, a := range subjects {
		for _, b := range subjects {
			if a == b {
				continue
			}
			ids[a] = ids[b]
			if validReaderSet(ids) {
				t.Fatal("role collision accepted", a, b)
			}
			ids[a] = a
		}
	}
}
