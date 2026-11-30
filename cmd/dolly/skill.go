package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	dolly "github.com/dirkpetersen/dolly"
)

// claudeDir returns the Claude Code config directory; tests replace it.
var claudeDir = defaultClaudeDir

// defaultClaudeDir is $CLAUDE_CONFIG_DIR, else ~/.claude.
func defaultClaudeDir() (string, error) {
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return d, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".claude"), nil
}

func runSkill(args []string, stdout, stderr io.Writer) int {
	fs := newFlags("skill", skillHelp, stderr, "")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	msg, err := installSkill()
	if err != nil {
		fmt.Fprintf(stderr, "dolly skill: %v\n", err)
		return exitError
	}
	fmt.Fprintln(stdout, "dolly: "+msg)
	return exitOK
}

const skillHelp = "Install the dolly-ldap Claude Code skill to $CLAUDE_CONFIG_DIR/skills/dolly-ldap/SKILL.md (default ~/.claude)."

// installSkill writes the embedded skill. The file is Dolly's own, so a
// different one is replaced; nothing else in the directory is touched.
func installSkill() (string, error) {
	dir, err := claudeDir()
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("Claude config directory %q is not an absolute path", dir)
	}
	path := filepath.Join(dir, "skills", "dolly-ldap", "SKILL.md")
	old, err := os.ReadFile(path)
	switch {
	case err == nil && bytes.Equal(old, dolly.Skill):
		return "the dolly-ldap skill at " + path + " is up to date", nil
	case err != nil && !errors.Is(err, os.ErrNotExist):
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".SKILL.md.tmp*")
	if err != nil {
		return "", err
	}
	_, werr := f.Write(dolly.Skill)
	werr = errors.Join(werr, f.Chmod(0o644), f.Close())
	if werr == nil {
		werr = os.Rename(f.Name(), path)
	}
	if werr != nil {
		os.Remove(f.Name())
		return "", werr
	}
	if old != nil {
		return "updated the dolly-ldap skill at " + path, nil
	}
	return "installed the dolly-ldap skill to " + path, nil
}
