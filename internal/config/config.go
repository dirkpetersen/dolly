// Package config loads and validates dolly.yaml.
//
// Validation is structural only: it never opens password, CA, or other
// referenced files, so a config (including dolly.yaml.template) validates on
// a host where those files don't exist yet. Secrets are read on use by
// Source.Password, Target.Password, and Notify.SMTPPassword, and `dolly
// check` will verify the files. The one file-system check at load time is the
// config file's own mode when it contains an inline password.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/mail"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"text/template"
	"text/template/parse"
	"time"

	"github.com/go-ldap/ldap/v3"
	"gopkg.in/yaml.v3"

	dolly "github.com/dirkpetersen/dolly"
	"github.com/dirkpetersen/dolly/internal/ldapconn"
)

// Config mirrors dolly.yaml (see dolly.yaml.template).
type Config struct {
	Source  Source  `yaml:"source"`
	Target  Target  `yaml:"target"`
	Mapping Mapping `yaml:"mapping"`
	// UPG holds the user private group settings (see README "User private
	// groups" and "gidNumber from the user private group").
	UPG    UPG    `yaml:"upg"`
	Sync   Sync   `yaml:"sync"`
	Notify Notify `yaml:"notify"`

	// Path is the absolute path of the file the config was loaded from.
	Path string `yaml:"-"`
}

// Source is the AD side.
type Source struct {
	URLs             []string `yaml:"urls"`
	CAFile           string   `yaml:"ca_file"`
	TLSFingerprint   []string `yaml:"tls_fingerprint"`
	BindDN           string   `yaml:"bind_dn"`
	BindPassword     string   `yaml:"bind_password"`
	BindPasswordFile string   `yaml:"bind_password_file"`
	// UsersBase and GroupsBase are searched one base at a time with the
	// one filter of each set; an entry under two bases counts once.
	UsersBase    StringList `yaml:"users_base"`
	UsersFilter  string     `yaml:"users_filter"`
	GroupsBase   StringList `yaml:"groups_base"`
	GroupsFilter string     `yaml:"groups_filter"`
	// SyncNonMembers makes runs that sync users read users_base and manage
	// every user found there. Without it (the default) they manage only the
	// members of the synced groups, found by DN (README "Only group members").
	SyncNonMembers bool `yaml:"sync_non_members"`
	PageSize       int  `yaml:"page_size"`
}

// StringList is a YAML list of strings; a single string is a one-element list.
type StringList []string

// UnmarshalYAML accepts a string or a list of strings.
func (l *StringList) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		var s string
		if err := n.Decode(&s); err != nil {
			return err
		}
		*l = nil
		if s != "" {
			*l = StringList{s}
		}
		return nil
	}
	var v []string
	if err := n.Decode(&v); err != nil {
		return err
	}
	*l = v
	return nil
}

// UPG is the top-level upg section. GroupName turns on the gidNumber lookup
// (users take gidNumber from the AD group of that name); From turns on the
// separate user private group set, replicated to target.upg_base.
type UPG struct {
	// GroupName is a Go template rendered with the user's AD attributes
	// and .uid set to the user's mapped uid, such as 'u-{{ .uid }}'.
	GroupName string `yaml:"group_name"`
	// When is GIDWhenMissing (default) or GIDWhenAlways.
	When string `yaml:"when"`
	// From is UPGFromAD (AD groups under Base matching Filter) or
	// UPGFromUsers (one group per synced user, made by Dolly); "" means no
	// separate set.
	From   string     `yaml:"from"`
	Base   StringList `yaml:"base"`
	Filter string     `yaml:"filter"`
	// GIDNumber (from: users) names the mapped user attribute that gives
	// the group's gidNumber; empty means gidNumber.
	GIDNumber string `yaml:"gid_number"`
}

// GIDAttr returns the user attribute a UPG made from a user takes its
// gidNumber from.
func (u UPG) GIDAttr() string {
	if u.GIDNumber == "" {
		return "gidNumber"
	}
	return u.GIDNumber
}

// upg.from values.
const (
	UPGFromAD    = "ad"
	UPGFromUsers = "users"
)

// UPGFrom returns upg.from, or "" without a separate UPG set.
func (c *Config) UPGFrom() string { return c.UPG.From }

// GIDFromUPG reports whether users take gidNumber from a group named by
// upg.group_name.
func (c *Config) GIDFromUPG() bool { return c.UPG.GroupName != "" }

// Target is the OpenLDAP side.
type Target struct {
	URL              string   `yaml:"url"`
	StartTLS         bool     `yaml:"start_tls"`
	CAFile           string   `yaml:"ca_file"`
	TLSFingerprint   []string `yaml:"tls_fingerprint"`
	BindDN           string   `yaml:"bind_dn"`
	BindPassword     string   `yaml:"bind_password"`
	BindPasswordFile string   `yaml:"bind_password_file"`
	UsersBase        string   `yaml:"users_base"`
	GroupsBase       string   `yaml:"groups_base"`
	StateBase        string   `yaml:"state_base"`
	UPGBase          string   `yaml:"upg_base"`
	EmptyGroupMember string   `yaml:"empty_group_member"`
}

// Mapping holds the attribute mapping for users and groups.
type Mapping struct {
	Users  UserMapping  `yaml:"users"`
	Groups GroupMapping `yaml:"groups"`
}

// UserMapping maps AD users to target entries.
type UserMapping struct {
	RDN           string            `yaml:"rdn"`
	ObjectClasses []string          `yaml:"object_classes"`
	Required      []string          `yaml:"required"`
	CreateOnly    []string          `yaml:"create_only"`
	Attributes    map[string]string `yaml:"attributes"`
}

// upg.when values.
const (
	GIDWhenMissing = "missing" // only when the AD user has no valid gidNumber
	GIDWhenAlways  = "always"  // the group's gidNumber wins whenever the group exists
)

// GroupMapping maps AD groups to target entries.
type GroupMapping struct {
	RDN           string            `yaml:"rdn"`
	ObjectClasses []string          `yaml:"object_classes"`
	Required      []string          `yaml:"required"`
	Attributes    map[string]string `yaml:"attributes"`
	Membership    []Membership      `yaml:"membership"`
	FlattenNested bool              `yaml:"flatten_nested"`
}

// Membership is one membership attribute written on target groups.
type Membership struct {
	Attribute string `yaml:"attribute"`
}

// Membership attribute names.
const (
	AttrMember    = "member"
	AttrMemberUID = "memberUid"
)

// Sync holds the sync policy.
type Sync struct {
	PruneUsers       bool     `yaml:"prune_users"`
	PruneAfterDays   int      `yaml:"prune_after_days"`
	DisabledShell    string   `yaml:"disabled_shell"`
	MaxDeletePercent float64  `yaml:"max_delete_percent"`
	MaxDeleteMin     int      `yaml:"max_delete_min"`
	LockTTL          Duration `yaml:"lock_ttl"`
	RunTimeout       Duration `yaml:"run_timeout"`
	NetworkTimeout   Duration `yaml:"network_timeout"`
}

// removedKeys explains config keys that no longer exist, so the unknown-key
// error says what to do instead of just "not found". The key is the Go type
// that held the field, a dot, and the field.
var removedKeys = map[string]string{
	"Sync.require_member_on_target": "sync.require_member_on_target was removed: a member is now always added to a target group only if its entry exists under users_base; delete the line",
	"Source.users":                  "source.users was replaced: write source.users_base (a list of DNs, one \"- DN\" line each) and source.users_filter (source.users.only_group_members was removed: syncing only group members is now the default; set source.sync_non_members: true to sync every user in source.users_base)",
	"Source.groups":                 "source.groups was replaced: write source.groups_base (a list of DNs, one \"- DN\" line each) and source.groups_filter",
	"Source.upg":                    "source.upg was moved: write from, base, filter, and gid_number in the top-level upg: section (upg.from, upg.base, upg.filter, upg.gid_number)",
	"UserMapping.gid_from_upg":      "mapping.users.gid_from_upg was moved: write group_name and when in the top-level upg: section (upg.group_name, upg.when)",
}

// Notify configures email notifications. An empty SMTPHost disables them.
type Notify struct {
	SMTPHost      string   `yaml:"smtp_host"`
	SMTPPort      int      `yaml:"smtp_port"`
	StartTLS      bool     `yaml:"start_tls"`
	Username      string   `yaml:"username"`
	Password      string   `yaml:"password"`
	PasswordFile  string   `yaml:"password_file"`
	From          string   `yaml:"from"`
	To            []string `yaml:"to"`
	SubjectPrefix string   `yaml:"subject_prefix"`
	On            string   `yaml:"on"`
	RemindEvery   Duration `yaml:"remind_every"`
}

// smtpsPort is the SMTP port with implicit TLS (notify.ImplicitTLSPort).
const smtpsPort = 465

// Duration is a time.Duration written as a Go duration string ("45m").
type Duration struct{ time.Duration }

// UnmarshalYAML parses a Go duration string.
func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	var s string
	if err := n.Decode(&s); err != nil {
		return fmt.Errorf("line %d: duration must be a string such as \"45m\"", n.Line)
	}
	v, err := time.ParseDuration(strings.TrimSpace(s))
	if err != nil {
		return fmt.Errorf("line %d: invalid duration %q (use Go syntax such as 30s, 45m, 24h)", n.Line, s)
	}
	d.Duration = v
	return nil
}

// Load reads, parses, and validates the config file at path. If the file
// holds an inline password it must not be readable by group or others.
func Load(path string) (*Config, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return nil, fmt.Errorf("reading config: %w", err)
	}
	c, err := Parse(data, abs)
	if err != nil {
		return nil, err
	}
	if c.hasInlinePassword() {
		st, err := os.Stat(abs)
		if err != nil {
			return nil, err
		}
		if perm := st.Mode().Perm(); perm&0o077 != 0 {
			return nil, fmt.Errorf("%s contains an inline password but has mode %04o; it must be readable only by its owner (chmod 600 %s), or move the password to a *_password_file",
				abs, perm, abs)
		}
	}
	return c, nil
}

// Parse decodes and validates config data. path is the config file's
// absolute path, used to resolve relative paths; it is not read.
//
// spec: a missing sync section takes all its values from
// dolly.yaml.template. In a present sync section only the keys that used to
// be required (lock_ttl, run_timeout, network_timeout) default; the others
// keep their zero value, so an existing config behaves as before. A missing
// mapping.users or mapping.groups subsection defaults only as a whole: keys
// inside a present subsection never default, so a mapping is always exactly
// what is written.
func Parse(data []byte, path string) (*Config, error) {
	def := templateDefaults()
	c := &Config{Path: path, Sync: Sync{LockTTL: def.Sync.LockTTL, RunTimeout: def.Sync.RunTimeout, NetworkTimeout: def.Sync.NetworkTimeout}} // keys in the file overwrite these
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(c); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("%s: config is empty", path)
		}
		return nil, fmt.Errorf("%s: %w", path, explainRemoved(err))
	}
	var present struct {
		Mapping map[string]yaml.Node `yaml:"mapping"`
		Sync    *yaml.Node           `yaml:"sync"`
	}
	if err := yaml.Unmarshal(data, &present); err == nil {
		if present.Sync == nil {
			c.Sync = def.Sync
		}
		if _, ok := present.Mapping["users"]; !ok {
			c.Mapping.Users = def.Mapping.Users
		}
		if _, ok := present.Mapping["groups"]; !ok {
			c.Mapping.Groups = def.Mapping.Groups
		}
	}
	c.applyDefaults()
	c.resolvePaths()
	if err := c.Validate(); err != nil {
		return nil, fmt.Errorf("%s: invalid config:\n%w", path, err)
	}
	return c, nil
}

// explainRemoved rewrites yaml.v3's unknown-field errors for removed keys.
func explainRemoved(err error) error {
	var te *yaml.TypeError
	if !errors.As(err, &te) {
		return err
	}
	changed := false
	for i, msg := range te.Errors {
		for key, why := range removedKeys {
			typ, field, _ := strings.Cut(key, ".")
			if strings.HasSuffix(msg, "field "+field+" not found in type config."+typ) {
				te.Errors[i] = msg + ": " + why
				changed = true
			}
		}
	}
	if !changed {
		return err
	}
	return te
}

// templateDefaults returns the mapping and sync sections of
// dolly.yaml.template, freshly decoded (so callers may keep the maps).
func templateDefaults() Config {
	var d Config
	if err := yaml.Unmarshal(dolly.ConfigTemplate, &d); err != nil {
		panic("dolly.yaml.template: " + err.Error()) // a test parses the template
	}
	return Config{Mapping: d.Mapping, Sync: d.Sync}
}

func (c *Config) applyDefaults() {
	// spec: README says paged AD searches use a page size of 500.
	if c.Source.PageSize == 0 {
		c.Source.PageSize = 500
	}
	if c.UPG.GroupName != "" && c.UPG.When == "" {
		c.UPG.When = GIDWhenMissing
	}
	// spec: a bare AD account name becomes the UPN <name>@<domain>, the
	// domain taken from the DC= components of the first users base (else
	// the first groups base). A down-level name (DOMAIN\name) is left as it is.
	c.Source.BindDN = BindName(c.Source.BindDN, append(append([]string(nil), c.Source.UsersBase...), c.Source.GroupsBase...)...)
}

// BindName returns the AD bind name Dolly uses for bindDN: a bare account
// name becomes <name>@<domain>, with the domain from the DC= components of
// the first base that has them; anything else (a DN, a UPN, DOMAIN\name,
// or a bare name without such a base) is returned as it is.
func BindName(bindDN string, bases ...string) string {
	if bindDN == "" || strings.ContainsAny(bindDN, "=@\\") {
		return bindDN
	}
	for _, base := range bases {
		if d := dnsDomain(base); d != "" {
			return strings.TrimSpace(bindDN) + "@" + d
		}
	}
	return bindDN
}

// dnsDomain returns the DNS domain of a DN's DC= components
// (DC=ad,DC=example,DC=edu -> ad.example.edu), or "".
func dnsDomain(dn string) string {
	d, err := ldap.ParseDN(dn)
	if err != nil {
		return ""
	}
	var parts []string
	for _, r := range d.RDNs {
		for _, a := range r.Attributes {
			if strings.EqualFold(a.Type, "dc") {
				parts = append(parts, a.Value)
			}
		}
	}
	return strings.Join(parts, ".")
}

func (c *Config) resolvePaths() {
	dir := filepath.Dir(c.Path)
	for _, p := range []*string{&c.Source.CAFile, &c.Source.BindPasswordFile, &c.Target.CAFile, &c.Target.BindPasswordFile, &c.Notify.PasswordFile} {
		if *p != "" && !filepath.IsAbs(*p) {
			*p = filepath.Join(dir, *p)
		}
	}
}

func (c *Config) hasInlinePassword() bool {
	return c.Source.BindPassword != "" || c.Target.BindPassword != "" || c.Notify.Password != ""
}

// Password returns the AD bind password, reading the file if configured.
func (s Source) Password() (string, error) { return secret(s.BindPassword, s.BindPasswordFile) }

// Password returns the target bind password, reading the file if configured.
func (t Target) Password() (string, error) { return secret(t.BindPassword, t.BindPasswordFile) }

// SMTPPassword returns the SMTP password, reading the file if configured.
func (n Notify) SMTPPassword() (string, error) { return secret(n.Password, n.PasswordFile) }

func secret(inline, file string) (string, error) {
	if inline != "" || file == "" {
		return inline, nil
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return "", fmt.Errorf("reading password file: %w", err)
	}
	return strings.TrimRight(string(b), "\r\n"), nil
}

// Membership attribute helpers.

// HasMember reports whether groups carry `member` DNs (groupOfNames).
func (m GroupMapping) HasMember() bool { return m.hasAttr(AttrMember) }

// HasMemberUID reports whether groups carry `memberUid` values.
func (m GroupMapping) HasMemberUID() bool { return m.hasAttr(AttrMemberUID) }

func (m GroupMapping) hasAttr(a string) bool {
	for _, x := range m.Membership {
		if strings.EqualFold(x.Attribute, a) {
			return true
		}
	}
	return false
}

// IsCreateOnly reports whether attr is written only when a user is created.
func (m UserMapping) IsCreateOnly(attr string) bool {
	for _, a := range m.CreateOnly {
		if strings.EqualFold(a, attr) {
			return true
		}
	}
	return false
}

// Value is a compiled mapping value: either a plain AD attribute name or a
// Go template executed with the AD attributes (first values) as data.
type Value struct {
	Attr string
	Tmpl *template.Template
}

var attrName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]*$`)

// CompileValue compiles a mapping value. A value containing "{{" is a Go
// template; anything else must be a plain attribute name.
func CompileValue(name, src string) (Value, error) {
	if strings.Contains(src, "{{") {
		t, err := template.New(name).Option("missingkey=zero").Parse(src)
		if err != nil {
			return Value{}, err
		}
		return Value{Tmpl: t}, nil
	}
	s := strings.TrimSpace(src)
	if !attrName.MatchString(s) {
		return Value{}, fmt.Errorf("%q is neither an AD attribute name nor a Go template", src)
	}
	return Value{Attr: s}, nil
}

// Sources returns the AD attributes the value reads: the plain attribute, or
// every field a template references (.name). The AD reader requests exactly
// these, so it never has to fetch every attribute of every object.
func (v Value) Sources() []string {
	if v.Tmpl == nil {
		if v.Attr == "" {
			return nil
		}
		return []string{v.Attr}
	}
	var out []string
	seen := map[string]bool{}
	var walk func(n parse.Node)
	walk = func(n parse.Node) {
		switch n := n.(type) {
		case *parse.ListNode:
			if n == nil {
				return
			}
			for _, c := range n.Nodes {
				walk(c)
			}
		case *parse.ActionNode:
			walk(n.Pipe)
		case *parse.PipeNode:
			if n == nil {
				return
			}
			for _, c := range n.Cmds {
				walk(c)
			}
		case *parse.CommandNode:
			for _, a := range n.Args {
				walk(a)
			}
		case *parse.FieldNode:
			if len(n.Ident) > 0 && !seen[strings.ToLower(n.Ident[0])] {
				seen[strings.ToLower(n.Ident[0])] = true
				out = append(out, n.Ident[0])
			}
		case *parse.ChainNode:
			walk(n.Node)
		case *parse.IfNode:
			walk(n.Pipe)
			walk(n.List)
			walk(n.ElseList)
		case *parse.WithNode:
			walk(n.Pipe)
			walk(n.List)
			walk(n.ElseList)
		case *parse.RangeNode:
			walk(n.Pipe)
			walk(n.List)
			walk(n.ElseList)
		case *parse.TemplateNode:
			walk(n.Pipe)
		}
	}
	if v.Tmpl.Tree != nil {
		walk(v.Tmpl.Tree.Root)
	}
	return out
}

// Validate checks the config for structural errors and returns all of them.
func (c *Config) Validate() error {
	var errs []error
	add := func(format string, a ...any) { errs = append(errs, fmt.Errorf("  "+format, a...)) }

	// source
	if len(c.Source.URLs) == 0 {
		add("source.urls: at least one domain controller URL is required")
	}
	for i, u := range c.Source.URLs {
		if err := checkURL(u); err != nil {
			add("source.urls[%d]: %v", i, err)
		}
	}
	switch b := c.Source.BindDN; {
	case b == "":
		add("source.bind_dn: required (a DN, a UPN such as svc-dolly@example.edu, or a bare account name)")
	case !strings.ContainsAny(b, "=@\\"):
		// applyDefaults turns a bare name into a UPN when it can.
		add("source.bind_dn: %q is a bare account name, but source.users_base and source.groups_base have no DC= components to take the domain from; write it as a UPN (name@domain) or a DN", b)
	}
	checkTLS("source", c.Source.CAFile, c.Source.TLSFingerprint, add)
	checkPassword("source.bind_password", c.Source.BindPassword, c.Source.BindPasswordFile, true, add)
	// spec: users_base is needed only when runs read it (sync_non_members);
	// without it users are found as group members, by DN.
	checkBases("source.groups_base", c.Source.GroupsBase, true, add)
	checkBases("source.users_base", c.Source.UsersBase, false, add)
	if c.Source.SyncNonMembers && len(c.Source.UsersBase) == 0 {
		add("source.users_base: required with source.sync_non_members: true (or --sync-non-members), which syncs every user found there")
	}
	checkFilter("source.users_filter", c.Source.UsersFilter, add)
	checkFilter("source.groups_filter", c.Source.GroupsFilter, add)
	if c.Source.PageSize < 1 || c.Source.PageSize > 1000 {
		add("source.page_size: must be between 1 and 1000 (AD's MaxPageSize), got %d", c.Source.PageSize)
	}

	// target
	if c.Target.URL == "" {
		add("target.url: required")
	} else if err := checkURL(c.Target.URL); err != nil {
		add("target.url: %v", err)
	} else if c.Target.StartTLS && strings.HasPrefix(strings.ToLower(c.Target.URL), "ldaps://") {
		add("target.start_tls: can't be combined with an ldaps:// URL")
	}
	checkTLS("target", c.Target.CAFile, c.Target.TLSFingerprint, add)
	// The source always uses TLS (LDAPS, or StartTLS for ldap://); the
	// target may be plaintext, and then TLS settings would be silently unused.
	if ldapconn.Scheme(c.Target.URL) == "ldap" && !c.Target.StartTLS && (c.Target.CAFile != "" || len(c.Target.TLSFingerprint) > 0) {
		add("target.ca_file / target.tls_fingerprint: set, but target.url is plaintext ldap:// with start_tls: false, so no TLS is used; set start_tls: true or use ldaps://, or remove them")
	}
	checkDN("target.bind_dn", c.Target.BindDN, true, add)
	checkPassword("target.bind_password", c.Target.BindPassword, c.Target.BindPasswordFile, true, add)
	checkDN("target.users_base", c.Target.UsersBase, true, add)
	checkDN("target.groups_base", c.Target.GroupsBase, true, add)
	checkDN("target.state_base", c.Target.StateBase, true, add)
	if ub, err1 := ldap.ParseDN(c.Target.UsersBase); err1 == nil && c.Target.UsersBase != "" {
		if gb, err2 := ldap.ParseDN(c.Target.GroupsBase); err2 == nil && ub.EqualFold(gb) {
			add("target.users_base and target.groups_base must differ; Dolly tells users from groups by their container")
		}
	}
	c.checkStateBase(add)
	c.checkUPG(add)
	checkDN("target.empty_group_member", c.Target.EmptyGroupMember, false, add)

	c.validateMapping(add)

	// sync
	s := c.Sync
	if s.PruneAfterDays < 0 {
		add("sync.prune_after_days: must not be negative")
	}
	if s.MaxDeletePercent < 0 || s.MaxDeletePercent > 100 {
		add("sync.max_delete_percent: must be between 0 and 100")
	}
	if s.MaxDeleteMin < 0 {
		add("sync.max_delete_min: must not be negative")
	}
	for _, d := range []struct {
		name string
		d    time.Duration
	}{{"sync.lock_ttl", s.LockTTL.Duration}, {"sync.run_timeout", s.RunTimeout.Duration}, {"sync.network_timeout", s.NetworkTimeout.Duration}} {
		if d.d <= 0 {
			add("%s: required and must be positive", d.name)
		}
	}
	if s.RunTimeout.Duration > 0 && s.LockTTL.Duration > 0 && s.RunTimeout.Duration >= s.LockTTL.Duration {
		add("sync.run_timeout (%s) must be shorter than sync.lock_ttl (%s), or a live run could have its lock broken", s.RunTimeout.Duration, s.LockTTL.Duration)
	}

	// notify
	n := c.Notify
	checkPassword("notify.password", n.Password, n.PasswordFile, false, add)
	if n.SMTPHost != "" {
		if n.SMTPPort < 1 || n.SMTPPort > 65535 {
			add("notify.smtp_port: must be between 1 and 65535")
		}
		if n.From == "" {
			add("notify.from: required when notify.smtp_host is set")
		} else if _, err := mail.ParseAddress(n.From); err != nil {
			add("notify.from: %q is not a mail address: %v", n.From, err)
		}
		if len(n.To) == 0 {
			add("notify.to: at least one recipient is required when notify.smtp_host is set")
		}
		for i, r := range n.To {
			if _, err := mail.ParseAddress(r); err != nil {
				add("notify.to[%d]: %q is not a mail address: %v", i, r, err)
			}
		}
		switch n.On {
		case "failure", "changes", "always":
		default:
			add("notify.on: must be failure, changes, or always, got %q", n.On)
		}
		if n.RemindEvery.Duration <= 0 {
			add("notify.remind_every: required and must be positive")
		}
		if n.Username == "" && (n.Password != "" || n.PasswordFile != "") {
			add("notify.username: required when a password is set")
		}
		if n.Username != "" && n.Password == "" && n.PasswordFile == "" {
			add("notify.password: set password or password_file when username is set")
		}
		// spec: without a username Dolly never sends AUTH (plain relay, with
		// or without StartTLS). With one, AUTH is sent only over TLS.
		if n.SMTPPort == smtpsPort && n.StartTLS {
			add("notify.start_tls: port %d uses implicit TLS; set start_tls: false", smtpsPort)
		}
		if n.Username != "" && !n.StartTLS && n.SMTPPort != smtpsPort {
			add("notify.username: SMTP AUTH is only sent over TLS; set notify.start_tls: true (or use port %d, implicit TLS), or leave username empty for unauthenticated relay", smtpsPort)
		}
	}
	return errors.Join(errs...)
}

func (c *Config) validateMapping(add func(string, ...any)) {
	u, g := c.Mapping.Users, c.Mapping.Groups
	checkValues := func(prefix string, attrs map[string]string) {
		if len(attrs) == 0 {
			add("%s.attributes: at least one attribute is required", prefix)
		}
		for name, src := range attrs {
			if !attrName.MatchString(name) {
				add("%s.attributes: %q is not a valid attribute name", prefix, name)
			}
			if _, err := CompileValue(name, src); err != nil {
				add("%s.attributes.%s: %v", prefix, name, err)
			}
		}
	}
	hasAll := func(prefix, field string, list []string, want ...string) {
		for _, w := range want {
			found := false
			for _, x := range list {
				if strings.EqualFold(x, w) {
					found = true
				}
			}
			if !found {
				add("%s.%s: must include %s", prefix, field, w)
			}
		}
	}
	lookup := func(attrs map[string]string, name string) (string, bool) {
		for k, v := range attrs {
			if strings.EqualFold(k, name) {
				return v, true
			}
		}
		return "", false
	}

	// users
	checkValues("mapping.users", u.Attributes)
	if len(u.ObjectClasses) == 0 {
		add("mapping.users.object_classes: required")
	}
	// spec: required attributes are absolute (CLAUDE.md), so the list may add
	// attributes but never drop the AD attributes that uid, uidNumber, and
	// gidNumber are mapped from. A value mapped through a template has no
	// single source attribute, so it can't be checked here; an empty result
	// still makes the user unusable (uid) or incomplete (the numbers).
	uidSrc, ok := lookup(u.Attributes, "uid")
	if !ok {
		add("mapping.users.attributes: uid is required (it names members and ownership records)")
	}
	for _, name := range []string{"uid", "uidNumber", "gidNumber"} {
		src, ok := lookup(u.Attributes, name)
		if !ok {
			if name != "uid" {
				add("mapping.users.attributes: %s is required (posixAccount needs it)", name)
			}
			continue
		}
		// spec: with upg.group_name the user's gidNumber may come from its
		// group, so its AD source need not be required.
		if name == "gidNumber" && c.GIDFromUPG() {
			continue
		}
		if v, err := CompileValue(name, src); err == nil && v.Attr != "" {
			hasAll("mapping.users", "required", u.Required, v.Attr)
		}
	}
	if u.RDN == "" {
		add("mapping.users.rdn: required")
	} else if rdnSrc, ok := lookup(u.Attributes, u.RDN); !ok {
		add("mapping.users.rdn: %q must be one of mapping.users.attributes", u.RDN)
	} else if !strings.EqualFold(u.RDN, "uid") && rdnSrc != uidSrc {
		// spec: roleOccupant DNs are <rdn>=<uid>,<users_base> and memberUid
		// ownership is derived from them, so the RDN value must be the uid.
		add("mapping.users.rdn: %q must map to the same value as uid (%q)", u.RDN, uidSrc)
	}
	for _, a := range u.CreateOnly {
		if _, ok := lookup(u.Attributes, a); !ok {
			add("mapping.users.create_only: %q is not in mapping.users.attributes", a)
		}
		if strings.EqualFold(a, u.RDN) || strings.EqualFold(a, "uid") {
			add("mapping.users.create_only: %q names the entry and can't be create-only", a)
		}
	}

	// groups
	checkValues("mapping.groups", g.Attributes)
	if len(g.ObjectClasses) == 0 {
		add("mapping.groups.object_classes: required")
	}
	hasAll("mapping.groups", "required", g.Required, "name", "gidNumber")
	if g.RDN == "" {
		add("mapping.groups.rdn: required")
	} else if _, ok := lookup(g.Attributes, g.RDN); !ok {
		add("mapping.groups.rdn: %q must be one of mapping.groups.attributes", g.RDN)
	}
	if len(g.Membership) == 0 {
		add("mapping.groups.membership: list member, memberUid, or both")
	}
	seen := map[string]bool{}
	for i, m := range g.Membership {
		switch m.Attribute {
		case AttrMember, AttrMemberUID:
		default:
			add("mapping.groups.membership[%d].attribute: must be %q or %q, got %q", i, AttrMember, AttrMemberUID, m.Attribute)
		}
		if seen[m.Attribute] {
			add("mapping.groups.membership: %q is listed twice", m.Attribute)
		}
		seen[m.Attribute] = true
	}
	for name := range g.Attributes {
		if strings.EqualFold(name, AttrMember) || strings.EqualFold(name, AttrMemberUID) {
			add("mapping.groups.attributes: %q is managed through membership and can't be mapped", name)
		}
	}
	if g.HasMember() && c.Target.EmptyGroupMember == "" {
		add("target.empty_group_member: required when mapping.groups.membership includes member (groupOfNames needs at least one member)")
	}
}

func checkURL(s string) error {
	u, err := url.Parse(s)
	if err != nil {
		return err
	}
	if u.Scheme != "ldap" && u.Scheme != "ldaps" {
		return fmt.Errorf("%q: scheme must be ldap:// or ldaps://", s)
	}
	if u.Host == "" {
		return fmt.Errorf("%q: host is missing", s)
	}
	return nil
}

// checkStateBase checks where state_base sits relative to the two bases.
// state_base may live inside users_base or groups_base (Dolly ignores that
// subtree when reading users and groups), but it must not equal either base,
// and neither base may live inside state_base.
func (c *Config) checkStateBase(add func(string, ...any)) {
	t := c.Target
	if t.StateBase == "" {
		return
	}
	sb, err := ldap.ParseDN(t.StateBase)
	if err != nil {
		return // checkDN reported it
	}
	for _, b := range []struct{ name, dn string }{{"users_base", t.UsersBase}, {"groups_base", t.GroupsBase}} {
		if b.dn == "" {
			continue
		}
		d, err := ldap.ParseDN(b.dn)
		if err != nil {
			continue
		}
		switch {
		case d.EqualFold(sb):
			add("target.state_base and target.%s must differ; state_base may live inside %s, but not be it", b.name, b.name)
		case sb.AncestorOfFold(d):
			add("target.%s must not be inside target.state_base (state_base may be inside %s, not the other way round)", b.name, b.name)
		}
	}
}

// checkTLS checks the tls_fingerprint list and that it isn't combined with
// ca_file (a pin replaces CA verification).
func checkTLS(side, caFile string, pins []string, add func(string, ...any)) {
	if caFile != "" && len(pins) > 0 {
		add("%s.ca_file and %s.tls_fingerprint are both set; set only one (a pinned certificate is not checked against a CA)", side, side)
	}
	for i, p := range pins {
		if _, err := ldapconn.ParseFingerprint(p); err != nil {
			add("%s.tls_fingerprint[%d]: %v", side, i, err)
		}
	}
}

// checkUPG checks the upg section: group_name for the gidNumber lookup,
// and the separate set, where upg.from and target.upg_base come together
// and upg_base is a base of its own.
func (c *Config) checkUPG(add func(string, ...any)) {
	u, t := c.UPG, c.Target
	if u.GroupName != "" {
		switch v, err := CompileValue("group_name", u.GroupName); {
		case err != nil:
			add("upg.group_name: %v", err)
		case v.Tmpl == nil:
			add("upg.group_name: must be a Go template such as 'u-{{ .uid }}'")
		}
		if u.When != GIDWhenMissing && u.When != GIDWhenAlways {
			add("upg.when: must be %s or %s, got %q", GIDWhenMissing, GIDWhenAlways, u.When)
		}
	} else if u.When != "" {
		add("upg.when: set, but upg.group_name is missing")
	}
	switch {
	case u.From == "" && t.UPGBase == "":
		if len(u.Base) > 0 || u.Filter != "" || u.GIDNumber != "" {
			add("upg.base, upg.filter, and upg.gid_number: only used with upg.from; set upg.from or remove them")
		}
		return
	case u.From == "":
		add("target.upg_base: set, but upg.from is missing; set both or neither")
		return
	}
	switch u.From {
	case UPGFromAD:
		if len(u.Base) == 0 {
			add("upg.base: required with from: ad")
		}
		checkBases("upg.base", u.Base, false, add)
		if u.Filter == "" {
			add("upg.filter: required with from: ad")
		} else if _, err := ldap.CompileFilter(u.Filter); err != nil {
			add("upg.filter: %v", err)
		}
	case UPGFromUsers:
		if len(u.Base) > 0 || u.Filter != "" {
			add("upg.base and upg.filter: not used with from: users (the groups are made from the synced users); remove them")
		}
		found := false
		for k := range c.Mapping.Users.Attributes {
			found = found || strings.EqualFold(k, u.GIDAttr())
		}
		if !found {
			add("upg.gid_number: %q is not an attribute in mapping.users.attributes", u.GIDAttr())
		}
	default:
		add("upg.from: must be %s or %s, got %q", UPGFromAD, UPGFromUsers, u.From)
	}
	if u.From == UPGFromAD && u.GIDNumber != "" {
		add("upg.gid_number: only used with from: users (with from: ad the group mapping gives gidNumber); remove it")
	}
	checkDN("target.upg_base", t.UPGBase, true, add)
	ub, err := ldap.ParseDN(t.UPGBase)
	if err != nil || t.UPGBase == "" {
		return
	}
	// spec: upg_base differs from every other base, and neither it nor
	// users_base or groups_base lies inside another (state_base may still
	// lie inside any of them).
	for _, b := range []struct{ name, dn string }{{"users_base", t.UsersBase}, {"groups_base", t.GroupsBase}, {"state_base", t.StateBase}} {
		d, err := ldap.ParseDN(b.dn)
		if err != nil || b.dn == "" {
			continue
		}
		switch {
		case d.EqualFold(ub):
			add("target.upg_base and target.%s must differ", b.name)
		case b.name == "state_base" && d.AncestorOfFold(ub):
			add("target.upg_base must not be inside target.state_base")
		case b.name == "state_base":
		case d.AncestorOfFold(ub), ub.AncestorOfFold(d):
			add("target.upg_base and target.%s must not be inside each other", b.name)
		}
	}
}

// checkBases checks a list of source search bases.
func checkBases(name string, bases []string, required bool, add func(string, ...any)) {
	if len(bases) == 0 && required {
		add("%s: at least one DN is required", name)
	}
	for i, dn := range bases {
		checkDN(fmt.Sprintf("%s[%d]", name, i), dn, true, add)
		// [OU=a,DC=b] in YAML flow style splits a DN at its commas.
		if d, err := ldap.ParseDN(dn); err == nil && len(bases) > 1 && len(d.RDNs) == 1 {
			add("%s[%d]: %q looks like part of a DN split at its commas; write one \"- DN\" line per base, or quote each DN in a [ ] list", name, i, dn)
		}
	}
}

func checkFilter(name, filter string, add func(string, ...any)) {
	if filter == "" {
		add("%s: required", name)
	} else if _, err := ldap.CompileFilter(filter); err != nil {
		add("%s: %v", name, err)
	}
}

func checkDN(name, dn string, required bool, add func(string, ...any)) {
	if dn == "" {
		if required {
			add("%s: required", name)
		}
		return
	}
	if _, err := ldap.ParseDN(dn); err != nil {
		add("%s: invalid DN %q: %v", name, dn, err)
	}
}

// checkPassword enforces "inline or file, never both; empty means unset".
func checkPassword(name, inline, file string, required bool, add func(string, ...any)) {
	switch {
	case inline != "" && file != "":
		add("%s and %s_file are both set; set only one", name, name)
	case required && inline == "" && file == "":
		add("%s or %s_file: one is required", name, name)
	}
}

// Find returns the config path to use: explicit if given, else ./dolly.yaml,
// else $XDG_CONFIG_HOME/dolly/dolly.yaml (XDG_CONFIG_HOME defaults to
// ~/.config).
func Find(explicit string) (string, error) {
	home, _ := os.UserHomeDir()
	return find(explicit, os.Getenv("XDG_CONFIG_HOME"), home, func(p string) bool {
		st, err := os.Stat(p)
		return err == nil && !st.IsDir()
	})
}

func find(explicit, xdg, home string, exists func(string) bool) (string, error) {
	if explicit != "" {
		if !exists(explicit) {
			return "", fmt.Errorf("config file %s: %w", explicit, fs.ErrNotExist)
		}
		return explicit, nil
	}
	tried := []string{"dolly.yaml"}
	if exists("dolly.yaml") {
		return "dolly.yaml", nil
	}
	// XDG: a relative XDG_CONFIG_HOME is invalid and must be ignored.
	if xdg == "" || !filepath.IsAbs(xdg) {
		if home == "" {
			return "", errors.New("no config found: ./dolly.yaml does not exist and neither XDG_CONFIG_HOME nor HOME is set; use --config")
		}
		xdg = filepath.Join(home, ".config")
	}
	p := filepath.Join(xdg, "dolly", "dolly.yaml")
	tried = append(tried, p)
	if exists(p) {
		return p, nil
	}
	return "", fmt.Errorf("no config found (tried %s); run `dolly install` or pass --config", strings.Join(tried, ", "))
}
