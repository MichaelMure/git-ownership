// cla.go — contributor license agreements recorded in the repository.
//
// cla-bot checks the authors of a pull request against a .clabot file that
// lists GitHub logins, emails and @domains: a clone has the records. Other
// CLA services (cla-assistant.io, EasyCLA, Google's or Microsoft's bots) keep
// theirs out of reach of a clone.
//
// The records name GitHub accounts, while a commit only carries an email:
// each author is matched to an account from what the history shows (see
// resolveCLA). An author that can't be matched is unknown, never unsigned.

package owner

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The status of an author against the CLA records.
const (
	claSigned   = "signed"
	claOwner    = "owner" // owns the repository: has no one to sign for
	claUnsigned = "unsigned"
	claUnknown  = "unknown" // not matched to a GitHub account
)

// claStatuses lists the statuses in chart order, bottom band first.
var claStatuses = []string{claSigned, claOwner, claUnknown, claUnsigned}

// claMatch ties an author email to a GitHub account.
type claMatch struct {
	login string
	via   string
}

// claList is what a .clabot file lists.
type claList struct {
	logins  map[string]string // lower case → as written
	emails  map[string]bool   // lower case
	domains map[string]bool   // "@domain", lower case
}

// size is the number of entries of the list.
func (l claList) size() int { return len(l.logins) + len(l.emails) + len(l.domains) }

// claRecords is what the repository records of who signed.
type claRecords struct {
	note string // why .clabot lists no contributors; the rest is empty then
	claList
	byName map[string]string   // foldName of a login → login; "" when two fold alike
	adds   map[string]claMatch // author email → the login their commit added to .clabot
	owners map[string]bool     // accounts owning the repository, lower case
}

// readCLA reads the .clabot file of branch. It returns nil without one, and
// records with a note when it doesn't list the contributors itself.
func readCLA(repo, branch string) *claRecords {
	data, err := gitCmd(repo, "show", branch+":.clabot")
	if err != nil {
		return nil
	}
	list, err := parseClabot(data)
	if err != nil {
		return &claRecords{note: err.Error()}
	}
	rec := &claRecords{claList: list, byName: make(map[string]string), owners: make(map[string]bool)}
	for _, login := range list.logins {
		if f := foldName(login); len(f) >= 3 {
			if _, dup := rec.byName[f]; dup {
				login = ""
			}
			rec.byName[f] = login
		}
	}
	rec.adds = clabotAdditions(repo, branch)
	// The accounts owning the repository, as its remotes tell.
	if out, err := gitCmd(repo, "remote", "-v"); err == nil {
		for _, m := range ghRemote.FindAllStringSubmatch(string(out), -1) {
			rec.owners[strings.ToLower(m[1])] = true
		}
	}
	return rec
}

// parseClabot reads the contributors a .clabot file lists, or why they
// aren't in it: cla-bot can also fetch the list from a URL or ask a webhook.
func parseClabot(data []byte) (claList, error) {
	var cfg struct {
		Contributors json.RawMessage `json:"contributors"`
		GithubURL    string          `json:"contributorListGithubUrl"`
		URL          string          `json:"contributorListUrl"`
		Webhook      string          `json:"contributorWebhook"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return claList{}, errors.New(".clabot is not valid JSON")
	}
	var entries []string
	if json.Unmarshal(cfg.Contributors, &entries) != nil {
		var url string
		_ = json.Unmarshal(cfg.Contributors, &url)
		if url = cmp.Or(url, cfg.GithubURL, cfg.URL, cfg.Webhook); url != "" {
			return claList{}, errors.New("contributors fetched from " + url)
		}
		return claList{}, errors.New(".clabot lists no contributors")
	}
	l := claList{logins: make(map[string]string), emails: make(map[string]bool), domains: make(map[string]bool)}
	for _, c := range entries {
		switch c = strings.TrimSpace(c); {
		case c == "":
		case strings.HasPrefix(c, "@"):
			l.domains[strings.ToLower(c)] = true
		case strings.Contains(c, "@"):
			l.emails[strings.ToLower(c)] = true
		default:
			l.logins[strings.ToLower(c)] = c
		}
	}
	return l, nil
}

// clabotAdditions reads the history of .clabot for the commits adding a
// single login: cla-bot projects commonly have contributors sign by adding
// themselves, so the author of such a commit is the account it adds. An
// author who added several logins at once maintains the list for others, and
// their single additions are left out too.
func clabotAdditions(repo, branch string) map[string]claMatch {
	out, err := gitCmd(repo, "log", "--format=%H%x1f%ae", branch, "--", ".clabot")
	if err != nil {
		return nil
	}
	type change struct{ hash, email string }
	var changes []change
	var names []string
	for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		if h, e, ok := strings.Cut(line, "\x1f"); ok {
			changes = append(changes, change{h, e})
			names = append(names, h+":.clabot", h+"^:.clabot")
		}
	}
	files, err := catFiles(repo, names)
	if err != nil {
		return nil
	}
	adds := make(map[string]claMatch)
	curators := make(map[string]bool)
	for i, c := range changes {
		// A version that is missing or lists no one has no logins.
		after, _ := parseClabot(files[2*i])
		before, _ := parseClabot(files[2*i+1])
		var added []string
		removed := false
		for l, login := range after.logins {
			if _, ok := before.logins[l]; !ok {
				added = append(added, login)
			}
		}
		for l := range before.logins {
			_, kept := after.logins[l]
			removed = removed || !kept
		}
		email := strings.ToLower(c.email)
		switch {
		case len(added) > 1:
			curators[email] = true
		case len(added) == 1 && !removed:
			if prev, ok := adds[email]; ok && !strings.EqualFold(prev.login, added[0]) {
				curators[email] = true // added several, one at a time
			}
			adds[email] = claMatch{login: added[0], via: "added @" + added[0] + " to .clabot in " + c.hash[:7]}
		}
	}
	for e := range curators {
		delete(adds, e)
	}
	return adds
}

// ── matching authors ──────────────────────────────────────────────────────────

// noreplyEmail is GitHub's private commit email: <id>+<login>@… since 2017,
// <login>@… before.
var noreplyEmail = regexp.MustCompile(`(?i)^(?:\d+\+)?([a-z0-9-]+(?:\[bot\])?)@users\.noreply\.github\.com$`)

// judge decides the status of one author email, from the matches the
// history gave it.
func (rec *claRecords) judge(email, name string, votes []claMatch) claPerson {
	lower := strings.ToLower(email)
	if rec.emails[lower] {
		return claPerson{Status: claSigned, Via: "email listed in .clabot"}
	}
	if at := strings.LastIndex(lower, "@"); at >= 0 && rec.domains[lower[at:]] {
		return claPerson{Status: claSigned, Via: lower[at:] + " listed in .clabot"}
	}
	var m claMatch
	if sm := noreplyEmail.FindStringSubmatch(email); sm != nil {
		m = claMatch{login: sm[1], via: "GitHub noreply email"}
	} else {
		logins := make(map[string]bool)
		for _, v := range votes {
			logins[strings.ToLower(v.login)] = true
		}
		switch len(logins) {
		case 0:
			// Last resort, and only towards a signer: a name that reads as
			// a login of the list, as "Michael Muré" does MichaelMure.
			if login := rec.byName[foldName(name)]; login != "" {
				return claPerson{Status: claSigned, Login: login, Via: "author name matches @" + login}
			}
			return claPerson{Status: claUnknown}
		case 1:
			m = votes[0]
		default:
			all := slices.Sorted(maps.Keys(logins))
			return claPerson{Status: claUnknown, Via: "matched to both @" + strings.Join(all, " and @")}
		}
	}
	if login, ok := rec.logins[strings.ToLower(m.login)]; ok {
		return claPerson{Status: claSigned, Login: login, Via: m.via}
	}
	if rec.owners[strings.ToLower(m.login)] {
		return claPerson{Status: claOwner, Login: m.login, Via: m.via + ", owns the repository"}
	}
	return claPerson{Status: claUnsigned, Login: m.login, Via: m.via}
}

var (
	prMerge  = regexp.MustCompile(`^Merge pull request #(\d+) from ([A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?)/`)
	ghRemote = regexp.MustCompile(`github\.com[:/]+([A-Za-z0-9-]+)/`)
)

// claPerson is the CLA status of a person, as the page shows it.
type claPerson struct {
	Status string `json:"s"`
	Login  string `json:"login,omitempty"`
	Via    string `json:"via,omitempty"` // how the author was matched
}

// claInfo is the CLA section of the page.
type claInfo struct {
	Signers int    `json:"signers"`
	Note    string `json:"note,omitempty"`
	// By the names authors show under; an author missing is unknown.
	People map[string]claPerson `json:"people,omitempty"`
}

// claResult is the status of every author of the history.
type claResult struct {
	Info   claInfo
	status map[string]string // author email → status of its person
}

// resolveCLA matches every author of the history to the CLA records, from
// the author email of each commit. A person, the emails merged under one
// name as the chart does, takes the status of its most telling email:
// unsigned over signed, as either way someone must look into it; signed over
// unknown, as unmatched emails are usually the same person's other addresses.
//
// Each author email is matched to a GitHub account by, in this order:
//   - its being listed in .clabot, by email or domain;
//   - GitHub's noreply address, which holds the account;
//   - the history: the only author of a pull request merged from
//     <login>/<branch>, or the author of a commit adding one login to
//     .clabot. Matches that disagree leave the author unknown;
//   - failing all of those, an author name that folds to a listed login.
func resolveCLA(repo, branch string, rec *claRecords, commits []commit, authors []string, mainPos map[string]int, emailToName map[string]string) (*claResult, error) {
	res := &claResult{Info: claInfo{Signers: rec.size(), Note: rec.note}}
	if rec.note != "" {
		return res, nil
	}
	out, err := gitCmd(repo, "log", "--first-parent", "--merges", "--reverse", "--format=%H%x1f%s", branch, "--")
	if err != nil {
		return nil, err
	}
	index := make(map[string]int, len(commits))
	for i, c := range commits {
		index[c.hash] = i
	}

	// Each merge of the main line, oldest first, brings in the commits of its
	// other parents that neither the main line nor an earlier merge holds: a
	// pull request's own commits.
	type vote struct {
		email string
		claMatch
	}
	var fromMerges []vote
	seen := make([]bool, len(commits))
	for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		hash, subject, _ := strings.Cut(line, "\x1f")
		i, ok := index[hash]
		if !ok {
			continue
		}
		emails := make(map[string]bool)
		stack := slices.Clone(commits[i].parents[1:])
		for len(stack) > 0 {
			h := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			j, ok := index[h] // missing in a shallow clone
			if _, onMain := mainPos[h]; !ok || onMain || seen[j] {
				continue
			}
			seen[j] = true
			if len(commits[j].parents) < 2 {
				emails[authors[j]] = true
			}
			stack = append(stack, commits[j].parents...)
		}
		m := prMerge.FindStringSubmatch(subject)
		if m == nil || len(emails) != 1 || rec.owners[strings.ToLower(m[2])] {
			continue
		}
		email := slices.Collect(maps.Keys(emails))[0]
		fromMerges = append(fromMerges, vote{email, claMatch{login: m[2], via: "pull request #" + m[1] + " from @" + m[2]}})
	}
	// An account whose branches carry the commits of several people is an
	// organization, or a shared one: it says nothing of who wrote them.
	people := make(map[string]map[string]bool)
	for _, v := range fromMerges {
		l := strings.ToLower(v.login)
		if people[l] == nil {
			people[l] = make(map[string]bool)
		}
		people[l][nameKey(displayName(emailToName, v.email))] = true
	}
	byEmail := make(map[string][]claMatch)
	for _, v := range fromMerges {
		if len(people[strings.ToLower(v.login)]) < 3 {
			e := strings.ToLower(v.email)
			byEmail[e] = append(byEmail[e], v.claMatch)
		}
	}
	for e, m := range rec.adds {
		byEmail[e] = append(byEmail[e], m)
	}

	// Judge every author, then each person from its emails.
	emails := slices.Sorted(maps.Keys(func() map[string]bool {
		set := make(map[string]bool)
		for _, e := range authors {
			set[e] = true
		}
		return set
	}()))
	rank := map[string]int{claUnknown: 0, claOwner: 1, claSigned: 2, claUnsigned: 3}
	persons := make(map[string]claPerson)
	for _, email := range emails {
		name := displayName(emailToName, email)
		key := nameKey(name)
		p := rec.judge(email, name, byEmail[strings.ToLower(email)])
		if prev, ok := persons[key]; !ok || rank[p.Status] > rank[prev.Status] ||
			(p.Status == prev.Status && prev.Via == "" && p.Via != "") {
			persons[key] = p
		}
	}
	res.status = make(map[string]string, len(emails))
	res.Info.People = make(map[string]claPerson)
	for _, email := range emails {
		name := displayName(emailToName, email)
		p := persons[nameKey(name)]
		res.status[email] = p.Status
		if p != (claPerson{Status: claUnknown}) {
			res.Info.People[name] = p
		}
	}
	return res, nil
}

// series returns, per status, the lines its authors hold at each snapshot.
func (r *claResult) series(h *history) map[string][]float64 {
	if r == nil || r.status == nil {
		return nil
	}
	emails := make(map[string][]string, len(claStatuses))
	for email := range h.series {
		status := cmp.Or(r.status[email], claUnknown)
		emails[status] = append(emails[status], email)
	}
	out := make(map[string][]float64, len(claStatuses))
	values := make([]int, len(h.totals))
	for _, status := range claStatuses {
		h.values(values, emails[status])
		lines := make([]float64, len(values))
		for i, n := range values {
			lines[i] = float64(n)
		}
		out[status] = lines
	}
	return out
}

// ── helpers ───────────────────────────────────────────────────────────────────

// foldName reduces a name or login to lower-case ASCII letters and digits,
// so that "Michael Muré" and "MichaelMure" compare equal.
func foldName(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r >= 128:
			b.WriteString(foldTable[r])
		}
	}
	return b.String()
}

var foldTable = func() map[rune]string {
	m := make(map[rune]string)
	for base, accented := range map[string]string{
		"a": "àáâãäåāăą", "c": "çćĉċč", "d": "ďđð", "e": "èéêëēĕėęě", "g": "ĝğġģ",
		"h": "ĥħ", "i": "ìíîïĩīĭįı", "j": "ĵ", "k": "ķ", "l": "ĺļľŀł",
		"n": "ñńņňŉ", "o": "òóôõöøōŏő", "r": "ŕŗř", "s": "śŝşšș", "t": "ţťŧț",
		"u": "ùúûüũūŭůűų", "w": "ŵ", "y": "ýÿŷ", "z": "źżž",
		"ae": "æ", "oe": "œ", "ss": "ß", "th": "þ",
	} {
		for _, r := range accented {
			m[r] = base
		}
	}
	return m
}()

// catFiles reads the objects named, such as "<rev>:<path>", in one git
// process: nil for one that doesn't exist or isn't a file.
func catFiles(repo string, names []string) ([][]byte, error) {
	res := make([][]byte, len(names))
	if len(names) == 0 {
		return res, nil
	}
	out, err := gitCmdInput(repo, strings.Join(names, "\n")+"\n", "cat-file", "--batch")
	if err != nil {
		return nil, err
	}
	for i := range names {
		nl := bytes.IndexByte(out, '\n')
		if nl < 0 {
			return nil, errors.New("git cat-file: truncated output")
		}
		header := string(out[:nl])
		out = out[nl+1:]
		// "<oid> <type> <size>", or "<name> missing" / "<name> ambiguous".
		if strings.HasSuffix(header, " missing") || strings.HasSuffix(header, " ambiguous") {
			continue
		}
		f := strings.Fields(header)
		size, err := strconv.Atoi(f[len(f)-1])
		if len(f) != 3 || err != nil || size+1 > len(out) {
			return nil, fmt.Errorf("git cat-file: unexpected header %q", header)
		}
		if f[1] == "blob" {
			res[i] = out[:size]
		}
		out = out[size+1:]
	}
	return res, nil
}

// summary tells, for the console, how the lines of the last snapshot stand.
func (r *claResult) summary(h *history) string {
	if r == nil || r.status == nil || len(h.totals) == 0 {
		return ""
	}
	total := h.totals[len(h.totals)-1]
	if total == 0 {
		return ""
	}
	counts := make(map[string]int, len(claStatuses))
	for email, n := range h.last {
		counts[cmp.Or(r.status[email], claUnknown)] += n
	}
	var parts []string
	for _, st := range claStatuses {
		if n := counts[st]; n > 0 {
			parts = append(parts, fmt.Sprintf("%.1f%% %s", float64(n)/float64(total)*100, st))
		}
	}
	return "lines at the last snapshot: " + strings.Join(parts, ", ")
}
