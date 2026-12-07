package owner

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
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

	// Every moved path ends up with the same ownership in both replays.
	for _, path := range []string{"vendor/a.txt", "pkg/a.txt", "vendor/b.txt", "lib/b.txt"} {
		if !slices.Equal(filtered.file(path), unfiltered.file(path)) {
			t.Errorf("different ownership for %q after filtering", path)
		}
		if path != "lib/b.txt" && len(filtered.file(path)) != 0 {
			t.Errorf("ownership retained at old path %q", path)
		}
	}
}

// TestReplayMatchesBlame replays a small history full of merges and checks
// that every author ends up owning what git blame gives them at the tip.
func TestReplayMatchesBlame(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found")
	}
	dir := t.TempDir()
	git := func(author string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME="+author, "GIT_AUTHOR_EMAIL="+author+"@example.com",
			"GIT_COMMITTER_NAME="+author, "GIT_COMMITTER_EMAIL="+author+"@example.com",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	write := func(path string, lines ...string) {
		t.Helper()
		full := filepath.Join(dir, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(author string) {
		t.Helper()
		git(author, "add", "-A")
		git(author, "commit", "-q", "-m", "work by "+author)
	}

	git("alice", "init", "-q", "-b", "main")
	write("a.txt", "a1", "a2", "a3", "a4", "a5")
	write("b.txt", "b1", "b2", "b3")
	write("e.txt", "e1", "e2", "e3", "e4")
	write("my file.txt", "s1", "s2")
	write("café.sql", "-- comment", "select 1;")
	write("r.txt", "r1", "r2", "r3")
	weirdPath := "odd/first\nsecond\t[1].txt"
	write(weirdPath, "old1", "old2")
	commit("alice")

	// A clean merge of a branch that edits and adds files.
	git("bob", "checkout", "-q", "-b", "feature")
	write("a.txt", "a1", "bob2", "a3", "a4", "a5")
	write("c.txt", "c1", "c2", "c3", "c4")
	write("my file.txt", "s1", "bob s2")
	write("café.sql", "++ not a header", "select 1;")
	commit("bob")
	git("carol", "checkout", "-q", "main")
	write("a.txt", "a1", "a2", "a3", "a4", "a5", "a6", "a7")
	git("carol", "mv", "b.txt", "d.txt")
	commit("carol")
	git("dave", "merge", "-q", "--no-ff", "-m", "merge feature", "feature")

	// A conflict, resolved to a line found in neither parent.
	git("erin", "checkout", "-q", "-b", "fix")
	write(weirdPath, "new1", "new2", "new3")
	write("a.txt", "erin1", "bob2", "a3", "a4", "a5", "a6", "a7")
	commit("erin")
	git("frank", "checkout", "-q", "main")
	write("a.txt", "frank1", "bob2", "a3", "a4", "a5", "a6", "a7")
	commit("frank")
	cmd := exec.Command("git", "merge", "-q", "fix")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	if err := cmd.Run(); err == nil {
		t.Fatal("expected a merge conflict")
	}
	write("a.txt", "grace1", "bob2", "a3", "a4", "a5", "a6", "a7")
	git("grace", "add", "a.txt")
	git("grace", "commit", "-q", "--no-edit")

	// A merge that moves and deletes files on its own.
	git("heidi", "checkout", "-q", "-b", "side")
	write("f.txt", "f1", "f2", "f3")
	commit("heidi")
	git("ivan", "checkout", "-q", "main")
	write("e.txt", "e1", "e2", "ivan3", "e4")
	commit("ivan")
	git("judy", "merge", "-q", "--no-ff", "--no-commit", "side")
	if err := os.Mkdir(filepath.Join(dir, "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	git("judy", "mv", "e.txt", "dir/e.txt")
	git("judy", "rm", "-q", "c.txt")
	git("judy", "commit", "-q", "-m", "merge side")

	// A merge taking a file as is from a branch that removed a line and put
	// it back: the line is no longer alice's, though the main line has it.
	git("oscar", "checkout", "-q", "-b", "revert")
	write("r.txt", "r1", "r3")
	commit("oscar")
	write("r.txt", "r1", "r2", "r3", "r4")
	commit("pat")
	git("quinn", "checkout", "-q", "main")
	write("q.txt", "q1")
	commit("quinn")
	git("rob", "merge", "-q", "--no-ff", "-m", "merge revert", "revert")

	// An octopus merge.
	git("kim", "checkout", "-q", "-b", "o1")
	write("g.txt", "g1", "g2")
	commit("kim")
	git("leo", "checkout", "-q", "-b", "o2", "main")
	write("h.txt", "h1")
	commit("leo")
	git("mia", "checkout", "-q", "main")
	git("mia", "merge", "-q", "--no-ff", "-m", "octopus", "o1", "o2")

	// Back on the main line.
	write("dir/e.txt", "ned1", "e2", "ivan3", "e4")
	commit("ned")

	// What git blame says at the tip.
	want := make(map[string]int)
	for file := range strings.SplitSeq(strings.TrimSuffix(git("x", "ls-files", "-z"), "\x00"), "\x00") {
		for _, line := range strings.Split(git("x", "blame", "--line-porcelain", "HEAD", "--", file), "\n") {
			if mail, ok := strings.CutPrefix(line, "author-mail <"); ok {
				want[strings.TrimSuffix(mail, ">")]++
			}
		}
	}

	commits, err := getCommits(dir, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	folders, err := selectFolders(dir, "HEAD", 10, &pathFilter{})
	if err != nil || folders.Lines["odd"] != 3 {
		t.Fatalf("folder selection with a quoted path: %v, %v", folders, err)
	}
	for _, workers := range []int{1, 3} {
		var got map[string]int
		err := streamLog(dir, commits, mainLine(commits), workers, &pathFilter{}, nil, func(c commitMeta, st *replayState) error {
			if c.Hash == commits[len(commits)-1].hash {
				got = maps.Clone(st.Totals)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if !maps.Equal(got, want) {
			t.Errorf("workers=%d: totals at the tip = %v, git blame = %v", workers, got, want)
		}
	}
}

// Keep two branches alive while both write to shared and separate pages.
func TestForksPreserveFileVersions(t *testing.T) {
	parent := newState(&pathFilter{})
	base := parent.index.author("base")
	for i := range pageSize*pageSize + 1 {
		parent.setFile(strconv.Itoa(i), []segment{{base, 1}})
	}
	child := parent.clone()
	// The coordinator only attaches author totals to the main line.
	child.Totals = nil
	other := child.index.author("other")
	paths := []string{"0", strconv.Itoa(pageSize), strconv.Itoa(pageSize * pageSize)}
	for _, p := range paths {
		child.setFile(p, []segment{{other, 2}})
	}
	parent.setFile("1", nil)
	for _, p := range paths {
		if got := parent.file(p); !slices.Equal(got, []segment{{base, 1}}) {
			t.Errorf("parent[%s] = %v", p, got)
		}
		if got := child.file(p); !slices.Equal(got, []segment{{other, 2}}) {
			t.Errorf("child[%s] = %v", p, got)
		}
	}
	if got := child.file("1"); !slices.Equal(got, []segment{{base, 1}}) {
		t.Errorf("parent deletion changed child: %v", got)
	}
}
