package stale

import (
	"context"
	"testing"
	"time"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/action"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/proposal"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/runner"
)

var now = time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

func prop(kind, source string, seenAgo time.Duration, acts ...action.Action) *proposal.Proposal {
	return &proposal.Proposal{ID: "p-abcdef", Kind: kind, Source: source, Status: proposal.Pending,
		Created: now.Add(-seenAgo - time.Hour), LastSeen: now.Add(-seenAgo), Actions: acts}
}

var (
	port    = action.Action{Kind: action.SELinuxPort, Params: map[string]string{"type": "http_port_t", "proto": "tcp", "port": "8443", "mode": "add"}}
	boolean = action.Action{Kind: action.SELinuxBoolean, Params: map[string]string{"name": "httpd_can_network_connect", "value": "on"}}
	restart = action.Action{Kind: action.UnitRestart, Params: map[string]string{"unit": "nginx.service"}}
	opts    = Options{SELinuxQuiet: 6 * time.Hour, MaxAge: 7 * 24 * time.Hour, Now: now}
)

// portLabeled answers semanage as when the port rule was added (by hand
// or by an apply).
func portLabeled(on bool) *runner.Fake {
	out := "Portcon: 1\n   portcon tcp 1024-32767 system_u:object_r:unreserved_port_t:s0\n"
	if on {
		out += "   portcon tcp 8443 system_u:object_r:http_port_t:s0\n"
	}
	return &runner.Fake{Answers: map[string]runner.Result{
		"seinfo --portcon=8443":               {Out: out},
		"getsebool httpd_can_network_connect": {Out: "httpd_can_network_connect --> off\n"},
	}}
}

func check(t *testing.T, name string, r runner.Reader, p *proposal.Proposal, want string) Verdict {
	t.Helper()
	v := Check(context.Background(), r, p, opts)
	if v.Verdict != want {
		t.Errorf("%s: %s (%s), want %s", name, v.Verdict, v.Reason, want)
	}
	return v
}

func TestSELinuxProposals(t *testing.T) {
	// The port was labeled by hand: resolved once the denials stopped.
	v := check(t, "quiet, port labeled", portLabeled(true), prop("selinux", "daemon", 7*time.Hour, port), Resolved)
	if len(v.Checks) != 1 || !v.Checks[0].OK {
		t.Errorf("checks %+v", v.Checks)
	}
	// Denials still coming in (seen 1 h ago): it waits, fixed or not.
	check(t, "denials still coming", portLabeled(true), prop("selinux", "daemon", time.Hour, port), Still)
	// Quiet but the fix is not in place: the problem may come back.
	check(t, "quiet, not labeled", portLabeled(false), prop("selinux", "daemon", 7*time.Hour, port), Still)
	// Several changes: every one must hold.
	check(t, "boolean still off", portLabeled(true), prop("selinux", "daemon", 7*time.Hour, port, boolean), Still)
	on := portLabeled(true)
	on.Answers["getsebool httpd_can_network_connect"] = runner.Result{Out: "httpd_can_network_connect --> on\n"}
	check(t, "port and boolean in place", on, prop("selinux", "daemon", 7*time.Hour, port, boolean), Resolved)
	// The same from basalt fix selinux (the command line).
	check(t, "filed from the command line", portLabeled(true), prop("selinux", "cli", 7*time.Hour, port), Resolved)
	// A report without a fix, quiet: only the age limit closes it.
	check(t, "report, quiet", portLabeled(true), prop("selinux", "daemon", 7*time.Hour), Still)
	check(t, "report, old", portLabeled(true), prop("selinux", "daemon", 8*24*time.Hour), NoLonger)
	// A check that cannot run (the confined view) never resolves.
	check(t, "seinfo cannot run", &runner.Fake{}, prop("selinux", "daemon", 7*time.Hour, port), Still)
}

// The confined daemon checks only what it may read (the loaded policy):
// a channel or a file label is left to the age limit there, never
// checked with a command that would trip a denial of its own.
func TestConfinedChecksOnlyThePolicy(t *testing.T) {
	co := opts
	co.Confined = true
	repo := action.Action{Kind: action.RepoEnable, Params: map[string]string{"repo": "basalt-tools"}}
	fc := action.Action{Kind: action.SELinuxRestorecon, Params: map[string]string{"path": "/srv/www"}}
	r := &runner.Fake{Default: &runner.Result{Out: "basalt-tools verified\n"}}
	for name, a := range map[string]action.Action{"repo": repo, "restorecon": fc} {
		v := Check(context.Background(), r, prop("action", "mcp", time.Minute, a), co)
		if v.Verdict != Still || len(r.Asked) != 0 {
			t.Errorf("%s: %s, asked %v", name, v.Verdict, r.Asked)
		}
	}
	if v := Check(context.Background(), portLabeled(true), prop("action", "mcp", time.Minute, port), co); v.Verdict != Resolved {
		t.Errorf("port in the confined view: %s", v.Verdict)
	}
}

func TestMCPAndCommandLineProposals(t *testing.T) {
	// An MCP client proposed the port rule; someone added it by hand.
	check(t, "mcp, in place", portLabeled(true), prop("action", "mcp", time.Minute, port), Resolved)
	check(t, "mcp, not in place", portLabeled(false), prop("action", "mcp", time.Minute, port), Still)
	check(t, "mcp, not in place, old", portLabeled(false), prop("action", "mcp", 8*24*time.Hour, port), NoLonger)
	// A restart is an event, not a state: never "already in place".
	check(t, "restart", &runner.Fake{Default: &runner.Result{Out: "active\n"}}, prop("action", "mcp", time.Minute, restart), Still)
	// A channel turned on by hand (dnf repo list shows it enabled).
	repo := action.Action{Kind: action.RepoEnable, Params: map[string]string{"repo": "basalt-tools"}}
	if repo.Validate() == nil {
		r := &runner.Fake{Answers: map[string]runner.Result{"dnf repo list --enabled": {Out: "repo id        repo name\nbasalt-tools   Basalt tools\n"}}}
		check(t, "channel on", r, prop("repo", "cli", time.Minute, repo), Resolved)
		r = &runner.Fake{Answers: map[string]runner.Result{"dnf repo list --enabled": {Out: "repo id   repo name\nfedora    Fedora\n"}}}
		check(t, "channel off", r, prop("repo", "cli", time.Minute, repo), Still)
	}
}

func TestUnitProposals(t *testing.T) {
	active := &runner.Fake{Answers: map[string]runner.Result{"systemctl is-active -- nginx.service": {Out: "active\n"}}}
	failed := &runner.Fake{Answers: map[string]runner.Result{"systemctl is-active -- nginx.service": {Out: "failed\n"}}}
	p := prop("unit", "daemon", time.Hour, restart)
	p.Subject = "nginx.service"
	check(t, "unit active again", active, p, Resolved)
	check(t, "unit still failed", failed, p, Still)
	p = prop("unit", "daemon", 8*24*time.Hour, restart)
	p.Subject = "nginx.service"
	check(t, "unit failed, not seen for 8 days", failed, p, NoLonger)
}

func TestDiskAndDnfProposals(t *testing.T) {
	vac := action.Action{Kind: action.JournalVacuum, Params: map[string]string{"size": "500M"}}
	check(t, "disk, recent", &runner.Fake{}, prop("disk", "daemon", time.Hour, vac), Still)
	check(t, "disk, old", &runner.Fake{}, prop("disk", "daemon", 8*24*time.Hour, vac), NoLonger)
	check(t, "dnf report, old", &runner.Fake{}, prop("dnf", "daemon", 8*24*time.Hour), NoLonger)
}

// Snapshot rollbacks and deletes keep their own identity and expiry: never
// closed here, however old.
func TestSnapshotProposalsKeepTheirOwnExpiry(t *testing.T) {
	rb := action.Action{Kind: action.SnapshotRollback, Params: map[string]string{"snapshot": "12", "id": "x", "until": "y"}}
	check(t, "rollback in a dnf report", &runner.Fake{}, prop("dnf", "daemon", 30*24*time.Hour, rb), OwnExpiry)
	check(t, "snapshot kind", &runner.Fake{}, prop("snapshot", "cli", 30*24*time.Hour), OwnExpiry)
	p := prop("unit", "daemon", 30*24*time.Hour)
	p.Hints = []action.Hint{{Actions: []action.Action{{Kind: action.SnapshotDelete, Params: map[string]string{"snapshot": "3"}}}}}
	check(t, "a hint with a delete", &runner.Fake{}, p, OwnExpiry)
}

func TestClosedAndClose(t *testing.T) {
	p := prop("selinux", "daemon", 30*24*time.Hour)
	p.Status = proposal.Applied
	check(t, "applied", &runner.Fake{}, p, Closed)

	p = prop("selinux", "daemon", 30*24*time.Hour)
	v := check(t, "old", &runner.Fake{}, p, NoLonger)
	if !Close(p, v) || p.Status != proposal.Expired || p.Extra["closed_because"] == "" {
		t.Fatalf("closed %+v", p)
	}
	if Close(p, v) {
		t.Fatal("closed twice")
	}
	p = prop("action", "mcp", time.Minute, port)
	v = check(t, "in place", portLabeled(true), p, Resolved)
	if !Close(p, v) || p.Status != proposal.Resolved || p.Extra["closed_because"] != "the change is already in place" {
		t.Fatalf("resolved %+v", p)
	}
	if Close(prop("x", "cli", 0), Verdict{Verdict: Still}) {
		t.Fatal("a proposal that still applies was closed")
	}
}

// A proposal stored without last_seen counts from its creation.
func TestLastSeenFallsBackToCreated(t *testing.T) {
	p := prop("action", "mcp", 0, restart)
	p.LastSeen = time.Time{}
	p.Created = now.Add(-8 * 24 * time.Hour)
	check(t, "no last_seen", &runner.Fake{}, p, NoLonger)
}
