// git.go — git subprocess helpers and parallel streaming log parser.

package owner

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"sync"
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

// commitMeta is the metadata we need per commit.
type commitMeta struct {
	Hash        string
	AuthorEmail string
	AuthorName  string
	Date        time.Time
}

// selectFolders chooses up to n folders to chart, from the tree of branch
// (see pickFolders). Lines are counted with git grep, which leaves binary
// files out, as the line ownership does.
func selectFolders(repo, branch string, n int, filter *pathFilter) (folderSelection, error) {
	files, err := countTextLines(context.Background(), repo, branch, nil)
	if err != nil {
		return folderSelection{}, err
	}
	return pickFolders(files, n, filter), nil
}

func countTextLines(ctx context.Context, repo, ref string, paths []string) ([]fileLines, error) {
	var files []fileLines
	args := []string{"--literal-pathspecs", "grep", "--threads=1", "-z", "-I", "-c", "", ref, "--"}
	args = append(args, paths...)
	err := readGit(ctx, repo, nil, args, func(stdout io.Reader) error {
		r := bufio.NewReader(stdout)
		for {
			// NUL terminates the path. Only the count ends in a newline.
			path, err := readNUL(r)
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return err
			}
			count, err := r.ReadString('\n')
			if err != nil {
				return err
			}
			lines, err := strconv.Atoi(strings.TrimSuffix(count, "\n"))
			if err != nil {
				return fmt.Errorf("git grep: unexpected count %q", count)
			}
			files = append(files, fileLines{strings.TrimPrefix(path, ref+":"), lines})
		}
	})
	var exitErr *exec.ExitError
	if err != nil && !(errors.As(err, &exitErr) && exitErr.ExitCode() == 1) {
		return nil, err
	}
	return files, nil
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
	var commits []commit
	err := readGit(context.Background(), repo, nil, []string{"rev-list", "--topo-order", "--reverse", "--parents", branch, "--"}, func(stdout io.Reader) error {
		ids := make(map[string]int)
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 64<<10), 16<<20)
		for sc.Scan() {
			f := strings.Fields(sc.Text())
			if len(f) == 0 {
				continue
			}
			hash := strings.Clone(f[0])
			parents := make([]string, len(f)-1)
			for i, p := range f[1:] {
				if idx, ok := ids[p]; ok {
					parents[i] = commits[idx].hash
				} else {
					parents[i] = strings.Clone(p)
				}
			}
			ids[hash] = len(commits)
			commits = append(commits, commit{hash, parents})
		}
		return sc.Err()
	})
	if err != nil {
		return nil, err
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
	var chain []string
	next := commits[len(commits)-1].hash
	for i := len(commits) - 1; i >= 0; i-- {
		c := commits[i]
		if c.hash != next {
			continue
		}
		chain = append(chain, next)
		if len(c.parents) == 0 {
			break
		}
		next = c.parents[0]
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
	from, to     string
	hunks        []hunk
	binaryChange bool // Git omitted the hunks because either version was binary
}

// parsedCommit is a commit with its changes against each of its parents
// (against the empty tree for a root commit). Parsing is done by the workers,
// so that the main goroutine only applies the changes.
type parsedCommit struct {
	inherited []inheritedFile
	meta      commitMeta
	diffs     [][]fileDiff
}

// ── byte-slice diff header prefixes (avoid sc.Text() allocation per line) ────

var (
	bDiffGit    = []byte("diff --git ")
	bRenameFrom = []byte("rename from ")
	bRenameTo   = []byte("rename to ")
	bMinus      = []byte("--- ")
	bPlus       = []byte("+++ ")
	bHunk       = []byte("@@ ")
	bBinary     = []byte("Binary files ")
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

// readGit streams stdout and reaps the process, including on parser errors.
func readGit(ctx context.Context, repo string, stdin io.Reader, args []string, read func(io.Reader) error) error {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = repo
	cmd.Stdin = stdin
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		return err
	}
	parseErr := read(out)
	out.Close()
	if err = cmd.Wait(); err != nil && parseErr == nil {
		return fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return parseErr
}

func readNUL(r *bufio.Reader) (string, error) {
	s, err := r.ReadString(0)
	if err == io.EOF && len(s) > 0 {
		return "", io.ErrUnexpectedEOF
	}
	return strings.TrimSuffix(s, "\x00"), err
}

func commitHeader(b string) (commitMeta, error) {
	fields := strings.SplitN(b, "\t", 4)
	if len(fields) != 4 {
		return commitMeta{}, fmt.Errorf("git diff-tree: unexpected header %q", b)
	}
	t, err := time.Parse(time.RFC3339, fields[3])
	if err != nil {
		return commitMeta{}, err
	}
	return commitMeta{fields[0], fields[1], fields[2], t}, nil
}

// Git C-quotes names containing tabs, newlines, quotes or backslashes.
func patchPath(b []byte) string {
	s := string(b)
	if strings.HasPrefix(s, "\"") {
		if path, err := strconv.Unquote(s); err == nil {
			return path
		}
	}
	return s
}

func readPatches(ctx context.Context, repo string, commits []commit, paths []string, accept func(parsedCommit)) error {
	if len(commits) == 0 {
		return nil
	}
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
	args := []string{"--literal-pathspecs", "-c", "core.quotePath=false", "diff-tree", "--stdin",
		"--always", "--root", "-p", "-U0", "--find-renames", "--src-prefix=a/", "--dst-prefix=b/", "--no-color",
		"--format=%x00%H%x09%ae%x09%an%x09%aI"}
	if len(paths) > 0 {
		args = append(args, "--no-renames", "--")
		args = append(args, paths...)
	}
	return readGit(ctx, repo, strings.NewReader(in.String()), args, func(stdout io.Reader) error {
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 32<<10), 64<<20)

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
				accept(cur)
				cur = parsedCommit{}
				next++
			}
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
				meta, err := commitHeader(string(b[1:]))
				if err != nil {
					return err
				}
				if next >= len(commits) || meta.Hash != commits[next].hash {
					return fmt.Errorf("git diff-tree: unexpected commit %s", meta.Hash)
				}
				cur.meta = meta
				continue
			}

			switch {
			case bytes.HasPrefix(b, bDiffGit):
				endFile()
				fd = &fileDiff{}
			case fd == nil:
				// Not inside a file's diff.
			case bytes.HasPrefix(b, bRenameFrom):
				fd.from = patchPath(b[len(bRenameFrom):])
			case bytes.HasPrefix(b, bRenameTo):
				fd.to = patchPath(b[len(bRenameTo):])
			case bytes.HasPrefix(b, bBinary):
				if err := fd.binarySummary(b[len(bBinary):]); err != nil {
					return err
				}
			case bytes.HasPrefix(b, bMinus):
				if path, ok := strings.CutPrefix(patchPath(bytes.TrimSuffix(b[len(bMinus):], []byte("\t"))), "a/"); ok {
					fd.from = path
				}
			case bytes.HasPrefix(b, bPlus):
				if path, ok := strings.CutPrefix(patchPath(bytes.TrimSuffix(b[len(bPlus):], []byte("\t"))), "b/"); ok {
					fd.to = path
				}
			case bytes.HasPrefix(b, bHunk):
				h := parseHunk(b)
				fd.hunks = append(fd.hunks, h)
				content = h.oldCount + h.newCount
			}
		}
		endDiff()
		if err := sc.Err(); err != nil {
			return err
		}
		if next != len(commits) {
			return fmt.Errorf("git diff-tree: got %d commits out of %d", next, len(commits))
		}
		return nil
	})
}

// streamLog replays commits (in the order of getCommits) and calls fn with
// each commit and the ownership state of its tree. The diffs are fetched by
// workers concurrent git processes, each on a slice of the commits, and
// applied in order here.
//
// Each commit starts from the state of its first parent. A state is kept only
// while one of its commit's children is still to be replayed, and handed over
// to the last one, so that only the branches being replayed side by side are
// held in memory. Author totals follow the main line. fn must not retain st.
func streamLog(repo string, commits []commit, main map[string]int, workers int, filter *pathFilter, dirs []string, fn func(commitMeta, *replayState) error) error {
	if len(commits) == 0 {
		return nil
	}
	workers = max(1, min(workers, len(commits)))

	// Bound both the work in flight and the distance parsers can get ahead
	// of replay. A slow early merge cannot buffer the rest of the history.
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	defer func() {
		cancel()
		wg.Wait()
	}()
	const batchSize = 128
	type batch struct {
		commits []parsedCommit
		err     error
	}
	var channels []chan batch
	pending := commits
	enqueue := func() {
		if len(pending) == 0 {
			return
		}
		size := min(batchSize, len(pending))
		group := pending[:size]
		pending = pending[size:]
		ch := make(chan batch, 1)
		channels = append(channels, ch)
		wg.Go(func() {
			parsed, err := fetchChunk(ctx, repo, group)
			ch <- batch{parsed, err}
		})
	}
	for range workers {
		enqueue()
	}
	children := make(map[string]int, len(commits))
	for _, c := range commits {
		for _, p := range c.parents {
			children[p]++
		}
	}
	states := make(map[string]*replayState)
	base := newState(filter)
	folders := make(map[string]map[string]int, len(dirs))
	for _, d := range dirs {
		folders[d] = make(map[string]int)
	}
	i := 0
	for len(channels) > 0 {
		b := <-channels[0]
		channels = channels[1:]
		if b.err != nil {
			return b.err
		}
		for _, pc := range b.commits {
			c := commits[i]
			i++
			if pc.meta.Hash != c.hash {
				return fmt.Errorf("replay out of order: got %s, want %s", pc.meta.Hash, c.hash)
			}

			parents := make([]*replayState, len(c.parents))
			for j, p := range c.parents {
				parents[j] = states[p]
				if parents[j] == nil {
					parents[j] = &replayState{index: base.index} // outside a shallow clone
				}
			}
			var st *replayState
			switch {
			case len(parents) == 0:
				st = &replayState{index: base.index}
			case children[c.parents[0]] == 1:
				st = parents[0] // last child: take it over
			default:
				st = parents[0].clone()
			}
			st.Totals, st.folders = nil, nil
			if _, onMain := main[c.hash]; onMain {
				st.Totals, st.folders = base.Totals, folders
			}
			if len(parents) > 1 {
				st.applyMerge(pc.meta.AuthorEmail, parents, pc.diffs, pc.inherited)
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
		enqueue()
	}
	return nil
}
