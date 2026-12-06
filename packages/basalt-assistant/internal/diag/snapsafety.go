package diag

// Safety checks of the Snapshots page's changes, run when a proposal is
// stored and again, by `basalt snapshots guard` and basalt-rollback, when
// it is applied:
//
//   - kernels: kernels live on /boot, outside the snapshots; a rollback is
//     only safe to a root that has the modules of a kernel still on /boot
//     (and its initramfs), else the rolled-back system cannot load the
//     modules for /boot/efi (vfat), an encrypted /home (dm_crypt) and so
//     on, and starts in emergency mode;
//   - a package transaction running: the rpm database lock, or rpm, dnf,
//     dracut, akmods or kernel-install running;
//   - identity: a snapshot number is reused by snapper once the highest
//     one is deleted, so a stored proposal names each snapshot by number,
//     creation date and subvolume UUID;
//   - layout: the layouts a rollback cannot work on.

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/runner"
)

// SafetyPaths are the files the checks read (tests point them elsewhere).
var SafetyPaths = struct {
	Boot, Proc, RPMLock, NvidiaState, Cmdline, Mounts string
}{"/boot", "/proc", "/usr/lib/sysimage/rpm/.rpm.lock", "/var/lib/basalt-nvidia/state", "/proc/cmdline", "/proc/self/mountinfo"}

// BootKernel is a kernel on /boot as a rollback target sees it.
type BootKernel struct {
	Release string `json:"release"`
	// Modules: the target root has a complete modules tree for it
	// (modules.dep and kernel/) with every module its own mounts need.
	Modules bool `json:"modules"`
	// Missing says what is missing when Modules is false and the target
	// has its directory ("" otherwise).
	Missing   string `json:"missing,omitempty"`
	Initramfs bool   `json:"initramfs"` // /boot has its initramfs
	Nvidia    bool   `json:"nvidia"`    // the target root has an NVIDIA module for it
}

// KernelPlan is what a rollback to a root would start with.
type KernelPlan struct {
	Kernels []BootKernel `json:"kernels"`
	// Use is the kernel the rolled-back system starts ("" when none fits).
	Use string `json:"use,omitempty"`
	// TargetModules are the kernels the target root has modules for.
	TargetModules []string `json:"target_modules"`
	// NvidiaMissing: this system uses the NVIDIA driver and the target root
	// has no NVIDIA module for the kernel it would start.
	NvidiaMissing bool `json:"nvidia_missing,omitempty"`
}

var reKernelRelease = regexp.MustCompile(`^[0-9][A-Za-z0-9._+~-]{0,100}$`)

// releaseCmp orders kernel releases (numbers compared as numbers).
func releaseCmp(a, b string) int {
	split := func(s string) []string { return regexp.MustCompile(`[0-9]+|[^0-9]+`).FindAllString(s, -1) }
	x, y := split(a), split(b)
	for i := 0; i < len(x) && i < len(y); i++ {
		if x[i] == y[i] {
			continue
		}
		nx, ex := strconv.Atoi(x[i])
		ny, ey := strconv.Atoi(y[i])
		if ex == nil && ey == nil {
			if nx < ny {
				return -1
			}
			return 1
		}
		return strings.Compare(x[i], y[i])
	}
	return len(x) - len(y)
}

// PlanKernels looks at the kernels on /boot for a rollback to root
// (/.snapshots/N/snapshot): the newest one whose modules are in that root
// and whose initramfs exists is the one it would start.
func PlanKernels(root string, nvidiaInUse bool) KernelPlan {
	var kp KernelPlan
	// Only complete modules trees count as the snapshot's kernels (an
	// empty directory left behind is not one).
	mods, _ := os.ReadDir(filepath.Join(root, "usr/lib/modules"))
	for _, m := range mods {
		if m.IsDir() && reKernelRelease.MatchString(m.Name()) && ModulesProblem(root, m.Name()) == "" {
			kp.TargetModules = append(kp.TargetModules, m.Name())
		}
	}
	sort.Slice(kp.TargetModules, func(i, j int) bool { return releaseCmp(kp.TargetModules[i], kp.TargetModules[j]) > 0 })
	vm, _ := filepath.Glob(filepath.Join(SafetyPaths.Boot, "vmlinuz-*"))
	for _, f := range vm {
		rel := strings.TrimPrefix(filepath.Base(f), "vmlinuz-")
		if strings.Contains(rel, "rescue") || !reKernelRelease.MatchString(rel) {
			continue
		}
		k := BootKernel{Release: rel}
		if st, err := os.Stat(filepath.Join(root, "usr/lib/modules", rel)); err == nil && st.IsDir() {
			k.Missing = ModulesProblem(root, rel)
			k.Modules = k.Missing == ""
			k.Nvidia = hasNvidiaModule(filepath.Join(root, "usr/lib/modules", rel))
		}
		if _, err := os.Stat(filepath.Join(SafetyPaths.Boot, "initramfs-"+rel+".img")); err == nil {
			k.Initramfs = true
		}
		kp.Kernels = append(kp.Kernels, k)
	}
	sort.Slice(kp.Kernels, func(i, j int) bool { return releaseCmp(kp.Kernels[i].Release, kp.Kernels[j].Release) > 0 })
	for _, k := range kp.Kernels {
		if k.Modules && k.Initramfs {
			kp.Use = k.Release
			kp.NvidiaMissing = nvidiaInUse && !k.Nvidia
			break
		}
	}
	return kp
}

// Refusal says why a rollback to that root cannot start, in plain words
// ("" when it can).
func (kp KernelPlan) Refusal() string {
	if kp.Use != "" {
		return ""
	}
	var onBoot []string
	for _, k := range kp.Kernels {
		s := k.Release
		if k.Modules && !k.Initramfs {
			s += " (its initramfs is missing)"
		}
		if k.Missing != "" {
			s += " (" + k.Missing + ")"
		}
		onBoot = append(onBoot, s)
	}
	have := "none"
	if len(kp.TargetModules) > 0 {
		have = strings.Join(kp.TargetModules, ", ")
	}
	return fmt.Sprintf("none of the kernels on /boot (%s) has its modules in that snapshot (it has modules for %s): "+
		"the rolled-back system could not load the drivers for /boot/efi, an encrypted /home and other disks, and would start in emergency mode. "+
		"Going back to it would need one of its kernels (%s) installed on /boot again first",
		strings.Join(onBoot, ", "), have, have)
}

// NeededModules are the kernel modules a start of root needs from its
// kernel: the file systems its fstab mounts at boot, and dm_crypt when its
// crypttab opens a volume (basalt-rollback's needed_modules).
func NeededModules(root string) []string {
	set := map[string]bool{}
	b, _ := os.ReadFile(filepath.Join(root, "etc/fstab"))
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) < 3 || strings.HasPrefix(f[0], "#") {
			continue
		}
		if len(f) >= 4 && regexp.MustCompile(`(^|,)noauto(,|$)`).MatchString(f[3]) {
			continue
		}
		switch f[2] {
		case "vfat", "ext4", "xfs", "btrfs", "f2fs", "exfat", "ntfs3":
			set[f[2]] = true
		case "ext2", "ext3":
			set["ext4"] = true
		}
	}
	c, _ := os.ReadFile(filepath.Join(root, "etc/crypttab"))
	for _, l := range strings.Split(string(c), "\n") {
		if t := strings.TrimSpace(l); t != "" && !strings.HasPrefix(t, "#") {
			set["dm_crypt"] = true
		}
	}
	var out []string
	for m := range set {
		out = append(out, m)
	}
	sort.Strings(out)
	return out
}

// moduleName is a module file's name as modprobe knows it.
func moduleName(path string) string {
	b := filepath.Base(path)
	for _, ext := range []string{".xz", ".zst", ".gz"} {
		b = strings.TrimSuffix(b, ext)
	}
	return strings.ReplaceAll(strings.TrimSuffix(b, ".ko"), "-", "_")
}

// ModulesProblem says why root's modules tree for kernel rel cannot start
// it ("" when it can): modules.dep and kernel/ must be there (an empty or
// partial directory is not a kernel), and each module NeededModules names
// must be built in or present with the files it depends on.
func ModulesProblem(root, rel string) string {
	dir := filepath.Join(root, "usr/lib/modules", rel)
	dep, err := os.ReadFile(filepath.Join(dir, "modules.dep"))
	if st, serr := os.Stat(filepath.Join(dir, "kernel")); err != nil || len(dep) == 0 || serr != nil || !st.IsDir() {
		return "its modules there are missing or incomplete"
	}
	builtin, _ := os.ReadFile(filepath.Join(dir, "modules.builtin"))
	for _, m := range NeededModules(root) {
		ok := false
		for _, l := range strings.Split(string(builtin), "\n") {
			if l != "" && moduleName(l) == m {
				ok = true
				break
			}
		}
		for _, l := range strings.Split(string(dep), "\n") {
			if ok {
				break
			}
			mod, deps, found := strings.Cut(l, ":")
			if !found || moduleName(mod) != m {
				continue
			}
			ok = true
			for _, f := range append([]string{mod}, strings.Fields(deps)...) {
				if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
					ok = false
				}
			}
			break
		}
		if !ok {
			return "no " + m + " module there, which its mounts need"
		}
	}
	return ""
}

func hasNvidiaModule(dir string) bool {
	found := false
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || found {
			return filepath.SkipDir
		}
		if !d.IsDir() && strings.HasPrefix(d.Name(), "nvidia") && strings.Contains(d.Name(), ".ko") {
			found = true
			return filepath.SkipAll
		}
		return nil
	})
	return found
}

// NvidiaInUse: basalt-nvidia says the driver is on (trial or active), or
// its module is loaded.
func NvidiaInUse() bool {
	st := readKVFile(SafetyPaths.NvidiaState)
	if st["mode"] == "active" || st["mode"] == "trial" {
		return true
	}
	b, _ := os.ReadFile(filepath.Join(SafetyPaths.Proc, "modules"))
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "nvidia ") {
			return true
		}
	}
	return false
}

func readKVFile(path string) map[string]string {
	m := map[string]string{}
	b, err := os.ReadFile(path)
	if err != nil {
		return m
	}
	for _, l := range strings.Split(string(b), "\n") {
		if k, v, ok := strings.Cut(l, "="); ok {
			m[k] = v
		}
	}
	return m
}

// busyPrograms are the programs that change the installed system.
// rpm itself is not listed: its transactions hold the database lock
// (checked first), and a running rpm is far more often a query (the
// Snapshots page's own package summaries are).
var busyPrograms = map[string]string{"dnf": "dnf", "dnf5": "dnf", "dnf-3": "dnf", "yum": "dnf",
	"dracut": "dracut (an initramfs is being built)", "akmods": "akmods (a kernel module is being built)",
	"kernel-install": "kernel-install (a kernel is being installed)", "rpm-ostree": "rpm-ostree", "packagekitd": ""}

// TransactionBusy says what changes the installed system right now ("" when
// nothing does): the rpm database's transaction lock held, or one of the
// programs above running. dnf5daemon-server and an idle packagekitd do not
// count; their transactions take the rpm lock.
func TransactionBusy() string {
	if f, err := os.OpenFile(SafetyPaths.RPMLock, os.O_RDONLY, 0); err == nil {
		lk := syscall.Flock_t{Type: syscall.F_WRLCK, Whence: io.SeekStart}
		if syscall.FcntlFlock(f.Fd(), syscall.F_GETLK, &lk) == nil && lk.Type != syscall.F_UNLCK {
			f.Close()
			return fmt.Sprintf("the package database is locked by a transaction (process %d)", lk.Pid)
		}
		f.Close()
	}
	ents, _ := os.ReadDir(SafetyPaths.Proc)
	for _, e := range ents {
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		b, err := os.ReadFile(filepath.Join(SafetyPaths.Proc, e.Name(), "comm"))
		if err != nil {
			continue
		}
		if what := busyPrograms[strings.TrimSpace(string(b))]; what != "" {
			return what + " is running (process " + e.Name() + ")"
		}
	}
	return ""
}

// SnapIdentity names one snapshot beyond its number.
type SnapIdentity struct {
	Number  int    `json:"number"`
	Created string `json:"created"` // info.xml date, UTC "2006-01-02 15:04:05"
	UUID    string `json:"uuid"`
}

// String is the form a proposal stores: N@YYYYMMDDhhmmss@UUID.
func (s SnapIdentity) String() string {
	return strconv.Itoa(s.Number) + "@" + strings.NewReplacer("-", "", ":", "", " ", "").Replace(s.Created) + "@" + s.UUID
}

var reIdentity = regexp.MustCompile(`^([1-9][0-9]{0,6})@([0-9]{14})@([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})$`)

// ParseIdentity reads N@YYYYMMDDhhmmss@UUID.
func ParseIdentity(s string) (SnapIdentity, error) {
	m := reIdentity.FindStringSubmatch(s)
	if m == nil {
		return SnapIdentity{}, fmt.Errorf("%q is not a snapshot identity", s)
	}
	n, _ := strconv.Atoi(m[1])
	c := m[2]
	return SnapIdentity{Number: n, Created: c[0:4] + "-" + c[4:6] + "-" + c[6:8] + " " + c[8:10] + ":" + c[10:12] + ":" + c[12:14], UUID: m[3]}, nil
}

var reSubvolUUID = regexp.MustCompile(`(?m)^\s*UUID:\s*([0-9a-f-]{36})\s*$`)

// Identity reads a snapshot's identity (root: btrfs subvolume show).
func (e *Env) Identity(ctx context.Context, n int) (SnapIdentity, error) {
	id := SnapIdentity{Number: n}
	b, err := e.ReadFile(filepath.Join(e.SnapshotDir, strconv.Itoa(n), "info.xml"))
	if err != nil {
		return id, fmt.Errorf("snapshot %d: %v", n, err)
	}
	s, err := ParseInfoXML(b)
	if err != nil || s.Number != n {
		return id, fmt.Errorf("snapshot %d: unreadable info.xml", n)
	}
	id.Created = s.Date
	res := e.R.Read(ctx, "btrfs", "subvolume", "show", filepath.Join(e.SnapshotDir, strconv.Itoa(n), "snapshot"))
	m := reSubvolUUID.FindStringSubmatch(res.Out)
	if res.Code != 0 || m == nil {
		return id, fmt.Errorf("snapshot %d: btrfs subvolume show: %s", n, firstLine(res.Out))
	}
	id.UUID = m[1]
	return id, nil
}

// LayoutProblem says why rollbacks cannot work on this system's layout
// ("" when they can), from the kernel command line and
// /proc/self/mountinfo (readable without root).
func LayoutProblem(cmdline, mountinfo string) string {
	// A start from the boot menu's snapshot names its subvolume on purpose.
	snapshotStart := strings.Contains(" "+cmdline+" ", " basalt.snapshot=")
	for _, f := range strings.Fields(cmdline) {
		if !snapshotStart && strings.HasPrefix(f, "rootflags=") && (strings.Contains(f, "subvol=") || strings.Contains(f, "subvolid=")) {
			return "the kernel command line names the root subvolume (" + f + "), so the computer would keep starting the same root after a rollback"
		}
	}
	// /boot must be its own file system, not part of the root's btrfs:
	// kernels would roll back with the root and GRUB would look for them
	// in the subvolume it was installed with.
	rootFS, bootFS, bootMounted := "", "", false
	for _, l := range strings.Split(mountinfo, "\n") {
		f := strings.Fields(l)
		if len(f) < 10 {
			continue
		}
		sep := 6
		for sep < len(f) && f[sep] != "-" {
			sep++
		}
		if sep+2 >= len(f) {
			continue
		}
		switch f[4] {
		case "/":
			rootFS = f[sep+1] + " " + f[sep+2]
			if f[sep+1] == "btrfs" && f[3] == "/" {
				return "the system runs from the btrfs top-level subvolume, which cannot be rolled back"
			}
		case "/boot":
			bootFS, bootMounted = f[sep+1]+" "+f[sep+2], true
		}
	}
	if !bootMounted || bootFS == rootFS || strings.HasPrefix(bootFS, "btrfs ") && strings.HasPrefix(rootFS, "btrfs ") && strings.Fields(bootFS)[1] == strings.Fields(rootFS)[1] {
		return "/boot is part of the root's btrfs file system: kernels would roll back with the root and the boot loader could stop finding them. Basalt OS keeps /boot on its own partition"
	}
	return ""
}

// selinuxType is the policy a root uses (SELINUXTYPE in its config).
func selinuxType(root string) string {
	if t := readKVFile(filepath.Join(root, "etc/selinux/config"))["SELINUXTYPE"]; t != "" && !strings.ContainsAny(t, "/.") {
		return strings.TrimSpace(t)
	}
	return "targeted"
}

// fileContexts are the file context lines of root's policy (file_contexts,
// .local and the path equivalences), whitespace normalized; ok is false
// when root has none.
func fileContexts(root string) (lines []string, ok bool) {
	dir := filepath.Join(root, "etc/selinux", selinuxType(root), "contexts/files")
	for _, name := range []string{"file_contexts", "file_contexts.local", "file_contexts.subs", "file_contexts.subs_dist"} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		if name == "file_contexts" {
			ok = true
		}
		for _, l := range strings.Split(string(b), "\n") {
			if f := strings.Fields(l); len(f) > 0 && !strings.HasPrefix(f[0], "#") {
				lines = append(lines, name+" "+strings.Join(f, " "))
			}
		}
	}
	return lines, ok
}

// literalPrefix is the part of a file context's path expression before its
// first regular expression character.
func literalPrefix(expr string) string {
	if i := strings.IndexAny(expr, `.^$*+?()[]{}|\`); i >= 0 {
		return expr[:i]
	}
	return expr
}

// contextsFor are the lines that can label files under mount point m: an
// expression whose literal part is inside m, or that m is inside of.
func contextsFor(lines []string, m string) []string {
	var out []string
	for _, l := range lines {
		f := strings.Fields(l)
		if len(f) < 2 {
			continue
		}
		relevant := false
		for _, expr := range f[1:] {
			if !strings.HasPrefix(expr, "/") {
				break
			}
			lit := literalPrefix(expr)
			if strings.HasPrefix(lit, m) || strings.HasPrefix(m, lit) {
				relevant = true
			}
			if f[0] == "file_contexts" || f[0] == "file_contexts.local" {
				break // only the path; the rest is the context
			}
		}
		if relevant {
			out = append(out, l)
		}
	}
	sort.Strings(out)
	return out
}

// RelabelMounts are the data volumes (mount points under /var and /srv,
// from mountinfo) whose files a rollback from the running root (cur) to
// target must relabel: those whose file contexts differ between the two
// policies. A policy change that does not touch their file contexts (a
// plain semodule change elsewhere) relabels nothing. When a root's file
// contexts cannot be read but both have a policy, every such volume is
// named.
func RelabelMounts(cur, target, mountinfo string) []string {
	a, okA := fileContexts(cur)
	b, okB := fileContexts(target)
	var mounts []string
	seen := map[string]bool{}
	for _, l := range strings.Split(mountinfo, "\n") {
		f := strings.Fields(l)
		if len(f) < 5 || seen[f[4]] {
			continue
		}
		m := f[4]
		if (strings.HasPrefix(m, "/var/") || m == "/srv" || strings.HasPrefix(m, "/srv/")) && !strings.ContainsAny(m, " \\") {
			seen[m] = true
			mounts = append(mounts, m)
		}
	}
	sort.Strings(mounts)
	if !okA && !okB {
		return nil
	}
	var out []string
	for _, m := range mounts {
		if !okA || !okB || strings.Join(contextsFor(a, m), "\n") != strings.Join(contextsFor(b, m), "\n") {
			out = append(out, m)
		}
	}
	return out
}

// OfflineUpdatePrepared: root has an update prepared for its next start:
// the /system-update link (written when the restart into it is chosen),
// dnf5's offline transaction downloaded and waiting (its state file says
// download-complete or ready, before the link exists), or PackageKit's
// prepared update (GNOME Software).
func OfflineUpdatePrepared(root string) bool {
	if _, err := os.Lstat(filepath.Join(root, "system-update")); err == nil {
		return true
	}
	b, _ := os.ReadFile(filepath.Join(root, "usr/lib/sysimage/libdnf5/offline/offline-transaction-state.toml"))
	for _, l := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(l, "=")
		if ok && strings.TrimSpace(k) == "status" {
			if st := strings.Trim(strings.TrimSpace(v), `"`); st == "download-complete" || st == "ready" {
				return true
			}
		}
	}
	if st, err := os.Stat(filepath.Join(root, "var/lib/PackageKit/prepared-update")); err == nil && st.Size() > 0 {
		return true
	}
	return false
}

// DataVolumes are the data volumes present that a rollback does not touch
// and whose content may not suit older software (databases, containers,
// virtual machines). mountinfo lists the mounts.
func DataVolumes(mountinfo string) []string {
	var out []string
	watch := map[string]string{"/var/lib/containers": "containers (/var/lib/containers)", "/var/lib/pgsql": "PostgreSQL (/var/lib/pgsql)",
		"/var/lib/mysql": "MySQL or MariaDB (/var/lib/mysql)", "/var/lib/libvirt": "virtual machines (/var/lib/libvirt)",
		"/var/lib/libvirt/images": "virtual machine disks (/var/lib/libvirt/images)",
		"/var/log":                "logs (/var/log)", "/var/cache": "caches (/var/cache)", "/srv": "/srv", "/home": "your files (/home)"}
	seen := map[string]bool{}
	for _, l := range strings.Split(mountinfo, "\n") {
		f := strings.Fields(l)
		if len(f) > 4 {
			if w, ok := watch[f[4]]; ok && !seen[f[4]] {
				seen[f[4]] = true
				out = append(out, w)
			}
		}
	}
	// A database in a directory of the root itself rolls back with it;
	// only its own volume stays.
	for _, d := range []string{"/var/lib/pgsql", "/var/lib/mysql"} {
		if seen[d] {
			continue
		}
		if ents, err := os.ReadDir(d); err == nil && len(ents) > 0 {
			out = append(out, watch[d]+", which is in the root: it goes back too")
		}
	}
	sort.Strings(out)
	return out
}

// packageKitChangeRoles are the PackageKit transaction roles that change
// the installed system (PkRoleEnum: install-files, install-packages,
// remove-packages, update-packages, repair-system, upgrade-system).
var packageKitChangeRoles = map[string]bool{"10": true, "11": true, "14": true, "21": true, "28": true, "32": true}

var reBusctlPath = regexp.MustCompile(`"(/[0-9A-Za-z_/]+)"`)

// PackageKitBusy says when PackageKit (GNOME Software's back end) runs a
// transaction that changes software ("" otherwise, or when it is not
// running: it is never started by this check). Its downloads and cache
// refreshes do not count; its commit holds the rpm lock too.
func PackageKitBusy(ctx context.Context, r runner.Reader) string {
	own := r.Read(ctx, "busctl", "call", "org.freedesktop.DBus", "/org/freedesktop/DBus", "org.freedesktop.DBus",
		"NameHasOwner", "s", "org.freedesktop.PackageKit")
	if own.Code != 0 || strings.TrimSpace(own.Out) != "b true" {
		return ""
	}
	list := r.Read(ctx, "busctl", "--json=short", "call", "org.freedesktop.PackageKit", "/org/freedesktop/PackageKit",
		"org.freedesktop.PackageKit", "GetTransactionList")
	if list.Code != 0 {
		return ""
	}
	for _, m := range reBusctlPath.FindAllStringSubmatch(list.Out, -1) {
		role := r.Read(ctx, "busctl", "get-property", "org.freedesktop.PackageKit", m[1], "org.freedesktop.PackageKit.Transaction", "Role")
		if f := strings.Fields(role.Out); role.Code == 0 && len(f) == 2 && packageKitChangeRoles[f[1]] {
			return "GNOME Software (PackageKit) is installing, updating or removing software"
		}
	}
	return ""
}

// PendingChange says what change of the installed system waits or runs
// besides a package transaction ("" when none): an update prepared for the
// next start of root, or a PackageKit transaction that changes software.
func PendingChange(ctx context.Context, r runner.Reader, root string) string {
	if OfflineUpdatePrepared(root) {
		return "an update is prepared for the next start: restart to install it first, or cancel it (sudo dnf offline clean)"
	}
	return PackageKitBusy(ctx, r)
}
