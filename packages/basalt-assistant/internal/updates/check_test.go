package updates

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The fixtures in testdata/dnf5 are real outputs of dnf 5.4.8 on Fedora 44
// (Basalt OS), one repository per run:
//
//	dnf -y makecache --refresh --repo=ID --setopt=ID.skip_if_unavailable=0
//
// against a throwaway repository signed with throwaway keys (expired,
// future, otherkey, tampered, good, refused: its server stopped), and
// against the real repositories with the network link down (offline) or
// the clock moved a year ahead or half a year back (clockahead,
// clockbehind: their https certificate). The last line is "exit=N".
func fixture(t *testing.T, name string) (string, bool) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "dnf5", name))
	if err != nil {
		t.Fatal(err)
	}
	out := string(b)
	return out, strings.Contains(out, "\nexit=0")
}

func TestParseFailureRealOutputs(t *testing.T) {
	cases := []struct {
		file, cause, detail string
		tls                 string
	}{
		{"expired-basalt.txt", CauseSignatureExpired, "signature is not alive", ""},
		{"future-basalt.txt", CauseSignatureNotYetValid, "Not live until", ""},
		{"otherkey-basalt.txt", CauseSignatureMismatch, "Signing key not found", ""},
		{"tampered-basalt.txt", CauseSignatureMismatch, "Bad PGP signature", ""},
		{"refused-basalt.txt", CauseUnreachable, "Could not connect to server", ""},
		{"offline-basalt-tools.txt", CauseUnreachable, "Could not resolve host", ""},
		{"offline-fedora.txt", CauseUnreachable, "Could not resolve host", ""},
		{"clockahead-basalt-tools.txt", CauseClock, "certificate has expired", "expired"},
		{"clockbehind-basalt-tools.txt", CauseClock, "certificate is not yet valid", "not_yet_valid"},
	}
	for _, c := range cases {
		out, ok := fixture(t, c.file)
		if ok {
			t.Fatalf("%s: the fixture exited 0", c.file)
		}
		f := ParseFailure(out)
		if f.Cause != c.cause {
			t.Errorf("%s: cause %q, want %q (detail %q)", c.file, f.Cause, c.cause, f.Detail)
		}
		if !strings.Contains(f.Detail, c.detail) {
			t.Errorf("%s: detail %q does not say %q", c.file, f.Detail, c.detail)
		}
		if strings.Contains(f.Detail, "\n") || len(f.Detail) > 400 {
			t.Errorf("%s: detail is not one short line: %q", c.file, f.Detail)
		}
		if f.TLS != c.tls {
			t.Errorf("%s: tls %q, want %q", c.file, f.TLS, c.tls)
		}
	}
	// The dates dnf prints.
	out, _ := fixture(t, "expired-basalt.txt")
	f := ParseFailure(out)
	if got := f.ExpiredAt.Format(time.RFC3339); got != "2026-12-19T19:25:05Z" {
		t.Errorf("expired at %s", got)
	}
	if got := f.SignedAt.Format(time.RFC3339); got != "2026-11-19T19:25:05Z" {
		t.Errorf("signed at %s", got)
	}
	out, _ = fixture(t, "future-basalt.txt")
	f = ParseFailure(out)
	if got := f.ValidFrom.Format(time.RFC3339); got != "2027-01-18T19:20:06Z" {
		t.Errorf("valid from %s", got)
	}
	for _, good := range []string{"good-basalt.txt", "good-fedora.txt"} {
		if _, ok := fixture(t, good); !ok {
			t.Errorf("%s: a good run must exit 0", good)
		}
	}
}

func TestParseRepoList(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "dnf5", "repo-list.json"))
	if err != nil {
		t.Fatal(err)
	}
	rs, err := ParseRepoList(string(b))
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range rs {
		ids = append(ids, r.ID)
	}
	if got := strings.Join(ids, " "); got != "basalt basalt-testing basalt-tools fedora fedora-cisco-openh264 updates" {
		t.Fatalf("repositories: %s", got)
	}
	// An id that could read as an option or a glob is never checked.
	rs, _ = ParseRepoList(`[{"id":"--setopt=x"},{"id":"a*"},{"id":"ok-1"}]`)
	if len(rs) != 1 || rs[0].ID != "ok-1" {
		t.Fatalf("unsafe ids kept: %+v", rs)
	}
	if _, err := ParseRepoList("Unknown argument"); err == nil {
		t.Fatal("an answer without JSON was accepted")
	}
}

func attempt(t *testing.T, id, file string) Attempt {
	out, ok := fixture(t, file)
	return Attempt{Repo: Repo{ID: id, Name: id}, OK: ok, Out: out}
}

func TestEvaluateCauses(t *testing.T) {
	// The clock of the lab VM when the fixtures were made.
	now := time.Date(2026, 12, 29, 19, 30, 0, 0, time.UTC)
	good := attempt(t, "fedora", "good-fedora.txt")
	prev := CheckState{LastOK: "2026-12-28T10:00:00Z", Repos: []RepoCheck{
		{ID: "basalt", OK: true, LastOK: "2026-12-28T10:00:00Z"}, {ID: "fedora", OK: true, LastOK: "2026-12-28T10:00:00Z"}}}

	// Expired with a clock a time service keeps: really expired.
	c := Evaluate([]Attempt{good, attempt(t, "basalt", "expired-basalt.txt")}, prev, now, true)
	r := c.Failed()
	if c.State != CheckFailed || !c.Notice || len(r) != 1 || r[0].ID != "basalt" || r[0].Cause != CauseSignatureExpired || r[0].Clock != "" {
		t.Fatalf("expired, synced: %+v", c)
	}
	if r[0].LastOK != "2026-12-28T10:00:00Z" || r[0].ExpiredAt != "2026-12-19T19:25:05Z" || !r[0].Basalt {
		t.Fatalf("expired: dates %+v", r[0])
	}
	if c.LastOK != prev.LastOK {
		t.Fatalf("a failed check moved the last good check: %s", c.LastOK)
	}
	if !strings.Contains(CauseText(r[0]), "expired") {
		t.Fatalf("cause text: %s", CauseText(r[0]))
	}
	// The same with a clock nobody keeps: maybe the clock is ahead.
	c = Evaluate([]Attempt{good, attempt(t, "basalt", "expired-basalt.txt")}, prev, now, false)
	if c.Failed()[0].Clock != ClockAhead || c.Clock.Suspect != ClockAhead {
		t.Fatalf("expired, not synced: %+v", c)
	}
	// Signed after this computer's date: the clock is behind, whatever
	// the time service says.
	c = Evaluate([]Attempt{good, attempt(t, "basalt", "future-basalt.txt")}, prev, now, true)
	if c.State != CheckFailed || c.Failed()[0].Cause != CauseSignatureNotYetValid || c.Clock.Suspect != ClockBehind || !c.Notice {
		t.Fatalf("future: %+v", c)
	}
	// A key this computer does not trust, and a changed list.
	for _, f := range []string{"otherkey-basalt.txt", "tampered-basalt.txt"} {
		c = Evaluate([]Attempt{good, attempt(t, "basalt", f)}, prev, now, true)
		if c.State != CheckFailed || c.Failed()[0].Cause != CauseSignatureMismatch || c.Clock.Suspect != "" || !c.Notice {
			t.Fatalf("%s: %+v", f, c)
		}
	}
	// Certificates and the clock.
	c = Evaluate([]Attempt{attempt(t, "basalt-tools", "clockbehind-basalt-tools.txt")}, prev, now, false)
	if c.Failed()[0].Cause != CauseClock || c.Clock.Suspect != ClockBehind {
		t.Fatalf("certificate not yet valid: %+v", c)
	}
	c = Evaluate([]Attempt{attempt(t, "basalt-tools", "clockahead-basalt-tools.txt")}, prev, now, false)
	if c.Failed()[0].Cause != CauseClock || c.Clock.Suspect != ClockAhead {
		t.Fatalf("certificate expired, clock not kept: %+v", c)
	}
	c = Evaluate([]Attempt{attempt(t, "basalt-tools", "clockahead-basalt-tools.txt")}, prev, now, true)
	if c.Failed()[0].Cause != CauseClock || c.Clock.Suspect != "" {
		t.Fatalf("certificate expired, clock kept: %+v", c)
	}
	// A repository that worked at a later date than the clock says now.
	back := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	c = Evaluate([]Attempt{attempt(t, "basalt", "tampered-basalt.txt")}, prev, back, true)
	if c.Clock.Suspect != ClockBehind {
		t.Fatalf("the clock went back: %+v", c)
	}
}

func TestEvaluateOfflineStaysQuiet(t *testing.T) {
	now := time.Date(2026, 12, 29, 19, 30, 0, 0, time.UTC)
	prev := CheckState{LastOK: "2026-12-27T10:00:00Z", Repos: []RepoCheck{
		{ID: "basalt-tools", OK: true, LastOK: "2026-12-27T10:00:00Z"}, {ID: "fedora", OK: true, LastOK: "2026-12-27T10:00:00Z"}}}
	off := []Attempt{attempt(t, "basalt-tools", "offline-basalt-tools.txt"), attempt(t, "fedora", "offline-fedora.txt")}
	c := Evaluate(off, prev, now, true)
	if c.State != CheckOffline || c.Notice {
		t.Fatalf("two days without a connection must stay quiet: %+v", c)
	}
	if c.Failed()[0].FailingSince != "2026-12-29T19:30:00Z" {
		t.Fatalf("failing since: %+v", c.Failed()[0])
	}
	// The next check, still offline: the start of the outage is kept.
	c2 := Evaluate(off, c, now.Add(6*time.Hour), true)
	if c2.Failed()[0].FailingSince != "2026-12-29T19:30:00Z" || c2.Failed()[0].LastOK != "2026-12-27T10:00:00Z" {
		t.Fatalf("outage start lost: %+v", c2.Failed()[0])
	}
	// More than OfflineLimit since the repository last worked: tell.
	c3 := Evaluate(off, c2, time.Date(2027, 1, 4, 11, 0, 0, 0, time.UTC), true)
	if c3.State != CheckFailed || !c3.Notice {
		t.Fatalf("eight days unreachable must be told: %+v", c3)
	}
	// Back online: every repository worked, the state clears by itself.
	on := []Attempt{attempt(t, "basalt-tools", "good-basalt.txt"), attempt(t, "fedora", "good-fedora.txt")}
	c4 := Evaluate(on, c3, time.Date(2027, 1, 4, 12, 0, 0, 0, time.UTC), true)
	if c4.State != CheckOK || c4.Notice || len(c4.Failed()) != 0 || c4.LastOK != "2027-01-04T12:00:00Z" {
		t.Fatalf("recovery: %+v", c4)
	}
	for _, r := range c4.Repos {
		if r.FailingSince != "" || r.Cause != "" || r.LastOK != "2027-01-04T12:00:00Z" {
			t.Fatalf("recovered repository keeps the failure: %+v", r)
		}
	}
}

func TestEvaluateOrderAndScope(t *testing.T) {
	now := time.Date(2026, 12, 29, 19, 30, 0, 0, time.UTC)
	c := Evaluate([]Attempt{
		attempt(t, "fedora", "good-fedora.txt"),
		attempt(t, "basalt-source-vscode", "tampered-basalt.txt"),
		attempt(t, "basalt-tools", "expired-basalt.txt"),
	}, CheckState{}, now, true)
	if c.Repos[0].ID != "basalt-tools" || c.Repos[1].ID != "basalt-source-vscode" || !c.Repos[2].OK {
		t.Fatalf("order: %+v", c.Repos)
	}
	if c.Repos[1].Basalt {
		t.Fatal("a source added through Basalt is not one of Basalt's own repositories")
	}
	// Only a source the person added fails: shown, but no notification.
	c = Evaluate([]Attempt{attempt(t, "fedora", "good-fedora.txt"), attempt(t, "basalt-source-vscode", "tampered-basalt.txt")}, CheckState{}, now, true)
	if c.State != CheckFailed || c.Notice {
		t.Fatalf("a third party source: %+v", c)
	}
	if c := Evaluate(nil, CheckState{}, now, true); c.State != CheckNever {
		t.Fatalf("no attempt: %s", c.State)
	}
}
