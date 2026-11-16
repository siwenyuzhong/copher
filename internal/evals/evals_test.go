//go:build evals

package evals

import (
	"flag"
	"path/filepath"
	"testing"
)

var update = flag.Bool("update", false, "record the current run as the baseline")

const dataDir = "testdata/evals"

// TestScenarios runs every scenario in testdata/evals and compares the run with
// the recorded baseline.
//
// Two things can fail here, and they mean different things. An assertion failure
// is behaviour that broke. A baseline difference is behaviour that moved: the
// scenario still passes, and the numbers say the turn now costs a different
// number of provider calls, tokens or tools. That is the half a green test suite
// cannot tell you, and it is the half this file is for.
//
// It is not a CI gate. go test ./... does not build this package at all, and the
// baseline is a snapshot of one scripted provider's arithmetic — refreshing it is
// an explicit -update, reviewed like any other diff.
func TestScenarios(t *testing.T) {
	scenarios, err := Load(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	baseline, err := loadBaseline(filepath.Join(dataDir, "baseline.json"))
	if err != nil {
		t.Fatal(err)
	}
	var entries []Entry
	for _, sc := range scenarios {
		t.Run(sc.Name, func(t *testing.T) {
			f := run(t, sc)
			problems := check(sc, f)
			entry := Entry{
				Name:   sc.Name,
				Pass:   len(problems) == 0,
				Steps:  f.Stats.Consumed,
				Peak:   f.Stats.PeakIn,
				Input:  f.Stats.TotalIn,
				Output: f.Stats.TotalOut,
				Tools:  len(f.Tools),
			}
			entries = append(entries, entry)
			if *update {
				for _, p := range problems {
					t.Errorf("%s", p)
				}
				return
			}
			want, ok := baseline[sc.Name]
			if !ok {
				t.Errorf("%s is not in the baseline: run -update once and read the diff", sc.Name)
			} else {
				for _, d := range compare(want, entry) {
					t.Errorf("behaviour moved since the baseline: %s", d)
				}
			}
			for _, p := range problems {
				t.Errorf("%s", p)
			}
		})
	}
	if *update {
		if err := writeBaseline(filepath.Join(dataDir, "baseline.json"), entries); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %d scenarios to %s", len(entries), filepath.Join(dataDir, "baseline.json"))
	}
}
