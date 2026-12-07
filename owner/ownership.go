// ownership.go — run-length encoded per-file line ownership and repo state.

package owner

import (
	"math"
	"slices"
	"strings"
)

// segment is a run of N consecutive lines all owned by the same author.
type segment struct {
	Author uint32
	N      int
}

// mergeSegs collapses adjacent segments with the same author.
func mergeSegs(in []segment) []segment {
	out := make([]segment, 0, len(in))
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

// A file version is immutable. Branches share its runs until the file changes.
type fileVersion struct {
	runs  []segment
	lines int
}

// IDs are local to one replay. The tables are shared by all its branches.
type ownershipIndex struct {
	filter     *pathFilter
	paths      map[string]int
	authorIDs  map[string]uint32
	emails     []string
	generation uint64
}

func (ix *ownershipIndex) author(email string) uint32 {
	if id, ok := ix.authorIDs[email]; ok {
		return id
	}
	id := uint32(len(ix.emails))
	ix.emails = append(ix.emails, email)
	ix.authorIDs[email] = id
	return id
}

func (ix *ownershipIndex) nextGeneration() uint64 {
	ix.generation++
	return ix.generation
}

// Two levels of 64-entry pages index files by path ID. A fork shares pages;
// its first write to a page copies only that page and its directory.
const pageSize = 64

type filePage struct {
	generation uint64
	files      [pageSize]*fileVersion
}
type pageDirectory struct {
	generation uint64
	pages      [pageSize]*filePage
}

type replayState struct {
	index       *ownershipIndex
	directories []*pageDirectory
	generation  uint64
	lines       int                       // tracked lines in this commit's tree, including on side branches
	Totals      map[string]int            // author totals when this tree is being charted
	folders     map[string]map[string]int // selected directory → author totals
}

func newState(filter *pathFilter) *replayState {
	return &replayState{
		index: &ownershipIndex{
			filter:    filter,
			paths:     make(map[string]int),
			authorIDs: make(map[string]uint32),
		},
		Totals: make(map[string]int),
	}
}

func (st *replayState) clone() *replayState {
	st.generation = st.index.nextGeneration()
	child := *st
	child.generation = st.index.nextGeneration()
	child.directories = slices.Clone(st.directories)
	return &child
}

func (st *replayState) version(id int) *fileVersion {
	top := id / (pageSize * pageSize)
	if top >= len(st.directories) || st.directories[top] == nil {
		return nil
	}
	page := st.directories[top].pages[id/pageSize%pageSize]
	if page == nil {
		return nil
	}
	return page.files[id%pageSize]
}

func (st *replayState) file(path string) []segment {
	if id, ok := st.index.paths[path]; ok {
		if v := st.version(id); v != nil {
			return v.runs
		}
	}
	return nil
}

func (st *replayState) write(id int, file *fileVersion) {
	top := id / (pageSize * pageSize)
	if top >= len(st.directories) {
		st.directories = append(st.directories, make([]*pageDirectory, top+1-len(st.directories))...)
	}
	dir := st.directories[top]
	if dir == nil || dir.generation != st.generation {
		owned := new(pageDirectory)
		if dir != nil {
			*owned = *dir
		}
		owned.generation = st.generation
		st.directories[top] = owned
		dir = owned
	}
	mid := id / pageSize % pageSize
	page := dir.pages[mid]
	if page == nil || page.generation != st.generation {
		owned := new(filePage)
		if page != nil {
			*owned = *page
		}
		owned.generation = st.generation
		dir.pages[mid] = owned
		page = owned
	}
	page.files[id%pageSize] = file
}

func (st *replayState) setFile(path string, runs []segment) {
	id, known := st.index.paths[path]
	if !known {
		if len(runs) == 0 {
			return
		}
		id = len(st.index.paths)
		st.index.paths[path] = id
	}
	old := st.version(id)
	var next *fileVersion
	if len(runs) > 0 {
		next = &fileVersion{runs, segsLen(runs)}
	}
	if old == nil && next == nil {
		return
	}
	st.write(id, next)
	if st.index.filter.excluded(path) {
		return
	}
	var removed []segment
	if old != nil {
		st.lines -= old.lines
		removed = old.runs
	}
	if next != nil {
		st.lines += next.lines
	}
	if st.Totals == nil {
		return
	}
	update := func(totals map[string]int) {
		for _, s := range removed {
			email := st.index.emails[s.Author]
			totals[email] -= s.N
			if totals[email] == 0 {
				delete(totals, email)
			}
		}
		for _, s := range runs {
			totals[st.index.emails[s.Author]] += s.N
		}
	}
	update(st.Totals)
	for {
		i := strings.LastIndexByte(path, '/')
		if i < 0 {
			break
		}
		path = path[:i]
		if totals := st.folders[path]; totals != nil {
			update(totals)
		}
	}
}

type fileChange struct {
	from, to string
	runs     []segment
}

// Read all source files before applying the changes. A rename can reuse a
// path another file vacates in the same commit.
func (st *replayState) replaceFiles(changes []fileChange) {
	for _, c := range changes {
		if c.from != "" && c.from != c.to {
			st.setFile(c.from, nil)
		}
	}
	for _, c := range changes {
		if c.to != "" {
			st.setFile(c.to, c.runs)
		}
	}
}

func (st *replayState) applyDiff(email string, diffs []fileDiff) {
	author := st.index.author(email)
	changes := make([]fileChange, 0, len(diffs))
	for _, fd := range diffs {
		var runs []segment
		if fd.to != "" {
			if fd.from != "" {
				runs = st.file(fd.from)
			}
			if len(fd.hunks) > 0 {
				runs = patchFile(runs, fd.hunks, author)
			}
		}
		changes = append(changes, fileChange{fd.from, fd.to, runs})
	}
	st.replaceFiles(changes)
}

// patchFile reads the original ownership runs in order, copying unchanged
// spans and substituting the author for the added lines in each hunk.
func patchFile(old []segment, hunks []hunk, author uint32) []segment {
	out := make([]segment, 0, len(old)+len(hunks))
	add := func(s segment) {
		if s.N == 0 {
			return
		}
		if len(out) > 0 && out[len(out)-1].Author == s.Author {
			out[len(out)-1].N += s.N
		} else {
			out = append(out, s)
		}
	}
	pos, skipped := 0, 0
	advance := func(end int, keep bool) {
		for pos < end && len(old) > 0 {
			count := min(old[0].N-skipped, end-pos)
			if keep {
				add(segment{old[0].Author, count})
			}
			pos += count
			skipped += count
			if skipped == old[0].N {
				old = old[1:]
				skipped = 0
			}
		}
	}
	for _, h := range hunks {
		start := h.oldStart
		if h.oldCount > 0 {
			start--
		}
		advance(start, true)
		advance(start+h.oldCount, false)
		add(segment{author, h.newCount})
	}
	advance(math.MaxInt, true)
	return out
}

// applyMerge turns st, the state of a merge's first parent, into the state of
// the merge. parents holds the state of each parent, diffs the changes from
// each parent to the merge. As git blame does, a file the merge took as is
// from a parent keeps that parent's owners; otherwise a line keeps its owner
// from the first parent where it is unchanged. Lines found in no parent, such
// as conflict resolutions, are the merge author's.
func (st *replayState) applyMerge(email string, parents []*replayState, diffs [][]fileDiff, inherited []inheritedFile) {
	changes := make([]fileChange, 0, len(inherited))
	for _, f := range inherited {
		var runs []segment
		if f.to != "" {
			runs = parents[f.parent].file(f.source)
		}
		changes = append(changes, fileChange{f.from, f.to, runs})
	}
	if len(diffs) == 0 {
		st.replaceFiles(changes)
		return
	}
	author := st.index.author(email)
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
	lines := func(segs []segment, from, n int) []segment {
		out := segRange(segs, from, n)
		if got := segsLen(out); got < n {
			out = append(out, segment{author, n - got})
		}
		return out
	}
	// owners returns the owners of lines [from, to) of the merge's file,
	// looking for them in parents j and after.
	var owners func(file string, j, from, to int) []segment
	owners = func(file string, j, from, to int) []segment {
		if from >= to {
			return nil
		}
		if j == len(parents) {
			return []segment{{author, to - from}}
		}
		fd := changed[j][file]
		if fd == nil { // same file in parent j
			return lines(parents[j].file(file), from, to-from)
		}
		var out []segment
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
	asIs := func(fd fileDiff) ([]segment, bool) {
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
	for _, fd := range diffs[0] {
		c := fileChange{from: fd.from, to: fd.to}
		if segs, ok := asIs(fd); ok {
			c.runs = segs
		} else if fd.to != "" {
			var old []segment
			if fd.from != "" {
				old = st.file(fd.from)
			}
			var segs []segment
			for _, p := range lineMap(fd.hunks, 0, math.MaxInt) {
				if p.old < 0 {
					segs = append(segs, owners(fd.to, 1, p.from, p.to)...)
				} else if p.to == math.MaxInt {
					segs = append(segs, segRange(old, p.old, segsLen(old)-p.old)...)
				} else {
					segs = append(segs, lines(old, p.old, p.to-p.from)...)
				}
			}
			c.runs = mergeSegs(segs)
		}
		changes = append(changes, c)
	}
	st.replaceFiles(changes)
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
func segRange(segs []segment, from, n int) []segment {
	end := from + n
	var out []segment
	pos := 0
	for _, s := range segs {
		if lo, hi := max(pos, from), min(pos+s.N, end); lo < hi {
			out = append(out, segment{s.Author, hi - lo})
		}
		if pos += s.N; pos >= end {
			break
		}
	}
	return out
}

func segsLen(segs []segment) int {
	n := 0
	for _, s := range segs {
		n += s.N
	}
	return n
}
