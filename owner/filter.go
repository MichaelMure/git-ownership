package owner

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// defaultExcludes are added to --exclude unless --no-default-excludes is
// given. They are files written by tools rather than by people, whose lines
// would only credit whoever last ran the tool: dependencies checked into the
// repo, lock files, and generated or minified code. Only names that mean such
// a file nearly everywhere belong here.
var defaultExcludes = []string{
	// Dependencies checked into the repo.
	"vendor/", "node_modules/", "bower_components/", "Pods/", "Carthage/",
	"Godeps/", ".yarn/", ".pnp.cjs", ".pnp.loader.mjs",

	// Lock and state files.
	"package-lock.json", "npm-shrinkwrap.json", "yarn.lock", "pnpm-lock.yaml",
	"bun.lock", "deno.lock", "Cargo.lock", "go.sum", "go.work.sum",
	"Gopkg.lock", "glide.lock", "Gemfile.lock", "composer.lock",
	"poetry.lock", "Pipfile.lock", "uv.lock", "pdm.lock", "mix.lock",
	"pubspec.lock", "Podfile.lock", "Package.resolved", "packages.lock.json",
	"gradle.lockfile", "flake.lock", ".terraform.lock.hcl", "Chart.lock",
	"*.tfstate", "*.tfstate.backup",

	// Generated code. "gen" only as "*.gen.*" and "*_gen.*": a wider pattern
	// would catch hand-written *_generic.go, genesis.go or codegen/.
	"*generated*", "*.gen.*", "*_gen.*",
	"*.pb.go", "*.pb.gw.go", "*.pb.cc", "*.pb.h", "*_pb2.py", "*_pb2_grpc.py",
	"*_pb2.pyi", "*.g.dart", "*.freezed.dart", "*.Designer.cs", "__snapshots__/",

	// Minified and bundled code, source maps. Only the JavaScript of dist/:
	// it also holds hand-written packaging, or Go's cmd/dist.
	"*.min.js", "*.min.css", "*.js.map", "*.css.map", "**/dist/**/*.js",
}

// DefaultExcludes returns a copy of the path patterns excluded by default.
func DefaultExcludes() []string {
	return slices.Clone(defaultExcludes)
}

// shadowedIncludes returns the include patterns that name something the
// default excludes leave out, such as vendor/ or go.sum. An include can't
// bring back what an exclude leaves out, so those match nothing as long as
// the defaults apply.
func shadowedIncludes(includes []string) []string {
	var defaults []globPattern
	for _, p := range defaultExcludes {
		g, _ := parseGlob(p) // valid, as tested
		defaults = append(defaults, g)
	}
	var shadowed []string
	for _, p := range includes {
		inc, err := parseGlob(p)
		if p == "" || err != nil {
			continue
		}
		for _, d := range defaults {
			if d.names(inc) {
				shadowed = append(shadowed, p)
				break
			}
		}
	}
	return shadowed
}

// pathFilter decides which file paths are tracked. A path is excluded when
// include patterns are given and it matches none of them, or when it matches
// any exclude pattern or exclude regex.
type pathFilter struct {
	includes  []globPattern
	excludes  []globPattern
	excludeRe []*regexp.Regexp

	// cache holds the outcome for each path seen (string → bool): excluded
	// is called for every hunk of history, and matching a few dozen patterns
	// costs microseconds.
	cache sync.Map
}

// newPathFilter parses the raw flag values. Empty values are ignored, so an
// unset shell variable passed as a flag value doesn't exclude everything.
func newPathFilter(includes, excludes, excludeRegexes []string) (*pathFilter, error) {
	f := &pathFilter{}
	for _, p := range includes {
		if p == "" {
			continue
		}
		g, err := parseGlob(p)
		if err != nil {
			return nil, fmt.Errorf("invalid --include %q: %w", p, err)
		}
		f.includes = append(f.includes, g)
	}
	for _, p := range excludes {
		if p == "" {
			continue
		}
		g, err := parseGlob(p)
		if err != nil {
			return nil, fmt.Errorf("invalid --exclude %q: %w", p, err)
		}
		f.excludes = append(f.excludes, g)
	}
	for _, r := range excludeRegexes {
		if r == "" {
			continue
		}
		re, err := regexp.Compile(r)
		if err != nil {
			return nil, fmt.Errorf("invalid --exclude-regex: %w", err)
		}
		f.excludeRe = append(f.excludeRe, re)
	}
	return f, nil
}

// excluded reports whether file (a repo-relative, slash-separated path)
// should be ignored.
func (f *pathFilter) excluded(file string) bool {
	if len(f.includes) == 0 && len(f.excludes) == 0 && len(f.excludeRe) == 0 {
		return false
	}
	if v, ok := f.cache.Load(file); ok {
		return v.(bool)
	}
	ex := f.match(file)
	f.cache.Store(file, ex)
	return ex
}

func (f *pathFilter) match(file string) bool {
	parts := strings.Split(file, "/")
	if len(f.includes) > 0 && !matchAnyGlob(f.includes, parts) {
		return true
	}
	if matchAnyGlob(f.excludes, parts) {
		return true
	}
	for _, re := range f.excludeRe {
		if re.MatchString(file) {
			return true
		}
	}
	return false
}

func matchAnyGlob(globs []globPattern, parts []string) bool {
	for _, g := range globs {
		if g.match(parts) {
			return true
		}
	}
	return false
}

// globPattern is a parsed gitignore-style pattern:
//   - a pattern without "/" matches a file or directory name at any depth;
//   - a pattern containing "/" is relative to the repo root;
//   - a trailing "/" only matches directories;
//   - "*", "?" and "[...]" match within a single path component;
//   - "**" as a whole component matches any number of directories.
//
// Matching a directory matches every file below it. Negation ("!") is not
// supported.
type globPattern struct {
	segs    []string // pattern split on "/"
	dirOnly bool
}

func parseGlob(p string) (globPattern, error) {
	if strings.HasPrefix(p, "!") {
		return globPattern{}, errors.New("negation is not supported")
	}
	var g globPattern
	if strings.HasSuffix(p, "/") {
		g.dirOnly = true
		p = strings.TrimRight(p, "/")
	}
	if !strings.Contains(p, "/") {
		p = "**/" + p
	}
	p = strings.TrimPrefix(p, "/")
	if p == "" || p == "**/" {
		return globPattern{}, errors.New("empty pattern")
	}
	g.segs = strings.Split(p, "/")
	for _, s := range g.segs {
		// path.Match validates the whole pattern even when it doesn't match.
		if _, err := path.Match(s, ""); err != nil {
			return globPattern{}, err
		}
	}
	return g, nil
}

// match reports whether the path split into parts, or one of its parent
// directories, matches g.
func (g globPattern) match(parts []string) bool {
	if g.dirOnly {
		// Only parent directories are candidates, never the file itself.
		parts = parts[:len(parts)-1]
		if len(parts) == 0 {
			return false
		}
	}
	return matchPrefix(g.segs, parts)
}

// names reports whether pattern p names something g matches: the path p
// spells out, as a file or a directory, or one of its parents. Wildcards in
// p are taken literally, so "*.pb.go" names what "*.pb.go" matches, but
// "*.go" doesn't.
func (g globPattern) names(p globPattern) bool {
	return matchPrefix(g.segs, p.segs)
}

// matchPrefix reports whether pattern segments pat match a leading portion
// of the path components parts.
func matchPrefix(pat, parts []string) bool {
	for len(pat) > 0 {
		if pat[0] == "**" {
			for i := 0; i <= len(parts); i++ {
				if matchPrefix(pat[1:], parts[i:]) {
					return true
				}
			}
			return false
		}
		if len(parts) == 0 {
			return false
		}
		if ok, _ := path.Match(pat[0], parts[0]); !ok {
			return false
		}
		pat, parts = pat[1:], parts[1:]
	}
	return true
}
