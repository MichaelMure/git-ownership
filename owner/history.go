package owner

type changeAt struct {
	pos   int
	delta int
}

// A history stores ownership changes between chart samples for one directory.
type history struct {
	totals []int
	series map[string][]changeAt
	sums   map[string]int
	last   map[string]int
}

func (h *history) capture(now map[string]int) {
	idx := len(h.totals)
	total := 0
	if h.series == nil {
		h.series = map[string][]changeAt{}
		h.sums = map[string]int{}
		h.last = map[string]int{}
	}
	for a, was := range h.last {
		if now[a] == 0 {
			h.series[a] = append(h.series[a], changeAt{idx, -was})
			delete(h.last, a)
		}
	}
	for a, n := range now {
		total += n
		h.sums[a] += n
		if delta := n - h.last[a]; delta != 0 {
			h.series[a] = append(h.series[a], changeAt{idx, delta})
			h.last[a] = n
		}
	}
	h.totals = append(h.totals, total)
}

func (h *history) values(dst []int, emails []string) {
	clear(dst)
	for _, a := range emails {
		for _, event := range h.series[a] {
			dst[event.pos] += event.delta
		}
	}
	for i := 1; i < len(dst); i++ {
		dst[i] += dst[i-1]
	}
}
