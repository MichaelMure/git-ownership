package main

import (
	"maps"
	"slices"
	"testing"
)

func TestRenameAcrossFilterBoundary(t *testing.T) {
	filter, err := newPathFilter(nil, []string{"vendor/"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	filtered := newState(filter)
	unfiltered := newState(&pathFilter{})

	steps := []struct {
		author string
		diffs  []fileDiff
		want   map[string]int // filtered totals after this step
	}{
		{"alice", []fileDiff{{to: "vendor/a.txt", hunks: []hunk{{0, 0, 1, 10}}}},
			map[string]int{}},
		// Moving into a tracked path brings alice's lines along.
		{"bob", []fileDiff{{from: "vendor/a.txt", to: "pkg/a.txt"}},
			map[string]int{"alice": 10}},
		// Later hunks apply against the real content.
		{"carol", []fileDiff{{from: "pkg/a.txt", to: "pkg/a.txt", hunks: []hunk{{1, 1, 1, 2}}}},
			map[string]int{"alice": 9, "carol": 2}},
		// Moving back out removes the lines from the totals...
		{"dave", []fileDiff{{from: "pkg/a.txt", to: "vendor/b.txt"}},
			map[string]int{}},
		// ...and edits while excluded are remembered.
		{"erin", []fileDiff{{from: "vendor/b.txt", to: "vendor/b.txt", hunks: []hunk{{11, 0, 12, 3}}}},
			map[string]int{}},
		{"frank", []fileDiff{{from: "vendor/b.txt", to: "lib/b.txt"}},
			map[string]int{"alice": 9, "carol": 2, "erin": 3}},
	}
	for i, s := range steps {
		filtered.applyDiff(s.author, s.diffs)
		unfiltered.applyDiff(s.author, s.diffs)
		if !maps.Equal(filtered.Totals, s.want) {
			t.Fatalf("step %d (%s): totals = %v, want %v", i, s.author, filtered.Totals, s.want)
		}
	}

	// Filtering must not change who owns what.
	if !maps.EqualFunc(filtered.Files, unfiltered.Files, slices.Equal[[]Seg]) {
		t.Errorf("tracked files differ from unfiltered run:\n%v\n%v", filtered.Files, unfiltered.Files)
	}
	if len(filtered.Untracked) != 0 {
		t.Errorf("untracked files left behind: %v", filtered.Untracked)
	}
}
