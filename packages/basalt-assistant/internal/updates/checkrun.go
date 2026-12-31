package updates

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/runner"
)

// The time a check may take. The unit's limit (TimeoutStartSec=15min in
// basalt-updates-check.service) holds the wait for the clock (ClockWait),
// the repository list, every repository run (CheckBudget) and the query of
// the cached lists after them, with room to spare. Each repository run is
// stopped at RepoLimit; dnf itself gives up on a server that sends nothing
// after four tries of action.CheckDNFTimeout seconds (80 s; with dnf's
// default of 30 seconds, 120 s per repository, six of them more than the
// unit's former limit of 10 minutes, measured with dnf 5.4).
const (
	ClockWait   = 90 * time.Second
	ListLimit   = 60 * time.Second
	RepoLimit   = 100 * time.Second
	CheckBudget = 9 * time.Minute
)

// RunFunc runs argv with a deadline (runner.Bounded; tests replace it).
type RunFunc func(ctx context.Context, limit time.Duration, argv ...string) runner.Result

// CheckOpts is what a check needs.
type CheckOpts struct {
	Prev   CheckState
	Run    RunFunc
	Now    func() time.Time
	Synced func() bool
	// RepoArgv is the command for one repository (the update.check
	// action's own command, action.go); AllArgv the one for every
	// repository at once with the ids to leave out.
	RepoArgv func(id string) ([]string, error)
	AllArgv  func(exclude []string) []string
	// Write records the "running" state before anything runs, so that a
	// check that is killed leaves "running" (read as "did not finish"),
	// never the previous outcome.
	Write func(CheckState)
	// Budget and RepoLimit default to CheckBudget and RepoLimit.
	Budget, RepoLimit time.Duration
}

// RunCheck is update.check: the enabled repositories one at a time, each
// with a deadline, within the budget. When ctx ends (the unit is stopped)
// the repositories not checked yet count as not answering in time and the
// outcome is "incomplete". Output returns what dnf said about the
// system's own repositories, addresses scrubbed, for the audit record.
func RunCheck(ctx context.Context, o CheckOpts) (CheckState, string) {
	if o.Budget <= 0 {
		o.Budget = CheckBudget
	}
	if o.RepoLimit <= 0 {
		o.RepoLimit = RepoLimit
	}
	start := o.Now()
	running := o.Prev
	running.State, running.Notice = CheckRunning, false
	running.At = start.UTC().Format(time.RFC3339)
	running.Clock = Clock{Now: running.At, Synced: o.Synced()}
	if o.Write != nil {
		o.Write(running)
	}
	var log strings.Builder
	list := o.Run(ctx, ListLimit, "dnf", "repo", "list", "--json")
	repos, skipped, err := ParseRepoList(list.Out)
	if err == nil && !list.OK() {
		err = fmt.Errorf("dnf repo list: exit %d", list.Code)
	}
	var at []Attempt
	listErr := ""
	if err != nil || len(repos) == 0 {
		listErr = "the list of enabled repositories could not be read"
		if l := failureDetail(list.Out); l != "" {
			listErr += ": " + ScrubURLs(l)
		}
		at = fallback(ctx, o, start, &log)
	} else {
		for _, r := range repos {
			left := o.Budget - o.Now().Sub(start)
			if ctx.Err() != nil || left < 5*time.Second {
				at = append(at, Attempt{Repo: r, TimedOut: true})
				continue
			}
			argv, err := o.RepoArgv(r.ID)
			if err != nil {
				skipped++
				continue
			}
			res := o.Run(ctx, min(o.RepoLimit, left), argv...)
			a := Attempt{Repo: r, OK: res.OK(), Out: res.Out, TimedOut: res.Err == runner.ErrDeadline}
			at = append(at, a)
			if !a.OK && (BasaltRepo(r.ID) || fedoraRepo(r.ID)) {
				fmt.Fprintf(&log, "== %s (exit %d)\n%s\n", r.ID, res.Code, ScrubURLs(strings.TrimSpace(res.Out)))
			}
		}
	}
	st := Evaluate(at, o.Prev, o.Now(), o.Synced())
	st.Skipped, st.ListError = skipped, listErr
	if skipped > 0 && st.State == CheckOK {
		// Not every enabled repository was checked: never "ok".
		st.State = CheckOffline
	}
	if ctx.Err() != nil {
		st.State, st.Notice = CheckIncomplete, false
	}
	return st, log.String()
}

// reForRepo: the repository dnf names in "Failed to download metadata
// (...) for repository "ID": reason".
var reForRepo = regexp.MustCompile(`for repository "([^"]+)"`)

// fallback checks every repository at once when their list cannot be read
// (a malformed repository file of another publisher can make
// `dnf repo list` fail): with skip_if_unavailable=0, dnf stops at the
// first repository that fails and names it; it is left out and the run
// repeated, until a run works or names nothing. A run that fails without
// naming a repository is one failure of every repository ("*").
func fallback(ctx context.Context, o CheckOpts, start time.Time, log *strings.Builder) []Attempt {
	var at []Attempt
	var exclude []string
	for i := 0; i < 12; i++ {
		left := o.Budget - o.Now().Sub(start)
		if ctx.Err() != nil || left < 5*time.Second {
			at = append(at, Attempt{Repo: Repo{ID: AllRepos, Name: "every enabled repository"}, TimedOut: true})
			return at
		}
		res := o.Run(ctx, min(o.RepoLimit*3, left), o.AllArgv(exclude)...)
		if res.OK() {
			return at
		}
		m := reForRepo.FindStringSubmatch(res.Out)
		if m == nil || res.Err == runner.ErrDeadline {
			at = append(at, Attempt{Repo: Repo{ID: AllRepos, Name: "every enabled repository"}, Out: res.Out, TimedOut: res.Err == runner.ErrDeadline})
			// Not dnf's words: they name another publisher's file, and
			// the audit log is readable by agents.
			fmt.Fprintf(log, "== every repository (exit %d): %s\n", res.Code, ParseFailure(res.Out).Cause)
			return at
		}
		id := m[1]
		if !ValidRepoID(id) {
			id = "unnamed"
		}
		at = append(at, Attempt{Repo: Repo{ID: id}, Out: res.Out})
		if BasaltRepo(id) || fedoraRepo(id) {
			fmt.Fprintf(log, "== %s (exit %d)\n%s\n", id, res.Code, ScrubURLs(strings.TrimSpace(res.Out)))
		}
		exclude = append(exclude, id)
	}
	return at
}

// AllRepos is the id of "every repository" when a run over all of them
// failed without naming one: it counts as the system's own.
const AllRepos = "*"
