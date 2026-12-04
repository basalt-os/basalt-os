package diag

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/runner"
)

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A kernel is usable only with a complete modules tree and the modules the
// root's own mounts need: an empty directory left behind is not a kernel.
func TestModulesProblem(t *testing.T) {
	root, k := t.TempDir(), "6.19.10-300.fc44.x86_64"
	d := filepath.Join(root, "usr/lib/modules", k)
	_ = os.MkdirAll(d, 0o755)
	if ModulesProblem(root, k) == "" {
		t.Error("an empty modules directory was accepted")
	}
	write(t, filepath.Join(root, "etc/fstab"), "UUID=a / btrfs subvol=root 0 0\nUUID=c /boot/efi vfat umask=0077 0 2\nUUID=d /mnt/x xfs noauto 0 0\n")
	write(t, filepath.Join(root, "etc/crypttab"), "# none yet\nluks-d UUID=d /etc/cryptsetup-keys.d/luks-d.key\n")
	write(t, filepath.Join(d, "modules.dep"), "kernel/fs/fat/vfat.ko.xz: kernel/fs/fat/fat.ko.xz\nkernel/fs/fat/fat.ko.xz:\n")
	write(t, filepath.Join(d, "modules.builtin"), "kernel/fs/btrfs/btrfs.ko\n")
	write(t, filepath.Join(d, "kernel/fs/fat/vfat.ko.xz"), "")
	if p := ModulesProblem(root, k); !strings.Contains(p, "dm_crypt") {
		t.Errorf("dm_crypt missing not said: %q", p)
	}
	write(t, filepath.Join(d, "modules.dep"), "kernel/fs/fat/vfat.ko.xz: kernel/fs/fat/fat.ko.xz\nkernel/fs/fat/fat.ko.xz:\nkernel/drivers/md/dm-crypt.ko.xz:\n")
	write(t, filepath.Join(d, "kernel/drivers/md/dm-crypt.ko.xz"), "")
	if p := ModulesProblem(root, k); !strings.Contains(p, "vfat") {
		t.Errorf("vfat's dependency fat.ko missing not said: %q", p)
	}
	write(t, filepath.Join(d, "kernel/fs/fat/fat.ko.xz"), "")
	if p := ModulesProblem(root, k); p != "" {
		t.Errorf("complete: %q", p)
	}
	if got := strings.Join(NeededModules(root), ","); got != "btrfs,dm_crypt,vfat" {
		t.Errorf("needed %s", got)
	}
}

// Only the data volumes whose file contexts differ are relabeled; a policy
// change that does not touch them relabels nothing.
func TestRelabelMounts(t *testing.T) {
	cur, old := t.TempDir(), t.TempDir()
	fc := func(root, body string) {
		write(t, filepath.Join(root, "etc/selinux/config"), "SELINUX=enforcing\nSELINUXTYPE=targeted\n")
		write(t, filepath.Join(root, "etc/selinux/targeted/contexts/files/file_contexts"), body)
	}
	base := "/.*\tsystem_u:object_r:default_t:s0\n/var/log(/.*)?\tsystem_u:object_r:var_log_t:s0\n/var/lib/containers(/.*)?\tsystem_u:object_r:container_var_lib_t:s0\n/usr/bin/foo\t--\tsystem_u:object_r:bin_t:s0\n"
	mi := "22 1 0:30 /root / rw - btrfs /dev/x rw\n24 22 0:30 /var_log /var/log rw - btrfs /dev/x rw\n25 22 0:30 /c /var/lib/containers rw - btrfs /dev/x rw\n26 22 0:30 /i /var/lib/libvirt/images rw - btrfs /dev/x rw\n27 22 0:33 / /home rw - ext4 /dev/y rw\n"
	fc(cur, base)
	fc(old, base+"/usr/bin/bar\t--\tsystem_u:object_r:bin_t:s0\n")
	if m := RelabelMounts(cur, old, mi); len(m) != 0 {
		t.Errorf("a change outside the data volumes relabels %v", m)
	}
	fc(old, strings.Replace(base, "container_var_lib_t", "var_lib_t", 1))
	if m := strings.Join(RelabelMounts(cur, old, mi), ","); m != "/var/lib/containers" {
		t.Errorf("containers' contexts changed: relabel %q", m)
	}
	fc(old, strings.Replace(base, "default_t", "unlabeled_t", 1))
	if m := strings.Join(RelabelMounts(cur, old, mi), ","); m != "/var/lib/containers,/var/lib/libvirt/images,/var/log" {
		t.Errorf("a generic rule changed: relabel %q", m)
	}
}

func TestOfflineUpdatePrepared(t *testing.T) {
	root := t.TempDir()
	if OfflineUpdatePrepared(root) {
		t.Error("none prepared")
	}
	_ = os.Symlink("/var/lib/dnf/offline", filepath.Join(root, "system-update"))
	if !OfflineUpdatePrepared(root) {
		t.Error("the /system-update link was not seen")
	}
	// dnf5: downloaded and waiting, before `dnf offline reboot` makes the link.
	r2 := t.TempDir()
	st := filepath.Join(r2, "usr/lib/sysimage/libdnf5/offline/offline-transaction-state.toml")
	write(t, st, "[offline-transaction-state]\nverb = \"upgrade\"\nstatus = \"download-complete\"\n")
	if !OfflineUpdatePrepared(r2) {
		t.Error("dnf5's prepared offline transaction was not seen")
	}
	write(t, st, "[offline-transaction-state]\nstatus = \"transaction-complete\"\n")
	if OfflineUpdatePrepared(r2) {
		t.Error("a finished offline transaction counted")
	}
	r3 := t.TempDir()
	write(t, filepath.Join(r3, "var/lib/PackageKit/prepared-update"), "[update]\nprepared_ids=x\n")
	if !OfflineUpdatePrepared(r3) {
		t.Error("PackageKit's prepared update was not seen")
	}
}

type pkFake map[string]runner.Result

func (f pkFake) Read(_ context.Context, argv ...string) runner.Result {
	return f[strings.Join(argv, " ")]
}

// PackageKit installing counts; its cache refresh does not; when it is not
// running it is never started.
func TestPackageKitBusy(t *testing.T) {
	own := "busctl call org.freedesktop.DBus /org/freedesktop/DBus org.freedesktop.DBus NameHasOwner s org.freedesktop.PackageKit"
	list := "busctl --json=short call org.freedesktop.PackageKit /org/freedesktop/PackageKit org.freedesktop.PackageKit GetTransactionList"
	role := "busctl get-property org.freedesktop.PackageKit /42_abc org.freedesktop.PackageKit.Transaction Role"
	f := pkFake{own: {Out: "b false\n"}}
	if PackageKitBusy(context.Background(), f) != "" {
		t.Error("not running")
	}
	f = pkFake{own: {Out: "b true\n"}, list: {Out: `{"type":"ao","data":[["/42_abc"]]}`}, role: {Out: "u 13\n"}}
	if PackageKitBusy(context.Background(), f) != "" {
		t.Error("a cache refresh counted")
	}
	f[role] = runner.Result{Out: "u 21\n"}
	if !strings.Contains(PackageKitBusy(context.Background(), f), "PackageKit") {
		t.Error("an update did not count")
	}
}

// A refusal names as the snapshot's kernels only complete modules trees:
// an empty directory left behind is not offered as a way back.
func TestRefusalNamesOnlyCompleteKernels(t *testing.T) {
	boot, root := t.TempDir(), t.TempDir()
	old := SafetyPaths.Boot
	SafetyPaths.Boot = boot
	defer func() { SafetyPaths.Boot = old }()
	write(t, filepath.Join(boot, "vmlinuz-7.3.6-200.fc44.x86_64"), "")
	write(t, filepath.Join(boot, "initramfs-7.3.6-200.fc44.x86_64.img"), "")
	_ = os.MkdirAll(filepath.Join(root, "usr/lib/modules/7.3.6-200.fc44.x86_64"), 0o755)
	write(t, filepath.Join(root, "usr/lib/modules/6.19.10-300.fc44.x86_64/modules.dep"), "kernel/x.ko.xz:\n")
	_ = os.MkdirAll(filepath.Join(root, "usr/lib/modules/6.19.10-300.fc44.x86_64/kernel"), 0o755)
	r := PlanKernels(root, false).Refusal()
	if !strings.Contains(r, "it has modules for 6.19.10-300.fc44.x86_64)") || strings.Contains(r, "one of its kernels (7.3.6") {
		t.Errorf("%s", r)
	}
}
