package updates

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func sampleCache() Cache {
	return Cache{Checked: "2026-12-30T05:31:29Z", Updates: []Update{{Name: "secret-tool", NEVRA: "secret-tool-1-1.fc44.noarch"}},
		Check: &CheckState{At: "2026-12-30T05:31:29Z", State: CheckFailed, Notice: true, LastOK: "2026-12-29T05:00:00Z",
			ListError: "dnf repo list: /etc/yum.repos.d/vendor.repo: bad line",
			Repos: []RepoCheck{
				{ID: "basalt", Name: "Basalt OS 44", Basalt: true, Cause: "signature_expired", Lasting: true, Detail: "https://obpkg.org/basalt/...: expired"},
				{ID: "fedora", Fedora: true, OK: true},
				{ID: "vendor-tools", Name: "Vendor tools", Cause: "unreachable", Detail: "https://user:pw@vendor.example/repo"},
			}}}
}

// The published form says whether every repository was checked and
// nothing a reader of a non-sensitive file should not see.
func TestPublishedOfKeepsOnlyTheOutcome(t *testing.T) {
	p := PublishedOf(sampleCache())
	b, _ := json.Marshal(p)
	s := string(b)
	for _, bad := range []string{"vendor", "Vendor", "user:pw", "obpkg.org", "secret-tool", "Basalt OS 44", "yum.repos.d"} {
		if strings.Contains(s, bad) {
			t.Errorf("published form has %q: %s", bad, s)
		}
	}
	if p.Version != PublishedVersion || p.Checked == "" || p.Check == nil || p.Check.State != CheckFailed || len(p.Check.Repos) != 3 {
		t.Fatalf("published %s", s)
	}
	if r := p.Check.Repos[0]; r.ID != "basalt" || !r.Basalt || r.Cause != "signature_expired" || !r.Lasting {
		t.Errorf("system repository %+v", r)
	}
	if r := p.Check.Repos[2]; r.ID != "" || r.OK || r.Cause != "unreachable" || r.System() {
		t.Errorf("a source the person added %+v", r)
	}
	if p.Check.ListError == "" {
		t.Error("the list error is said (without its text)")
	}
	if q := PublishedOf(Cache{Checked: "x"}); q.Check != nil || q.Version != PublishedVersion {
		t.Errorf("no check: %+v", q)
	}
}

// Every write of the report publishes the outcome next to it (mode 0644),
// and a Sys without a PublishPath publishes nothing.
func TestWriteCachePublishes(t *testing.T) {
	d := t.TempDir()
	pub := filepath.Join(d, "published", "update-check.json")
	s := Sys{CachePath: filepath.Join(d, "state", "updates.json"), PublishPath: pub}
	if err := WriteCheck(s, *sampleCache().Check); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(pub)
	if err != nil || st.Mode().Perm() != 0o644 {
		t.Fatalf("published file %v %v", st, err)
	}
	var p Published
	b, _ := os.ReadFile(pub)
	if json.Unmarshal(b, &p) != nil || p.Check == nil || p.Check.State != CheckFailed {
		t.Errorf("published %s", b)
	}
	if st, _ := os.Stat(filepath.Dir(pub)); st.Mode().Perm() != 0o755 {
		t.Errorf("directory mode %v", st.Mode())
	}
	left, _ := filepath.Glob(filepath.Join(d, "published", ".update-check-*"))
	if len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}
	s2 := Sys{CachePath: filepath.Join(d, "other", "updates.json")}
	if err := WriteCheck(s2, CheckState{State: CheckOK}); err != nil {
		t.Fatal(err)
	}
	if ents, _ := os.ReadDir(filepath.Join(d, "other")); len(ents) != 2 { // updates.json and its lock
		t.Errorf("files without a PublishPath: %v", ents)
	}
}
