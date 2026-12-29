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
	c.Repos = append(c.Repos, failed...)
	c.Repos = append(c.Repos, updates.RepoCheck{ID: "fedora", OK: true, LastOK: "2026-12-29T19:30:00Z"})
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
		{"unreachable for long", updates.RepoCheck{ID: "basalt", Basalt: true, Cause: updates.CauseUnreachable, LastOK: "2026-12-20T19:00:00Z"},
			[]string{"not been reachable for 9 days", "could not be reached for 9 days"}, nil},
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
	a := UpdatesCheckKey(checkState(updates.CheckFailed, true, updates.RepoCheck{ID: "basalt", Cause: updates.CauseSignatureExpired}))
	b := UpdatesCheckKey(checkState(updates.CheckFailed, true, updates.RepoCheck{ID: "basalt", Cause: updates.CauseSignatureExpired, LastOK: "x"}))
	d := UpdatesCheckKey(checkState(updates.CheckFailed, true, updates.RepoCheck{ID: "basalt", Cause: updates.CauseSignatureMismatch}))
	if a != b || a == d || a != "updates-check:basalt=signature_expired" {
		t.Fatalf("keys %q %q %q", a, b, d)
	}
}
