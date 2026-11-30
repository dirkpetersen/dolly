package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dirkpetersen/dolly/internal/ldapfake"
)

// --only-groups needs a list: a missing value, an empty one, an empty
// element, or the next flag taken as the value is a flag error (exit 1)
// before any read. adopt doesn't take the flag.
func TestOnlyGroupsFlagErrors(t *testing.T) {
	template := templateCopy(t)
	const msg = "--only-groups needs a comma-separated list of group sAMAccountNames"
	for _, tc := range []struct {
		args []string
		msg  string
	}{
		{[]string{"sync", "--config", template, "--only-groups"}, msg},
		{[]string{"sync", "--config", template, "-only-groups"}, msg},
		{[]string{"sync", "--config", template, "--only-groups="}, msg},
		{[]string{"sync", "--config", template, "--only-groups", ","}, msg},
		{[]string{"sync", "--config", template, "--only-groups", "hpc,"}, msg},
		{[]string{"sync", "--config", template, "--only-groups", "hpc, ,staff"}, msg},
		{[]string{"sync", "--only-groups", "--dry-run", "--config", template}, msg},
		{[]string{"adopt", "--only-groups", "hpc", "--config", template}, "flag provided but not defined"},
	} {
		code, _, errs := runCLI(tc.args...)
		if code != 1 || !strings.Contains(errs, tc.msg) {
			t.Errorf("%v: exit %d, stderr %q; want 1 and %q", tc.args, code, errs, tc.msg)
		}
	}
	if got, err := parseOnlyGroups(" hpc ,staff,hpc"); err != nil || strings.Join(got, "|") != "hpc|staff|hpc" {
		t.Errorf("parseOnlyGroups = %q, %v", got, err)
	}
	if _, _, errs := runCLI("sync", "-h"); !strings.Contains(errs, "--only-groups") {
		t.Errorf("help lacks --only-groups: %s", errs)
	}
}

const onlyGroupsFixture = `now: 2024-06-01T00:00:00Z
ad:
  users:
    - {guid: 00000000-0000-0000-0000-000000000001, dn: "CN=jdoe,OU=People,DC=example,DC=edu", attrs: {sAMAccountName: [jdoe], uidNumber: ["1001"], gidNumber: ["100"]}, userAccountControl: 512}
    - {guid: 00000000-0000-0000-0000-000000000002, dn: "CN=bob,OU=People,DC=example,DC=edu", attrs: {sAMAccountName: [bob], uidNumber: ["1002"], gidNumber: ["100"]}, userAccountControl: 512}
  groups:
    - {guid: 00000000-0000-0000-0000-0000000000a1, dn: "CN=HPC Users,OU=Groups,DC=example,DC=edu", attrs: {name: [hpc-users], sAMAccountName: [hpc], gidNumber: ["5001"]}, members: ["CN=jdoe,OU=People,DC=example,DC=edu"]}
    - {guid: 00000000-0000-0000-0000-0000000000a2, dn: "CN=staff,OU=Groups,DC=example,DC=edu", attrs: {name: [staff], sAMAccountName: [staff], gidNumber: ["5002"]}, members: ["CN=bob,OU=People,DC=example,DC=edu"]}
target: {entries: []}
`

// --only-groups plans the listed group (matched by sAMAccountName, any
// case) and its members only; a name without a match is an error. A real
// run writes no cn=status.
func TestOnlyGroupsRun(t *testing.T) {
	fix := filepath.Join(t.TempDir(), "fix.yaml")
	if err := os.WriteFile(fix, []byte(onlyGroupsFixture), 0o644); err != nil {
		t.Fatal(err)
	}
	template := templateCopy(t)
	code, out, errs := runCLI("sync", "--dry-run", "-v", "--config", template, "--fixture", fix, "--only-groups", "HPC")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	for _, want := range []string{"Groups: only 1 listed (--only-groups)", "add uid=jdoe,", "add cn=hpc-users,"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "bob") || strings.Contains(out, "cn=staff") {
		t.Errorf("unlisted group or its member planned:\n%s", out)
	}

	code, _, errs = runCLI("sync", "--dry-run", "--config", template, "--fixture", fix, "--only-groups", "hpc,nosuch,hpc-users")
	if code != 1 || !strings.Contains(errs, "no synced AD group has the sAMAccountName hpc-users, nosuch") {
		t.Errorf("unknown names: exit %d, stderr %q", code, errs)
	}

	dir := ldapfake.New()
	withFake(t, dir, "", false)
	withSnapshots(t, fix)
	code, out, errs = runCLI("sync", "--config", template, "--only-groups", "hpc")
	if code != 0 || !dir.Has("uid=jdoe,ou=people,dc=local") || dir.Has("uid=bob,ou=people,dc=local") || dir.Has(lockDN) {
		t.Fatalf("exit %d\nstdout:\n%s\nstderr:\n%s", code, out, errs)
	}
	if dir.Has("cn=status,ou=dolly,dc=local") || !strings.Contains(errs, "--only-groups: cn=status not written, no notification sent") {
		t.Errorf("cn=status written by an --only-groups run; stderr %q", errs)
	}
}
