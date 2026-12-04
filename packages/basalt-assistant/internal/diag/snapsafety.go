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
	"crypto/sha256"
	"encoding/hex"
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
)

// SafetyPaths are the files the checks read (tests point them elsewhere).
var SafetyPaths = struct {
	Boot, Proc, RPMLock, NvidiaState, Cmdline, Mounts string
}{"/boot", "/proc", "/usr/lib/sysimage/rpm/.rpm.lock", "/var/lib/basalt-nvidia/state", "/proc/cmdline", "/proc/self/mountinfo"}

// BootKernel is a kernel on /boot as a rollback target sees it.
type BootKernel struct {
	Release   string `json:"release"`
	Modules   bool   `json:"modules"`   // the target root has /usr/lib/modules/RELEASE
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
	mods, _ := os.ReadDir(filepath.Join(root, "usr/lib/modules"))
	for _, m := range mods {
		if m.IsDir() && reKernelRelease.MatchString(m.Name()) {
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
			k.Modules = true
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

// PolicyDigest is the SHA-256 of the loaded SELinux policy file of a root
// ("" when there is none).
func PolicyDigest(root string) string {
	ms, _ := filepath.Glob(filepath.Join(root, "etc/selinux/targeted/policy/policy.*"))
	if len(ms) == 0 {
		return ""
	}
	sort.Strings(ms)
	b, err := os.ReadFile(ms[len(ms)-1])
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// DataVolumes are the data volumes present that a rollback does not touch
// and whose content may not suit older software (databases, containers,
// virtual machines). mountinfo lists the mounts.
func DataVolumes(mountinfo string) []string {
	var out []string
	watch := map[string]string{"/var/lib/containers": "containers (/var/lib/containers)", "/var/lib/pgsql": "PostgreSQL (/var/lib/pgsql)",
		"/var/lib/mysql": "MySQL or MariaDB (/var/lib/mysql)", "/var/lib/libvirt": "virtual machines (/var/lib/libvirt)",
		"/var/log": "logs (/var/log)", "/var/cache": "caches (/var/cache)", "/srv": "/srv", "/home": "your files (/home)"}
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
