package scan

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aiblewmymind/bridget-cli/internal/api"
	"github.com/aiblewmymind/bridget-cli/internal/hash"
	"github.com/aiblewmymind/bridget-cli/internal/projects"
	"github.com/aiblewmymind/bridget-cli/internal/state"
)

func write(t *testing.T, root, rel, content string) string {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	os.Chtimes(p, old, old)
	return p
}

type countingOpen struct {
	n     int
	names []string
}

func (c *countingOpen) open(name string) (io.ReadCloser, error) {
	c.n++
	c.names = append(c.names, name)
	return os.Open(name)
}

type fakeAttr struct{ paths map[string]bool }

func (f fakeAttr) IsPlaceholder(p string, _ fs.FileInfo) bool { return f.paths[filepath.Base(p)] }

func run(t *testing.T, o Options) Scan {
	t.Helper()
	if o.Attr == nil {
		o.Attr = fakeAttr{}
	}
	s, err := Run(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestBlobOIDMatchesGit(t *testing.T) {
	if got := hash.BlobOID([]byte("hello\n")); got != "ce013625030ba8dba906f756967f9e9ca394464a" {
		t.Fatal(got)
	}
}

func TestEOLStyle(t *testing.T) {
	for in, want := range map[string]string{"a\nb\n": "lf", "a\r\nb\r\n": "crlf", "a\nb\r\n": "mixed", "abc": "none"} {
		if got := hash.EOLStyle([]byte(in)); got != want {
			t.Errorf("%q: %s want %s", in, got, want)
		}
	}
	if string(hash.ToEOL([]byte("a\nb\n"), "crlf")) != "a\r\nb\r\n" || string(hash.ToEOL([]byte("a\r\nb"), "lf")) != "a\nb" {
		t.Fatal("ToEOL")
	}
}

func TestScan_GitignoreNested(t *testing.T) {
	root := t.TempDir()
	write(t, root, ".gitignore", "*.log\n")
	write(t, root, "a.log", "x")
	write(t, root, "sub/.gitignore", "!keep.log\n")
	write(t, root, "sub/keep.log", "keep")
	write(t, root, "sub/drop.log", "drop")
	s := run(t, Options{Root: root})
	if s.Files["a.log"].SkipReason != "ignored" || s.Files["sub/drop.log"].SkipReason != "ignored" {
		t.Fatalf("ignored: %+v %+v", s.Files["a.log"], s.Files["sub/drop.log"])
	}
	if s.Files["sub/keep.log"].Kind != KindText {
		t.Fatalf("negated: %+v", s.Files["sub/keep.log"])
	}
	if !s.IsIgnored("deep/x.log") {
		t.Fatal("absent ignored path must match")
	}
}

func TestScan_SymlinkSkipped(t *testing.T) {
	root := t.TempDir()
	write(t, root, "real.md", "x")
	if err := os.Symlink(filepath.Join(root, "real.md"), filepath.Join(root, "link.md")); err != nil {
		t.Skip("no symlinks")
	}
	s := run(t, Options{Root: root})
	if s.Files["link.md"].SkipReason != "symlink" {
		t.Fatalf("%+v", s.Files["link.md"])
	}
}

func TestScan_NFC(t *testing.T) {
	root := t.TempDir()
	write(t, root, "cafe\u0301.md", "x") // NFD é
	s := run(t, Options{Root: root})
	if _, ok := s.Files["caf\u00e9.md"]; !ok {
		t.Fatalf("keys: %v", keys(s))
	}
}

func keys(s Scan) []string {
	var out []string
	for k := range s.Files {
		out = append(out, k)
	}
	return out
}

func TestScan_FastPathSkipsRead(t *testing.T) {
	root := t.TempDir()
	p := write(t, root, "a.md", "hello\n")
	fi, _ := os.Stat(p)
	prev := state.New("f")
	prev.Files["a.md"] = state.Entry{Source: state.SourceGit, LocalHash: hash.BlobOID([]byte("hello\n")), NormHash: "n", Size: fi.Size(), MtimeNs: fi.ModTime().UnixNano()}
	c := &countingOpen{}
	s := run(t, Options{Root: root, Prev: prev, Open: c.open})
	if c.n != 0 || s.Files["a.md"].NormHash != "n" {
		t.Fatalf("opened %d, %+v", c.n, s.Files["a.md"])
	}
}

func TestScan_RacyMtimeRehashes(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "a.md")
	os.WriteFile(p, []byte("hello\n"), 0o644)
	now := time.Now()
	os.Chtimes(p, now, now)
	fi, _ := os.Stat(p)
	prev := state.New("f")
	prev.Files["a.md"] = state.Entry{Source: state.SourceGit, LocalHash: "stale", Size: fi.Size(), MtimeNs: fi.ModTime().UnixNano()}
	c := &countingOpen{}
	s := run(t, Options{Root: root, Prev: prev, Open: c.open, Now: now})
	if c.n != 1 || s.Files["a.md"].BlobOID != hash.BlobOID([]byte("hello\n")) {
		t.Fatalf("opened %d %+v", c.n, s.Files["a.md"])
	}
}

func TestScan_PlaceholderCountsAsUnchanged(t *testing.T) {
	root := t.TempDir()
	p := write(t, root, "cloud.md", "x")
	fi, _ := os.Lstat(p)
	prev := state.New("f")
	prev.Files["cloud.md"] = state.Entry{Source: state.SourceGit, LocalHash: "h", NormHash: "n", Size: fi.Size(), MtimeNs: fi.ModTime().UnixNano()}
	c := &countingOpen{}
	s := run(t, Options{Root: root, Prev: prev, Open: c.open, Attr: fakeAttr{map[string]bool{"cloud.md": true}}})
	lf := s.Files["cloud.md"]
	if c.n != 0 || !lf.Placeholder || lf.Kind != KindText || lf.BlobOID != "h" {
		t.Fatalf("opened %d %+v", c.n, lf)
	}
}

func TestScan_PlaceholderMetadataChangedIsHeld(t *testing.T) {
	root := t.TempDir()
	write(t, root, "cloud.md", "x")
	prev := state.New("f")
	prev.Files["cloud.md"] = state.Entry{Source: state.SourceGit, LocalHash: "h", Size: 999, MtimeNs: 1}
	c := &countingOpen{}
	s := run(t, Options{Root: root, Prev: prev, Open: c.open, Attr: fakeAttr{map[string]bool{"cloud.md": true}}})
	if c.n != 0 || s.Files["cloud.md"].SkipReason != "held" {
		t.Fatalf("opened %d %+v", c.n, s.Files["cloud.md"])
	}
}

// statFlagged reports a dataless file with its full size; the check must come before the
// size/mtime fast path.
func TestScan_DatalessFullSizeNeverOpened(t *testing.T) {
	root := t.TempDir()
	p := write(t, root, "big.md", strings.Repeat("y", 4096))
	fi, _ := os.Lstat(p)
	prev := state.New("f")
	prev.Files["big.md"] = state.Entry{Source: state.SourceGit, LocalHash: "h", Size: fi.Size(), MtimeNs: fi.ModTime().UnixNano() + 5}
	c := &countingOpen{}
	s := run(t, Options{Root: root, Prev: prev, Open: c.open, Attr: fakeAttr{map[string]bool{"big.md": true}}})
	if c.n != 0 || !s.Files["big.md"].Placeholder {
		t.Fatalf("opened %d %+v", c.n, s.Files["big.md"])
	}
}

func TestScan_CloudCopyWithoutSiblingIsNormal(t *testing.T) {
	root := t.TempDir()
	write(t, root, "notes (conflicted copy 2026-11-01).md", "x")
	write(t, root, "brief.md", "b")
	write(t, root, "brief (conflicted copy 2026-11-01).md", "c")
	s := run(t, Options{Root: root})
	if s.Files["notes (conflicted copy 2026-11-01).md"].Kind != KindText {
		t.Fatal("copy without its original is a normal file")
	}
	if s.Files["brief (conflicted copy 2026-11-01).md"].SkipReason != "ignored" {
		t.Fatal("copy with its original is excluded")
	}
}

func TestScan_CaseProbeCreatesNothing(t *testing.T) {
	root := t.TempDir()
	write(t, root, FolderIDFile, "id")
	run(t, Options{Root: root})
	entries, _ := os.ReadDir(root)
	if len(entries) != 1 {
		t.Fatalf("probe created files: %v", entries)
	}
}

func TestScan_ICloudStubMapsToOriginal(t *testing.T) {
	root := t.TempDir()
	write(t, root, "docs/.report.md.icloud", "stub")
	c := &countingOpen{}
	s := run(t, Options{Root: root, Open: c.open})
	lf, ok := s.Files["docs/report.md"]
	if !ok || !lf.Placeholder || c.n != 0 {
		t.Fatalf("%v %+v opened %d", keys(s), lf, c.n)
	}
	if _, stub := s.Files["docs/.report.md.icloud"]; stub {
		t.Fatal("the stub itself is never synced")
	}
}

func TestScan_CSVUnder1MBIsText(t *testing.T) {
	root := t.TempDir()
	write(t, root, "data.csv", "a,b\n1,2\n")
	s := run(t, Options{Root: root})
	if s.Files["data.csv"].Kind != KindText {
		t.Fatalf("%+v", s.Files["data.csv"])
	}
}

func TestScan_SmallBinaryIsSkip(t *testing.T) {
	root := t.TempDir()
	write(t, root, "x.bin", "a\x00b")
	write(t, root, "deck.pdf", "%PDF-1.4 \x00 binary")
	s := run(t, Options{Root: root})
	if s.Files["x.bin"].SkipReason != "binary" {
		t.Fatalf("%+v", s.Files["x.bin"])
	}
	if s.Files["deck.pdf"].Kind != KindDoc || s.Files["deck.pdf"].Mime != "application/pdf" {
		t.Fatalf("%+v", s.Files["deck.pdf"])
	}
}

func TestScan_ProjectNotDescended(t *testing.T) {
	root := t.TempDir()
	write(t, root, "clients/acme/brief.md", "b")
	write(t, root, "clients/acme/demo-app/.git/HEAD", "ref: refs/heads/main\n")
	write(t, root, "clients/acme/demo-app/index.html", "<html>")
	c := &countingOpen{}
	s := run(t, Options{Root: root, Open: c.open})
	if len(s.Projects) != 1 || s.Projects[0].Path != "clients/acme/demo-app" {
		t.Fatalf("projects %+v", s.Projects)
	}
	for k := range s.Files {
		if strings.HasPrefix(k, "clients/acme/demo-app") {
			t.Fatalf("project file listed: %s", k)
		}
	}
	for _, n := range c.names {
		if strings.Contains(n, "demo-app") {
			t.Fatalf("project file opened: %s", n)
		}
	}
}

func TestScan_ProjectGitFile(t *testing.T) {
	root := t.TempDir()
	write(t, root, "wt/.git", "gitdir: ../real.git\n")
	write(t, root, "real.git/config", "[remote \"origin\"]\n\turl = git@github.com:acme/app.git\n")
	write(t, root, "real.git/HEAD", "ref\n")
	s := run(t, Options{Root: root})
	var pr *api.Project
	for i := range s.Projects {
		if s.Projects[i].Path == "wt" {
			pr = &s.Projects[i]
		}
	}
	if pr == nil || pr.Address == nil || *pr.Address != "github.com/acme/app" {
		t.Fatalf("%+v", s.Projects)
	}
}

func TestScan_RootRepoIsNotAProject(t *testing.T) {
	root := t.TempDir()
	write(t, root, ".git/HEAD", "ref\n")
	write(t, root, "a.md", "x")
	s := run(t, Options{Root: root})
	if len(s.Projects) != 0 || s.Files["a.md"].Kind != KindText {
		t.Fatalf("%+v %v", s.Projects, keys(s))
	}
}

func TestScan_IgnoredFolderNotChecked(t *testing.T) {
	root := t.TempDir()
	write(t, root, ".gitignore", "vendor/\n")
	write(t, root, "vendor/lib/.git/HEAD", "x")
	s := run(t, Options{Root: root})
	if len(s.Projects) != 0 || !s.IsIgnored("vendor/lib/x.go") {
		t.Fatalf("%+v", s.Projects)
	}
}

func TestScan_ProjectCap(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 102; i++ {
		write(t, root, filepath.Join("p", fmt.Sprintf("%03d", i), ".git", "HEAD"), "x")
	}
	write(t, root, "p/101/file.md", "inside the 102nd")
	s := run(t, Options{Root: root})
	if len(s.Projects) != 100 || len(s.ProjectsOmitted) != 2 || !s.InSkipSet("p/101/file.md") {
		t.Fatalf("%d %v", len(s.Projects), s.ProjectsOmitted)
	}
	if _, ok := s.Files["p/101/file.md"]; ok {
		t.Fatal("omitted project contents listed")
	}
}

func TestProjects_LastChangeFromReflog(t *testing.T) {
	root := t.TempDir()
	write(t, root, "app/.git/logs/HEAD", "0000 1111 A <a@x> 1700000000 +0000\tcommit (initial): first\n1111 2222 A <a@x> 1764300000 +0100\tcommit: Add pricing page\n")
	pr := projects.Read(filepath.Join(root, "app"), "app", nil)
	if pr.LastChange == nil || *pr.LastChange != "Add pricing page" || pr.LastChangeAt == nil || pr.LastChangeAt.Unix() != 1764300000 {
		t.Fatalf("%+v", pr)
	}
}

func TestProjects_NoReflogUsesHeadMtime(t *testing.T) {
	root := t.TempDir()
	write(t, root, "app/.git/HEAD", "ref\n")
	pr := projects.Read(filepath.Join(root, "app"), "app", nil)
	if pr.LastChangeAt == nil || pr.LastChange != nil {
		t.Fatalf("%+v", pr)
	}
}

func TestProjects_PlaceholderNotOpened(t *testing.T) {
	root := t.TempDir()
	write(t, root, "app/.git/config", "[remote \"origin\"]\n\turl = https://github.com/a/b\n")
	pr := projects.Read(filepath.Join(root, "app"), "app", fakeAttr{map[string]bool{"config": true}})
	if pr.Address != nil {
		t.Fatalf("placeholder config was read: %+v", pr)
	}
}

func TestDisplayAddress(t *testing.T) {
	cases := map[string]string{
		"https://u:ghp_x@github.com/a/b.git": "github.com/a/b",
		"git@github.com:a/b.git":             "github.com/a/b",
		"ssh://git@host:2222/x":              "host:2222/x",
		"https://github.com/a/b?x=1#y":       "github.com/a/b",
		"/srv/repos/x.git":                   "",
		"file:///x":                          "",
		`C:\repos\x`:                         "",
	}
	for in, want := range cases {
		got := projects.DisplayAddress(in)
		if (want == "" && got != nil) || (want != "" && (got == nil || *got != want)) {
			t.Errorf("%s → %v, want %q", in, got, want)
		}
	}
}

func TestWindowsNameProblem(t *testing.T) {
	for p, want := range map[string]bool{"CON.md": true, "a/aux": true, "com3.txt": true, "lpt9": true, "x.": true, "y ": true, "a:b": true, "ok.md": false, "console.md": false, "dir/sub/ok": false, strings.Repeat("a", 241): true} {
		if WindowsNameProblem(p) != want {
			t.Errorf("%q: want %v", p, want)
		}
	}
}

func TestScan_CopyShapedNames(t *testing.T) {
	root := t.TempDir()
	write(t, root, "brief.from-ChatGPT.md", "x")
	write(t, root, "from-notes.md", "x")
	s := run(t, Options{Root: root})
	if !s.Files["brief.from-ChatGPT.md"].CopyLike || s.Files["brief.from-ChatGPT.md"].SkipReason != "" {
		t.Fatalf("%+v", s.Files["brief.from-ChatGPT.md"])
	}
	if s.Files["from-notes.md"].CopyLike {
		t.Fatal("a normal name matched the copy pattern")
	}
	for in, want := range map[string]string{"brief.from-ChatGPT.md": "brief.md", "tasks/t.from-Grok-2.md": "tasks/t.md", "Makefile.from-another AI": "Makefile", "x.md": ""} {
		if got := CopyOriginal(in); got != want {
			t.Errorf("%s → %q want %q", in, got, want)
		}
	}
}

func TestScan_TempFilesIgnored(t *testing.T) {
	root := t.TempDir()
	write(t, root, ".brief.md.tmp-12345", "partial")
	write(t, root, ".settings.json.bridget-999", "partial")
	s := run(t, Options{Root: root})
	if len(s.Files) != 0 {
		t.Fatalf("%v", keys(s))
	}
}

func TestIsCloudTag(t *testing.T) {
	for tag, want := range map[uint32]bool{0x9000001A: true, 0x9000101A: true, 0x9000F01A: true, 0xA000000C: false, 0x80000013: false} {
		if IsCloudTag(tag) != want {
			t.Errorf("%#x", tag)
		}
	}
}

// mcp serves this list as /v1/state excludes (mcp server/src/context/sync/excludes.ts; the JSON is
// copied from there). It must drop junk and secrets at any depth and keep everything a person writes.
func TestScan_DefaultServerExcludes(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "default-excludes.json"))
	if err != nil {
		t.Fatal(err)
	}
	var ex []string
	if err := json.Unmarshal(raw, &ex); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	drop := []string{
		".DS_Store", "clients/._brand.png", "Thumbs.db", "a/desktop.ini", "~$proposal.docx", ".~lock.budget.ods#",
		"notes.md.swp", ".next/trace", "site/.next/cache/x.json", "node_modules/x/index.js", "app/node_modules/y.js",
		"py/__pycache__/m.cpython-310.pyc", "py/m.pyc", ".venv/bin/python", ".env", "app/.env.local", ".env.production",
		".cache/x", "npm-debug.log.1", ".svn/entries", "$RECYCLE.BIN/x",
	}
	keep := []string{
		"notes.md", ".env.example", "app/.env.example", "clients/brand.png", "venv-notes.md", "cache/notes.md",
		"next/plan.md", "docs/environment.md", "report.log.md",
	}
	for _, p := range append(append([]string{}, drop...), keep...) {
		write(t, root, p, "x")
	}
	s := run(t, Options{Root: root, ServerExcludes: ex})
	for _, p := range drop {
		if !s.IsIgnored(p) {
			t.Errorf("%s must be excluded", p)
		}
	}
	for _, p := range keep {
		if s.IsIgnored(p) || s.Files[p].SkipReason == "ignored" {
			t.Errorf("%s must sync", p)
		}
	}
}
