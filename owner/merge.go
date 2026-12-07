package owner

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strings"
)

// rawFile compares a path in a merge to one parent using Git object IDs.
type rawFile struct {
	from, to string
	same     bool
}

type inheritedFile struct {
	from, to, source string
	parent           int // parent supplying source, or -1 for a deletion
}

type mergePlan struct {
	meta         commitMeta
	parents      [][]rawFile
	checkRenames bool
	inherited    []inheritedFile
	unresolved   map[string]bool
}

// The combined diff lists only paths changed from both parents. A path
// changed from the first parent but absent here matches the second parent.
// If the combined diff shows an addition, check for a rename in that
// parent. For octopus merges compare against each parent directly.
func planMerges(ctx context.Context, repo string, commits []commit) (map[string]*mergePlan, error) {
	plans := make(map[string]*mergePlan)
	var first, combined, other []treeComparison
	for _, c := range commits {
		if len(c.parents) < 2 {
			continue
		}
		plan := &mergePlan{parents: make([][]rawFile, len(c.parents))}
		plans[c.hash] = plan
		first = append(first, treeComparison{c.hash, c.parents[0], 0, plan})
		if len(c.parents) == 2 {
			combined = append(combined, treeComparison{c.hash, "", 1, plan})
		}
	}
	if err := readTrees(ctx, repo, first, false); err != nil {
		return nil, err
	}
	if err := readTrees(ctx, repo, combined, true); err != nil {
		return nil, err
	}
	for _, c := range commits {
		plan := plans[c.hash]
		if plan == nil || len(c.parents) == 2 && !plan.checkRenames {
			continue
		}
		for j := 1; j < len(c.parents); j++ {
			plan.parents[j] = nil
			other = append(other, treeComparison{c.hash, c.parents[j], j, plan})
		}
	}
	if err := readTrees(ctx, repo, other, false); err != nil {
		return nil, err
	}
	for hash, plan := range plans {
		var ok bool
		plan.inherited, plan.unresolved, ok = inheritance(plan.parents)
		plan.parents = nil
		if !ok {
			delete(plans, hash)
		}
	}
	return plans, nil
}

type treeComparison struct {
	hash, parent string
	index        int
	plan         *mergePlan
}

func readTrees(ctx context.Context, repo string, requests []treeComparison, combined bool) error {
	if len(requests) == 0 {
		return nil
	}
	var in strings.Builder
	for _, r := range requests {
		if combined {
			fmt.Fprintln(&in, r.hash)
		} else {
			fmt.Fprintln(&in, r.hash, r.parent)
		}
	}
	args := []string{"diff-tree", "--stdin", "-r", "-z", "--raw", "--always", "--no-abbrev", "--format=%x01%H%x09%ae%x09%an%x09%aI"}
	if combined {
		args = append(args, "-c", "--no-renames")
	} else {
		args = append(args, "-M")
	}
	return readGit(ctx, repo, strings.NewReader(in.String()), args, func(stdout io.Reader) error {
		r := bufio.NewReaderSize(stdout, 32<<10)
		fieldCount := 5 // old mode, new mode, old blob, new blob, status
		if combined {
			fieldCount = 7
		}
		next := 0
		var req treeComparison
		for {
			s, err := readNUL(r)
			if err == io.EOF {
				break
			}
			if err != nil {
				return err
			}
			s = strings.TrimPrefix(s, "\n")
			if s == "" {
				continue
			}
			if s[0] == 1 {
				meta, err := commitHeader(s[1:])
				if err != nil {
					return err
				}
				if next >= len(requests) || meta.Hash != requests[next].hash {
					return fmt.Errorf("git diff-tree: unexpected raw commit %s", meta.Hash)
				}
				req = requests[next]
				next++
				req.plan.meta = meta
				continue
			}
			fields := strings.Fields(s)
			if req.plan == nil || s[0] != ':' || len(fields) != fieldCount {
				return fmt.Errorf("git diff-tree: bad raw diff %q", s)
			}
			path, err := readNUL(r)
			if err != nil {
				return err
			}
			status := fields[len(fields)-1]
			if combined {
				if len(status) != 2 {
					return fmt.Errorf("git diff-tree: bad combined status %q", status)
				}
				if status[1] == 'A' {
					req.plan.checkRenames = true
				}
				if status[1] != 'D' {
					req.plan.parents[1] = append(req.plan.parents[1], rawFile{path, path, status[1] != 'T' && fields[4] == fields[5]})
				}
				continue
			}
			f := rawFile{path, path, fields[2] == fields[3]}
			switch status[0] {
			case 'R':
				f.to, err = readNUL(r)
				if err != nil {
					return err
				}
			case 'A':
				f.from = ""
			case 'D':
				f.to = ""
			case 'T':
				// Git presents a type change as a deletion and an addition.
				// Another parent can still supply an intact file at this path.
				f.same = false
			case 'M':
			default:
				return fmt.Errorf("git diff-tree: unexpected status %q", status)
			}
			req.plan.parents[req.index] = append(req.plan.parents[req.index], f)
		}
		if next != len(requests) {
			return fmt.Errorf("git diff-tree: got %d raw comparisons, want %d", next, len(requests))
		}
		return nil
	})
}

// Match intact files at the same path first, then intact renames in parent
// order, as in applyMerge. Only unresolved files need line-by-line patches.
// Path-limiting a diff can hide a rename source, so request the full patch
// if any unresolved file was renamed.
func inheritance(ds [][]rawFile) ([]inheritedFile, map[string]bool, bool) {
	paths := map[string]bool{}
	others := make([]map[string]rawFile, len(ds))
	for j := 1; j < len(ds); j++ {
		others[j] = make(map[string]rawFile, len(ds[j]))
		for _, f := range ds[j] {
			if f.to != "" {
				others[j][f.to] = f
			}
		}
	}
	var changes []inheritedFile
	for _, f := range ds[0] {
		if f.from == f.to && f.same {
			continue
		}
		change := inheritedFile{from: f.from, to: f.to, parent: -1}
		if f.to != "" {
			for j := 1; j < len(ds); j++ {
				g, ok := others[j][f.to]
				if !ok || (g.same && g.from == f.to) {
					change.parent, change.source = j, f.to
					break
				}
			}
			if change.parent < 0 && f.same {
				change.parent, change.source = 0, f.from
			}
			if change.parent < 0 {
				for j := 1; j < len(ds); j++ {
					g := others[j][f.to]
					if g.same {
						change.parent, change.source = j, g.from
						break
					}
				}
			}
			if change.parent < 0 {
				if f.from != "" && f.from != f.to {
					return nil, nil, false
				}
				for j := 1; j < len(ds); j++ {
					g := others[j][f.to]
					if g.from != "" && g.from != g.to {
						return nil, nil, false
					}
				}
				paths[f.to] = true
				continue
			}
		}
		changes = append(changes, change)
	}
	return changes, paths, true
}

func fetchChunk(ctx context.Context, repo string, commits []commit) ([]parsedCommit, error) {
	plans, err := planMerges(ctx, repo, commits)
	if err != nil {
		return nil, err
	}
	var full, partial []commit
	pathset := map[string]bool{}
	for _, c := range commits {
		plan := plans[c.hash]
		if plan == nil {
			full = append(full, c)
		} else if len(plan.unresolved) > 0 {
			partial = append(partial, c)
			for path := range plan.unresolved {
				pathset[path] = true
			}
		}
	}
	// Leave room for options and the environment. A large path union can
	// use an unrestricted diff and still discard unrelated files below.
	var paths []string
	var size int
	for path := range pathset {
		size += len(path) + 1
		if size > 12<<10 {
			paths = nil
			break
		}
		paths = append(paths, path)
	}
	patches := make(map[string]parsedCommit, len(commits))
	if err := readPatches(ctx, repo, full, nil, func(pc parsedCommit) { patches[pc.meta.Hash] = pc }); err != nil {
		return nil, err
	}
	if err := readPatches(ctx, repo, partial, paths, func(pc parsedCommit) {
		plan := plans[pc.meta.Hash]
		for j, ds := range pc.diffs {
			kept := ds[:0]
			for _, fd := range ds {
				if plan.unresolved[fd.to] || fd.to == "" && plan.unresolved[fd.from] {
					kept = append(kept, fd)
				}
			}
			clear(ds[len(kept):])
			pc.diffs[j] = kept
		}
		patches[pc.meta.Hash] = pc
	}); err != nil {
		return nil, err
	}
	out := make([]parsedCommit, 0, len(commits))
	for _, c := range commits {
		pc := patches[c.hash]
		if plan := plans[c.hash]; plan != nil {
			pc.meta = plan.meta
			pc.inherited = plan.inherited
		}
		if err := resolveBinaryChanges(ctx, repo, &pc); err != nil {
			return nil, err
		}
		out = append(out, pc)
	}
	return out, nil
}
