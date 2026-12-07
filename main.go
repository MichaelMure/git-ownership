// git-ownership: visualise % of code per author over every commit in a repo.
package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/MichaelMure/git-ownership/owner"
)

func main() {
	branchFlag := flag.String("branch", "HEAD", "branch/ref to analyse")
	outputFlag := flag.String("output", "", "output HTML file (default: <reponame>.html)")
	maxPtsFlag := flag.Int("max-points", 1000,
		"max chart data points — commits on the main line are strided to fit; 0 = record every one")
	maxGraphFlag := flag.Int("max-graph", 50,
		"max authors included as individual chart datasets; 0 = all")
	folderFlag := flag.Int("folder", 10,
		"number of largest folders to break down (searched at any depth); 0 = whole project only")
	workersFlag := flag.Int("workers", runtime.NumCPU(),
		"parallel git diff-tree workers (default: number of CPUs)")
	var includeFlag, excludeFlag, excludeRegexFlag stringList
	flag.Var(&includeFlag, "include",
		"only track paths matching this gitignore-style `pattern` (repeatable)")
	flag.Var(&excludeFlag, "exclude",
		"exclude paths matching this gitignore-style `pattern` (repeatable, e.g. vendor/ or '*.pb.go')")
	flag.Var(&excludeRegexFlag, "exclude-regex",
		"exclude file paths matching this `regex` (repeatable, e.g. ^vendor/)")
	noDefaultsFlag := flag.Bool("no-default-excludes", false,
		"track the files excluded by default too (listed below)")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "Usage: git-ownership [flags] <repo-path>\n\nFlags:\n")
		flag.PrintDefaults()
		fmt.Fprintf(os.Stderr, `
Patterns (--include, --exclude) follow .gitignore syntax: without a "/" they
match a name at any depth, a leading "/" anchors to the repo root, a trailing
"/" matches directories only, and "**" matches any number of directories.

Unless --no-default-excludes is given, lock files, dependencies checked into
the repo, and generated, minified or bundled code are excluded too: their lines
would only credit whoever last ran the tool that wrote them. They apply
before --include, which can't bring them back. The default patterns:
%s
Examples:
  git-ownership .
  git-ownership --branch main /path/to/repo
  git-ownership --output graph.html --max-points 0 .
  git-ownership --exclude vendor/ --exclude '*.pb.go' /path/to/repo
  git-ownership --include /pkg/ --exclude testdata/ /path/to/repo
  git-ownership --exclude-regex '^vendor/' /path/to/repo
  git-ownership --no-default-excludes --include vendor/ /path/to/repo
`, wrapList(owner.DefaultExcludes(), "  ", 78))
	}
	flag.Parse()
	repo := "."
	if flag.NArg() > 0 {
		repo = flag.Arg(0)
	}

	outFile := *outputFlag
	if outFile == "" {
		absRepo, err := filepath.Abs(repo)
		if err != nil {
			log.Fatalf("invalid repo path: %v", err)
		}
		outFile = filepath.Base(absRepo) + ".html"
	}
	opts := owner.Options{
		MaxPoints:         *maxPtsFlag,
		MaxGraph:          *maxGraphFlag,
		Folders:           *folderFlag,
		Workers:           *workersFlag,
		Include:           includeFlag,
		Exclude:           excludeFlag,
		ExcludeRegex:      excludeRegexFlag,
		NoDefaultExcludes: *noDefaultsFlag,
		Progress:          os.Stdout,
		Warnings:          os.Stderr,
	}
	if err := owner.GenerateReport(repo, *branchFlag, outFile, opts); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("Output     : %s\n", outFile)
}

// stringList is a flag.Value collecting every occurrence of a repeatable flag.
type stringList []string

func (s *stringList) String() string     { return strings.Join(*s, ", ") }
func (s *stringList) Set(v string) error { *s = append(*s, v); return nil }

// wrapList joins items with ", " into lines of at most width columns, each
// starting with indent.
func wrapList(items []string, indent string, width int) string {
	var b strings.Builder
	line := indent
	for i, it := range items {
		if i < len(items)-1 {
			it += ","
		}
		if line != indent && len(line)+1+len(it) > width {
			b.WriteString(line + "\n")
			line = indent
		}
		if line != indent {
			line += " "
		}
		line += it
	}
	return b.String() + line + "\n"
}
