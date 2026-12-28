package labretire

import (
	"bytes"
	"encoding/json"
	"testing"
)

const run = "lab-21"
const region = "test-1"

func TestRestartIsReadOnly(t *testing.T) {
	f, m := Fixture(run, region)
	before, err := json.Marshal([2]Proof{f, m})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		var checkpoint [2]Proof
		if err := json.Unmarshal(before, &checkpoint); err != nil {
			t.Fatal(err)
		}
		if err := Check(run, region, checkpoint[0], checkpoint[1]); err != nil {
			t.Fatal(err)
		}
		after, err := json.Marshal(checkpoint)
		if err != nil || !bytes.Equal(before, after) {
			t.Fatal("changed retained evidence")
		}
	}
}

func TestRejectUnsafeCleanup(t *testing.T) {
	cases := map[string]func(*Proof){
		"foreign run":    func(p *Proof) { p.Run = "another" },
		"wrong role":     func(p *Proof) { p.Role = "other" },
		"missing export": func(p *Proof) { p.Export = nil },
		"changed export": func(p *Proof) { p.Export = append(p.Export, ' ') },
		"nonempty export": func(p *Proof) {
			p.Export = bytes.Replace(p.Export, []byte("[]"), []byte(`["orphan"]`), 1)
			p.ExportSHA256 = hash(p.Export)
		},
		"duplicate field": func(p *Proof) {
			p.Admission = bytes.Replace(p.Admission, []byte(`"run_id":"lab-21"`), []byte(`"run_id":"other","run_id":"lab-21"`), 1)
		},
		"trailing data":            func(p *Proof) { p.Admission = append(p.Admission, []byte("{}")...) },
		"wrong type":               func(p *Proof) { p.Admission = bytes.Replace(p.Admission, []byte("string"), []byte("number"), 1) },
		"wrong value":              func(p *Proof) { p.Admission = bytes.Replace(p.Admission, []byte(`"lab-21"`), []byte("1"), 1) },
		"altered independent view": func(p *Proof) { p.Shown["expires_at"] = "2027-01-01T00:00:00Z" },
		"wrong run in both": func(p *Proof) {
			p.Admission = bytes.ReplaceAll(p.Admission, []byte(run), []byte("wrong"))
			p.Shown["run_id"] = "wrong"
			if p.Role == "fleet" {
				p.Shown["management_run_id"] = "wrong"
			}
		},
		"missing read":        func(p *Proof) { p.Reads = p.Reads[:1] },
		"same observation":    func(p *Proof) { p.Reads[1] = p.Reads[0] },
		"partial":             func(p *Proof) { p.Reads[0].Complete = false },
		"unknown inventory":   func(p *Proof) { p.Reads[0].Resources = nil },
		"resource reappeared": func(p *Proof) { p.Reads[1].Resources = []string{"node"} },
		"wrong bucket":        func(p *Proof) { p.Reads[1].Bucket += "x" },
		"wrong region":        func(p *Proof) { p.Reads[1].Region = "another" },
		"unknown key":         func(p *Proof) { p.Reads[1].Objects[1].Key += ".other" },
		"active lock": func(p *Proof) {
			r := &p.Reads[1]
			r.Objects = append(r.Objects, Object{Kind: "current", Key: r.Objects[0].Key + ".tflock"})
		},
		"incomplete upload": func(p *Proof) { p.Reads[1].Objects[2].Kind = "multipart" },
		"missing state":     func(p *Proof) { p.Reads[0].Objects = p.Reads[0].Objects[1:] },
		"duplicate version": func(p *Proof) { r := &p.Reads[0]; r.Objects = append(r.Objects, r.Objects[1]) },
	}
	for name, change := range cases {
		for i, role := range []string{"fleet", "management"} {
			t.Run(role+"/"+name, func(t *testing.T) {
				f, m := Fixture(run, region)
				change([]*Proof{&f, &m}[i])
				if err := Check(run, region, f, m); err == nil {
					t.Fatal("incorrectly eligible")
				}
			})
		}
	}
}
func TestCrossRootReadReuse(t *testing.T) {
	f, m := Fixture(run, region)
	m.Reads[0].ID = f.Reads[1].ID
	if Check(run, region, f, m) == nil {
		t.Fatal("cross-root replay")
	}
}

func TestRetainedHistoryOrderAndDrift(t *testing.T) {
	f, m := Fixture(run, region)
	items := f.Reads[1].Objects
	items[0], items[1] = items[1], items[0]
	if err := Check(run, region, f, m); err != nil {
		t.Fatal(err)
	}
	items[0].Version = "v4"
	if Check(run, region, f, m) == nil {
		t.Fatal("changed version set")
	}
}
