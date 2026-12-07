package owner

import (
	"slices"
	"testing"
)

func TestHistoryMergesEmailsAcrossEmptySamples(t *testing.T) {
	var h history
	for _, totals := range []map[string]int{{"a": 2}, {"a": 2, "b": 3}, {}, {"b": 4}} {
		h.capture(totals)
	}
	for _, tc := range []struct {
		emails []string
		want   []int
	}{
		{[]string{"a"}, []int{2, 2, 0, 0}},
		{[]string{"a", "b"}, []int{2, 5, 0, 4}},
	} {
		got := make([]int, len(h.totals))
		h.values(got, tc.emails)
		if !slices.Equal(got, tc.want) {
			t.Errorf("emails %v: got %v, want %v", tc.emails, got, tc.want)
		}
	}
}

func TestCLAHistory(t *testing.T) {
	var h history
	h.capture(map[string]int{"signed-a": 2, "unknown": 4})
	h.capture(map[string]int{"signed-a": 1, "signed-b": 3, "owner": 4})
	r := &claResult{status: map[string]string{"signed-a": claSigned, "signed-b": claSigned, "owner": claOwner}}
	got := r.series(&h)
	for status, want := range map[string][]float64{
		claSigned: {2, 4}, claUnknown: {4, 0}, claOwner: {0, 4}, claUnsigned: {0, 0},
	} {
		if !slices.Equal(got[status], want) {
			t.Errorf("%s = %v, want %v", status, got[status], want)
		}
	}
	if got := r.summary(&h); got != "lines at the last snapshot: 50.0% signed, 50.0% owner" {
		t.Errorf("last snapshot: %s", got)
	}
}
