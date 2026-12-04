package diag

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPlanKernels(t *testing.T) {
	boot, root := t.TempDir(), t.TempDir()
	old := SafetyPaths.Boot
	SafetyPaths.Boot = boot
	defer func() { SafetyPaths.Boot = old }()
	touch := func(dir, f string) { _ = os.WriteFile(filepath.Join(dir, f), nil, 0o644) }
	for _, k := range []string{"6.19.10-300.fc44.x86_64", "7.2.8-200.fc44.x86_64", "7.10.1-200.fc44.x86_64"} {
		touch(boot, "vmlinuz-"+k)
		touch(boot, "initramfs-"+k+".img")
	}
	touch(boot, "vmlinuz-0-rescue-abc")
	_ = os.MkdirAll(filepath.Join(root, "usr/lib/modules/6.1.0-100.fc44.x86_64"), 0o755)
	kp := PlanKernels(root, false)
	_ = os.MkdirAll(filepath.Join(root, "usr/lib/modules/6.1.0-100.fc44.x86_64/kernel"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "usr/lib/modules/6.1.0-100.fc44.x86_64/modules.dep"), []byte("kernel/x.ko.xz:\n"), 0o644)
	kp = PlanKernels(root, false)
	if kp.Use != "" || !strings.Contains(kp.Refusal(), "none of the kernels on /boot (7.10.1-200.fc44.x86_64, 7.2.8-200.fc44.x86_64, 6.19.10-300.fc44.x86_64)") ||
		!strings.Contains(kp.Refusal(), "6.1.0-100.fc44.x86_64") {
		t.Fatalf("refusal: %+v %q", kp, kp.Refusal())
	}
	// Two of them in the root: the newest (numerically: 7.10 after 7.2).
	for _, k := range []string{"7.2.8-200.fc44.x86_64", "7.10.1-200.fc44.x86_64"} {
		_ = os.MkdirAll(filepath.Join(root, "usr/lib/modules", k, "kernel"), 0o755)
		_ = os.WriteFile(filepath.Join(root, "usr/lib/modules", k, "modules.dep"), []byte("kernel/x.ko.xz:\n"), 0o644)
	}
	if kp = PlanKernels(root, true); kp.Use != "7.10.1-200.fc44.x86_64" || !kp.NvidiaMissing {
		t.Fatalf("use: %+v", kp)
	}
	_ = os.MkdirAll(filepath.Join(root, "usr/lib/modules/7.10.1-200.fc44.x86_64/extra"), 0o755)
	touch(filepath.Join(root, "usr/lib/modules/7.10.1-200.fc44.x86_64/extra"), "nvidia.ko.xz")
	if kp = PlanKernels(root, true); kp.NvidiaMissing {
		t.Fatalf("nvidia module present: %+v", kp)
	}
	_ = os.Remove(filepath.Join(boot, "initramfs-7.10.1-200.fc44.x86_64.img"))
	if kp = PlanKernels(root, false); kp.Use != "7.2.8-200.fc44.x86_64" {
		t.Fatalf("without its initramfs: %+v", kp)
	}
}

func TestLayoutProblem(t *testing.T) {
	good := "22 1 0:30 /root / rw - btrfs /dev/vda3 rw,subvol=/root\n23 22 252:2 / /boot rw - ext4 /dev/vda2 rw\n"
	if p := LayoutProblem("ro quiet", good); p != "" {
		t.Errorf("supported layout: %s", p)
	}
	// The boot menu's snapshot entry names its subvolume.
	if p := LayoutProblem("ro rootflags=subvol=root/.snapshots/176/snapshot basalt.snapshot=176", good); p != "" {
		t.Errorf("a start from the boot menu: %s", p)
	}
	cases := map[string][2]string{
		"top level":         {"ro", "22 1 0:30 / / rw - btrfs /dev/vda3 rw,subvolid=5\n23 22 252:2 / /boot rw - ext4 /dev/vda2 rw\n"},
		"rootflags":         {"ro rootflags=subvol=root", good},
		"boot in the root":  {"ro", "22 1 0:30 /root / rw - btrfs /dev/vda3 rw,subvol=/root\n"},
		"boot as subvolume": {"ro", "22 1 0:30 /root / rw - btrfs /dev/vda3 rw,subvol=/root\n23 22 0:30 /boot /boot rw - btrfs /dev/vda3 rw\n"},
	}
	for name, c := range cases {
		if p := LayoutProblem(c[0], c[1]); p == "" {
			t.Errorf("%s: not seen", name)
		}
	}
}

func TestIdentity(t *testing.T) {
	id := SnapIdentity{Number: 12, Created: "2026-12-04 08:22:40", UUID: "0f1e2d3c-4b5a-6978-8796-a5b4c3d2e1f0"}
	back, err := ParseIdentity(id.String())
	if err != nil || back != id || id.String() != "12@20261204082240@0f1e2d3c-4b5a-6978-8796-a5b4c3d2e1f0" {
		t.Fatalf("%q %+v %v", id.String(), back, err)
	}
	for _, bad := range []string{"12", "12@2026@x", "0@20261204082240@0f1e2d3c-4b5a-6978-8796-a5b4c3d2e1f0", "12@20261204082240@../../x"} {
		if _, err := ParseIdentity(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestTransactionBusyByProcess(t *testing.T) {
	proc := t.TempDir()
	old := SafetyPaths
	SafetyPaths.Proc, SafetyPaths.RPMLock = proc, filepath.Join(proc, "no-lock")
	defer func() { SafetyPaths = old }()
	mk := func(pid, comm string) {
		_ = os.MkdirAll(filepath.Join(proc, pid), 0o755)
		_ = os.WriteFile(filepath.Join(proc, pid, "comm"), []byte(comm+"\n"), 0o644)
	}
	mk("1", "systemd")
	mk("20", "packagekitd")
	mk("21", "rpm") // a query: transactions hold the lock
	if why := TransactionBusy(); why != "" {
		t.Errorf("idle: %q", why)
	}
	mk("42", "dracut")
	if why := TransactionBusy(); !strings.Contains(why, "dracut") {
		t.Errorf("dracut: %q", why)
	}
}

// An unfinished change (a pre snapshot without its post) is never in a
// cleanup, however old.
func TestUnfinishedKeptByCleanup(t *testing.T) {
	snaps := sampleSnaps()
	snaps = append(snaps[:1], append([]Snapshot{snap(1000, "pre", 0, t0.Add(30*time.Minute), "dnf5 upgrade", map[string]string{"basalt": "dnf"})}, snaps[1:]...)...)
	p := BuildPage(PageInput{Snaps: snaps, Subvols: SubvolInfo{ByID: map[int]int{}}, Now: t0.Add(48 * time.Hour)})
	for _, n := range p.Cleanup.Snapshots {
		if n == 1000 {
			t.Fatalf("an unfinished change in the cleanup: %v", p.Cleanup.Snapshots)
		}
	}
	for _, e := range p.Entries {
		if e.Number == 1000 && e.Keep != "unfinished" && e.Keep != "newest" {
			t.Errorf("keep %q", e.Keep)
		}
	}
}
