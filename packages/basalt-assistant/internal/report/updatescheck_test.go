package report

import (
	"strings"
	"testing"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/titles"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/updates"
)

func checkState(state string, notice bool, failed ...updates.RepoCheck) updates.CheckState {
	c := updates.CheckState{At: "2026-12-29T19:30:00Z", State: state, Notice: notice,
		Clock: updates.Clock{Now: "2026-12-29T19:30:00Z", Synced: true}}
	for _, r := range failed {
		// A failed repository of these tests is a lasting one unless it
		// says otherwise (FailCount -1).
		if r.FailCount >= 0 {
			r.Lasting = true
		} else {
			r.FailCount = 1
		}
		c.Repos = append(c.Repos, r)
	}
	c.Repos = append(c.Repos, updates.RepoCheck{ID: "fedora", Fedora: true, OK: true, LastOK: "2026-12-29T19:30:00Z"})
	return c
}

// Each cause is said in plain words, with what to do, never as "cause
// unknown", and every sentence goes through the catalog.
func TestFromUpdatesCheck(t *testing.T) {
	last := "2026-12-28T10:00:00Z"
	cases := []struct {
		name string
		repo updates.RepoCheck
		want []string
		not  []string
	}{
		{"expired", updates.RepoCheck{ID: "basalt", Basalt: true, Cause: updates.CauseSignatureExpired, ExpiredAt: "2026-12-19T19:25:05Z", LastOK: last},
			[]string{"signature of its package list expired", "expired on 2026-12-19 19:25 UTC", "kept by a time service", "The repository basalt last worked on 2026-12-28 10:00 UTC", "https://basalt-os.org", "other repositories still arrive"},
			[]string{"Date and time", "cause unknown"}},
		{"expired, clock ahead", updates.RepoCheck{ID: "basalt", Basalt: true, Cause: updates.CauseSignatureExpired, Clock: updates.ClockAhead, ExpiredAt: "2026-12-19T19:25:05Z"},
			[]string{"clock looks wrong", "may be ahead", "Settings, Date and time", "has not worked on this computer yet"}, []string{"basalt-os.org"}},
		{"not yet valid", updates.RepoCheck{ID: "basalt", Basalt: true, Cause: updates.CauseSignatureNotYetValid, Clock: updates.ClockBehind, ValidFrom: "2027-01-18T19:20:06Z", SignedAt: "2027-01-18T19:25:06Z"},
			[]string{"clock looks wrong", "signed on 2027-01-18 19:25 UTC", "probably behind", "Settings, Date and time"}, nil},
		{"certificate", updates.RepoCheck{ID: "basalt-tools", Basalt: true, Cause: updates.CauseClock, Clock: updates.ClockAhead},
			[]string{"clock looks wrong", "certificate looks expired", "probably ahead"}, nil},
		{"mismatch", updates.RepoCheck{ID: "basalt", Basalt: true, Cause: updates.CauseSignatureMismatch, LastOK: last},
			[]string{"does not match its signing key", "damaged download", "Check for updates again later"}, []string{"Date and time"}},
		{"unreachable for long", updates.RepoCheck{ID: "basalt", Basalt: true, Cause: updates.CauseUnreachable, LastOK: "2026-12-10T19:00:00Z", FailingSince: "2026-12-20T19:00:00Z"},
			[]string{"not been reachable for 9 days", "could not be reached for 9 days"}, nil},
		{"expired, clock not kept yet", updates.RepoCheck{ID: "basalt", Basalt: true, Cause: updates.CauseSignatureExpired, ClockUnsynced: true, ExpiredAt: "2026-12-19T19:25:05Z"},
			[]string{"signature of its package list expired", "not kept by a time service yet", "correct it first"}, []string{"clock looks wrong", "may be ahead"}},
		{"transport for long", updates.RepoCheck{ID: "basalt", Basalt: true, Cause: updates.CauseTransport, FailingSince: "2026-12-27T08:00:00Z"},
			[]string{"has not answered with its package list for 2 days", "sign-in page"}, nil},
		{"other", updates.RepoCheck{ID: "basalt", Basalt: true, Cause: updates.CauseOther, Detail: "Status code: 404 for http://x/repodata/repomd.xml"},
			[]string{"could not be checked", "For basalt, dnf said: Status code: 404"}, nil},
	}
	for _, c := range cases {
		st := checkState(updates.CheckFailed, true, c.repo)
		p := FromUpdatesCheck("daemon", st)
		if p == nil {
			t.Fatalf("%s: no report", c.name)
		}
		all := p.Title + " | " + p.Report
		for _, w := range c.want {
			if !strings.Contains(all, w) {
				t.Errorf("%s: %q missing in %q", c.name, w, all)
			}
		}
		for _, w := range c.not {
			if strings.Contains(all, w) {
				t.Errorf("%s: %q must not be in %q", c.name, w, all)
			}
		}
		if len(p.Actions) != 0 || p.Kind != UpdatesCheckKind || !strings.HasPrefix(p.Key, "updates-check:basalt") {
			t.Errorf("%s: kind %s key %s actions %d", c.name, p.Kind, p.Key, len(p.Actions))
		}
		if !titles.Known(p.Title) {
			t.Errorf("%s: the title is not in internal/titles: %q", c.name, p.Title)
		}
		if !titles.KnownReport(p.Report) {
			t.Errorf("%s: a sentence of the report is not in internal/titles: %q", c.name, p.Report)
		}
		if !strings.Contains(strings.Join(p.Evidence, "\n"), "cause: "+c.repo.Cause) {
			t.Errorf("%s: evidence %v", c.name, p.Evidence)
		}
	}
	// Nothing to report: a check that worked, or a short outage.
	if FromUpdatesCheck("daemon", checkState(updates.CheckOK, false)) != nil {
		t.Fatal("a good check made a report")
	}
	if FromUpdatesCheck("daemon", checkState(updates.CheckOffline, false, updates.RepoCheck{ID: "basalt", Cause: updates.CauseUnreachable})) != nil {
		t.Fatal("a short outage made a report")
	}
	// The key follows the failed repositories and their causes only.
	a := UpdatesCheckKey(checkState(updates.CheckFailed, true, updates.RepoCheck{ID: "basalt", Basalt: true, Cause: updates.CauseSignatureExpired}))
	b := UpdatesCheckKey(checkState(updates.CheckFailed, true, updates.RepoCheck{ID: "basalt", Basalt: true, Cause: updates.CauseSignatureExpired, LastOK: "x"}))
	d := UpdatesCheckKey(checkState(updates.CheckFailed, true, updates.RepoCheck{ID: "basalt", Basalt: true, Cause: updates.CauseSignatureMismatch}))
	if a != b || a == d || a != "updates-check:basalt=signature_expired" {
		t.Fatalf("keys %q %q %q", a, b, d)
	}
}

// A source the person added is never in the report (agents read it with
// basalt_proposal) and never changes its key; dnf's words are scrubbed.
func TestUpdatesCheckReportKeepsThirdPartyOut(t *testing.T) {
	vendor := updates.RepoCheck{ID: "vendor-private", Cause: updates.CauseSignatureMismatch,
		Detail: `Status code: 403 for https://user:s3cret@vendor.example/repo?token=abc`}
	basalt := updates.RepoCheck{ID: "basalt", Basalt: true, Cause: updates.CauseSignatureExpired, ExpiredAt: "2026-12-19T19:25:05Z",
		Detail: "signature is not alive https://obpkg.org/basalt/repomd.xml?x=1"}
	// Only the vendor fails: nothing to report.
	if p := FromUpdatesCheck("daemon", checkState(updates.CheckFailed, false, vendor)); p != nil {
		t.Fatalf("a report for a source the person added: %+v", p)
	}
	st := checkState(updates.CheckFailed, true, basalt, vendor)
	p := FromUpdatesCheck("daemon", st)
	all := p.Title + p.Report + strings.Join(p.Evidence, "\n")
	for _, bad := range []string{"vendor", "s3cret", "token", "x=1"} {
		if strings.Contains(all, bad) {
			t.Fatalf("%q in the report: %s", bad, all)
		}
	}
	// The vendor flapping does not change the key.
	if UpdatesCheckKey(st) != UpdatesCheckKey(checkState(updates.CheckFailed, true, basalt)) {
		t.Fatal("the key follows a source the person added")
	}
	// A passing failure of a system repository does not change it either.
	tr := updates.RepoCheck{ID: "updates", Fedora: true, Cause: updates.CauseTransport, FailCount: -1}
	if UpdatesCheckKey(checkState(updates.CheckFailed, true, basalt, tr)) != UpdatesCheckKey(checkState(updates.CheckFailed, true, basalt)) {
		t.Fatal("the key follows a passing failure")
	}
	// Every repository (the list could not be read): no file name of
	// another publisher.
	all2 := FromUpdatesCheck("daemon", checkState(updates.CheckFailed, true, updates.RepoCheck{ID: updates.AllRepos, Cause: updates.CauseConfig,
		FailingSince: "2026-12-27T08:00:00Z", Detail: `Error in configuration file "/etc/yum.repos.d/vendor-private.repo"`}))
	if all2 == nil || strings.Contains(all2.Report+strings.Join(all2.Evidence, " "), "vendor-private") || !strings.Contains(all2.Report, "repository definitions") {
		t.Fatalf("every repository: %+v", all2)
	}
}

// A report is closed only when every repository it names was checked and
// worked: a check with no connection leaves it open.
func TestUpdatesCheckResolved(t *testing.T) {
	ids := []string{"basalt"}
	off := updates.CheckState{State: updates.CheckOffline, Repos: []updates.RepoCheck{{ID: "basalt", Cause: updates.CauseUnreachable}, {ID: "fedora", OK: true}}}
	if UpdatesCheckResolved(off, ids) {
		t.Fatal("an offline check closed the report")
	}
	ok := updates.CheckState{State: updates.CheckOK, Repos: []updates.RepoCheck{{ID: "basalt", OK: true}}}
	if !UpdatesCheckResolved(ok, ids) {
		t.Fatal("a good check did not close it")
	}
	// basalt works, a source the person added does not: closed.
	mixed := updates.CheckState{State: updates.CheckFailed, Repos: []updates.RepoCheck{{ID: "basalt", OK: true}, {ID: "vendor", Cause: updates.CauseSignatureMismatch}}}
	if !UpdatesCheckResolved(mixed, ids) {
		t.Fatal("a source the person added kept the report open")
	}
	for _, st := range []string{updates.CheckRunning, updates.CheckIncomplete} {
		if UpdatesCheckResolved(updates.CheckState{State: st, Repos: ok.Repos}, ids) {
			t.Fatalf("%s closed the report", st)
		}
	}
}
