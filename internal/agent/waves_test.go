package agent

import (
	"path/filepath"
	"testing"
)

func editJob(name string, paths ...string) toolJob {
	return toolJob{part: nil, action: "edit", paths: paths}
}

func waveNames(waves [][]toolJob) [][]string {
	out := make([][]string, 0, len(waves))
	for _, w := range waves {
		var row []string
		for _, j := range w {
			row = append(row, j.action)
		}
		out = append(out, row)
	}
	return out
}

func TestPlanWavesDisjointFilesShareWave(t *testing.T) {
	a := editJob("a", "a.go")
	b := editJob("b", "b.go")
	waves := planWaves([]toolJob{a, b}, "/work")
	if len(waves) != 1 || len(waves[0]) != 2 {
		t.Fatalf("disjoint edits should share one wave, got %v", waveNames(waves))
	}
}

func TestPlanWavesSameFileSerializes(t *testing.T) {
	a := editJob("a", "a.go")
	b := editJob("b", filepath.Join("/work", "a.go")) // same file, other spelling
	waves := planWaves([]toolJob{a, b}, "/work")
	if len(waves) != 2 || len(waves[0]) != 1 || len(waves[1]) != 1 {
		t.Fatalf("same file must serialize in model order, got %v", waveNames(waves))
	}
}

func TestPlanWavesExclusiveJobsAlone(t *testing.T) {
	shell := toolJob{action: "bash", paths: []string{"*"}}
	git := toolJob{action: "git"}
	a := editJob("a", "a.go")
	waves := planWaves([]toolJob{shell, a, git}, "/work")
	if len(waves) != 3 {
		t.Fatalf("shell and git need waves of one, got %v", waveNames(waves))
	}
	if len(waves[0]) != 1 || waves[0][0].action != "bash" {
		t.Fatalf("first wave should be the shell alone: %v", waveNames(waves))
	}
	if len(waves[1]) != 1 || waves[1][0].action != "edit" {
		t.Fatalf("second wave should be the edit: %v", waveNames(waves))
	}
}

func TestPlanWavesMultiEditOverlap(t *testing.T) {
	a := editJob("a", "x.go", "y.go")
	b := editJob("b", "y.go", "z.go")
	waves := planWaves([]toolJob{a, b}, "/work")
	if len(waves) != 2 {
		t.Fatalf("overlapping multi-edits must not run side by side, got %v", waveNames(waves))
	}
}
