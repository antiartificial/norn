package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestRehearsalFailClosed(t *testing.T) {
	for _, failure := range []string{"bootstrap", "retirement"} {
		t.Run(failure, func(t *testing.T) {
			f := validFixture()
			r := evaluate(f, testNow)
			var called []string
			step := func(area string) localCheck {
				return func(ctx context.Context, run string) error {
					if run != f.Binding.Run || ctx.Err() != nil {
						t.Fatal("wrong run or canceled check")
					}
					if _, ok := ctx.Deadline(); !ok {
						t.Fatal("unbounded check")
					}
					called = append(called, area)
					if area == failure {
						return errors.New("private diagnostic")
					}
					return nil
				}
			}
			r.rehearse(f.Binding.Run, step("bootstrap"), step("retirement"))
			if !reflect.DeepEqual(called, []string{"bootstrap", "retirement"}) || r.LiveActionsAuthorized || len(r.Blockers) != 1 || r.Blockers[0] != failure+": local rehearsal failed" {
				t.Fatal(r, called)
			}
			if (r.Local.Bootstrap == "failed") != (failure == "bootstrap") || (r.Local.Retirement == "failed") != (failure == "retirement") {
				t.Fatal(r.Local)
			}
		})
	}
}

func TestLocalRehearsalCLI(t *testing.T) {
	for _, tc := range []struct {
		at   time.Time
		want int
	}{{testNow, 0}, {testNow.Add(5 * time.Minute), 1}} {
		var out, stderr bytes.Buffer
		code := run([]string{"-evidence", "testdata/complete.json", "-rehearse"}, &out, &stderr, tc.at)
		var r report
		if code != tc.want || json.Unmarshal(out.Bytes(), &r) != nil || r.LiveActionsAuthorized {
			t.Fatal(code, out.String(), stderr.String())
		}
		if tc.want == 0 {
			if r.Local == nil || r.Local.Bootstrap != "passed" || r.Local.Retirement != "passed" {
				t.Fatal(out.String())
			}
		} else if r.Local != nil || !strings.Contains(out.String(), "stale proof") {
			t.Fatal(out.String())
		}
	}
}
