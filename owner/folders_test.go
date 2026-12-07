package owner

import (
	"maps"
	"slices"
	"testing"
)

// repoFiles turns a file path → line count map into a file list.
func repoFiles(lines map[string]int) []fileLines {
	var files []fileLines
	for _, path := range slices.Sorted(maps.Keys(lines)) {
		files = append(files, fileLines{path, lines[path]})
	}
	return files
}

func TestPickFolders(t *testing.T) {
	tests := []struct {
		name         string
		n            int
		files        map[string]int
		wantDirs     []string
		wantCombined []string
	}{
		{
			name:     "balanced top level keeps the largest",
			n:        3,
			files:    map[string]int{"a/f": 50, "b/f": 40, "c/f": 30, "d/f": 20},
			wantDirs: []string{"a", "b", "c"},
		},
		{
			name: "big subfolders are charted along with their parent before small folders",
			n:    4,
			files: map[string]int{
				"a/f": 100, "b/f": 1, "b/x/f": 40, "b/y/f": 30, "c/f": 10, "d/f": 10,
			},
			// b/ keeps its chart, as its own file means it can't be combined.
			wantDirs: []string{"a", "b", "b/x", "b/y"},
		},
		{
			name: "a folder holding most of the repo is drilled into",
			n:    3,
			files: map[string]int{
				"src/f": 10, "src/a/f": 400, "src/b/f": 300, "src/c/f": 200, "test/f": 50, "misc/f": 40,
			},
			wantDirs: []string{"src/a", "src/b", "src/c"},
		},
		{
			name: "subfolders that complete a folder free a slot",
			n:    4,
			files: map[string]int{
				"a/x/f": 30, "a/y/f": 20, "b/f": 40, "c/f": 30, "d/f": 10,
			},
			wantDirs:     []string{"b", "a/x", "c", "a/y"},
			wantCombined: []string{"a"},
		},
		{
			name: "own lines keep a folder from being combined",
			n:    4,
			files: map[string]int{
				"a/f": 1, "a/x/f": 30, "a/y/f": 20, "b/f": 40, "c/f": 30, "d/f": 10,
			},
			wantDirs: []string{"a", "b", "a/x", "c"},
		},
		{
			name: "lines in a hidden subfolder keep a folder from being combined",
			n:    4,
			files: map[string]int{
				"a/.gen/f": 1, "a/x/f": 30, "a/y/f": 20, "b/f": 40, "c/f": 30, "d/f": 10,
			},
			wantDirs: []string{"a", "b", "a/x", "c"},
		},
		{
			name: "a folder wins over its only subfolder",
			n:    3,
			files: map[string]int{
				"a/x/f": 50, "b/f": 40, "c/f": 30, "d/f": 10,
			},
			wantDirs: []string{"a", "b", "c"},
		},
		{
			name: "combined folders nest",
			n:    3,
			files: map[string]int{
				"s/i/f": 20, "s/b/p/f": 20, "s/b/q/f": 20, "m/f": 10,
			},
			wantDirs:     []string{"s/b/p", "s/b/q", "s/i"},
			wantCombined: []string{"s", "s/b"},
		},
		{
			name: "files without lines don't count",
			n:    3,
			files: map[string]int{
				"a/x/f": 30, "a/y/f": 20, "a/logo.png": 0, "b/f": 40, "c/f": 25,
			},
			wantDirs:     []string{"b", "a/x", "a/y"},
			wantCombined: []string{"a"},
		},
		{
			name:  "no folders",
			n:     3,
			files: map[string]int{"f": 40},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := pickFolders(repoFiles(tt.files), tt.n, &pathFilter{})
			if !slices.Equal(got.Dirs, tt.wantDirs) {
				t.Errorf("Dirs = %q, want %q", got.Dirs, tt.wantDirs)
			}
			if !slices.Equal(got.Combined, tt.wantCombined) {
				t.Errorf("Combined = %q, want %q", got.Combined, tt.wantCombined)
			}
		})
	}
}

func TestPickFoldersLines(t *testing.T) {
	files := repoFiles(map[string]int{
		"f": 7, "a/x/f": 30, "a/y/f": 20, "b/f": 40, "c/f": 30, "d/f": 10, ".github/f": 70,
	})
	got := pickFolders(files, 4, &pathFilter{})
	want := map[string]int{"a": 50, "a/x": 30, "a/y": 20, "b": 40, "c": 30}
	if !maps.Equal(got.Lines, want) {
		t.Errorf("Lines = %v, want %v", got.Lines, want)
	}
	// Hidden folders are left out, as before.
	if got.TotalLines != 137 {
		t.Errorf("TotalLines = %d, want 137", got.TotalLines)
	}
}
