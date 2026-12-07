// folders.go — choosing which folders get their own breakdown.

package owner

import (
	"slices"
	"strings"
)

// fileLines is a file of the tree being analysed, with its number of lines.
type fileLines struct {
	path  string
	lines int
}

// folderSelection is the outcome of pickFolders.
type folderSelection struct {
	// Dirs get a chart of their own, largest first. --folder caps how many,
	// as each one adds a full chart to the HTML. One can sit inside another.
	Dirs []string
	// Combined folders have all their lines inside subfolders that are in
	// Dirs or Combined themselves, so the page can rebuild their chart by
	// summing those subfolders: they cost nothing in the HTML. Largest first.
	Combined []string
	// Lines holds the number of lines under each folder in Dirs and Combined.
	Lines map[string]int
	// TotalLines is the number of lines considered, across the whole repo.
	TotalLines int
}

// pickFolders chooses up to n folders to chart, given every file of the repo
// with its line count.
//
// Each folder you can view, charted or combined, is credited with what it
// adds to the nearest folder above it that you can also view (the whole repo
// at the top): its lines, scaled by the share of that parent they are not.
// A folder almost as big as its parent adds little, a tiny folder adds
// little, and a folder holding a good part of a big one adds a lot. The
// choice of up to n charts with the most credit wins. That drills into a
// folder holding most of the repo, details big folders before charting small
// ones, and charts a subfolder that completes a combined folder when that
// folder is worth it.
func pickFolders(files []fileLines, n int, filter *pathFilter) folderSelection {
	sel := folderSelection{Lines: make(map[string]int)}
	t := newDirTree(files, filter)
	sel.TotalLines = t.total
	if n <= 0 {
		return sel
	}

	all, _ := t.plans("", t.total, n, make(map[planKey]planSet))
	sel.Dirs = t.bySize(all[n].dirs)
	sel.Combined = t.bySize(t.combined(sel.Dirs))
	for _, d := range slices.Concat(sel.Dirs, sel.Combined) {
		sel.Lines[d] = t.lines[d]
	}
	return sel
}

// dirTree is the folder structure of the repo at one commit. "" is the root.
type dirTree struct {
	lines    map[string]int      // lines under each folder, at any depth
	children map[string][]string // subfolders of each folder, largest first
	// own counts the lines under each folder that are in none of its
	// listed subfolders: in its own files, and in hidden subfolders.
	own   map[string]int
	total int
}

func newDirTree(files []fileLines, filter *pathFilter) *dirTree {
	t := &dirTree{
		lines:    make(map[string]int),
		children: make(map[string][]string),
		own:      make(map[string]int),
	}
	subdirs := make(map[string]map[string]bool)
	for _, f := range files {
		if f.lines <= 0 || filter.excluded(f.path) {
			continue
		}
		dirs := strings.Split(f.path, "/")
		dirs = dirs[:len(dirs)-1]
		// Hidden folders (.github, …) are never offered, but their lines
		// still belong to the folder above them.
		visible := slices.IndexFunc(dirs, func(d string) bool { return strings.HasPrefix(d, ".") })
		if visible < 0 {
			visible = len(dirs)
		}
		t.own[strings.Join(dirs[:visible], "/")] += f.lines
		if visible < len(dirs) {
			continue
		}
		t.total += f.lines
		parent := ""
		for depth := 1; depth <= len(dirs); depth++ {
			dir := strings.Join(dirs[:depth], "/")
			t.lines[dir] += f.lines
			if subdirs[parent] == nil {
				subdirs[parent] = make(map[string]bool)
			}
			subdirs[parent][dir] = true
			parent = dir
		}
	}
	for parent, set := range subdirs {
		dirs := make([]string, 0, len(set))
		for d := range set {
			dirs = append(dirs, d)
		}
		t.children[parent] = t.bySize(dirs)
	}
	return t
}

// bySize sorts dirs in place, largest first, then by path, and returns it.
func (t *dirTree) bySize(dirs []string) []string {
	slices.SortFunc(dirs, func(a, b string) int {
		if c := t.lines[b] - t.lines[a]; c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
	return dirs
}

// combinable reports whether dir can be shown as the sum of its subfolders.
// With a single subfolder the sum would repeat that subfolder, so it doesn't
// count.
func (t *dirTree) combinable(dir string) bool {
	return dir != "" && t.own[dir] == 0 && len(t.children[dir]) >= 2
}

// gain is the credit for viewing a folder of l lines, when the nearest
// viewable folder above it has a lines.
func gain(l, a int) float64 {
	if a <= 0 {
		return 0
	}
	return float64(l) * (1 - float64(l)/float64(a))
}

// plan is a set of folders to chart within one subtree, with its credit.
type plan struct {
	value float64
	dirs  []string
}

type planKey struct {
	dir   string
	above int // lines of the nearest viewable folder above dir
}

type planSet struct{ all, whole []*plan }

// plans returns, for each budget b in 0..n, the plan with the most credit
// charting at most b folders within the subtree at dir: in all[b] any plan,
// in whole[b] one that makes dir itself viewable (nil if there is none).
// above is the size of the nearest viewable folder above dir.
func (t *dirTree) plans(dir string, above, n int, memo map[planKey]planSet) (all, whole []*plan) {
	key := planKey{dir, above}
	if ps, ok := memo[key]; ok {
		return ps.all, ps.whole
	}
	all = make([]*plan, n+1)
	whole = make([]*plan, n+1)

	if dir != "" {
		g := gain(t.lines[dir], above)
		// Charted: one slot, and its subfolders now compare to it.
		below := t.subPlans(dir, t.lines[dir], n, false, memo)
		for b := 1; b <= n; b++ {
			p := &plan{value: g + below[b-1].value, dirs: slices.Concat([]string{dir}, below[b-1].dirs)}
			all[b], whole[b] = p, p
		}
		// Combined: free, if all of its subfolders are viewable.
		if t.combinable(dir) {
			sub := t.subPlans(dir, t.lines[dir], n, true, memo)
			for b := range n + 1 {
				if sub[b] != nil {
					p := &plan{value: g + sub[b].value, dirs: sub[b].dirs}
					all[b] = better(all[b], p)
					whole[b] = better(whole[b], p)
				}
			}
		}
	}
	// Not viewable: its subfolders compare to the folder above it. Only
	// taken when strictly better, so that a folder wins over its only
	// subfolder.
	for b, p := range t.subPlans(dir, above, n, false, memo) {
		all[b] = better(all[b], p)
	}

	memo[key] = planSet{all, whole}
	return all, whole
}

// subPlans combines the plans of dir's subfolders, given the size of the
// nearest viewable folder above them. With whole, every subfolder must be
// viewable.
func (t *dirTree) subPlans(dir string, above, n int, whole bool, memo map[planKey]planSet) []*plan {
	acc := slices.Repeat([]*plan{{}}, n+1)
	for _, c := range t.children[dir] {
		cAll, cWhole := t.plans(c, above, n, memo)
		use := cAll
		if whole {
			use = cWhole
		}
		next := make([]*plan, n+1)
		for b := range n + 1 {
			// On a tie, the earlier and larger subfolders keep the budget.
			best := -1
			for k := 0; k <= b; k++ {
				if acc[b-k] == nil || use[k] == nil {
					continue
				}
				if best < 0 || acc[b-k].value+use[k].value > acc[b-best].value+use[best].value {
					best = k
				}
			}
			if best >= 0 {
				next[b] = &plan{
					value: acc[b-best].value + use[best].value,
					dirs:  slices.Concat(acc[b-best].dirs, use[best].dirs),
				}
			}
		}
		acc = next
	}
	return acc
}

// better returns p if it has strictly more credit than cur, else cur.
func better(cur, p *plan) *plan {
	if p == nil || (cur != nil && p.value <= cur.value) {
		return cur
	}
	return p
}

// combined returns the folders made viewable by charting dirs, beyond dirs
// themselves: the combinable folders whose subfolders are all viewable.
func (t *dirTree) combined(dirs []string) []string {
	viewable := make(map[string]bool)
	for _, d := range dirs {
		viewable[d] = true
	}
	var parents []string
	for _, d := range dirs {
		for p := parentDir(d); p != "" && !viewable[p] && !slices.Contains(parents, p); p = parentDir(p) {
			parents = append(parents, p)
		}
	}
	// Deepest first, so that a combined folder can complete its own parent.
	slices.SortFunc(parents, func(a, b string) int {
		return strings.Count(b, "/") - strings.Count(a, "/")
	})
	var out []string
	for _, p := range parents {
		if t.combinable(p) && !slices.ContainsFunc(t.children[p], func(c string) bool { return !viewable[c] }) {
			viewable[p] = true
			out = append(out, p)
		}
	}
	return out
}

// parentDir returns the folder holding dir, "" for a root-level folder.
func parentDir(dir string) string {
	if i := strings.LastIndexByte(dir, '/'); i >= 0 {
		return dir[:i]
	}
	return ""
}
