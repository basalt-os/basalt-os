package updates

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/runner"
)

// fakeClock moves forward by the limit of each stopped run.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func fixtureOut(t *testing.T, name string) string {
	out, _ := fixture(t, name)
	return out
}

func repoListJSON(ids ...string) string {
	var rs []Repo
	for _, id := range ids {
		rs = append(rs, Repo{ID: id, Name: id})
	}
	b, _ := json.Marshal(rs)
	return string(b)
}

// checkOpts is a check over a fake dnf: answers maps a repository id to
// a fixture, "hole" to a run stopped at its deadline.
func checkOpts(t *testing.T, clk *fakeClock, list string, answers map[string]string, writes *[]CheckState) CheckOpts {
	return CheckOpts{
		Now: clk.now, Synced: func() bool { return true },
		Run: func(ctx context.Context, limit time.Duration, argv ...string) runner.Result {
			if ctx.Err() != nil {
				return runner.Result{Code: -1, Err: runner.ErrDeadline}
			}
			if strings.Join(argv[:3], " ") == "dnf repo list" {
				return runner.Result{Out: list}
			}
			id := strings.TrimPrefix(argv[4], "--repo=")
			switch a := answers[id]; a {
			case "":
				clk.add(2 * time.Second)
				return runner.Result{Out: fixtureOut(t, "good-basalt.txt")}
			case "hole":
				clk.add(limit)
				return runner.Result{Out: "Updating and loading repositories:", Code: -1, Err: runner.ErrDeadline}
			default:
				clk.add(time.Second)
				return runner.Result{Out: fixtureOut(t, a), Code: 1}
			}
		},
		RepoArgv: func(id string) ([]string, error) {
			return []string{"dnf", "-y", "makecache", "--refresh", "--repo=" + id}, nil
		},
		AllArgv: func(ex []string) []string { return append([]string{"dnf", "-y", "makecache", "--refresh"}, ex...) },
		Write:   func(c CheckState) { *writes = append(*writes, c) },
	}
}

// A silent server never holds the check past its budget: every
// repository gets at most RepoLimit, the ones the budget cannot hold are
// "timeout", and the outcome is written. "running" is written before
// anything runs, so that a check killed from outside never leaves the
// previous "ok" behind.
func TestRunCheckBlackHole(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 12, 29, 20, 0, 0, 0, time.UTC)}
	var writes []CheckState
	prev := CheckState{State: CheckOK, LastOK: "2026-12-29T08:00:00Z", Repos: []RepoCheck{{ID: "basalt", OK: true}}}
	ids := []string{"basalt", "basalt-testing", "basalt-tools", "fedora", "fedora-cisco-openh264", "updates"}
	answers := map[string]string{}
	for _, id := range ids {
		answers[id] = "hole"
	}
	o := checkOpts(t, clk, repoListJSON(ids...), answers, &writes)
	o.Prev = prev
	st, _ := RunCheck(context.Background(), o)
	if len(writes) != 1 || writes[0].State != CheckRunning || writes[0].At != "2026-12-29T20:00:00Z" {
		t.Fatalf("running state first: %+v", writes)
	}
	if took := clk.now().Sub(time.Date(2026, 12, 29, 20, 0, 0, 0, time.UTC)); took > CheckBudget {
		t.Fatalf("the check took %s, more than its budget %s", took, CheckBudget)
	}
	if st.State != CheckOffline || st.Notice || len(st.Failed()) != len(ids) {
		t.Fatalf("outcome: %+v", st)
	}
	for _, r := range st.Repos {
		if r.Cause != CauseTimeout || r.Detail != "the repository did not answer in time" {
			t.Fatalf("%s: cause %s, detail %q (dnf's banner is no reason)", r.ID, r.Cause, r.Detail)
		}
	}
	// 9 minutes of budget, 100 s per repository: five ran, the sixth was
	// never started.
	if CheckBudget+ClockWait+ListLimit+2*time.Minute > 15*time.Minute {
		t.Fatal("the budget does not fit the unit's limit of 15 minutes")
	}
}

// The unit stops the check (SIGTERM): what is known is kept, the rest is
// "timeout", and the outcome is "incomplete", never the previous one.
func TestRunCheckStopped(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 12, 29, 20, 0, 0, 0, time.UTC)}
	var writes []CheckState
	ctx, cancel := context.WithCancel(context.Background())
	o := checkOpts(t, clk, repoListJSON("basalt", "fedora", "updates"), map[string]string{}, &writes)
	inner := o.Run
	n := 0
	o.Run = func(c context.Context, limit time.Duration, argv ...string) runner.Result {
		r := inner(c, limit, argv...)
		if n++; n == 2 { // the list, then basalt: stop now
			cancel()
		}
		return r
	}
	o.Prev = CheckState{State: CheckOK, LastOK: "2026-12-29T08:00:00Z"}
	st, _ := RunCheck(ctx, o)
	if st.State != CheckIncomplete || st.Notice {
		t.Fatalf("stopped: %+v", st)
	}
	kept := false
	for _, r := range st.Repos {
		kept = kept || (r.ID == "basalt" && r.OK)
	}
	if !kept {
		t.Fatalf("what was checked is kept: %+v", st.Repos)
	}
	timedOut := 0
	for _, r := range st.Repos {
		if r.Cause == CauseTimeout {
			timedOut++
		}
	}
	if timedOut != 2 {
		t.Fatalf("the rest is timeout: %+v", st.Repos)
	}
}

// Ids the check does not run dnf with are counted: the outcome is never
// "ok" while some enabled repositories were not checked.
func TestRunCheckSkippedIds(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 12, 29, 20, 0, 0, 0, time.UTC)}
	var writes []CheckState
	o := checkOpts(t, clk, `[{"id":"basalt"},{"id":"--weird"},{"id":"a*b"}]`, map[string]string{}, &writes)
	st, _ := RunCheck(context.Background(), o)
	if st.Skipped != 2 || st.State == CheckOK || st.Notice {
		t.Fatalf("skipped: %+v", st)
	}
}

// The list of repositories cannot be read: every repository at once with
// skip_if_unavailable=0 on each, leaving out the one dnf names, until a
// run works (real dnf 5.4 outputs of that loop). A Basalt repository named
// there is told as from the normal path. A malformed repository file (dnf
// refuses everything and names no repository) is a failure of every
// repository. Before, the single attempt was called "all", neither
// Basalt's nor Fedora's, so nothing was ever told.
func TestRunCheckFallback(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 12, 29, 20, 0, 0, 0, time.UTC)}
	var writes []CheckState
	o := checkOpts(t, clk, fixtureOut(t, "malformed-repo-list.txt"), nil, &writes)
	runs := []string{"fallback-glob-1.txt", "fallback-glob-3.txt"}
	var excluded [][]string
	o.Run = func(ctx context.Context, limit time.Duration, argv ...string) runner.Result {
		if strings.Join(argv[:3], " ") == "dnf repo list" {
			return runner.Result{Out: fixtureOut(t, "malformed-repo-list.txt"), Code: 1}
		}
		excluded = append(excluded, argv[4:])
		f := runs[0]
		runs = runs[1:]
		out, ok := fixture(t, f)
		if ok {
			return runner.Result{Out: out}
		}
		return runner.Result{Out: out, Code: 1}
	}
	st, log := RunCheck(context.Background(), o)
	if !strings.Contains(st.ListError, "could not be read") || len(st.Failed()) != 1 || st.Failed()[0].ID != "zz-other" {
		t.Fatalf("fallback: %+v", st)
	}
	if len(excluded) != 2 || len(excluded[1]) != 1 || excluded[1][0] != "zz-other" {
		t.Fatalf("excluded: %v", excluded)
	}
	if strings.Contains(log, "zz-other") {
		t.Fatal("a source the person added is in the audit output")
	}
	// A Basalt repository with an expired signature, named by the
	// fallback: told.
	runs2 := []string{"expired-basalt.txt", "good-basalt.txt"}
	o.Run = func(ctx context.Context, limit time.Duration, argv ...string) runner.Result {
		if strings.Join(argv[:3], " ") == "dnf repo list" {
			return runner.Result{Code: 1, Out: "x"}
		}
		out, ok := fixture(t, runs2[0])
		runs2 = runs2[1:]
		if ok {
			return runner.Result{Out: out}
		}
		return runner.Result{Out: out, Code: 1}
	}
	st, _ = RunCheck(context.Background(), o)
	if !st.Notice || st.Failed()[0].ID != "basalt" || st.Failed()[0].Cause != CauseSignatureExpired {
		t.Fatalf("fallback, basalt expired: %+v", st)
	}
	// A malformed repository file: every repository, config, shown.
	o.Run = func(ctx context.Context, limit time.Duration, argv ...string) runner.Result {
		return runner.Result{Out: fixtureOut(t, "malformed-makecache.txt"), Code: 1}
	}
	st, log = RunCheck(context.Background(), o)
	if r := st.Failed(); len(r) != 1 || r[0].ID != AllRepos || r[0].Cause != CauseConfig || st.State != CheckFailed {
		t.Fatalf("malformed: %+v", st)
	}
	// The audit output never names the other publisher's file (the VM
	// showed it there).
	if strings.Contains(log, "broken-vendor") || !strings.Contains(log, "config") {
		t.Fatalf("audit output: %q", log)
	}
}

// A "running" check that has not written its outcome for longer than
// RunningStale did not finish: the report says "incomplete".
func TestStaleRunningIsIncomplete(t *testing.T) {
	now := time.Date(2026, 12, 29, 20, 0, 0, 0, time.UTC)
	r := effectiveCheck(&CheckState{State: CheckRunning, At: "2026-12-29T19:59:00Z"}, now)
	if r.State != CheckRunning {
		t.Fatalf("fresh: %s", r.State)
	}
	r = effectiveCheck(&CheckState{State: CheckRunning, At: "2026-12-29T19:30:00Z", Notice: true}, now)
	if r.State != CheckIncomplete || r.Notice {
		t.Fatalf("stale: %+v", r)
	}
}

// Two writers at once (the unit and an administrator's `sudo basalt
// updates check`) never share a temporary file and never leave a broken
// file; a second check is refused while one runs.
func TestCacheWritesAreLocked(t *testing.T) {
	dir := t.TempDir()
	s := Sys{CachePath: filepath.Join(dir, "updates.json")}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_ = WriteCheck(s, CheckState{State: CheckOK, At: time.Unix(int64(i), 0).UTC().Format(time.RFC3339)})
		}(i)
	}
	wg.Wait()
	b, err := os.ReadFile(s.CachePath)
	if err != nil {
		t.Fatal(err)
	}
	var c Cache
	if err := json.Unmarshal(b, &c); err != nil || c.Check == nil {
		t.Fatalf("broken cache: %v %s", err, b)
	}
	left, _ := filepath.Glob(filepath.Join(dir, ".updates-*.tmp"))
	if len(left) != 0 {
		t.Fatalf("temporary files left: %v", left)
	}
	unlock, err := LockCheck(s)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := LockCheck(s); err == nil {
		t.Fatal("a second check ran beside the first")
	}
	unlock()
	if u, err := LockCheck(s); err != nil {
		t.Fatal(err)
	} else {
		u()
	}
}
