# git-ownership

Walks a git repo's full history and produces a single self-contained HTML file
showing how code ownership (surviving lines per author) evolved over time.

## Examples (click to open)

<table>
<tr>
<td align="center" width="50%">
<b>Linux kernel</b><br>
<a href="https://michaelmure.github.io/git-ownership/results/linux.html">
<img src="https://michaelmure.github.io/git-ownership/results/linux.png" alt="Linux kernel">
</a>
</td>
<td align="center" width="50%">
<b>git-bug</b><br>
<a href="https://michaelmure.github.io/git-ownership/results/git-bug.html">
<img src="https://michaelmure.github.io/git-ownership/results/git-bug.png" alt="git-bug">
</a>
</td>
</tr>
<tr>
<td align="center">
<b>Home Assistant</b><br>
<a href="https://michaelmure.github.io/git-ownership/results/homeassistant-core.html">
<img src="https://michaelmure.github.io/git-ownership/results/homeassistant-core.png" alt="Home Assistant">
</a>
</td>
<td align="center">
<b>Kubernetes</b><br>
<a href="https://michaelmure.github.io/git-ownership/results/kubernetes.html">
<img src="https://michaelmure.github.io/git-ownership/results/kubernetes.png" alt="Kubernetes">
</a>
</td>
</tr>
<tr>
<td align="center">
<b>Traefik</b><br>
<a href="https://michaelmure.github.io/git-ownership/results/traefik.html">
<img src="https://michaelmure.github.io/git-ownership/results/traefik.png" alt="Traefik">
</a>
</td>
<td align="center">
<b>GIMP</b><br>
<a href="https://michaelmure.github.io/git-ownership/results/gimp.html">
<img src="https://michaelmure.github.io/git-ownership/results/gimp.png" alt="GIMP">
</a>
</td>
</tr>
</table>

## Build

```
go build -o git-ownership .
```

No external dependencies.

## Usage

```
git-ownership /path/to/repo
```

This writes `<reponame>.html` in the current directory. Open it in a browser.

Lock files, vendored dependencies and generated code (`go.sum`, `vendor/`,
`*.pb.go`, `*.min.js`…) are left out by default: `--help` lists the patterns,
and `--no-default-excludes` turns them off. They apply before `--include`,
which can't bring them back. To exclude more, or to restrict tracking to part
of the repo (all three flags can be repeated):

```
git-ownership --exclude third_party/ --exclude '*_test.go' /path/to/repo
git-ownership --include /pkg/ --exclude testdata/ /path/to/repo
git-ownership --exclude-regex '_mock\.go$' /path/to/repo
```

`--include` and `--exclude` patterns follow `.gitignore` syntax:

| Pattern          | Matches                                                  |
|------------------|----------------------------------------------------------|
| `third_party`    | any file or directory named `third_party`, at any depth  |
| `third_party/`   | any directory named `third_party`, at any depth          |
| `/third_party/`  | only the `third_party` directory at the repo root        |
| `*_test.go`      | any file ending in `_test.go`, at any depth              |
| `docs/*.md`      | `.md` files directly in the root `docs` directory        |
| `**/testdata/**` | everything under any `testdata` directory                |

A file is tracked when it matches at least one `--include` (if any are given)
and no `--exclude` or `--exclude-regex`. Negation (`!pattern`) is not supported.

### Flags

| Flag                    | Default           | Description                                                            |
|-------------------------|-------------------|------------------------------------------------------------------------|
| `--branch`              | `HEAD`            | Branch/ref to analyse                                                  |
| `--output`              | `<reponame>.html` | Output file path                                                       |
| `--max-points`          | `1000`            | Max chart data points, along the main line (0 = all; see below)        |
| `--max-graph`           | `50`              | Max authors included as individual chart datasets (0 = all)            |
| `--folder`              | `10`              | Number of sub-folders to break down (0 = whole repo only); see below   |
| `--workers`             | num CPUs          | Parallel `git diff-tree` workers                                       |
| `--include`             | _(all)_           | Only track paths matching this pattern (repeatable)                    |
| `--exclude`             | _(none)_          | Exclude paths matching this pattern (repeatable, e.g. `third_party/`)  |
| `--exclude-regex`       | _(none)_          | Exclude file paths matching this regex (repeatable, e.g. `_mock\.go$`) |
| `--no-default-excludes` | _(off)_           | Track lock files, vendored and generated code too                      |

## Output

A single fully self-contained `.html` file with Chart.js embedded — no
internet access required.

- **Hover** for a tooltip showing all authors at that commit, sorted by line count
- **Click** a band or legend entry to open the author panel (stats + sparkline)
- **Toggle** between Line Count / % Share and Commits / Time x-axis
- **Bands slider** controls how many authors get individual colored bands; the rest are grouped into Others — click any Others member for their individual sparkline
- **Folder dropdown** (when `--folder` > 0) switches between whole-repo and per-folder breakdowns.
  Folders are chosen at any depth by lines of code: each one counts for what it adds to the folder
  above it, so big folders get broken down before small ones are shown. A folder whose lines all
  sit in broken-down subfolders is offered too, as their sum, at no cost in file size
- **Search** by name or email to jump to any author

### How lines are attributed

Every commit is replayed, side branches included. A line belongs to the author
of the commit that last changed it, as `git blame` sees it: a merge keeps the
owner of each line it takes from a branch, and its own author gets only the
lines found in none of them, such as conflict resolutions. The chart follows
the main line, the first parents from the tip of `--branch`, where work done on
a side branch shows up once it is merged.
