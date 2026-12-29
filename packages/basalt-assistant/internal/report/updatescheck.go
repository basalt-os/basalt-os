package report

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/proposal"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/updates"
)

// UpdatesCheckUnit is the unit Settings and the daily timer start to
// check for updates (basalt updates check). When it fails, its own record
// (the per repository outcome in the updates report) says why: the
// daemon never files the generic "stopped: cause unknown" unit report
// for it, but this report, in plain words.
const UpdatesCheckUnit = "basalt-updates-check.service"

// UpdatesCheckKind is the kind of that report.
const UpdatesCheckKind = "updates"

// ShellFeatureUpdatesCheck is the file basalt-shell's package installs
// when its desktop shows this report as a notification itself (and
// withdraws it). Without it the daemon has basalt-notify show it.
var ShellFeatureUpdatesCheck = "/usr/share/basalt-shell/features/update-check"

// ShellShowsUpdatesCheck reports that file (tests replace it).
var ShellShowsUpdatesCheck = func() bool {
	_, err := os.Stat(ShellFeatureUpdatesCheck)
	return err == nil
}

// Reported is what a report is about: the system's own repositories
// (Basalt's and Fedora's) that could not be checked for a lasting reason.
// A source the person added is never in it: it shows on the Updates page,
// for the person; the report is readable by agents (basalt_proposal).
func Reported(c updates.CheckState) []updates.RepoCheck {
	if !c.Notice {
		return nil
	}
	var out []updates.RepoCheck
	for _, r := range c.Failed() {
		if r.System() && r.Lasting {
			out = append(out, r)
		}
	}
	return out
}

// UpdatesCheckKey is the report's dedup key for a check outcome: the
// system's repositories it is about and their causes ("" when there is
// nothing to report). Sources the person added, and repositories that
// only fail for a passing reason, do not change it.
func UpdatesCheckKey(c updates.CheckState) string {
	rs := Reported(c)
	if len(rs) == 0 {
		return ""
	}
	var parts []string
	for _, r := range rs {
		parts = append(parts, r.ID+"="+r.Cause)
	}
	sort.Strings(parts)
	return "updates-check:" + strings.Join(parts, ",")
}

// UpdatesCheckResolved reports whether the outcome c closes a report about
// the repositories ids: every one of them was checked and worked. A check
// that could not reach them (no connection) leaves the report open.
func UpdatesCheckResolved(c updates.CheckState, ids []string) bool {
	if c.State == updates.CheckRunning || c.State == updates.CheckIncomplete || c.State == updates.CheckNever {
		return false
	}
	ok := map[string]bool{}
	for _, r := range c.Repos {
		ok[r.ID] = r.OK
	}
	for _, id := range ids {
		if !ok[id] {
			return false
		}
	}
	return len(ids) > 0
}

// ReportedRepos are the repositories a report names (its evidence lines
// "repository: ID").
func ReportedRepos(p *proposal.Proposal) []string {
	var ids []string
	for _, e := range p.Evidence {
		if id, ok := strings.CutPrefix(e, "repository: "); ok {
			ids = append(ids, id)
		}
	}
	return ids
}

// repoName: how a report names a repository ("*" is every repository,
// when their list could not be read).
func repoName(id string) string {
	if id == updates.AllRepos {
		return "the software sources"
	}
	return id
}

// day formats a time of the check for the report.
func day(s string) string {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return s
	}
	return t.UTC().Format("2006-01-02 15:04 UTC")
}

// FromUpdatesCheck is the report for a check that could not check some of
// the repositories (nil when there is nothing to report). It changes
// nothing.
func FromUpdatesCheck(source string, c updates.CheckState) *proposal.Proposal {
	key := UpdatesCheckKey(c)
	failed := Reported(c)
	if key == "" || len(failed) == 0 {
		return nil
	}
	// The one the report is about: the first failed repository (Basalt's
	// own come first, updates.Evaluate).
	r := failed[0]
	var ids []string
	for _, f := range failed {
		ids = append(ids, repoName(f.ID))
	}
	names := strings.Join(ids, ", ")
	p := base(source, UpdatesCheckKind, "update.check", key)
	switch r.Cause {
	case updates.CauseSignatureExpired:
		p.Title = "Updates from " + names + " could not be checked: the signature of its package list expired"
		if r.Clock == updates.ClockAhead {
			p.Title = "Updates from " + names + " could not be checked: this computer's clock looks wrong"
		}
	case updates.CauseSignatureNotYetValid, updates.CauseClock:
		p.Title = "Updates from " + names + " could not be checked: this computer's clock looks wrong"
		if r.Clock == "" {
			p.Title = "Updates from " + names + " could not be checked"
		}
	case updates.CauseSignatureMismatch:
		p.Title = "Updates from " + names + " could not be checked: its package list does not match its signing key"
	case updates.CauseUnreachable, updates.CauseTimeout:
		p.Title = fmt.Sprintf("Updates from %s could not be checked: it has not been reachable for %d days", names, outageDays(r, c))
	default:
		p.Title = "Updates from " + names + " could not be checked"
	}

	now := day(c.Clock.Now)
	var s []string
	s = append(s, fmt.Sprintf("The last check for updates, on %s, could not check %s, so this computer may not be up to date.", day(c.At), names))
	switch r.Cause {
	case updates.CauseSignatureExpired:
		if r.Clock == updates.ClockAhead {
			s = append(s, fmt.Sprintf("The signature of the package list of %s expired on %s, and this computer's clock, which no time service keeps, may be ahead: it says %s.", r.ID, day(r.ExpiredAt), now))
		} else {
			if r.ClockUnsynced {
				s = append(s, fmt.Sprintf("The signature of the package list of %s expired on %s, so the repository has not been signed again yet and its updates are not used until it is.", r.ID, day(r.ExpiredAt)))
				s = append(s, "This computer's clock is not kept by a time service yet: if its date is wrong, correct it first.")
			} else {
				s = append(s, fmt.Sprintf("The signature of the package list of %s expired on %s and this computer's clock is kept by a time service, so the repository has not been signed again yet: its updates are not used until it is.", r.ID, day(r.ExpiredAt)))
			}
		}
	case updates.CauseSignatureNotYetValid:
		when := r.ValidFrom
		if r.SignedAt != "" {
			when = r.SignedAt
		}
		s = append(s, fmt.Sprintf("The package list of %s was signed on %s, later than the date on this computer (%s): the clock of this computer is probably behind.", r.ID, day(when), now))
	case updates.CauseClock:
		switch r.Clock {
		case updates.ClockBehind:
			s = append(s, fmt.Sprintf("The secure connection to %s failed because its certificate is not valid yet at the date on this computer (%s): the clock is probably behind.", r.ID, now))
		case updates.ClockAhead:
			s = append(s, fmt.Sprintf("The secure connection to %s failed because its certificate looks expired at the date on this computer (%s): the clock is probably ahead.", r.ID, now))
		default:
			s = append(s, fmt.Sprintf("The secure connection to %s failed on its certificate's dates.", r.ID))
		}
	case updates.CauseSignatureMismatch:
		s = append(s, fmt.Sprintf("The package list of %s does not match the signing key this computer trusts for it, so it was not used.", r.ID))
		s = append(s, "This can be a damaged download or a mirror that serves other content; if it keeps happening, someone may have changed the list on its way, and no update from it is installed while it does not match.")
	case updates.CauseUnreachable:
		s = append(s, fmt.Sprintf("The repository %s could not be reached for %d days.", repoName(r.ID), outageDays(r, c)))
	case updates.CauseTimeout:
		s = append(s, fmt.Sprintf("The repository %s has not answered in time for %d days.", repoName(r.ID), outageDays(r, c)))
	case updates.CauseTransport:
		s = append(s, fmt.Sprintf("The repository %s has not answered with its package list for %d days: a server error, a network sign-in page or a certificate for another name answered instead.", repoName(r.ID), outageDays(r, c)))
	case updates.CauseConfig:
		s = append(s, fmt.Sprintf("The repository definitions on this computer could not be read for %d days.", outageDays(r, c)))
	default:
		if r.Detail != "" && r.ID != updates.AllRepos {
			s = append(s, fmt.Sprintf("For %s, dnf said: %s.", repoName(r.ID), strings.TrimSuffix(updates.ScrubURLs(r.Detail), ".")))
		}
	}
	if r.ID == updates.AllRepos {
		// No repository named.
	} else if r.LastOK != "" {
		s = append(s, fmt.Sprintf("The repository %s last worked on %s.", r.ID, day(r.LastOK)))
	} else {
		s = append(s, fmt.Sprintf("The repository %s has not worked on this computer yet.", r.ID))
	}
	if r.Clock != "" {
		s = append(s, "Check the date and time (Settings, Date and time), then check for updates again.")
	} else {
		s = append(s, "Check for updates again later (Settings, Updates and channels).")
		s = append(s, "If it keeps failing, look for news at https://basalt-os.org.")
	}
	for _, x := range c.Repos {
		if x.OK {
			s = append(s, "Updates from the other repositories still arrive.")
			break
		}
	}
	s = append(s, "Nothing will be changed by this report.")
	p.Report = strings.Join(s, " ")
	for _, f := range failed {
		p.Evidence = append(p.Evidence, "repository: "+f.ID, "cause: "+f.Cause)
		if f.Clock != "" {
			p.Evidence = append(p.Evidence, "clock: "+f.Clock)
		}
		// dnf's words, addresses scrubbed; for "every repository" (the
		// list could not be read) they name another publisher's file, so
		// only the cause is kept.
		if f.Detail != "" && f.ID != updates.AllRepos {
			p.Evidence = append(p.Evidence, "dnf: "+updates.ScrubURLs(f.Detail))
		}
	}
	p.Evidence = append(p.Evidence, fmt.Sprintf("clock synchronized: %t", c.Clock.Synced))
	if c.Notice {
		p.Severity = 2
	} else {
		p.Severity = 1
	}
	return finish(p)
}

// outageDays: whole days since the first failed check of the current run
// of failures (never since the repository last worked: a computer that was
// switched off was not failing).
func outageDays(r updates.RepoCheck, c updates.CheckState) int {
	now, err := time.Parse(time.RFC3339, c.At)
	if err != nil {
		return 0
	}
	return updates.OutageDays(r, now)
}
