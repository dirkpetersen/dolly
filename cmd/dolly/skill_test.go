package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	dolly "github.com/dirkpetersen/dolly"
)

// dolly skill installs, keeps, and replaces only its own file.
func TestSkill(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "claude")
	claudeDir = func() (string, error) { return dir, nil }
	t.Cleanup(func() { claudeDir = func() (string, error) { return "", os.ErrPermission } })
	path := filepath.Join(dir, "skills", "dolly-ldap", "SKILL.md")
	other := filepath.Join(dir, "skills", "dolly-ldap", "notes.md")

	code, out, errs := runCLI("skill")
	if code != 0 || out != "dolly: installed the dolly-ldap skill to "+path+"\n" {
		t.Fatalf("install: exit %d %q %q", code, out, errs)
	}
	data, err := os.ReadFile(path)
	st, _ := os.Stat(path)
	if err != nil || string(data) != string(dolly.Skill) || st.Mode().Perm() != 0o644 || !strings.Contains(string(data), "name: dolly-ldap") {
		t.Fatalf("file: %v %v", err, st)
	}
	if _, out, _ = runCLI("skill"); !strings.Contains(out, "is up to date") {
		t.Errorf("again: %q", out)
	}
	os.WriteFile(path, []byte("old"), 0o644)
	os.WriteFile(other, []byte("mine"), 0o644)
	if _, out, _ = runCLI("skill"); out != "dolly: updated the dolly-ldap skill at "+path+"\n" {
		t.Errorf("update: %q", out)
	}
	if data, _ := os.ReadFile(other); string(data) != "mine" {
		t.Error("another file was touched")
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 2 {
		t.Errorf("temp file left: %v", entries)
	}
}

// The directory is $CLAUDE_CONFIG_DIR, else ~/.claude.
func TestDefaultClaudeDir(t *testing.T) {
	t.Setenv("HOME", "/home/u")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	if d, _ := defaultClaudeDir(); d != "/home/u/.claude" {
		t.Errorf("default: %q", d)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", "/opt/claude")
	if d, _ := defaultClaudeDir(); d != "/opt/claude" {
		t.Errorf("env: %q", d)
	}
}
