package owner

import (
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestMainLine(t *testing.T) {
	// a ← b ← d (merge of b and c) ← e, with c branching off a.
	commits := []commit{
		{"a", nil},
		{"b", []string{"a"}},
		{"c", []string{"a"}},
		{"d", []string{"b", "c"}},
		{"e", []string{"d"}},
	}
	got := mainLine(commits)
	want := map[string]int{"a": 0, "b": 1, "d": 2, "e": 3}
	if !maps.Equal(got, want) {
		t.Errorf("mainLine = %v, want %v", got, want)
	}
}

// A binary summary can describe a text file on either side. Git omits
// the hunk headers even when the previous version had tracked owners.
func TestBinaryTransitions(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	git := func(args ...string) {
		t.Helper()
		if _, err := gitCmd(dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	path := "file and other\t[1]"
	var authors []string
	for i, content := range []string{"old\ntext\n", "bin\x00ary", "back\nto\ntext", "bin\x00again", ""} {
		author := fmt.Sprintf("a%d@example.com", i)
		authors = append(authors, author)
		if content == "" {
			git("rm", "--", path)
		} else {
			if err := os.WriteFile(filepath.Join(dir, path), []byte(content), 0644); err != nil {
				t.Fatal(err)
			}
			git("add", "--", path)
		}
		git("-c", "user.name=test", "-c", "user.email="+author, "commit", "-qm", "change")
	}
	want := []int{2, 0, 3, 0, 0}
	commits, err := getCommits(dir, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	i := 0
	err = streamLog(dir, commits, mainLine(commits), 2, &pathFilter{}, nil, func(_ commitMeta, st *replayState) error {
		if st.lines != want[i] || st.Totals[authors[i]] != want[i] {
			t.Errorf("commit %d: lines %d, authors %v, want %d", i, st.lines, st.Totals, want[i])
		}
		i++
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A file type change in an octopus merge can appear in the raw diffs of
// several parents. An intact blob from one parent still needs no patch.
func TestMergePlansTypeChangesPerFile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	git := func(input string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=test", "-c", "user.email=test@example.com"}, args...)...)
		cmd.Dir = dir
		cmd.Stdin = strings.NewReader(input)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("", "init", "-q")
	blob := func(body string) string { return git(body, "hash-object", "-w", "--stdin") }
	file, link, empty := blob("regular\n"), blob("target"), blob("")
	tree := func(mode, id, other string) string {
		return git(fmt.Sprintf("%s blob %s\tkind\n100644 blob %s\tother\n", mode, id, other), "mktree")
	}
	left := git("left", "commit-tree", tree("100644", file, file))
	right := git("right", "commit-tree", tree("120000", link, link))
	third := git("third", "commit-tree", tree("100644", blob("third\n"), empty))
	for _, tc := range []struct {
		name, mode, kind string
		inherited        bool
	}{
		{"inherited symlink", "120000", link, true}, {"new empty regular file", "100644", empty, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parents := []string{left, right, third}
			if !tc.inherited {
				parents[0], parents[1] = parents[1], parents[0]
			}
			hash := git("merge", "commit-tree", tree(tc.mode, tc.kind, blob("resolved\n")), "-p", parents[0], "-p", parents[1], "-p", parents[2])
			cs := []commit{{hash, parents}}
			plans, err := planMerges(t.Context(), dir, cs)
			if err != nil {
				t.Fatal(err)
			}
			p := plans[hash]
			if p == nil {
				t.Fatal("unrelated type change forced full patches against every parent")
			}
			if p.unresolved["kind"] == tc.inherited || !p.unresolved["other"] {
				t.Errorf("unresolved paths: %v", p.unresolved)
			}
			history, err := getCommits(dir, hash)
			if err != nil {
				t.Fatal(err)
			}
			err = streamLog(dir, history, mainLine(history), 2, &pathFilter{}, nil, func(c commitMeta, st *replayState) error {
				if c.Hash == hash {
					want := 1
					if tc.inherited {
						want++
					}
					if st.lines != want {
						t.Errorf("merged tree has %d lines, want %d", st.lines, want)
					}
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}
