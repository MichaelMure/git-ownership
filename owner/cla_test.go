package owner

import (
	"cmp"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestFoldName(t *testing.T) {
	for _, tt := range []struct{ a, b string }{
		{"Michael Muré", "MichaelMure"},
		{"Stéphane Raimbault", "stephane-raimbault"},
		{"Jürgen Weiß", "jurgenweiss"},
	} {
		if foldName(tt.a) != foldName(tt.b) {
			t.Errorf("foldName(%q) = %q, foldName(%q) = %q", tt.a, foldName(tt.a), tt.b, foldName(tt.b))
		}
	}
}

func TestParseClabot(t *testing.T) {
	list, err := parseClabot([]byte(`{"contributors": ["Ab", "b@X.org", "@corp.example", ""]}`))
	if err != nil || list.logins["ab"] != "Ab" || !list.emails["b@x.org"] || !list.domains["@corp.example"] || list.size() != 3 {
		t.Fatalf("list = %+v, %v", list, err)
	}
	for _, cfg := range []string{
		`{"contributors": "https://api.github.com/repos/o/r/contents/list.json"}`,
		`{"contributorListUrl": "https://example.com/list.json"}`,
	} {
		if _, err := parseClabot([]byte(cfg)); err == nil || !strings.Contains(err.Error(), "fetched from") {
			t.Errorf("%s: err = %v, want a note that the list is fetched", cfg, err)
		}
	}
}

// testRepo is a git repository built for a test, outside any user config.
type testRepo struct {
	t   *testing.T
	dir string
}

func newTestRepo(t *testing.T) *testRepo {
	r := &testRepo{t, t.TempDir()}
	r.git("init", "-q", "-b", "main")
	return r
}

func (r *testRepo) git(args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = r.dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_COMMITTER_NAME=ci", "GIT_COMMITTER_EMAIL=ci@example.com",
		"GIT_AUTHOR_NAME=ci", "GIT_AUTHOR_EMAIL=ci@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// commit writes the files, and commits them by author ("Name <email>").
func (r *testRepo) commit(author, msg string, files map[string]string) {
	r.t.Helper()
	for path, content := range files {
		full := filepath.Join(r.dir, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			r.t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			r.t.Fatal(err)
		}
		r.git("add", path)
	}
	r.git("commit", "-q", "--allow-empty", "--author", author, "-m", msg)
}

// people resolves the authors of the repository against its CLA records.
func (r *testRepo) people() (*claRecords, map[string]claPerson) {
	r.t.Helper()
	rec := readCLA(r.dir, "main")
	if rec == nil {
		r.t.Fatal("no CLA found")
	}
	commits, err := getCommits(r.dir, "main")
	if err != nil {
		r.t.Fatal(err)
	}
	// What the replay gives: the author email of each commit, and the name
	// each email last committed with.
	emailOf := make(map[string]string)
	emailToName := make(map[string]string)
	for line := range strings.SplitSeq(r.git("log", "--format=%H%x1f%ae%x1f%an", "main"), "\n") {
		f := strings.Split(line, "\x1f")
		emailOf[f[0]] = f[1]
		emailToName[f[1]] = f[2]
	}
	authors := make([]string, len(commits))
	for i, c := range commits {
		authors[i] = emailOf[c.hash]
	}
	res, err := resolveCLA(r.dir, "main", rec, commits, authors, mainLine(commits), emailToName)
	if err != nil {
		r.t.Fatal(err)
	}
	// By person, as the page reads them.
	people := make(map[string]claPerson)
	for _, email := range authors {
		name := displayName(emailToName, email)
		people[nameKey(name)] = cmp.Or(res.Info.People[name], claPerson{Status: claUnknown})
	}
	return rec, people
}

func TestResolveCLA(t *testing.T) {
	r := newTestRepo(t)
	r.git("remote", "add", "origin", "git@github.com:ana/tool.git")
	r.commit("Ana Ölund <ana@home.example>", "start", map[string]string{
		".clabot": `{"contributors": ["AnaOlund", "@corp.example", "bob", "Erin"]}`,
	})
	r.commit("Frank <frank@corp.example>", "work", map[string]string{"f": "1\n"})
	// A contributor signing by adding themselves.
	r.commit("Zed <zed@example.com>", "sign", map[string]string{
		".clabot": `{"contributors": ["AnaOlund", "@corp.example", "bob", "Erin", "zed-dev"]}`,
	})
	// Someone keeping the list for others: their additions say nothing of
	// their own account.
	r.commit("Curator <cur@example.com>", "add two", map[string]string{
		".clabot": `{"contributors": ["AnaOlund", "@corp.example", "bob", "Erin", "zed-dev", "x1", "y2"]}`,
	})
	r.commit("Curator <cur@example.com>", "add one", map[string]string{
		".clabot": `{"contributors": ["AnaOlund", "@corp.example", "bob", "Erin", "zed-dev", "x1", "y2", "w3"]}`,
	})
	// Pull requests from forks, and one from a branch of the repository,
	// which names its owner rather than its author.
	for _, pr := range []struct{ n, login, author string }{
		{"2", "bob", "Bob <bob@example.com>"},
		{"3", "carl", "Carl <carl@example.com>"},
		{"4", "ana", "Mallory <mallory@example.com>"},
	} {
		r.git("checkout", "-q", "-b", pr.login)
		r.commit(pr.author, "work", map[string]string{pr.login: "1\n"})
		r.git("checkout", "-q", "main")
		r.git("merge", "-q", "--no-ff", pr.login, "-m", "Merge pull request #"+pr.n+" from "+pr.login+"/work")
	}
	r.commit("Alice <1001+alice@users.noreply.github.com>", "alice", map[string]string{"alice": "1\n"})
	r.commit("Erin <erin@example.org>", "erin", map[string]string{"erin": "1\n"})
	r.commit("Dave Doe <dave@example.net>", "dave", map[string]string{"dave": "1\n"})
	// The owner of the repository, with no one to sign for.
	r.commit("ana <1+ana@users.noreply.github.com>", "more", map[string]string{"a": "1\n"})

	rec, people := r.people()
	if rec.note != "" || rec.size() != 8 {
		t.Fatalf("records: note %q, %d entries", rec.note, rec.size())
	}
	want := map[string]struct{ status, login, via string }{
		"ana ölund": {claSigned, "AnaOlund", "author name matches @AnaOlund"}, // listed others too: a curator
		"frank":     {claSigned, "", "@corp.example listed in .clabot"},
		"zed":       {claSigned, "zed-dev", "added @zed-dev to .clabot in "},
		"bob":       {claSigned, "bob", "pull request #2 from @bob"},
		"carl":      {claUnsigned, "carl", "pull request #3 from @carl"},
		"alice":     {claUnsigned, "alice", "GitHub noreply email"},
		"erin":      {claSigned, "Erin", "author name matches @Erin"},
		"ana":       {claOwner, "ana", "GitHub noreply email, owns the repository"},
		"curator":   {claUnknown, "", ""},
		"mallory":   {claUnknown, "", ""},
		"dave doe":  {claUnknown, "", ""},
	}
	for key, w := range want {
		p := people[key]
		if p.Status != w.status || p.Login != w.login || !strings.HasPrefix(p.Via, w.via) || (w.via == "" && p.Via != "") {
			t.Errorf("%s = %+v, want %+v", key, p, w)
		}
	}
}

func TestReadCLA(t *testing.T) {
	r := newTestRepo(t)
	r.commit("A <a@example.com>", "start", map[string]string{
		".clabot": `{"contributors": "https://api.github.com/repos/o/r/contributors"}`,
	})
	if rec := readCLA(r.dir, "main"); rec == nil || rec.note != "contributors fetched from https://api.github.com/repos/o/r/contributors" {
		t.Errorf("records = %+v", rec)
	}

	r = newTestRepo(t)
	r.commit("A <a@example.com>", "start", map[string]string{"README": "no CLA\n"})
	if rec := readCLA(r.dir, "main"); rec != nil {
		t.Errorf("records = %+v, want none", rec)
	}
}
