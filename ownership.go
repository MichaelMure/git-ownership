// ownership.go — run-length encoded per-file line ownership and repo state.

package main

import (
	"maps"
	"math"
	"strings"
)

// Seg is a run of N consecutive lines all owned by the same author.
type Seg struct {
	Author string
	N      int
}

// mergeSegs collapses adjacent segments with the same author.
func mergeSegs(in []Seg) []Seg {
	out := make([]Seg, 0, len(in))
	for _, s := range in {
		if s.N <= 0 {
			continue
		}
		if len(out) > 0 && out[len(out)-1].Author == s.Author {
			out[len(out)-1].N += s.N
		} else {
			out = append(out, s)
		}
	}
	return out
}

// deleteRange removes `count` lines starting at `pos` (0-indexed).
// Returns the updated segments and a map of author → lines removed.
func deleteRange(segs []Seg, pos, count int) ([]Seg, map[string]int) {
	removed := make(map[string]int)
	if count == 0 || len(segs) == 0 {
		return segs, removed
	}
	end := pos + count
	out := make([]Seg, 0, len(segs))
	cur := 0
	for _, s := range segs {
		hi := cur + s.N
		if hi <= pos || cur >= end {
			out = append(out, s) // entirely outside deletion zone
		} else {
			if cur < pos { // prefix before zone
				out = append(out, Seg{s.Author, pos - cur})
			}
			dFrom := max(cur, pos)
			dTo := min(hi, end)
			removed[s.Author] += dTo - dFrom
			if hi > end { // suffix after zone
				out = append(out, Seg{s.Author, hi - end})
			}
		}
		cur = hi
	}
	return mergeSegs(out), removed
}

// insertAt inserts `count` lines by `author` at position `pos` (0-indexed).
func insertAt(segs []Seg, pos int, author string, count int) []Seg {
	if count == 0 {
		return segs
	}
	out := make([]Seg, 0, len(segs)+2)
	cur := 0
	done := false
	for _, s := range segs {
		if !done && cur+s.N >= pos {
			pre := pos - cur
			if pre > 0 {
				out = append(out, Seg{s.Author, pre})
			}
			out = append(out, Seg{author, count})
			suf := s.N - pre
			if suf > 0 {
				out = append(out, Seg{s.Author, suf})
			}
			done = true
		} else {
			out = append(out, s)
		}
		cur += s.N
	}
	if !done {
		out = append(out, Seg{author, count})
	}
	return mergeSegs(out)
}

// State is the full ownership picture of the repo at a point in time.
//
// Files excluded by the filter are still replayed into Untracked, but don't
// count towards Totals. That way a file moved across the filter boundary keeps
// its original authors, and filtering never changes who owns a line.
type State struct {
	Files     map[string][]Seg // tracked filepath → RLE ownership
	Untracked map[string][]Seg // excluded filepath → RLE ownership
	Totals    map[string]int   // author email → total lines in tracked files

	filter *pathFilter
}

func newState(filter *pathFilter) *State {
	return &State{
		Files:     make(map[string][]Seg),
		Untracked: make(map[string][]Seg),
		Totals:    make(map[string]int),
		filter:    filter,
	}
}

// filesFor returns the map holding file, and whether it counts towards Totals.
func (st *State) filesFor(file string) (map[string][]Seg, bool) {
	if st.filter.excluded(file) {
		return st.Untracked, false
	}
	return st.Files, true
}

func (st *State) subTotal(author string, n int) {
	st.Totals[author] -= n
	if st.Totals[author] <= 0 {
		delete(st.Totals, author)
	}
}

func (st *State) totalLines() int {
	n := 0
	for _, v := range st.Totals {
		n += v
	}
	return n
}

func (st *State) copyTotals() map[string]int {
	m := make(map[string]int, len(st.Totals))
	for k, v := range st.Totals {
		m[k] = v
	}
	return m
}

// applyHunk applies one diff hunk to a single file.
//
// oldStart is the 1-indexed line number in the pre-patch file.
// offset is the running delta for this file in this diff (caller must track).
//
// After a deletion of D lines and insertion of A lines:
//
//	offset += A - D
func (st *State) applyHunk(file string, oldStart, oldCount, newCount int, author string, offset *int) {
	files, tracked := st.filesFor(file)
	segs := files[file]

	if oldCount > 0 {
		delPos := oldStart - 1 + *offset
		if delPos < 0 {
			delPos = 0
		}
		newSegs, removed := deleteRange(segs, delPos, oldCount)
		segs = newSegs
		if tracked {
			for a, n := range removed {
				st.subTotal(a, n)
			}
		}
	}

	if newCount > 0 {
		var insertPos int
		if oldCount == 0 {
			// Pure insertion: git says "after line oldStart" → 0-indexed = oldStart
			insertPos = oldStart + *offset
		} else {
			// Replacement: insert where we just deleted
			insertPos = oldStart - 1 + *offset
		}
		if insertPos < 0 {
			insertPos = 0
		}
		segs = insertAt(segs, insertPos, author, newCount)
		if tracked {
			st.Totals[author] += newCount
		}
	}

	*offset += newCount - oldCount

	if len(segs) == 0 {
		delete(files, file)
	} else {
		files[file] = segs
	}
}

// clone returns an independent copy of the state. Segment slices are shared:
// they are never modified in place, only replaced.
func (st *State) clone() *State {
	return &State{
		Files:     maps.Clone(st.Files),
		Untracked: maps.Clone(st.Untracked),
		Totals:    maps.Clone(st.Totals),
		filter:    st.filter,
	}
}

// file returns the ownership of file, tracked or not.
func (st *State) file(file string) []Seg {
	files, _ := st.filesFor(file)
	return files[file]
}

// setFile replaces the ownership of file (nil removes it), updating Totals.
func (st *State) setFile(file string, segs []Seg) {
	files, tracked := st.filesFor(file)
	if tracked {
		for _, s := range files[file] {
			st.subTotal(s.Author, s.N)
		}
		for _, s := range segs {
			st.Totals[s.Author] += s.N
		}
	}
	if len(segs) == 0 {
		delete(files, file)
	} else {
		files[file] = segs
	}
}

// applyDiff applies the changes a commit by author made to its only parent:
// new lines are the author's, the others keep their owner.
func (st *State) applyDiff(author string, diffs []fileDiff) {
	// Move renamed files first, all at once, so that files trading names
	// don't overwrite each other. A file moved across the filter boundary
	// keeps its authors, and its lines join or leave Totals.
	moved := make([][]Seg, len(diffs))
	for i, fd := range diffs {
		if fd.from != "" && fd.to != "" && fd.from != fd.to {
			moved[i] = st.file(fd.from)
			st.setFile(fd.from, nil)
		}
	}
	for i, fd := range diffs {
		switch {
		case fd.to == "":
			st.setFile(fd.from, nil)
			continue
		case fd.from == "":
			st.setFile(fd.to, nil) // a new file starts empty
		case fd.from != fd.to:
			st.setFile(fd.to, moved[i])
		}
		off := 0
		for _, h := range fd.hunks {
			st.applyHunk(fd.to, h.oldStart, h.oldCount, h.newCount, author, &off)
		}
	}
}

// applyMerge turns st, the state of a merge's first parent, into the state of
// the merge. parents holds the state of each parent, diffs the changes from
// each parent to the merge. As git blame does, a file the merge took as is
// from a parent keeps that parent's owners; otherwise a line keeps its owner
// from the first parent where it is unchanged. Lines found in no parent, such
// as conflict resolutions, are the merge author's.
func (st *State) applyMerge(author string, parents []*State, diffs [][]fileDiff) {
	// Changes from the other parents, by path in the merge.
	changed := make([]map[string]*fileDiff, len(parents))
	for j := 1; j < len(parents); j++ {
		changed[j] = make(map[string]*fileDiff, len(diffs[j]))
		for k := range diffs[j] {
			if fd := &diffs[j][k]; fd.to != "" {
				changed[j][fd.to] = fd
			}
		}
	}

	// lines returns n lines of segs from line from, completed by author's if
	// segs is too short (only when the state has drifted from the repo).
	lines := func(segs []Seg, from, n int) []Seg {
		out := segRange(segs, from, n)
		if got := segsLen(out); got < n {
			out = append(out, Seg{author, n - got})
		}
		return out
	}
	// owners returns the owners of lines [from, to) of the merge's file,
	// looking for them in parents j and after.
	var owners func(file string, j, from, to int) []Seg
	owners = func(file string, j, from, to int) []Seg {
		if from >= to {
			return nil
		}
		if j == len(parents) {
			return []Seg{{author, to - from}}
		}
		fd := changed[j][file]
		if fd == nil { // same file in parent j
			return lines(parents[j].file(file), from, to-from)
		}
		var out []Seg
		for _, p := range lineMap(fd.hunks, from, to) {
			if p.old < 0 {
				out = append(out, owners(file, j+1, p.from, p.to)...)
			} else {
				out = append(out, lines(parents[j].file(fd.from), p.old, p.to-p.from)...)
			}
		}
		return out
	}

	// asIs returns the owners of the merge's file fd.to if its content is a
	// parent's, as is: from the first such parent at the same path, else from
	// the first one under another path.
	asIs := func(fd fileDiff) ([]Seg, bool) {
		if fd.to == "" {
			return nil, false
		}
		// The change from each parent to the file, nil if none.
		from := func(j int) *fileDiff {
			if j == 0 {
				return &fd
			}
			return changed[j][fd.to]
		}
		for j := range parents {
			if d := from(j); d == nil || (d.from == fd.to && len(d.hunks) == 0) {
				return parents[j].file(fd.to), true
			}
		}
		for j := range parents {
			if d := from(j); d != nil && d.from != "" && len(d.hunks) == 0 {
				return parents[j].file(d.from), true
			}
		}
		return nil, false
	}

	// Rebuild every file the merge changed relative to its first parent, all
	// from the parents' states, before writing anything to st (which can be
	// the first parent's state itself).
	type change struct {
		from, to string
		segs     []Seg
	}
	changes := make([]change, 0, len(diffs[0]))
	for _, fd := range diffs[0] {
		c := change{from: fd.from, to: fd.to}
		if segs, ok := asIs(fd); ok {
			c.segs = segs
		} else if fd.to != "" {
			var old []Seg
			if fd.from != "" {
				old = st.file(fd.from)
			}
			var segs []Seg
			for _, p := range lineMap(fd.hunks, 0, math.MaxInt) {
				if p.old < 0 {
					segs = append(segs, owners(fd.to, 1, p.from, p.to)...)
				} else if p.to == math.MaxInt {
					segs = append(segs, segRange(old, p.old, segsLen(old)-p.old)...)
				} else {
					segs = append(segs, lines(old, p.old, p.to-p.from)...)
				}
			}
			c.segs = mergeSegs(segs)
		}
		changes = append(changes, c)
	}
	for _, c := range changes {
		if c.from != "" {
			st.setFile(c.from, nil)
		}
	}
	for _, c := range changes {
		if c.to != "" {
			st.setFile(c.to, c.segs)
		}
	}
}

// linePiece is a run [from, to) of lines on the new side of a diff: unchanged
// from old line old onwards, or new (old = -1).
type linePiece struct{ from, to, old int }

// lineMap splits lines [from, to) of the new side of a diff into unchanged
// and new runs, given the diff's -U0 hunks. The last unchanged run is open
// ended: it stops at to.
func lineMap(hunks []hunk, from, to int) []linePiece {
	var out []linePiece
	add := func(nFrom, nTo, old int) {
		lo, hi := max(nFrom, from), min(nTo, to)
		if lo >= hi {
			return
		}
		if old >= 0 {
			old += lo - nFrom
		}
		out = append(out, linePiece{lo, hi, old})
	}
	oPos, nPos := 0, 0 // where the current unchanged run starts, on each side
	for _, h := range hunks {
		// 0-indexed start of the change on each side.
		oFrom, nFrom := h.oldStart-1, h.newStart-1
		if h.oldCount == 0 {
			oFrom++
		}
		if h.newCount == 0 {
			nFrom++
		}
		add(nPos, nFrom, oPos)
		add(nFrom, nFrom+h.newCount, -1)
		oPos, nPos = oFrom+h.oldCount, nFrom+h.newCount
	}
	add(nPos, math.MaxInt, oPos)
	return out
}

// segRange returns the segments covering n lines from line from.
func segRange(segs []Seg, from, n int) []Seg {
	end := from + n
	var out []Seg
	pos := 0
	for _, s := range segs {
		if lo, hi := max(pos, from), min(pos+s.N, end); lo < hi {
			out = append(out, Seg{s.Author, hi - lo})
		}
		if pos += s.N; pos >= end {
			break
		}
	}
	return out
}

func segsLen(segs []Seg) int {
	n := 0
	for _, s := range segs {
		n += s.N
	}
	return n
}

// computeDirTotals returns per-directory author line counts for a targeted set
// of directories. Only directories present in trackDirs are computed, so the
// caller controls memory by passing only the directories it cares about.
func (st *State) computeDirTotals(trackDirs map[string]bool) map[string]map[string]int {
	result := make(map[string]map[string]int)
	for file, segs := range st.Files {
		// Walk every ancestor directory of this file (deepest → shallowest).
		prefix := file
		for {
			i := strings.LastIndexByte(prefix, '/')
			if i <= 0 {
				break
			}
			prefix = prefix[:i]
			if !trackDirs[prefix] {
				continue
			}
			m := result[prefix]
			if m == nil {
				m = make(map[string]int)
				result[prefix] = m
			}
			for _, seg := range segs {
				m[seg.Author] += seg.N
			}
		}
	}
	return result
}
