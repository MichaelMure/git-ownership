// git.go — git subprocess helpers and parallel streaming log parser.

package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

func gitCmd(dir string, args ...string) ([]byte, error) {
	return gitCmdInput(dir, "", args...)
}

// gitCmdInput runs git with stdin as its input.
func gitCmdInput(dir, stdin string, args ...string) ([]byte, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(stdin)
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git %v: %w — %s", args, err, strings.TrimSpace(errBuf.String()))
	}
	return out.Bytes(), nil
}

// CommitMeta is the metadata we need per commit.
type CommitMeta struct {
	Hash        string
	AuthorEmail string
	AuthorName  string
	Date        time.Time
}

// selectFolders chooses up to n folders to chart, from the tree of branch
// (see pickFolders). Lines are counted with git grep, which leaves binary
// files out, as the line ownership does.
func selectFolders(repo, branch string, n int, filter *pathFilter) (folderSelection, error) {
	out, err := gitCmd(repo, "grep", "-z", "-I", "-c", "", branch, "--")
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		out, err = nil, nil // no text file at all
	}
	if err != nil {
		return folderSelection{}, err
	}
	// Each line is "<branch>:<path>\x00<count>".
	var files []fileLines
	for line := range strings.SplitSeq(string(out), "\n") {
		path, count, ok := strings.Cut(strings.TrimPrefix(line, branch+":"), "\x00")
		if !ok {
			continue
		}
		lines, err := strconv.Atoi(count)
		if err != nil {
			return folderSelection{}, fmt.Errorf("git grep: unexpected count in %q", line)
		}
		files = append(files, fileLines{path, lines})
	}
	return pickFolders(files, n, filter), nil
}

// commit is a node of the history graph.
type commit struct {
	hash    string
	parents []string
}

// getCommits returns every commit reachable from branch, parents before
// children, keeping each line of history together (git's topological order).
// The last one is the tip of branch.
func getCommits(repo, branch string) ([]commit, error) {
	out, err := gitCmd(repo, "rev-list", "--topo-order", "--reverse", "--parents", branch, "--")
	if err != nil {
		return nil, err
	}
	var commits []commit
	for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		if f := strings.Fields(line); len(f) > 0 {
			commits = append(commits, commit{hash: f[0], parents: f[1:]})
		}
	}
	return commits, nil
}

// mainLine returns the position of each commit on the first-parent chain
// leading to the tip, oldest first: the history of the branch itself, into
// which side branches are merged.
func mainLine(commits []commit) map[string]int {
	if len(commits) == 0 {
		return nil
	}
	firstParent := make(map[string]string, len(commits))
	for _, c := range commits {
		if len(c.parents) > 0 {
			firstParent[c.hash] = c.parents[0]
		}
	}
	var chain []string
	for h := commits[len(commits)-1].hash; h != ""; h = firstParent[h] {
		chain = append(chain, h)
	}
	pos := make(map[string]int, len(chain))
	for i, h := range chain {
		pos[h] = len(chain) - 1 - i
	}
	return pos
}

// ── diffs ─────────────────────────────────────────────────────────────────────

// hunk is one change of a -U0 diff: oldCount lines from oldStart replaced by
// newCount lines from newStart (1-indexed). A side with a count of 0 gives
// the line after which the change happens.
type hunk struct {
	oldStart, oldCount, newStart, newCount int
}

// fileDiff is the change of one file between two commits. from is the path
// before ("" for an added file), to the path after ("" for a deleted file).
type fileDiff struct {
	from, to string
	hunks    []hunk
}

// parsedCommit is a commit with its changes against each of its parents
// (against the empty tree for a root commit). Parsing is done by the workers,
// so that the main goroutine only applies the changes.
type parsedCommit struct {
	meta  CommitMeta
	diffs [][]fileDiff
	err   error
}

// ── byte-slice diff header prefixes (avoid sc.Text() allocation per line) ────

var (
	bDiffGit    = []byte("diff --git ")
	bRenameFrom = []byte("rename from ")
	bRenameTo   = []byte("rename to ")
	bMinus      = []byte("--- ")
	bPlus       = []byte("+++ ")
	bHunk       = []byte("@@ ")
	bDevNull    = []byte("/dev/null")
)

// parseHunk parses "@@ -A[,B] +C[,D] @@…" without allocations.
func parseHunk(b []byte) (h hunk) {
	i := 3 // skip "@@ "
	if i >= len(b) || b[i] != '-' {
		return
	}
	i++
	readInt := func() int {
		n := 0
		for i < len(b) && b[i] >= '0' && b[i] <= '9' {
			n = n*10 + int(b[i]-'0')
			i++
		}
		return n
	}
	h.oldStart = readInt()
	h.oldCount = 1
	if i < len(b) && b[i] == ',' {
		i++
		h.oldCount = readInt()
	}
	for i < len(b) && b[i] != '+' {
		i++
	}
	i++ // skip '+'
	h.newStart = readInt()
	h.newCount = 1
	if i < len(b) && b[i] == ',' {
		i++
		h.newCount = readInt()
	}
	return
}

// ── per-chunk worker ──────────────────────────────────────────────────────────

// fetchChunk runs one git diff-tree process over exactly the given commits,
// in that order, diffing a merge against each of its parents. Parsed commits
// are sent on the returned channel, which is closed on finish; a failure is
// sent as a last parsedCommit with err set.
func fetchChunk(repo string, commits []commit) <-chan parsedCommit {
	// Room for the whole chunk (and an error): the chunks are applied one
	// after the other, and a worker that had to wait for its turn would hold
	// its git process back, leaving one at work at a time.
	ch := make(chan parsedCommit, len(commits)+1)
	go func() {
		defer close(ch)
		// One input line per diff: "<commit>" against its parent (or the empty
		// tree), "<merge> <parent>" against each parent of a merge.
		var in strings.Builder
		for _, c := range commits {
			if len(c.parents) < 2 {
				fmt.Fprintln(&in, c.hash)
				continue
			}
			for _, p := range c.parents {
				fmt.Fprintln(&in, c.hash, p)
			}
		}
		cmd := exec.Command("git", "-c", "core.quotePath=false", "diff-tree", "--stdin",
			"--always", "--root", "-p", "-U0", "--find-renames", "--no-color",
			"--format=%x00%H%x09%ae%x09%an%x09%aI",
		)
		cmd.Dir = repo
		cmd.Stdin = strings.NewReader(in.String())
		var errBuf bytes.Buffer
		cmd.Stderr = &errBuf
		stdout, err := cmd.StdoutPipe()
		if err == nil {
			err = cmd.Start()
		}
		if err != nil {
			ch <- parsedCommit{err: err}
			return
		}

		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 64<<20), 64<<20)

		next := 0 // index in commits of the commit being read
		var (
			cur     parsedCommit
			diffs   []fileDiff
			fd      *fileDiff
			content int // lines of the current hunk still to skip
		)
		endFile := func() {
			if fd != nil && (fd.from != "" || fd.to != "") {
				diffs = append(diffs, *fd)
			}
			fd = nil
		}
		// endDiff closes the diff being read, and sends its commit once it
		// has a diff for each parent.
		endDiff := func() {
			endFile()
			if cur.meta.Hash == "" {
				return
			}
			cur.diffs = append(cur.diffs, diffs)
			diffs = nil
			if len(cur.diffs) == max(1, len(commits[next].parents)) {
				ch <- cur
				cur = parsedCommit{}
				next++
			}
		}
		fail := func(err error) {
			stdout.Close()
			cmd.Wait()
			ch <- parsedCommit{err: err}
		}

		for sc.Scan() {
			b := sc.Bytes()
			if len(b) == 0 {
				continue
			}
			// A hunk's own lines, which could look like headers ("--- …").
			if content > 0 && (b[0] == '-' || b[0] == '+') {
				content--
				continue
			}
			if b[0] == '\\' { // "\ No newline at end of file"
				continue
			}
			content = 0
			if b[0] == 0 {
				endDiff()
				parts := strings.SplitN(string(b[1:]), "\t", 4)
				if len(parts) != 4 || next >= len(commits) || parts[0] != commits[next].hash {
					fail(fmt.Errorf("git diff-tree: unexpected header %q", b[1:]))
					return
				}
				t, err := time.Parse(time.RFC3339, parts[3])
				if err != nil {
					fail(fmt.Errorf("git diff-tree: bad date in %q", b[1:]))
					return
				}
				cur.meta = CommitMeta{Hash: parts[0], AuthorEmail: parts[1], AuthorName: parts[2], Date: t}
				continue
			}

			switch {
			case bytes.HasPrefix(b, bDiffGit):
				endFile()
				fd = &fileDiff{}
			case fd == nil:
				// Not inside a file's diff.
			case bytes.HasPrefix(b, bRenameFrom):
				fd.from = string(b[len(bRenameFrom):])
			case bytes.HasPrefix(b, bRenameTo):
				fd.to = string(b[len(bRenameTo):])
			case bytes.HasPrefix(b, bMinus):
				// git ends the line with a tab when the path has a space.
				if src := bytes.TrimSuffix(b[len(bMinus):], []byte("\t")); !bytes.Equal(src, bDevNull) && bytes.HasPrefix(src, []byte("a/")) {
					fd.from = string(src[2:])
				}
			case bytes.HasPrefix(b, bPlus):
				if dst := bytes.TrimSuffix(b[len(bPlus):], []byte("\t")); !bytes.Equal(dst, bDevNull) && bytes.HasPrefix(dst, []byte("b/")) {
					fd.to = string(dst[2:])
				}
			case bytes.HasPrefix(b, bHunk):
				h := parseHunk(b)
				fd.hunks = append(fd.hunks, h)
				content = h.oldCount + h.newCount
			}
		}
		endDiff()
		if err := sc.Err(); err != nil {
			fail(err)
			return
		}
		if err := cmd.Wait(); err != nil {
			ch <- parsedCommit{err: fmt.Errorf("git diff-tree: %w — %s", err, strings.TrimSpace(errBuf.String()))}
			return
		}
		if next != len(commits) {
			ch <- parsedCommit{err: fmt.Errorf("git diff-tree: got %d commits out of %d", next, len(commits))}
		}
	}()
	return ch
}

// ── parallel coordinator ──────────────────────────────────────────────────────

// streamLog replays commits (in the order of getCommits) and calls fn with
// each commit and the ownership state of its tree. The diffs are fetched by
// workers concurrent git processes, each on a slice of the commits, and
// applied in order here.
//
// Each commit starts from the state of its first parent. A state is kept only
// while one of its commit's children is still to be replayed, and handed over
// to the last one, so that only the branches being replayed side by side are
// held in memory. fn must not keep the state.
func streamLog(repo string, commits []commit, workers int, filter *pathFilter, fn func(CommitMeta, *State) error) error {
	if len(commits) == 0 {
		return nil
	}
	workers = max(1, min(workers, len(commits)))

	// Split commits into workers chunks; last chunk absorbs the remainder.
	// Launch all workers now so git processes overlap with each other
	// and with our application work.
	chunkSize := len(commits) / workers
	channels := make([]<-chan parsedCommit, workers)
	for k := range channels {
		end := (k + 1) * chunkSize
		if k == workers-1 {
			end = len(commits)
		}
		channels[k] = fetchChunk(repo, commits[k*chunkSize:end])
	}

	children := make(map[string]int, len(commits))
	for _, c := range commits {
		for _, p := range c.parents {
			children[p]++
		}
	}
	states := make(map[string]*State)

	i := 0
	for _, ch := range channels {
		for pc := range ch {
			if pc.err != nil {
				return pc.err
			}
			c := commits[i]
			i++
			if pc.meta.Hash != c.hash {
				return fmt.Errorf("replay out of order: got %s, want %s", pc.meta.Hash, c.hash)
			}

			parents := make([]*State, len(c.parents))
			for j, p := range c.parents {
				parents[j] = states[p]
				if parents[j] == nil {
					parents[j] = newState(filter) // outside a shallow clone
				}
			}
			var st *State
			switch {
			case len(parents) == 0:
				st = newState(filter)
			case children[c.parents[0]] == 1:
				st = parents[0] // last child: take it over
			default:
				st = parents[0].clone()
			}
			if len(parents) > 1 {
				st.applyMerge(pc.meta.AuthorEmail, parents, pc.diffs)
			} else {
				st.applyDiff(pc.meta.AuthorEmail, pc.diffs[0])
			}

			for _, p := range c.parents {
				if children[p]--; children[p] == 0 {
					delete(states, p)
				}
			}
			if children[c.hash] > 0 {
				states[c.hash] = st
			}
			if err := fn(pc.meta, st); err != nil {
				return err
			}
		}
	}
	return nil
}
