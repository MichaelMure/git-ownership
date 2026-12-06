// chart.go — snapshot types and chart data builder.

package main

import (
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
)

type Snapshot struct {
	Label     string
	Totals    map[string]int            // global author → lines
	Total     int                       // total lines across all authors
	DirTotals map[string]map[string]int // root-dir → author → lines (not serialised)
}

// folderData is one entry in the per-folder chart array embedded in the HTML.
type folderData struct {
	Path  string     `json:"path"`
	Chart *chartData `json:"chart,omitempty"` // nil for a combined folder
	// Combined folders carry no chart: the page sums the charts of the
	// folders below them (see pickFolders).
	Combined bool `json:"combined,omitempty"`
}

// buildAllFolderData builds chart data for "/" (whole repo) followed by one
// entry per selected directory, in the order provided by selectedDirs, then
// one chartless entry per combined directory.
func buildAllFolderData(snaps []Snapshot, emailToName map[string]string, maxBands int, selectedDirs, combinedDirs []string, cla *claResult) []folderData {
	// Compute a stable global author ranking from the root-level snapshots so
	// that every folder uses the same dataset order and palette colours.
	nameTotals := make(map[string]int)
	for _, s := range snaps {
		for email, n := range s.Totals {
			nameTotals[nameKey(displayName(emailToName, email))] += n
		}
	}
	type nameTotal struct{ name string; total int }
	ranked := make([]nameTotal, 0, len(nameTotals))
	for name, total := range nameTotals {
		ranked = append(ranked, nameTotal{name, total})
	}
	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].total != ranked[j].total {
			return ranked[i].total > ranked[j].total
		}
		return ranked[i].name < ranked[j].name // stable output across runs
	})
	globalRank := make(map[string]int, len(ranked))
	for i, nt := range ranked {
		globalRank[nt.name] = i
	}

	rootChart := buildChart(snaps, emailToName, maxBands, globalRank)
	rootChart.CLA = cla.series(snaps)
	folders := []folderData{{Path: "/", Chart: &rootChart}}
	for _, dir := range selectedDirs {
		dirSnaps := make([]Snapshot, len(snaps))
		for i, s := range snaps {
			totals := s.DirTotals[dir]
			total := 0
			for _, n := range totals {
				total += n
			}
			dirSnaps[i] = Snapshot{Label: s.Label, Totals: totals, Total: total}
		}
		chart := buildChart(dirSnaps, emailToName, maxBands, globalRank)
		chart.CLA = cla.series(dirSnaps)
		folders = append(folders, folderData{Path: dir, Chart: &chart})
	}
	for _, dir := range combinedDirs {
		folders = append(folders, folderData{Path: dir, Combined: true})
	}
	return folders
}

// displayName is the name an author email shows under: the last name it
// committed with, else its local part.
func displayName(emailToName map[string]string, email string) string {
	if n := emailToName[email]; n != "" {
		return n
	}
	if at := strings.LastIndex(email, "@"); at >= 0 {
		return email[:at]
	}
	return email
}

// nameKey is what authors are merged on: the emails whose names share it
// are one person.
func nameKey(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

// chartDataset carries both the % and absolute line-count series for one author,
// plus display metadata. The JS switches between pctData and absData on toggle.
type chartDataset struct {
	Label           string    `json:"label"`
	Email           string    `json:"email"`
	PctData         []float64 `json:"pctData"`
	AbsData         []float64 `json:"absData"`
	Fill            bool      `json:"fill"`
	BackgroundColor string    `json:"backgroundColor"`
	BorderColor     string    `json:"borderColor"`
	BorderWidth     float64   `json:"borderWidth"`
	Tension         float64   `json:"tension"`
}

// member is an author excluded from the chart datasets (beyond --max-graph)
// but included in the search index with their stats (no time-series).
type member struct {
	Name       string  `json:"name"`
	Email      string  `json:"email"`
	FinalLines int     `json:"finalLines"`
	PeakLines  int     `json:"peakLines"`
	PeakShare  float64 `json:"peakShare"` // max ownership % across all snapshots
	FirstDate  string  `json:"firstDate"`
	LastDate   string  `json:"lastDate"`
}

type chartData struct {
	Labels   []string       `json:"labels"`
	Datasets []chartDataset `json:"datasets"`
	TotalAbs []float64      `json:"totalAbs"` // total lines across ALL authors per snapshot (incl. excluded)
	Members  []member       `json:"members,omitempty"` // excluded authors: searchable but no time-series
	// Lines per CLA status at each snapshot, with CLA records.
	CLA map[string][]float64 `json:"cla,omitempty"`
}

var palette = []string{
	"#e94560", "#3ed6a0", "#3b82f6", "#fbbf24", "#a78bfa",
	"#fb7185", "#22d3ee", "#a3e635", "#f97316", "#ec4899",
	"#10b981", "#6366f1", "#f59e0b", "#ef4444", "#14b8a6",
	"#8b5cf6", "#06b6d4", "#84cc16", "#f43f5e", "#0ea5e9",
}

// hexPastel returns a pastel version of a hex colour: 82% original + 18% white.
func hexPastel(hex string) string {
	hex = strings.TrimPrefix(hex, "#")
	var r, g, b int
	fmt.Sscanf(hex[0:2], "%x", &r)
	fmt.Sscanf(hex[2:4], "%x", &g)
	fmt.Sscanf(hex[4:6], "%x", &b)
	return fmt.Sprintf("rgba(%d,%d,%d,0.90)",
		int(float64(r)*0.82+255*0.18),
		int(float64(g)*0.82+255*0.18),
		int(float64(b)*0.82+255*0.18),
	)
}

func buildChart(snaps []Snapshot, emailToName map[string]string, maxBands int, globalRank map[string]int) chartData {
	// sumSnap returns the total lines across a slice of emails at one snapshot.
	sumSnap := func(s Snapshot, emails []string) int {
		n := 0
		for _, e := range emails {
			n += s.Totals[e]
		}
		return n
	}

	// Collect per-email totals (sum across all snapshots — proxy for ranking).
	emailTotals := make(map[string]int)
	for _, s := range snaps {
		for a, n := range s.Totals {
			emailTotals[a] += n
		}
	}

	// Merge emails that share the same normalised display name into one entry.
	type group struct {
		name   string
		emails []string
		total  int // sum of emailTotals across group
	}
	nameToGroup := make(map[string]*group)
	// In email order, so that the group's name, taken from its first email,
	// is the same on every run.
	for _, email := range slices.Sorted(maps.Keys(emailTotals)) {
		t := emailTotals[email]
		name := displayName(emailToName, email)
		key := nameKey(name)
		g, ok := nameToGroup[key]
		if !ok {
			g = &group{name: name}
			nameToGroup[key] = g
		}
		g.emails = append(g.emails, email)
		g.total += t
	}
	groups := make([]*group, 0, len(nameToGroup))
	for _, g := range nameToGroup {
		sort.Strings(g.emails) // deterministic order
		groups = append(groups, g)
	}
	// Sort by global rank so dataset order (= stack order) is identical across
	// all folders. Authors absent from globalRank fall back to local total.
	sort.Slice(groups, func(i, j int) bool {
		ri, oki := globalRank[nameKey(groups[i].name)]
		rj, okj := globalRank[nameKey(groups[j].name)]
		if oki && okj { return ri < rj }
		if oki { return true }
		if okj { return false }
		return groups[i].total > groups[j].total
	})

	labels := make([]string, len(snaps))
	for i, s := range snaps {
		labels[i] = s.Label
	}

	// Cap to maxBands. Keep excluded groups to build the searchable members list.
	var excludedGroups []*group
	if maxBands > 0 && len(groups) > maxBands {
		excludedGroups = groups[maxBands:]
		groups = groups[:maxBands]
	}

	ds := make([]chartDataset, 0, len(groups))
	nextUnranked := len(globalRank)
	for _, g := range groups {
		rank, ok := globalRank[nameKey(g.name)]
		if !ok {
			rank = nextUnranked
			nextUnranked++
		}
		color := palette[rank%len(palette)]
		pct := make([]float64, len(snaps))
		abs := make([]float64, len(snaps))
		for j, s := range snaps {
			v := sumSnap(s, g.emails)
			abs[j] = float64(v)
			if s.Total > 0 {
				pct[j] = float64(v) / float64(s.Total) * 100
			}
		}
		ds = append(ds, chartDataset{
			Label:           g.name,
			Email:           strings.Join(g.emails, ", "),
			PctData:         pct,
			AbsData:         abs,
			Fill:            true,
			BackgroundColor: hexPastel(color),
			BorderColor:     color,
			BorderWidth:     1.5,
			Tension:         0.3,
		})
	}

	totalAbs := make([]float64, len(snaps))
	for j, s := range snaps {
		totalAbs[j] = float64(s.Total)
	}

	// Build the searchable members list from excluded groups.
	var members []member
	for _, g := range excludedGroups {
		var peak, finalLines int
		var peakShare float64
		var prevV int
		var firstDate, lastDate string
		for j, s := range snaps {
			v := sumSnap(s, g.emails)
			if v > 0 && firstDate == "" {
				firstDate = s.Label[:10]
			}
			if v > prevV {
				lastDate = s.Label[:10]
			}
			if v > peak {
				peak = v
			}
			if s.Total > 0 {
				if share := float64(v) / float64(s.Total) * 100; share > peakShare {
					peakShare = share
				}
			}
			if j == len(snaps)-1 {
				finalLines = v
			}
			prevV = v
		}
		if peak == 0 {
			continue // author has no lines in this folder
		}
		members = append(members, member{
			Name:       g.name,
			Email:      strings.Join(g.emails, ", "),
			FinalLines: finalLines,
			PeakLines:  peak,
			PeakShare:  peakShare,
			FirstDate:  firstDate,
			LastDate:   lastDate,
		})
	}
	// Already sorted by global rank; stable for search display.

	return chartData{Labels: labels, Datasets: ds, TotalAbs: totalAbs, Members: members}
}
