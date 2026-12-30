package cli

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/diag"
)

func setBoot(t *testing.T, files ...string) {
	t.Helper()
	boot := t.TempDir()
	for _, f := range files {
		_ = os.WriteFile(filepath.Join(boot, f), nil, 0o644)
	}
	diag.SafetyPaths.Boot = boot
}

func runSnap(t *testing.T, f *btrfsFake, n int, prep func(a *app, dir string), argv ...string) (string, error) {
	t.Helper()
	a, out, d := snapApp(t, append(argv, "--json"), f, n)
	if prep != nil {
		prep(a, d)
	}
	err := a.dispatch(context.Background())
	if err == nil && a.saveErr != nil {
		err = a.storeErr()
	}
	return out.String(), err
}

// A rollback to a snapshot whose kernels are all gone from /boot would
// start in emergency mode: refused when it is stored, saying why.
func TestRollbackRefusedWithoutAKernel(t *testing.T) {
	withSnapSystem(t)
	setBoot(t, "vmlinuz-7.0.0", "initramfs-7.0.0.img")
	_, err := runSnap(t, &btrfsFake{running: "309", deflt: "309"}, 9, nil, "snapshots", "propose", "rollback", "4")
	if err == nil || !strings.Contains(err.Error(), "none of the kernels on /boot (7.0.0)") || !strings.Contains(err.Error(), "6.0.0") {
		t.Fatalf("not refused: %v", err)
	}
	// A kernel whose initramfs is missing does not count.
	setBoot(t, "vmlinuz-6.0.0")
	if _, err := runSnap(t, &btrfsFake{running: "309", deflt: "309"}, 9, nil, "snapshots", "propose", "rollback", "4"); err == nil ||
		!strings.Contains(err.Error(), "initramfs is missing") {
		t.Fatalf("no initramfs: %v", err)
	}
}

// Across one kernel update the older kernel still on /boot is used, named
// in the proposal, and a missing NVIDIA module is said.
func TestRollbackNamesItsKernel(t *testing.T) {
	withSnapSystem(t)
	setBoot(t, "vmlinuz-6.0.0", "initramfs-6.0.0.img", "vmlinuz-7.0.0", "initramfs-7.0.0.img")
	st := filepath.Join(t.TempDir(), "state")
	_ = os.WriteFile(st, []byte("mode=active\n"), 0o644)
	old := diag.SafetyPaths.NvidiaState
	diag.SafetyPaths.NvidiaState = st
	defer func() { diag.SafetyPaths.NvidiaState = old }()
	out, err := runSnap(t, &btrfsFake{running: "309", deflt: "309"}, 9, nil, "snapshots", "propose", "rollback", "4")
	if err != nil || !strings.Contains(out, "basalt-rollback --yes --kernel 6.0.0 4") || !strings.Contains(out, "basalt snapshots guard --idle --until") {
		t.Fatalf("%v %s", err, out)
	}
}

// A proposal that could not be saved (a read-only root, a full disk) is an
// error, never "stored".
func TestFailedSaveIsAnError(t *testing.T) {
	withSnapSystem(t)
	out, err := runSnap(t, &btrfsFake{running: "309", deflt: "309"}, 9, func(a *app, d string) {
		blocker := filepath.Join(d, "not-a-dir")
		_ = os.WriteFile(blocker, nil, 0o600)
		a.store.Dir = filepath.Join(blocker, "proposals")
	}, "snapshots", "propose", "create", "--description-hex", "61")
	if err == nil || !strings.Contains(err.Error(), "could not be stored") || strings.Contains(out, `"stored": true`) {
		t.Fatalf("%v %s", err, out)
	}
}

func markRole(t *testing.T, dir string, n int, role string) {
	t.Helper()
	p := filepath.Join(dir, "snap", strconvI(n), "info.xml")
	b, _ := os.ReadFile(p)
	s := strings.Replace(string(b), "</snapshot>", "<userdata><key>basalt-keep</key><value>"+role+"</value></userdata></snapshot>", 1)
	_ = os.WriteFile(p, []byte(s), 0o600)
}

func strconvI(n int) string { return itoa(n) }

func itoa(n int) string { return strconv.Itoa(n) }

// The snapshot the update's undo or the driver's rollback needs is deleted
// only on its own, the sheet says its role, and the driver's is forgotten
// by basalt-nvidia.
func TestDeleteRoles(t *testing.T) {
	withSnapSystem(t)
	f := &btrfsFake{running: "313", deflt: "313"}
	if _, err := runSnap(t, f, 13, func(a *app, d string) { markRole(t, d, 2, "undo") }, "snapshots", "propose", "delete", "2,3,6,7"); err == nil ||
		!strings.Contains(err.Error(), "deleted on its own") {
		t.Fatalf("mixed: %v", err)
	}
	out, err := runSnap(t, f, 13, func(a *app, d string) { markRole(t, d, 2, "undo") }, "snapshots", "propose", "delete", "2,3")
	if err != nil || !strings.Contains(out, `"stored": true`) {
		t.Fatalf("alone: %v %s", err, out)
	}
	a, outb, d := snapApp(t, []string{"snapshots", "propose", "delete", "2,3", "--json"}, f, 13)
	markRole(t, d, 2, "driver")
	if err := a.dispatch(context.Background()); err != nil || !strings.Contains(outb.String(), "basalt-nvidia forget-snapshot 2") {
		t.Fatalf("driver: %v %s", err, outb.String())
	}
	pg, _ := a.currentPage(context.Background())
	ev := strings.Join(snapEvidence(pg, []int{2, 3}), "\n")
	if !strings.Contains(ev, "the NVIDIA driver's rollback snapshot") || !strings.Contains(ev, time.Now().Local().Format("MST")) {
		t.Errorf("evidence: %s", ev)
	}
}

// guard, the first step of every stored rollback and delete: expired,
// another snapshot under the number, a package change running.
func TestGuard(t *testing.T) {
	withSnapSystem(t)
	f := &btrfsFake{running: "309", deflt: "309", uuid: map[string]string{"4": "11111111-2222-3333-4444-555555555555"}}
	a, _, _ := snapApp(t, []string{"snapshots", "guard"}, f, 9)
	id, err := a.identity(context.Background(), 4)
	if err != nil {
		t.Fatal(err)
	}
	g := func(args ...string) error {
		a, _, _ := snapApp(t, append([]string{"snapshots", "guard"}, args...), f, 9)
		return a.dispatch(context.Background())
	}
	if err := g("--idle", "--until", "9999999999", "--id", id); err != nil {
		t.Errorf("the same snapshot: %v", err)
	}
	if err := g("--until", "1700000000"); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Errorf("expired: %v", err)
	}
	other := strings.Replace(id, "11111111", "99999999", 1)
	if err := g("--id", other); err == nil || !strings.Contains(err.Error(), "no longer the snapshot") {
		t.Errorf("another snapshot under the number: %v", err)
	}
	transactionBusy = func() string { return "dnf is running (process 42)" }
	if err := g("--idle"); err == nil || !strings.Contains(err.Error(), "dnf is running") {
		t.Errorf("busy: %v", err)
	}
	// The same at propose time.
	if _, err := runSnap(t, f, 9, nil, "snapshots", "propose", "delete", "2,3"); err == nil || !strings.Contains(err.Error(), "dnf is running") {
		t.Errorf("busy at propose: %v", err)
	}
}

// TestGuardAcrossASecond is TestGuard's first step with a clock that
// moves one second between the two apps (at midnight UTC, as in a CI run
// that once failed with "snapshot 4 is no longer the snapshot this request
// named"): the identity a request names is taken from one app and checked
// by the next, and the fake snapshots must be the same snapshots in both.
// With dates taken from the clock on every call it failed every time.
func TestGuardAcrossASecond(t *testing.T) {
	withSnapSystem(t)
	clock := time.Date(2026, 12, 30, 23, 59, 58, 900_000_000, time.UTC).Add(48 * time.Hour)
	old := snapNow
	snapNow = func() time.Time { clock = clock.Add(time.Second); return clock }
	defer func() { snapNow = old }()
	f := &btrfsFake{running: "309", deflt: "309", uuid: map[string]string{"4": "11111111-2222-3333-4444-555555555555"}}
	a, _, _ := snapApp(t, []string{"snapshots", "guard"}, f, 9)
	id, err := a.identity(context.Background(), 4)
	if err != nil {
		t.Fatal(err)
	}
	b, _, _ := snapApp(t, []string{"snapshots", "guard", "--idle", "--until", "9999999999", "--id", id}, f, 9)
	if err := b.dispatch(context.Background()); err != nil {
		t.Errorf("the same snapshot, one second later: %v", err)
	}
}

// Layouts a rollback cannot work on, and a read-only start from the boot
// menu: the page says so, and changes are refused.
func TestUnsupportedAndReadOnly(t *testing.T) {
	withSnapSystem(t)
	procMountinfo = func() string {
		return "22 1 0:30 /root / rw - btrfs /dev/vda3 rw,subvol=/root\n"
	}
	out, err := runSnap(t, &btrfsFake{running: "309", deflt: "309"}, 9, nil, "snapshots", "page", "--cached")
	if err != nil || !strings.Contains(out, "/boot is part of the root") {
		t.Fatalf("no /boot partition: %v %s", err, out)
	}
	if _, err := runSnap(t, &btrfsFake{running: "309", deflt: "309"}, 9, nil, "snapshots", "propose", "rollback", "4"); err == nil ||
		!strings.Contains(err.Error(), "cannot work on this system") {
		t.Fatalf("rollback on that layout: %v", err)
	}
	procMountinfo = func() string { return goodMountinfo }
	procCmdline = func() string { return "BOOT_IMAGE=x ro basalt.snapshot=4" }
	out, err = runSnap(t, &btrfsFake{running: "304", deflt: "309"}, 9, nil, "snapshots", "page", "--cached")
	if err != nil || !strings.Contains(out, `"read_only": true`) || !strings.Contains(out, `"booted_number": 4`) {
		t.Fatalf("read-only page: %v %s", err, out)
	}
	if _, err := runSnap(t, &btrfsFake{running: "304", deflt: "309"}, 9, nil, "snapshots", "propose", "delete", "2,3"); err == nil ||
		!strings.Contains(err.Error(), "boot menu") {
		t.Fatalf("delete on a read-only start: %v", err)
	}
}

// An administrator without root never reads "no snapshots" when the list
// could not be read.
func TestUnprivilegedUnreadableList(t *testing.T) {
	withSnapSystem(t)
	a, out, _ := snapApp(t, []string{"snapshots"}, &btrfsFake{}, 3)
	a.root = false
	a.env.CanList = func(string) bool { return false }
	a.env.SnapshotIndexPath = ""
	err := a.dispatch(context.Background())
	if err == nil || !strings.Contains(err.Error(), "could not read the snapshots") || strings.Contains(out.String(), "no snapshots") {
		t.Fatalf("%v %q", err, out.String())
	}
}

// The file view names system files only and is not published.
func TestFileViewNamesSystemFilesOnly(t *testing.T) {
	fc := FilterFiles(diag.FileChanges{Total: 4, Lines: []string{"c..... /etc/fstab", "+..... /root/.bash_history", "c..... /var/lib/x/db", "+..... /usr/bin/jq"}})
	if len(fc.Lines) != 2 || fc.Total != 4 || strings.Contains(strings.Join(fc.Lines, " "), "/root") {
		t.Errorf("%+v", fc)
	}
}

// Snapshots taken by hand cannot pile up silently.
func TestManualLimit(t *testing.T) {
	withSnapSystem(t)
	_, err := runSnap(t, &btrfsFake{running: "309", deflt: "309"}, 11, func(a *app, d string) {
		for i := 1; i <= 11; i++ {
			p := filepath.Join(d, "snap", itoa(i), "info.xml")
			b, _ := os.ReadFile(p)
			s := strings.Replace(string(b), "<value>dnf</value>", "<value>manual</value>", 1)
			s = strings.Replace(s, "<type>pre</type>", "<type>single</type>", 1)
			s = strings.Replace(s, "<type>post</type>", "<type>single</type>", 1)
			s = strings.Replace(s, "</snapshot>", "<userdata><key>basalt</key><value>manual</value></userdata></snapshot>", 1)
			_ = os.WriteFile(p, []byte(s), 0o600)
		}
	}, "snapshots", "propose", "create", "--description-hex", "61")
	if err == nil || !strings.Contains(err.Error(), "taken by hand") {
		t.Fatalf("%v", err)
	}
}
