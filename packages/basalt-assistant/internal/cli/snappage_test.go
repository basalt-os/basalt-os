package cli

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/audit"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/config"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/decide"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/diag"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/proposal"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/runner"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/selinux"
)

// btrfsFake answers the read-only btrfs queries the proposals ask (the
// running and default subvolumes) and records everything else.
type btrfsFake struct {
	ran            []string
	running, deflt string
	subvols        string
	uuid           map[string]string
	snapperList    string // snapper --csvout list --columns number,cleanup,userdata
}

func (f *btrfsFake) Read(ctx context.Context, argv ...string) runner.Result {
	c := strings.Join(argv, " ")
	f.ran = append(f.ran, c)
	switch c {
	case "btrfs subvolume list /":
		return runner.Result{Out: f.subvols}
	case "btrfs subvolume get-default /":
		return runner.Result{Out: "ID " + f.deflt + " gen 1 top level 5 path x\n"}
	case "btrfs inspect-internal rootid /":
		return runner.Result{Out: f.running + "\n"}
	}
	if strings.HasPrefix(c, "snapper --no-dbus -c root --csvout list --columns number,cleanup,userdata") {
		return runner.Result{Out: f.snapperList}
	}
	if strings.HasPrefix(c, "snapper -c root modify ") {
		return runner.Result{}
	}
	if strings.HasPrefix(c, "btrfs subvolume show ") {
		n := filepath.Base(filepath.Dir(strings.TrimPrefix(c, "btrfs subvolume show ")))
		u := f.uuid[n]
		if u == "" {
			u = fmt.Sprintf("00000000-0000-0000-0000-%012s", n)
		}
		return runner.Result{Out: "\tName: snapshot\n\tUUID: " + u + "\n"}
	}
	return runner.Result{Code: 1}
}

// snapNow is the clock the fake snapshots' dates come from (a test of the
// clock replaces it).
var snapNow = time.Now

// snapBases holds the time each test's fake snapshots start from.
var snapBases sync.Map

// snapBase is the time the fake snapshots of one test start from, the same
// for every snapApp call of that test: info.xml dates have whole seconds
// and are part of a snapshot's identity (diag.SnapIdentity), so an
// identity taken from one app is the identity of the same snapshot in the
// next one, wherever the clock is between the two calls.
func snapBase(t *testing.T) time.Time {
	t.Helper()
	if v, ok := snapBases.Load(t); ok {
		return v.(time.Time)
	}
	at := snapNow().Add(-48 * time.Hour).UTC().Truncate(time.Second)
	snapBases.Store(t, at)
	t.Cleanup(func() { snapBases.Delete(t) })
	return at
}

func snapApp(t *testing.T, argv []string, f *btrfsFake, n int) (*app, *bytes.Buffer, string) {
	t.Helper()
	d := t.TempDir()
	sd := filepath.Join(d, "snap")
	var sub strings.Builder
	at := snapBase(t)
	for i := 1; i <= n; i++ {
		typ, pre, ud := "single", "", ""
		if i > 1 && i%2 == 0 {
			typ, ud = "pre", "<userdata><key>basalt</key><value>dnf</value></userdata>"
		} else if i > 1 {
			typ, pre, ud = "post", fmt.Sprintf("<pre_num>%d</pre_num>", i-1), "<userdata><key>basalt</key><value>dnf</value></userdata>"
		}
		if i == 1 {
			ud = "<userdata><key>important</key><value>yes</value></userdata>"
		}
		x := fmt.Sprintf("<snapshot><type>%s</type><num>%d</num>%s<date>%s</date><description>s%d</description>%s</snapshot>",
			typ, i, pre, at.Add(time.Duration(i)*time.Minute).Format("2006-01-02 15:04:05"), i, ud)
		if err := os.MkdirAll(filepath.Join(sd, fmt.Sprint(i)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sd, fmt.Sprint(i), "info.xml"), []byte(x), 0o600); err != nil {
			t.Fatal(err)
		}
		// Every snapshot has the modules of kernel 6.0.0 (on the fake /boot).
		completeModules(t, filepath.Join(sd, fmt.Sprint(i), "snapshot"), "6.0.0")
		fmt.Fprintf(&sub, "ID %d gen 1 top level 258 path .snapshots/%d/snapshot\n", 300+i, i)
	}
	f.subvols = sub.String()
	o, err := parse(argv)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Defaults()
	cfg.StateDir, cfg.AuditPath = d, filepath.Join(d, "audit.jsonl")
	layer := decide.FromConfigFull(cfg.DecideConfig(), nil, cfg.Thresholds, cfg.DefaultThreshold)
	env := diag.Real(false, layer)
	env.R, env.Policy, env.Isolate = f, selinux.NewPolicy(f), nil
	env.SnapshotDir = sd
	env.CanList = nil
	// The host's own snapper configuration and published snapshot list
	// are never part of a test.
	env.SnapperConfig, env.SnapshotIndexPath = filepath.Join(d, "snapper-root"), filepath.Join(d, "snapshots.json")
	env.HistoryPath = filepath.Join(d, "history.jsonl")
	out := &bytes.Buffer{}
	a := &app{o: o, cfg: cfg, env: env, layer: layer, store: proposal.Store{Dir: filepath.Join(d, "proposals")},
		audit: audit.New(cfg.AuditPath, "basalt"), out: out, root: true}
	return a, out, d
}

// A mountinfo of the supported layout: / on a btrfs subvolume, /boot on
// its own ext4 partition.
const goodMountinfo = `22 1 0:30 /root / rw shared:1 - btrfs /dev/mapper/luks-a rw,subvol=/root
23 22 252:2 / /boot rw shared:2 - ext4 /dev/vda2 rw
24 22 0:30 /var_log /var/log rw shared:3 - btrfs /dev/mapper/luks-a rw,subvol=/var_log`

// completeModules writes a complete modules tree for kernel k in root.
func completeModules(t *testing.T, root, k string) {
	t.Helper()
	d := filepath.Join(root, "usr/lib/modules", k)
	if err := os.MkdirAll(filepath.Join(d, "kernel"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(d, "modules.dep"), []byte("kernel/drivers/x.ko.xz:\n"), 0o644)
}

func withSnapSystem(t *testing.T) {
	t.Helper()
	oldFS, oldSnapper, oldShared, oldBusy, oldMI, oldCmd, oldLim, oldBoot := rootFSType, snapperConfigured, snapShared, transactionBusy, procMountinfo, procCmdline, snapperLimits, diag.SafetyPaths.Boot
	oldPending, oldRelabel, oldNv := pendingChange, relabelMounts, nvidiaSnapshot
	pendingChange = func(context.Context, *app) string { return "" }
	relabelMounts = func(string) []string { return nil }
	nvidiaSnapshot = func() string { return "" }
	rootFSType = func() string { return "btrfs" }
	snapperConfigured = func() bool { return true }
	shared := t.TempDir()
	snapShared = func(name string) string { return filepath.Join(shared, name) }
	transactionBusy = func() string { return "" }
	procMountinfo = func() string { return goodMountinfo }
	procCmdline = func() string { return "BOOT_IMAGE=/vmlinuz-6.0.0 root=UUID=x ro" }
	snapperLimits = func() (string, string) { return "20", "5" }
	boot := t.TempDir()
	for _, f := range []string{"vmlinuz-6.0.0", "initramfs-6.0.0.img"} {
		_ = os.WriteFile(filepath.Join(boot, f), nil, 0o644)
	}
	diag.SafetyPaths.Boot = boot
	t.Cleanup(func() {
		rootFSType, snapperConfigured, snapShared, transactionBusy, procMountinfo, procCmdline, snapperLimits, diag.SafetyPaths.Boot = oldFS, oldSnapper, oldShared, oldBusy, oldMI, oldCmd, oldLim, oldBoot
		pendingChange, relabelMounts, nvidiaSnapshot = oldPending, oldRelabel, oldNv
	})
}

// The forms the desktop's read helper allows run no rpm, dnf, snapper or
// btrfs change: at most btrfs's read-only queries of the running and
// default subvolumes, so a proposal never deletes the running system.
func TestSnapshotsReadHelperForms(t *testing.T) {
	withSnapSystem(t)
	for _, argv := range [][]string{
		{"snapshots", "page", "--json", "--cached"},
		{"snapshots", "changes", "4", "--json", "--cached"},
		{"snapshots", "changes", "4", "--files", "--json", "--cached"},
		{"snapshots", "propose", "rollback", "4", "--json"},
		{"snapshots", "propose", "delete", "4,5", "--json"},
		{"snapshots", "propose", "cleanup", "--expect", "2,3", "--json"},
		{"snapshots", "propose", "create", "--description-hex", hex.EncodeToString([]byte("antes")), "--json"},
	} {
		f := &btrfsFake{running: "309", deflt: "309"}
		a, _, _ := snapApp(t, argv, f, 9)
		_ = a.dispatch(context.Background())
		for _, r := range f.ran {
			p := strings.Fields(r)[0]
			allowed := r == "btrfs subvolume list /" || r == "btrfs subvolume get-default /" || r == "btrfs inspect-internal rootid /" ||
				strings.HasPrefix(r, "btrfs subvolume show ")
			if p == "rpm" || p == "dnf" || p == "dnf5" || p == "snapper" || (p == "btrfs" && !allowed) || p == "basalt-rollback" {
				t.Errorf("basalt %s ran %q", strings.Join(argv, " "), r)
			}
		}
	}
}

func TestSnapshotsProposals(t *testing.T) {
	withSnapSystem(t)
	run := func(argv ...string) (string, error) {
		f := &btrfsFake{running: "309", deflt: "309"} // runs from 9
		a, out, _ := snapApp(t, append(argv, "--json"), f, 9)
		err := a.dispatch(context.Background())
		return out.String(), err
	}
	// Never the running snapshot, nor a number not in the list.
	if _, err := run("snapshots", "propose", "delete", "9"); err == nil || !strings.Contains(err.Error(), "runs from") {
		t.Errorf("deleting the running snapshot: %v", err)
	}
	if _, err := run("snapshots", "propose", "delete", "42"); err == nil {
		t.Error("an unknown snapshot accepted")
	}
	if _, err := run("snapshots", "propose", "delete", "4;rm"); err == nil {
		t.Error("not a number accepted")
	}
	out, err := run("snapshots", "propose", "delete", "4,5")
	if err != nil {
		t.Fatal(err)
	}
	var ref map[string]any
	if json.Unmarshal([]byte(out), &ref) != nil || ref["stored"] != true || !strings.Contains(fmt.Sprint(ref["commands"]), "snapper -c root delete 5") {
		t.Errorf("stored %s", out)
	}
	// A post snapshot is rolled back through its pre.
	if _, err := run("snapshots", "propose", "rollback", "5"); err == nil || !strings.Contains(err.Error(), "pair 4") {
		t.Errorf("rollback to a post: %v", err)
	}
	if out, err := run("snapshots", "propose", "rollback", "4"); err != nil || !strings.Contains(out, "basalt-rollback --yes --kernel 6.0.0 4") {
		t.Errorf("rollback: %v %s", err, out)
	}
	// Cleanup: 9 snapshots = 1 (initial) + pairs 2-3, 4-5, 6-7, 8-9: the
	// newest 5 entries keep everything; with 13 snapshots, 2-3 goes.
	if _, err := run("snapshots", "propose", "cleanup", "--expect", "2,3"); err == nil || !strings.Contains(err.Error(), "changed since the preview") {
		t.Errorf("cleanup with nothing to delete: %v", err)
	}
	f := &btrfsFake{running: "313", deflt: "313"}
	a, out2, _ := snapApp(t, []string{"snapshots", "propose", "cleanup", "--expect", "2,3", "--json"}, f, 13)
	if err := a.dispatch(context.Background()); err != nil || !strings.Contains(out2.String(), "snapper -c root delete 2") {
		t.Errorf("cleanup: %v %s", err, out2.String())
	}
	// Create: the description is checked after decoding.
	if _, err := run("snapshots", "propose", "create", "--description-hex", hex.EncodeToString([]byte("-rf"))); err == nil {
		t.Error("a description starting with a dash accepted")
	}
	if _, err := run("snapshots", "propose", "create", "--description-hex", "zz"); err == nil {
		t.Error("not hexadecimal accepted")
	}
	if out, err := run("snapshots", "propose", "create", "--description-hex", hex.EncodeToString([]byte("Antes da configuração"))); err != nil ||
		!strings.Contains(out, "Antes da configuração") {
		t.Errorf("create: %v %s", err, out)
	}
}

func TestRebuildPageFromCache(t *testing.T) {
	at := time.Now().Add(-time.Hour).UTC()
	snaps := []diag.Snapshot{{Number: 1, Type: "single", Time: at, Description: "initial state"},
		{Number: 2, Type: "pre", Time: at, Userdata: map[string]string{"basalt": "dnf"}},
		{Number: 3, Type: "post", Pre: 2, Time: at, Userdata: map[string]string{"basalt": "dnf"}}}
	cached := diag.Page{Version: diag.PageVersion, Time: at, DefaultNumber: 0, RunningNumber: 0, Space: diag.Space{State: "measured"},
		Entries: []diag.PageEntry{{Number: 2, Post: 3, Numbers: []int{2, 3}, Exclusive: 100, Summary: &diag.PkgSummary{Installed: 2}},
			{Number: 1, Numbers: []int{1}, Exclusive: 10}}}
	p := rebuildPage(snaps, cached, true, nil, time.Now())
	if !p.Fresh || p.Space.Total != 110 || p.Entries[0].Summary == nil || p.Entries[0].Summary.Installed != 2 || p.RollbackPending {
		t.Errorf("%+v", p)
	}
	// A snapshot taken since the refresh shows without its size.
	snaps = append(snaps, diag.Snapshot{Number: 4, Type: "single", Time: time.Now().UTC(), Userdata: map[string]string{"basalt": "manual"}})
	p = rebuildPage(snaps, cached, true, nil, time.Now())
	if p.Fresh || p.Entries[0].Number != 4 || p.Entries[0].Exclusive != -1 {
		t.Errorf("%+v", p.Entries[0])
	}
	// A rollback pending in the cache stays pending.
	cached.DefaultNumber = 2
	if p = rebuildPage(snaps, cached, true, nil, time.Now()); !p.RollbackPending || p.DefaultNumber != 2 {
		t.Errorf("pending %v default %d", p.RollbackPending, p.DefaultNumber)
	}
}

func TestInvertDiff(t *testing.T) {
	d := invertDiff(diag.PackageDiff{Added: []string{"a"}, Removed: []string{"b"}, Changed: []string{"c.x86_64: 0:1-1 -> 0:2-1"}})
	if fmt.Sprint(d.Added, d.Removed, d.Changed) != "[b] [a] [c.x86_64: 0:2-1 -> 0:1-1]" {
		t.Errorf("%+v", d)
	}
}
