package engine

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/audit"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/config"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/decide"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/diag"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/journal"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/proposal"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/report"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/runner"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/updates"
)

const checkUnit = "basalt-updates-check.service"

func checkEngine(t *testing.T) (*Engine, proposal.Store, string) {
	dir := t.TempDir()
	show := "Id=" + checkUnit + "\nLoadState=loaded\nActiveState=failed\nSubState=failed\nResult=exit-code" +
		"\nExecMainCode=1\nExecMainStatus=1\nNRestarts=0\nFragmentPath=/usr/lib/systemd/system/" + checkUnit + "\n"
	fake := &runner.Fake{Default: &runner.Result{}, Prefixes: map[string]runner.Result{
		"systemctl show --timestamp=unix": {Out: show},
	}}
	al := audit.New(dir+"/audit.jsonl", "basalt-assistantd")
	al.Journal = false
	layer := decide.NewRules(al, nil)
	env := &diag.Env{R: fake, Confined: true, Now: time.Now, Decide: layer, SnapshotDir: dir,
		Glob: func(string) []string { return nil }, Label: func(string) string { return "" },
		Statfs:   func(p string) (diag.FSStat, error) { return diag.FSStat{Total: 100, Free: 90}, nil },
		ReadFile: func(string) ([]byte, error) { return nil, io.EOF }, HistoryPath: dir + "/h.jsonl"}
	cfg := config.Defaults()
	cfg.StateDir, cfg.MaxPerHour, cfg.AVCSettle, cfg.UnitSettle = dir, 20, time.Hour, time.Hour
	st := proposal.Store{Dir: dir + "/proposals"}
	return New(cfg, env, st, al, layer, io.Discard), st, dir
}

// writeCheck writes the updates report the check leaves (the cache).
func writeCheck(t *testing.T, dir string, c updates.CheckState) {
	t.Helper()
	b, _ := json.Marshal(updates.Cache{Checked: "2026-12-28T10:00:00Z", Updates: []updates.Update{}, Check: &c})
	if err := os.WriteFile(filepath.Join(dir, "updates.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func failCheck(g *Engine) {
	g.onEntry(journal.Entry{PID: 1, Unit: checkUnit, MessageID: journal.MsgUnitFailed, Message: checkUnit + ": Failed with result 'exit-code'."})
	g.flush()
}

func pendingOf(t *testing.T, st proposal.Store) []*proposal.Proposal {
	ps, err := st.List(proposal.Pending)
	if err != nil {
		t.Fatal(err)
	}
	return ps
}

// A failed check is reported from its own outcome, once, and closed by a
// check that works; never "stopped: cause unknown".
func TestUpdatesCheckReportedFromItsOutcome(t *testing.T) {
	g, st, dir := checkEngine(t)
	expired := updates.CheckState{At: "2026-12-29T19:30:00Z", State: updates.CheckFailed, Notice: true,
		Clock: updates.Clock{Now: "2026-12-29T19:30:00Z", Synced: true},
		Repos: []updates.RepoCheck{{ID: "basalt", Basalt: true, Cause: updates.CauseSignatureExpired, ExpiredAt: "2026-12-19T19:25:05Z",
			LastOK: "2026-12-28T10:00:00Z"}, {ID: "fedora", OK: true}}}
	writeCheck(t, dir, expired)
	failCheck(g)
	failCheck(g) // the timer, then Settings: the same outcome
	ps := pendingOf(t, st)
	if len(ps) != 1 {
		t.Fatalf("%d proposals, want 1", len(ps))
	}
	p := ps[0]
	if p.Kind != report.UpdatesCheckKind || p.Subject != "update.check" || strings.Contains(p.Title, "cause unknown") ||
		!strings.Contains(p.Title, "signature of its package list expired") || len(p.Actions) != 0 {
		t.Fatalf("report: %+v", p)
	}
	// The desktop shows the notification itself: the decision is "list
	// only" (no second notification from basalt-notify).
	rs, _ := audit.Tail(dir+"/audit.jsonl", 0)
	notified := false
	for _, r := range rs {
		var d struct {
			Notify bool `json:"notify"`
		}
		_ = json.Unmarshal(r.Data, &d)
		if r.Type == "finding" && d.Notify {
			notified = true
		}
	}
	if notified {
		t.Fatal("basalt-notify was asked to notify too")
	}
	// Another cause: the old report no longer says it.
	mismatch := expired
	mismatch.Repos = []updates.RepoCheck{{ID: "basalt", Basalt: true, Cause: updates.CauseSignatureMismatch}, {ID: "fedora", OK: true}}
	writeCheck(t, dir, mismatch)
	g.resolveUnits(t.Context())
	if ps := pendingOf(t, st); len(ps) != 0 {
		t.Fatalf("the old report stays open: %+v", ps)
	}
	failCheck(g)
	if ps := pendingOf(t, st); len(ps) != 1 || !strings.Contains(ps[0].Title, "does not match its signing key") {
		t.Fatalf("new cause: %+v", ps)
	}
	// A check that works closes it.
	writeCheck(t, dir, updates.CheckState{At: "2026-12-29T20:00:00Z", State: updates.CheckOK, Repos: []updates.RepoCheck{{ID: "basalt", OK: true}}})
	g.resolveUnits(t.Context())
	if ps := pendingOf(t, st); len(ps) != 0 {
		t.Fatalf("not closed after a good check: %+v", ps)
	}
}

// A short outage is no report at all, and an older assistant's "cause
// unknown" report about the unit is closed.
func TestUpdatesCheckOfflineQuietAndOldReportClosed(t *testing.T) {
	g, st, dir := checkEngine(t)
	writeCheck(t, dir, updates.CheckState{At: "2026-12-29T19:30:00Z", State: updates.CheckOffline,
		Repos: []updates.RepoCheck{{ID: "basalt", Basalt: true, Cause: updates.CauseUnreachable, LastOK: "2026-12-28T10:00:00Z"}}})
	failCheck(g)
	if ps := pendingOf(t, st); len(ps) != 0 {
		t.Fatalf("a short outage was reported: %+v", ps)
	}
	now := time.Now().UTC()
	old := &proposal.Proposal{ID: "p-0c0c0c", Created: now, Updated: now, LastSeen: now, Source: "daemon", Kind: "unit",
		Subject: checkUnit, Key: "unit:" + checkUnit + ":unknown", Title: checkUnit + " stopped: cause unknown", Status: proposal.Pending}
	if err := st.Save(old); err != nil {
		t.Fatal(err)
	}
	g.resolveUnits(t.Context())
	if p, _ := st.Load("p-0c0c0c"); p.Status != proposal.Resolved {
		t.Fatalf("old report: %s", p.Status)
	}
}
