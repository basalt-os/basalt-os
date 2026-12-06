package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/action"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/diag"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/proposal"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/report"
)

// A rollback a diagnosis made (the dnf failure's, basalt snapshots
// rollback, the driver's) and a disk report's delete take the same path as
// the page's: stored with identity, expiry, kernel and role.
func TestEveryStoredSnapshotChangeIsPrepared(t *testing.T) {
	withSnapSystem(t)
	relabelMounts = func(string) []string { return []string{"/var/log"} }
	var stored []*proposal.Proposal
	_, err := runSnap(t, &btrfsFake{running: "309", deflt: "309"}, 9, func(a *app, d string) {
		rb := report.FromRollback("cli", &diag.RollbackPlan{Target: diag.Snapshot{Number: 4},
			Actions: []action.Action{{Kind: action.SnapshotRollback, Params: map[string]string{"snapshot": "4"}}}}, "The transaction failed.", "")
		del := &proposal.Proposal{ID: proposal.NewID(), Source: "cli", Kind: "disk", Key: "disk:x", Status: proposal.Pending, Title: "disk",
			Actions: []action.Action{{Kind: action.SnapshotDelete, Params: map[string]string{"snapshot": "6"}}}}
		for _, p := range []*proposal.Proposal{rb, del} {
			p = a.keep(p)
			if a.saveErr != nil {
				t.Fatalf("keep: %v", a.saveErr)
			}
			q, err := a.store.Load(p.ID)
			if err != nil {
				t.Fatal(err)
			}
			stored = append(stored, q)
		}
	}, "snapshots", "page")
	if err != nil {
		t.Fatal(err)
	}
	r := stored[0].Actions[0].Params
	if !strings.HasPrefix(r["id"], "4@") || r["until"] == "" || r["kernel"] != "6.0.0" || r["relabel"] != "/var/log" {
		t.Errorf("rollback stored as %v", r)
	}
	d := stored[1].Actions[0].Params
	if !strings.HasPrefix(d["id"], "6@") || d["until"] == "" {
		t.Errorf("delete stored as %v", d)
	}
	cmds, _ := stored[0].Actions[0].Commands()
	if len(cmds) != 2 || !strings.Contains(cmds[0].String(), "guard --idle --until") || !strings.Contains(cmds[0].String(), "--id 4@") {
		t.Errorf("rollback commands %v", cmds)
	}
}

// A rollback or delete stored by an older version (no identity) is never
// applied: Validate refuses it, saying to ask again.
func TestStoredWithoutIdentityIsRefused(t *testing.T) {
	for _, kind := range []string{action.SnapshotRollback, action.SnapshotDelete, action.UpdateRollback} {
		params := map[string]string{"snapshot": "4"}
		if kind == action.UpdateRollback {
			params["proposal"] = "p-a1b2c3"
		}
		p := &proposal.Proposal{ID: "p-000001", Source: "cli", Status: proposal.Pending, Actions: []action.Action{{Kind: kind, Params: params}}}
		if err := p.Validate(); !errors.Is(err, action.ErrNoIdentity) || !strings.Contains(err.Error(), "ask again") {
			t.Errorf("%s: %v", kind, err)
		}
	}
}

// An MCP client's or the daemon's delete is a hint until root confirms it;
// basalt confirm prepares it like any other.
func TestConfinedDeleteIsAHintConfirmedWithIdentity(t *testing.T) {
	withSnapSystem(t)
	p := &proposal.Proposal{ID: "p-0000aa", Source: "mcp", Kind: "action", Key: "mcp:x", Status: proposal.Pending, Title: "delete",
		Actions: []action.Action{{Kind: action.SnapshotDelete, Params: map[string]string{"snapshot": "6"}}}}
	if !p.HoldForRoot("mcp") || len(p.Actions) != 0 || len(p.Hints) != 1 {
		t.Fatalf("an MCP delete was not held for root: %+v", p)
	}
	var ap *app
	_, err := runSnap(t, &btrfsFake{running: "309", deflt: "309"}, 9, func(a *app, d string) {
		if err := a.store.Save(p); err != nil {
			t.Fatal(err)
		}
		ap = a
	}, "confirm", p.ID)
	if err != nil {
		t.Fatal(err)
	}
	all, _ := ap.store.List("")
	found := false
	for _, q := range all {
		if q.Extra["confirms"] == p.ID {
			found = true
			if a := q.Actions[0].Params; !strings.HasPrefix(a["id"], "6@") || a["until"] == "" {
				t.Errorf("confirmed delete %v", a)
			}
		}
	}
	if !found {
		t.Error("no confirmed proposal")
	}
}

// makeManual marks the first n snapshots as taken by hand.
func makeManual(t *testing.T, d string, n int) {
	t.Helper()
	for i := 1; i <= n; i++ {
		p := filepath.Join(d, "snap", itoa(i), "info.xml")
		b, _ := os.ReadFile(p)
		s := strings.Replace(string(b), "<value>dnf</value>", "<value>manual</value>", 1)
		s = strings.Replace(s, "<type>pre</type>", "<type>single</type>", 1)
		s = strings.Replace(s, "<type>post</type>", "<type>single</type>", 1)
		s = strings.Replace(s, "</snapshot>", "<userdata><key>basalt</key><value>manual</value></userdata></snapshot>", 1)
		_ = os.WriteFile(p, []byte(s), 0o600)
	}
}

// The guard stops a delete whose snapshot took a role since (it became the
// NVIDIA driver's rollback snapshot), and a create past the limit.
func TestGuardRoleAndManualLimit(t *testing.T) {
	withSnapSystem(t)
	var id string
	_, err := runSnap(t, &btrfsFake{running: "309", deflt: "309"}, 9, func(a *app, d string) {
		s, err := a.env.Identity(context.Background(), 6)
		if err != nil {
			t.Fatal(err)
		}
		id = s.String()
		nvidiaSnapshot = func() string { return "6" }
		a.o.kv["--id"], a.o.kv["--role"] = id, "none"
	}, "snapshots", "guard")
	if err == nil || !strings.Contains(err.Error(), "another role") {
		t.Fatalf("role change not caught: %v", err)
	}
	nvidiaSnapshot = func() string { return "" }
	_, err = runSnap(t, &btrfsFake{running: "309", deflt: "309"}, 11, func(a *app, d string) {
		makeManual(t, d, 10)
		a.o.kv["--manual-below"] = "10"
	}, "snapshots", "guard")
	if err == nil || !strings.Contains(err.Error(), "taken by hand") {
		t.Fatalf("manual limit at apply: %v", err)
	}
}

// An update prepared for the next start, or PackageKit installing, stops
// a rollback when it is stored and when it is applied.
func TestPendingChangeStopsARollback(t *testing.T) {
	withSnapSystem(t)
	pendingChange = func(context.Context, *app) string { return "an update is prepared for the next start" }
	if _, err := runSnap(t, &btrfsFake{running: "309", deflt: "309"}, 9, nil, "snapshots", "propose", "rollback", "4"); err == nil ||
		!strings.Contains(err.Error(), "prepared for the next start") {
		t.Fatalf("propose: %v", err)
	}
	_, err := runSnap(t, &btrfsFake{running: "309", deflt: "309"}, 9, func(a *app, d string) { a.o.idle = true }, "snapshots", "guard")
	if err == nil || !strings.Contains(err.Error(), "prepared for the next start") {
		t.Fatalf("guard: %v", err)
	}
}

// The file view names the whole path, spaces included.
func TestFileViewWholePath(t *testing.T) {
	fc := FilterFiles(diag.FileChanges{Lines: []string{"+..... /root/a /etc/x", "c..... /etc/my file"}})
	if len(fc.Lines) != 1 || fc.Lines[0] != "c..... /etc/my file" {
		t.Errorf("%q", fc.Lines)
	}
}

// Without quotas the page still says the free space, carries the last
// "measure space" with the cache, and names a snapshot of an older release.
func TestSpaceWithoutQuotas(t *testing.T) {
	withSnapSystem(t)
	oldStat, oldRoot, oldBudget := statfsRoot, osRoot, measureBudget
	defer func() { statfsRoot, osRoot, measureBudget = oldStat, oldRoot, oldBudget }()
	statfsRoot = func() (int64, int64) { return 48 << 30, 3 << 30 }
	osRoot = t.TempDir()
	write := func(p, b string) { _ = os.MkdirAll(filepath.Dir(p), 0o755); _ = os.WriteFile(p, []byte(b), 0o644) }
	write(filepath.Join(osRoot, "etc/os-release"), "NAME=\"Basalt OS\"\nVERSION_ID=44\n")
	f := &btrfsFake{running: "309", deflt: "309"}
	out, err := runSnap(t, f, 9, func(a *app, d string) {
		write(filepath.Join(d, "snap/1/snapshot/etc/os-release"), "VERSION_ID=43\n")
		m := diag.SpaceMeasure{Bytes: map[int]int64{1: 7 << 30}}
		_ = diag.WriteJSONFile(a.snapCache("snapshots-space.json"), m, 0o600)
	}, "snapshots", "refresh")
	if err != nil {
		t.Fatal(err)
	}
	var p diag.Page
	if err := json.Unmarshal([]byte(out), &p); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if p.Space.FreeBytes != 3<<30 || p.Space.SizeBytes != 48<<30 {
		t.Errorf("space %+v", p.Space)
	}
	for _, e := range p.Entries {
		if e.Number == 1 && (e.OldRelease != "43" || e.MeasuredBytes == nil || *e.MeasuredBytes != 7<<30) {
			t.Errorf("initial entry %+v", e)
		}
	}
}

// keep-migrate gives the existing holders their role and takes them out of
// snapper's number cleanup, once; it never deletes.
func TestKeepMigrate(t *testing.T) {
	withSnapSystem(t)
	nvidiaSnapshot = func() string { return "6" }
	f := &btrfsFake{running: "309", deflt: "309"}
	f.snapperList = "6,number,basalt=dnf\n8,number,basalt=dnf\n"
	_, err := runSnap(t, f, 9, nil, "snapshots", "keep-migrate")
	if err != nil {
		t.Fatal(err)
	}
	var mods []string
	for _, c := range f.ran {
		if strings.Contains(c, "snapper") && strings.Contains(c, " delete") {
			t.Errorf("deleted: %s", c)
		}
		if strings.Contains(c, " modify ") {
			mods = append(mods, c)
		}
	}
	if len(mods) != 1 || !strings.Contains(mods[0], "basalt-keep=driver 6") || !strings.Contains(mods[0], "--cleanup-algorithm  --userdata") && !strings.Contains(mods[0], "--cleanup-algorithm") {
		t.Errorf("modify %v", mods)
	}
	// Already kept: nothing to do.
	f2 := &btrfsFake{running: "309", deflt: "309", snapperList: "6,,basalt=dnf basalt-keep=driver\n"}
	_, _ = runSnap(t, f2, 9, nil, "snapshots", "keep-migrate")
	for _, c := range f2.ran {
		if strings.Contains(c, " modify ") {
			t.Errorf("not idempotent: %s", c)
		}
	}
}

// A pair is deleted whole: each delete's guard runs right before it, in
// the proposal's order, on the snapshots as they are then.
func TestPairDeleteGuardsInApplyOrder(t *testing.T) {
	withSnapSystem(t)
	f := &btrfsFake{running: "309", deflt: "309"}
	a, _, d := snapApp(t, []string{"snapshots", "page", "--json"}, f, 9)
	ctx := context.Background()
	acts, err := a.deleteActions(ctx, []int{2, 3})
	if err != nil {
		t.Fatal(err)
	}
	for _, act := range acts {
		cmds, err := act.Commands()
		if err != nil {
			t.Fatal(err)
		}
		g := cmds[0].Argv
		o, err := parse(g[1:])
		if err != nil {
			t.Fatal(err)
		}
		a.o = o
		if err := a.snapshotsGuard(ctx); err != nil {
			t.Fatalf("guard of snapshot %s after the deletes before it: %v", act.Params["snapshot"], err)
		}
		// snapper delete N
		if err := os.RemoveAll(filepath.Join(d, "snap", act.Params["snapshot"])); err != nil {
			t.Fatal(err)
		}
	}
}
