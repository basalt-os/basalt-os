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
	rs, skipped, err := ParseRepoList(string(b))
	if err != nil || skipped != 0 {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range rs {
		ids = append(ids, r.ID)
	}
	if got := strings.Join(ids, " "); got != "basalt basalt-testing basalt-tools fedora fedora-cisco-openh264 updates" {
		t.Fatalf("repositories: %s", got)
	}
	// An id that could read as an option or a glob is never checked, and
	// counted.
	rs, skipped, _ = ParseRepoList(`[{"id":"--setopt=x"},{"id":"a*"},{"id":"ok-1"}]`)
	if len(rs) != 1 || rs[0].ID != "ok-1" || skipped != 2 {
		t.Fatalf("unsafe ids kept: %+v, skipped %d", rs, skipped)
	}
	if _, _, err := ParseRepoList("Unknown argument"); err == nil {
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
	// The same with a clock nobody keeps yet, and dates that do not say
	// it is ahead: still the signature, the clock only as a second
	// possibility (TestExpiredWithUnsyncedClock).
	c = Evaluate([]Attempt{good, attempt(t, "basalt", "expired-basalt.txt")}, prev, now, false)
	if c.Failed()[0].Clock != "" || !c.Failed()[0].ClockUnsynced || c.Clock.Suspect != "" {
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
	// Six days after the first failed check (eight since it last
	// worked): the outage counts from the first failure, still quiet.
	c3 := Evaluate(off, c2, time.Date(2027, 1, 4, 11, 0, 0, 0, time.UTC), true)
	if c3.State != CheckOffline || c3.Notice || OutageDays(c3.Failed()[0], time.Date(2027, 1, 4, 11, 0, 0, 0, time.UTC)) != 5 {
		t.Fatalf("six days unreachable must stay quiet: %+v", c3)
	}
	// Seven days after the first failure, the third failed check: tell.
	c3 = Evaluate(off, c3, time.Date(2027, 1, 5, 20, 0, 0, 0, time.UTC), true)
	if c3.State != CheckFailed || !c3.Notice || c3.Failed()[0].FailCount != 4 {
		t.Fatalf("a week unreachable must be told: %+v", c3)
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

// Answers that are not the repository (real dnf 5.4 outputs: a network
// sign-in page over http and over https, a self-signed certificate, HTTP
// 503, 404, 403) are passing transport trouble: quiet on the first check,
// told only when they last (TransportLimit, at least MinFailures checks).
// Before, each was "other" and told at once.
func TestTransportIsQuietUntilItLasts(t *testing.T) {
	now := time.Date(2026, 12, 29, 19, 30, 0, 0, time.UTC)
	// portal-http-signed: the same page for a repository that signs its
	// list (repo_gpgcheck=1): dnf says "Error during parsing OpenPGP
	// packets" about the page it got as the signature (seen in the VM as
	// a false "does not match its signing key").
	for _, f := range []string{"portal-http.txt", "portal-http-signed.txt", "portal-https.txt", "selfsigned.txt", "http503.txt", "http404.txt", "http403.txt"} {
		a := attempt(t, "basalt", f)
		c := Evaluate([]Attempt{a, attempt(t, "fedora", "good-fedora.txt")}, CheckState{}, now, true)
		r := c.Failed()[0]
		if r.Cause != CauseTransport || r.Lasting || c.Notice || c.State != CheckOffline {
			t.Errorf("%s: first check: cause %s lasting %v notice %v state %s", f, r.Cause, r.Lasting, c.Notice, c.State)
		}
		// The same a day later: still quiet.
		c = Evaluate([]Attempt{a}, c, now.Add(24*time.Hour), true)
		if c.Notice {
			t.Errorf("%s: a day later: told", f)
		}
		// Two days after the first failure, the third check: told.
		c = Evaluate([]Attempt{a}, c, now.Add(49*time.Hour), true)
		if !c.Notice || c.State != CheckFailed {
			t.Errorf("%s: two days later: not told (%+v)", f, c.Failed()[0])
		}
	}
	// One check two days later is not "lasting" (one failure only).
	c := Evaluate([]Attempt{attempt(t, "basalt", "http503.txt")}, CheckState{}, now, true)
	if c.Notice {
		t.Fatal("first 503 told")
	}
	// Signature causes are told at once.
	for _, f := range []string{"expired-basalt.txt", "future-basalt.txt", "otherkey-basalt.txt", "tampered-basalt.txt"} {
		c := Evaluate([]Attempt{attempt(t, "basalt", f)}, CheckState{}, now, true)
		if !c.Notice || !c.Failed()[0].Lasting {
			t.Errorf("%s: a signature cause must be told at once", f)
		}
	}
	// A silent server (real outputs with the check's dnf options): timeout
	// or unreachable, quiet.
	for _, f := range []string{"blackhole-check.txt", "blackhole-bounded.txt", "unroutable-bounded.txt"} {
		c := Evaluate([]Attempt{attempt(t, "basalt", f)}, CheckState{}, now, true)
		if r := c.Failed()[0]; r.Cause != CauseUnreachable || c.Notice {
			t.Errorf("%s: cause %s notice %v", f, r.Cause, c.Notice)
		}
	}
	c = Evaluate([]Attempt{{Repo: Repo{ID: "basalt"}, TimedOut: true}}, CheckState{}, now, true)
	if r := c.Failed()[0]; r.Cause != CauseTimeout || c.Notice || c.State != CheckOffline {
		t.Fatalf("timed out: %+v", c)
	}
}

// After a week switched off, the first check after the start (no
// connection yet) is the first failure: quiet, whatever the last check
// that worked. Before, the outage counted from LastOK: "8 days".
func TestReturnAfterAWeekOffIsQuiet(t *testing.T) {
	last := "2026-12-21T10:00:00Z"
	prev := CheckState{State: CheckOK, LastOK: last, Repos: []RepoCheck{{ID: "basalt", OK: true, LastOK: last}, {ID: "fedora", OK: true, LastOK: last}}}
	now := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)
	c := Evaluate([]Attempt{attempt(t, "basalt", "offline-basalt-tools.txt"), attempt(t, "fedora", "offline-fedora.txt")}, prev, now, false)
	r := c.Failed()[0]
	if c.Notice || c.State != CheckOffline || r.FailingSince != now.Format(time.RFC3339) || r.FailCount != 1 || OutageDays(r, now) != 0 {
		t.Fatalf("after a week off: %+v", c)
	}
}

// An expired signature with a clock no time service keeps yet (right
// after a start or a resume) is an expired signature unless the dates
// support a clock ahead. Before, it was always "the clock looks wrong".
func TestExpiredWithUnsyncedClock(t *testing.T) {
	// The fixture's signature: signed 2026-11-19, expired 2026-12-19
	// (a 30 day lifetime).
	exp := attempt(t, "basalt", "expired-basalt.txt")
	now := time.Date(2026, 12, 29, 19, 30, 0, 0, time.UTC)
	c := Evaluate([]Attempt{exp}, CheckState{}, now, false)
	r := c.Failed()[0]
	if r.Cause != CauseSignatureExpired || r.Clock != "" || !r.ClockUnsynced || c.Clock.Suspect != "" {
		t.Fatalf("expired, unsynced, ten days overdue: %+v", r)
	}
	if !strings.Contains(CauseText(r), "if this computer's date is wrong") {
		t.Fatalf("text: %s", CauseText(r))
	}
	// Overdue by more than its whole lifetime: the clock is probably ahead.
	late := time.Date(2027, 2, 27, 19, 30, 0, 0, time.UTC)
	if r := Evaluate([]Attempt{exp}, CheckState{}, late, false).Failed()[0]; r.Clock != ClockAhead || r.ClockUnsynced {
		t.Fatalf("overdue by a lifetime: %+v", r)
	}
	// A certificate that looks expired on another repository: ahead too.
	c = Evaluate([]Attempt{exp, attempt(t, "basalt-tools", "clockahead-basalt-tools.txt")}, CheckState{}, now, false)
	if c.Repos[0].Clock != ClockAhead {
		t.Fatalf("with a certificate that looks expired: %+v", c.Repos)
	}
	// A kept clock: never the clock.
	if r := Evaluate([]Attempt{exp}, CheckState{}, late, true).Failed()[0]; r.Clock != "" || r.ClockUnsynced {
		t.Fatalf("kept clock: %+v", r)
	}
}

// Sources the person added never make the check tell anyone, and are not
// named in the summary (it goes to the audit log, which agents read).
func TestThirdPartyIsPageOnly(t *testing.T) {
	now := time.Date(2026, 12, 29, 19, 30, 0, 0, time.UTC)
	c := Evaluate([]Attempt{attempt(t, "fedora", "good-fedora.txt"), attempt(t, "vendor-private", "tampered-basalt.txt")}, CheckState{}, now, true)
	if c.State != CheckFailed || c.Notice || c.Failed()[0].System() {
		t.Fatalf("third party: %+v", c)
	}
	if strings.Contains(c.Summary(), "vendor-private") || !strings.Contains(c.Summary(), "1 software sources added") {
		t.Fatalf("summary: %s", c.Summary())
	}
	// And when the system's own fail too, only they are told.
	c = Evaluate([]Attempt{attempt(t, "basalt", "expired-basalt.txt"), attempt(t, "vendor-private", "tampered-basalt.txt")}, CheckState{}, now, true)
	if !c.Notice || strings.Contains(c.Summary(), "vendor-private") {
		t.Fatalf("both: %+v %s", c, c.Summary())
	}
}

func TestScrubURLs(t *testing.T) {
	in := `Failed to download metadata (baseurl: "https://user:s3cret@vendor.example/repo/?token=abc&x=1") for repository "v": Status code: 403 for https://vendor.example/r/repomd.xml?sig=xyz (IP: 1.2.3.4)`
	out := ScrubURLs(in)
	for _, bad := range []string{"s3cret", "user:", "token=abc", "sig=xyz"} {
		if strings.Contains(out, bad) {
			t.Fatalf("%q left in %q", bad, out)
		}
	}
	if !strings.Contains(out, "https://vendor.example/repo/") || !strings.Contains(out, "https://vendor.example/r/repomd.xml") {
		t.Fatalf("addresses lost: %q", out)
	}
	c := Evaluate([]Attempt{{Repo: Repo{ID: "v"}, Out: in + "\nexit=1"}}, CheckState{}, time.Now(), true)
	if strings.Contains(c.Repos[0].Detail, "s3cret") || strings.Contains(c.Repos[0].Detail, "token") {
		t.Fatalf("detail: %q", c.Repos[0].Detail)
	}
}

func TestConfigErrorIsShownAtOnce(t *testing.T) {
	now := time.Date(2026, 12, 29, 19, 30, 0, 0, time.UTC)
	out, _ := fixture(t, "malformed-makecache.txt")
	c := Evaluate([]Attempt{{Repo: Repo{ID: AllRepos}, Out: out}}, CheckState{}, now, true)
	r := c.Failed()[0]
	if r.Cause != CauseConfig || c.State != CheckFailed || c.Notice || !r.System() {
		t.Fatalf("config: %+v", c)
	}
}
