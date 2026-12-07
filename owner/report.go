// Package owner generates HTML reports of line ownership over Git history.
package owner

import (
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

// Options controls the contents of an ownership report and its progress output.
type Options struct {
	MaxPoints int // Target number of snapshots. Zero samples every main-line commit.
	MaxGraph  int // Maximum authors charted individually. Zero includes all authors.
	Folders   int // Number of folders to chart. Zero charts the whole repository only.
	Workers   int // Number of parallel Git workers. Values below one use one worker.

	Include           []string // Gitignore-style patterns for paths to track.
	Exclude           []string // Additional gitignore-style patterns to exclude.
	ExcludeRegex      []string // Regular expressions for paths to exclude.
	NoDefaultExcludes bool     // Include paths normally excluded by DefaultExcludes.

	Progress io.Writer // Receives progress messages. Nil discards them.
	Warnings io.Writer // Receives filter warnings. Nil discards them.
}

// GenerateReport analyses the Git history reachable from ref in repo and writes
// a self-contained HTML report to outFile.
func GenerateReport(repo, ref, outFile string, opts Options) error {
	progress := opts.Progress
	if progress == nil {
		progress = io.Discard
	}
	warnings := opts.Warnings
	if warnings == nil {
		warnings = io.Discard
	}
	excludes := opts.Exclude
	if !opts.NoDefaultExcludes {
		excludes = slices.Concat(excludes, defaultExcludes)
		for _, p := range shadowedIncludes(opts.Include) {
			fmt.Fprintf(warnings, "warning: --include %s only matches files excluded by default; add --no-default-excludes to track them\n", p)
		}
	}
	filter, err := newPathFilter(opts.Include, excludes, opts.ExcludeRegex)
	if err != nil {
		return err
	}

	absRepo, err := filepath.Abs(repo)
	if err != nil {
		return fmt.Errorf("invalid repo path: %w", err)
	}
	if _, err := gitCmd(absRepo, "rev-parse", "--git-dir"); err != nil {
		return fmt.Errorf("%s is not a git repository", absRepo)
	}

	fmt.Fprintf(progress, "Repository : %s\n", absRepo)
	fmt.Fprintf(progress, "Branch     : %s\n", ref)
	fmt.Fprintf(progress, "Workers    : %d\n", opts.Workers)
	if !opts.NoDefaultExcludes {
		fmt.Fprintln(progress, "Excluding  : lock files, vendored and generated code (--no-default-excludes to keep them)")
	}

	// Select folders by line count at the requested revision.
	var folderSel folderSelection
	if opts.Folders > 0 {
		fmt.Fprint(progress, "Folders    : scanning… ")
		var dirErr error
		folderSel, dirErr = selectFolders(absRepo, ref, opts.Folders, filter)
		if dirErr != nil {
			fmt.Fprintf(progress, "\rFolders    : (skipped: %v)\n", dirErr)
			folderSel = folderSelection{}
		}
	}

	if len(folderSel.Dirs) > 0 {
		printFolderTree(progress, folderSel)
	}

	// The cla-bot records, matched to the authors once the history is
	// replayed.
	claRec := readCLA(absRepo, ref)
	switch {
	case claRec == nil:
	case claRec.note != "":
		fmt.Fprintf(progress, "CLA        : cla-bot — %s\n", claRec.note)
	case claRec.size() == 1:
		fmt.Fprintln(progress, "CLA        : cla-bot, 1 signer in .clabot")
	default:
		fmt.Fprintf(progress, "CLA        : cla-bot, %d signers in .clabot\n", claRec.size())
	}

	hist := map[string]*history{"/": {}}
	for _, dir := range folderSel.Dirs {
		hist[dir] = new(history)
	}

	// Fetch commits and determine snapshot stride. Snapshots follow the
	// main line, where side branches show up as they are merged.
	fmt.Fprint(progress, "Snapshots  : loading commit list… ")
	commits, err := getCommits(absRepo, ref)
	if err != nil {
		fmt.Fprintln(progress)
		return err
	}
	total := len(commits)
	if total == 0 {
		return errors.New("no commits found")
	}
	mainPos := mainLine(commits)
	stride := 1
	if opts.MaxPoints > 0 && len(mainPos) > opts.MaxPoints {
		stride = len(mainPos) / opts.MaxPoints
	}
	if stride > 1 {
		fmt.Fprintf(progress, "\rSnapshots  : every %d commits on the main line (%d of %d commits)\n\n", stride, len(mainPos), total)
	} else {
		fmt.Fprintf(progress, "\rSnapshots  : every commit on the main line (%d of %d commits)\n\n", len(mainPos), total)
	}

	// Replay history with parallel git workers.
	var snaps []snapshot
	emailToName := make(map[string]string)
	var authors []string // author email of each commit, with a .clabot

	start := time.Now()
	i := 0

	if err := streamLog(absRepo, commits, mainPos, opts.Workers, filter, folderSel.Dirs, func(c commitMeta, state *replayState) error {
		if c.AuthorName != "" {
			emailToName[c.AuthorEmail] = c.AuthorName
		}
		if claRec != nil && claRec.note == "" {
			// Share the email strings already held by the replay.
			id := state.index.author(c.AuthorEmail)
			authors = append(authors, state.index.emails[id])
		}

		pos, onMain := mainPos[c.Hash]
		wantSnap := onMain && (pos == 0 || pos == len(mainPos)-1 || (pos+1)%stride == 0)
		if wantSnap {
			hist["/"].capture(state.Totals)
			for _, dir := range folderSel.Dirs {
				hist[dir].capture(state.folders[dir])
			}
			snaps = append(snaps, snapshot{Label: c.Date.Format("2006-01-02") + " " + c.Hash[:7], authorCount: len(state.Totals)})
		}

		if (i+1)%200 == 0 || i == total-1 {
			elapsed := time.Since(start)
			rate := float64(i+1) / elapsed.Seconds()
			remaining := float64(total-i-1) / rate
			eta := time.Duration(remaining) * time.Second
			fmt.Fprintf(progress, "\r[%d/%d] %.0f commits/s  ETA %-8s  lines tracked: %-8d",
				i+1, total, rate, eta.Round(time.Second), state.lines)
		}
		i++
		return nil
	}); err != nil {
		fmt.Fprintln(progress)
		return fmt.Errorf("stream log: %w", err)
	}

	fmt.Fprintf(progress, "\n\nDone in %s\n", time.Since(start).Round(time.Millisecond*100))
	fmt.Fprintf(progress, "Snapshots  : %d\n", len(snaps))

	var cla *claResult
	if claRec != nil {
		if cla, err = resolveCLA(absRepo, ref, claRec, commits, authors, mainPos, emailToName); err != nil {
			return fmt.Errorf("CLA: %w", err)
		}
		if line := cla.summary(hist["/"]); line != "" {
			fmt.Fprintf(progress, "CLA        : %s\n", line)
		}
	}

	// Build per-folder chart data and render HTML.
	folders := buildAllFolderData(hist, snaps, emailToName, opts.MaxGraph, folderSel.Dirs, folderSel.Combined, cla)
	vars, err := buildTemplateVars(filepath.Base(absRepo), ref, total, snaps, folders, cla)
	if err != nil {
		return err
	}
	return renderHTML(outFile, vars)
}

func printFolderTree(progress io.Writer, folderSel folderSelection) {
	fmt.Fprintf(progress, "\rFolders    : \033[1;36m/\033[0m  %d lines\n", folderSel.TotalLines)

	// Build the full node set: selected dirs + all their ancestor directories,
	// so the tree has no gaps and renders correctly.
	type treeNode struct {
		path     string
		name     string
		depth    int
		lines    int
		selected bool
		combined bool
	}
	nodeMap := make(map[string]*treeNode)
	for _, d := range folderSel.Dirs {
		parts := strings.Split(d, "/")
		for depth := range parts {
			path := strings.Join(parts[:depth+1], "/")
			if _, exists := nodeMap[path]; !exists {
				nodeMap[path] = &treeNode{path: path, name: parts[depth], depth: depth}
			}
		}
		nodeMap[d].selected = true
		nodeMap[d].lines = folderSel.Lines[d]
	}
	for _, d := range folderSel.Combined {
		nodeMap[d].combined = true
		nodeMap[d].lines = folderSel.Lines[d]
	}
	nodes := make([]*treeNode, 0, len(nodeMap))
	for _, n := range nodeMap {
		nodes = append(nodes, n)
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].path < nodes[j].path })

	// Does the ancestor of nodes[i] at `level` have any later sibling?
	hasLaterSiblingAt := func(i, level int) bool {
		parts := strings.Split(nodes[i].path, "/")
		myAncestor := strings.Join(parts[:level+1], "/")
		parentPath := strings.Join(parts[:level], "/")
		for _, other := range nodes[i+1:] {
			op := strings.Split(other.path, "/")
			if len(op) > level {
				if strings.Join(op[:level], "/") == parentPath &&
					strings.Join(op[:level+1], "/") != myAncestor {
					return true
				}
			}
		}
		return false
	}

	// Is nodes[i] the last child of its parent?
	isLastSibling := func(i int) bool {
		n := nodes[i]
		parts := strings.Split(n.path, "/")
		myParent := strings.Join(parts[:n.depth], "/")
		for _, other := range nodes[i+1:] {
			if other.depth == n.depth {
				op := strings.Split(other.path, "/")
				if strings.Join(op[:other.depth], "/") == myParent {
					return false
				}
			}
		}
		return true
	}

	for i, n := range nodes {
		var prefix strings.Builder
		for level := 0; level < n.depth; level++ {
			if hasLaterSiblingAt(i, level) {
				prefix.WriteString("│   ")
			} else {
				prefix.WriteString("    ")
			}
		}
		connector := "├── "
		if isLastSibling(i) {
			connector = "└── "
		}
		switch {
		case n.selected:
			fmt.Fprintf(progress, "             %s%s\033[1;36m%s/\033[0m  %d lines\n", prefix.String(), connector, n.name, n.lines)
		case n.combined:
			fmt.Fprintf(progress, "             %s%s\033[1;36m%s/\033[0m  %d lines  \033[1;33mcombined\033[0m\n", prefix.String(), connector, n.name, n.lines)
		default:
			fmt.Fprintf(progress, "             %s%s%s/\n", prefix.String(), connector, n.name)
		}
	}
}
