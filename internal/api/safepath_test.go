package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSafePath(t *testing.T) {
	for _, tc := range []struct {
		p    string
		goos string
		ok   bool
	}{
		{"notes.md", "darwin", true},
		{"clients/acme/brand.md", "darwin", true},
		{".hidden/x.md", "darwin", true},
		{"...", "darwin", true},       // a legal (odd) name on macOS and Linux
		{`a\..\b.md`, "darwin", true}, // backslash is an ordinary character outside Windows
		{"", "darwin", false},
		{"..", "darwin", false},
		{"../x.md", "darwin", false},
		{"a/../../x.md", "darwin", false},
		{"./x.md", "darwin", false},
		{"/etc/passwd", "darwin", false},
		{"a//b.md", "darwin", false},
		{"a/", "darwin", false},
		{"a\x00b", "darwin", false},
		{`a\..\..\x.md`, "windows", false},
		{`\\server\share\x`, "windows", false},
		{"C:/Windows/x", "windows", false},
		{"c:x.md", "windows", false},
		{"... /x.md", "windows", false}, // Windows strips trailing dots and spaces: this is ".."-like
		{"clients/acme/brand.md", "windows", true},
	} {
		if got := safePath(tc.p, tc.goos); got != tc.ok {
			t.Errorf("safePath(%q, %s) = %v, want %v", tc.p, tc.goos, got, tc.ok)
		}
	}
}

// Every reply that carries paths is refused whole when one of them would leave the folder.
func TestUnsafeServerPathsRefused(t *testing.T) {
	bodies := map[string]string{
		base + "/state":              `{"files":[{"path":"ok.md"},{"path":"../../.ssh/authorized_keys"}]}`,
		base + "/read":               `{"items":[{"path":"../x.md","kind":"file","text":"x"}]}`,
		base + "/commit":             `{"results":[{"path":"a/../../x.md","outcome":"merged"}]}`,
		base + "/read-at":            `{"path":"/etc/passwd","kind":"file"}`,
		base + "/documents/download": `{"items":[{"path":"../x.pdf"}]}`,
		base + "/documents/finalize": `{"outcome":"saved","path":"../x.pdf"}`,
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(bodies[r.URL.Path]))
	}))
	defer ts.Close()
	c := New(ts.URL, "tok", "", ts.Client())
	ctx := context.Background()
	calls := map[string]func() error{
		"state":    func() error { _, err := c.State(ctx, false); return err },
		"read":     func() error { _, err := c.Read(ctx, []string{"x.md"}); return err },
		"commit":   func() error { _, err := c.Commit(ctx, "s", nil); return err },
		"read-at":  func() error { _, err := c.ReadAt(ctx, "x.md", "v"); return err },
		"download": func() error { _, err := c.Download(ctx, []string{"x.pdf"}); return err },
		"finalize": func() error { _, err := c.Finalize(ctx, "u", nil); return err },
	}
	for name, call := range calls {
		err := call()
		e, ok := asErr(err)
		if !ok || e.Code != "unsafe_path" {
			t.Errorf("%s: want unsafe_path error, got %v", name, err)
		}
	}
}
