// Package dolly holds files embedded into the binary from the repository
// root. The code lives under cmd/ and internal/.
package dolly

import _ "embed"

// ConfigTemplate is dolly.yaml.template, used by `dolly install` to create a
// config and by tests to check that the template stays valid.
//
//go:embed dolly.yaml.template
var ConfigTemplate []byte

// Skill is the Claude Code skill for Dolly, which `dolly skill` installs.
// The file is named explicitly: a directory pattern would skip the dot dir.
//
//go:embed .claude/skills/dolly-ldap/SKILL.md
var Skill []byte
