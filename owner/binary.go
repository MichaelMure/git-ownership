package owner

import (
	"bytes"
	"context"
	"fmt"
	"strings"
)

// Patch output omits ---/+++ headers for binary changes. For a rename Git
// already supplied both paths. Otherwise the names either include /dev/null
// or are identical apart from a/ and b/, even if they contain " and ".
func (fd *fileDiff) binarySummary(summary []byte) error {
	names := bytes.TrimSuffix(summary, []byte(" differ"))
	switch {
	case fd.from != "" && fd.to != "": // rename headers
	case bytes.HasPrefix(names, []byte("/dev/null and ")):
		fd.to = strings.TrimPrefix(patchPath(names[len("/dev/null and "):]), "b/")
	case bytes.HasSuffix(names, []byte(" and /dev/null")):
		fd.from = strings.TrimPrefix(patchPath(names[:len(names)-len(" and /dev/null")]), "a/")
	default:
		const sep = " and "
		n := (len(names) - len(sep)) / 2
		if n <= 0 || n+len(sep) > len(names) || string(names[n:n+len(sep)]) != sep {
			return fmt.Errorf("git diff-tree: unexpected binary summary %q", summary)
		}
		fd.from = strings.TrimPrefix(patchPath(names[:n]), "a/")
		fd.to = strings.TrimPrefix(patchPath(names[n+len(sep):]), "b/")
	}
	fd.binaryChange = fd.from != "" && fd.to != ""
	return nil
}

// When both paths exist, Git's binary summary doesn't say which side is
// binary. Count text in the destination so text-to-binary drops its owners
// and binary-to-text credits the new lines. Additions and deletions already
// name the binary side and need no further Git query.
func resolveBinaryChanges(ctx context.Context, repo string, pc *parsedCommit) error {
	var paths []string
	var seen map[string]bool
	for _, ds := range pc.diffs {
		for _, fd := range ds {
			if fd.binaryChange && !seen[fd.to] {
				if seen == nil {
					seen = make(map[string]bool)
				}
				seen[fd.to] = true
				paths = append(paths, fd.to)
			}
		}
	}
	if len(paths) == 0 {
		return nil
	}
	counts := make(map[string]int, len(paths))
	for len(paths) > 0 {
		n := 1
		size := len(paths[0]) + 1
		for n < len(paths) && size+len(paths[n])+1 <= 12<<10 {
			size += len(paths[n]) + 1
			n++
		}
		files, err := countTextLines(ctx, repo, pc.meta.Hash, paths[:n])
		if err != nil {
			return err
		}
		for _, f := range files {
			counts[f.path] = f.lines
		}
		paths = paths[n:]
	}
	for i, ds := range pc.diffs {
		var removals []fileDiff
		for j, fd := range ds {
			if !fd.binaryChange {
				continue
			}
			if fd.from != fd.to {
				removals = append(removals, fileDiff{from: fd.from})
			}
			ds[j] = fileDiff{to: fd.to}
			if n := counts[fd.to]; n > 0 {
				ds[j].hunks = []hunk{{newStart: 1, newCount: n}}
			}
		}
		pc.diffs[i] = append(ds, removals...)
	}
	return nil
}
