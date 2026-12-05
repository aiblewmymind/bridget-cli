package creds

import (
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/aiblewmymind/bridget-cli/internal/paths"
)

func home(t *testing.T) { t.Setenv("BRIDGET_HOME", t.TempDir()) }

func TestParseExchange(t *testing.T) {
	h, tok, err := ParseExchange("protocol=https\nhost=context.example.com\nusername=amplifiers\npassword=abc/def+1\n\n")
	if err != nil || h != "context.example.com" || tok != "abc/def+1" {
		t.Fatalf("got %q %q %v", h, tok, err)
	}
	if _, _, err := ParseExchange("protocol=https\nhost=x\nusername=amplifiers\n\n"); err == nil {
		t.Fatal("missing password must error")
	}
}

func TestSaveKeepsOtherLines(t *testing.T) {
	home(t)
	other := "https://amplifiers:raw@other.example.com"
	if err := os.WriteFile(paths.Credentials(), []byte(other+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Save("h.example.com", "one"); err != nil {
		t.Fatal(err)
	}
	if err := Save("h.example.com", "two"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(paths.Credentials())
	s := string(b)
	if !strings.Contains(s, other) || strings.Count(s, "@h.example.com") != 1 || !strings.Contains(s, ":two@") {
		t.Fatalf("credentials file: %q", s)
	}
	if tok, _ := Load("other.example.com"); tok != "raw" {
		t.Fatalf("other host token %q", tok)
	}
}

func TestSaveMode0600(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no unix modes")
	}
	home(t)
	if err := Save("h", "t"); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(paths.Credentials())
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode().Perm())
	}
}

func TestLoadURLUnescapes(t *testing.T) {
	home(t)
	if err := Save("h", "a b/c?d&e=f"); err != nil {
		t.Fatal(err)
	}
	tok, err := Load("h")
	if err != nil || tok != "a b/c?d&e=f" {
		t.Fatalf("got %q %v", tok, err)
	}
	if _, err := Load("nope"); err != ErrNoCredential {
		t.Fatalf("want ErrNoCredential, got %v", err)
	}
	if err := Remove("h"); err != nil {
		t.Fatal(err)
	}
	if _, err := Load("h"); err != ErrNoCredential {
		t.Fatal("removed credential still loads")
	}
}
