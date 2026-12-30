package steps

import (
	"slices"
	"strings"
	"testing"

	"github.com/basalt-os/basalt-os/packages/basalt-installer/internal/plan"
	"github.com/basalt-os/basalt-os/packages/basalt-installer/internal/probe"
)

const (
	gib = int64(1) << 30
	mib = int64(1) << 20
)

// dualFacts is a laptop with two NVMe disks: nvme0n1 holds Windows
// (ESP, MSR, a BitLocker C: and an NTFS data partition), an old Fedora
// (/boot ext4 and a btrfs root) and 100 GiB of free space; nvme1n1 holds
// a LUKS volume (another system's /home) and must never be touched.
func dualFacts() probe.Facts {
	sec := int64(512)
	part := func(disk string, n int, start, size int64, typ, fs, label string) probe.Partition {
		return probe.Partition{Path: PartitionPath(disk, n), Number: n, Start: start / sec, Sectors: size / sec, Bytes: size,
			Type: typ, FSType: fs, Label: label, UUID: strings.Repeat(string(rune('a'+n)), 8), PartUUID: strings.Repeat(string(rune('a'+n)), 8) + "-0000-0000-0000-000000000000", Disk: disk}
	}
	d0 := "/dev/nvme0n1"
	win := probe.Disk{Name: "nvme0n1", Path: d0, SizeBytes: 512 * gib, Model: "WD Black SN770", Serial: "W123", Tran: "nvme", Table: "gpt", SectorSize: 512,
		Contents: "6 partitions"}
	win.Partitions = []probe.Partition{
		part(d0, 1, 1*mib, 260*mib, probe.TypeESP, "vfat", "SYSTEM"),
		part(d0, 2, 261*mib, 16*mib, probe.TypeMSR, "", ""),
		part(d0, 3, 277*mib, 200*gib, probe.TypeWindows, "BitLocker", ""),
		part(d0, 4, 201*gib, 100*gib, probe.TypeWindows, "ntfs", "DATA"),
		part(d0, 5, 301*gib, 1*gib, "0fc63daf-8483-4772-8e79-3d69d8477de4", "ext4", "boot"),
		part(d0, 6, 302*gib, 100*gib, "0fc63daf-8483-4772-8e79-3d69d8477de4", "btrfs", "fedora"),
	}
	win.Free = []probe.Region{{Start: 402 * gib / sec, Sectors: 100 * gib / sec, Bytes: 100 * gib}}
	d1 := "/dev/nvme1n1"
	data := probe.Disk{Name: "nvme1n1", Path: d1, SizeBytes: 1900 * gib, Model: "Samsung 990", Serial: "S456", Tran: "nvme", Table: "gpt", SectorSize: 512,
		Contents: "1 partition: crypto_LUKS"}
	data.Partitions = []probe.Partition{part(d1, 1, 1*mib, 1400*gib, "0fc63daf-8483-4772-8e79-3d69d8477de4", "crypto_LUKS", "")}
	f := probe.Facts{UEFI: true, SecureBoot: "enabled", TPM2: true, Arch: "x86_64", MemoryMiB: 32768, Release: 44,
		Disks: []probe.Disk{win, data}, SecureBootDB: probe.SecureBootDB{Read: true, WindowsCA: true, UEFICA: true},
		BootEntries: []probe.BootEntry{{Num: "0000", Name: "Windows Boot Manager", PartUUID: win.Partitions[0].PartUUID, Loader: `\EFI\Microsoft\Boot\bootmgfw.efi`},
			{Num: "0001", Name: "Fedora", PartUUID: win.Partitions[0].PartUUID, Loader: `\EFI\fedora\shimx64.efi`}}}
	for i := range f.Disks {
		probe.DescribeHolds(&f.Disks[i], f.BootEntries)
	}
	return f
}

func dualPlan() plan.Plan {
	p := basePlan("/dev/nvme0n1")
	p.Target.Wipe = false
	return p
}

// Installing alongside writes only the new partitions; the Windows and
// Fedora partitions and the other disk appear only as untouched.
func TestAlongsideTouchesOnlyNewPartitions(t *testing.T) {
	f := dualFacts()
	r, list := generate(t, dualPlan(), f)
	if err := CheckSafety(r, list); err != nil {
		t.Fatal(err)
	}
	for _, s := range list {
		c := s.Command()
		for _, dev := range []string{"nvme0n1p1 ", "nvme0n1p3", "nvme0n1p4", "nvme0n1p5", "nvme0n1p6", "nvme1n1"} {
			if strings.Contains(c+" ", "/dev/"+dev) && !strings.HasPrefix(s.Title, "List the other systems") {
				t.Errorf("step %q names %s: %s", s.Title, dev, c)
			}
		}
		if strings.Contains(c, "--zap-all") || strings.Contains(c, "--clear") {
			t.Errorf("the partition table is rewritten: %s", c)
		}
	}
	if len(r.NewParts) != 3 || r.NewParts[0].Number != 7 {
		t.Fatalf("new partitions: %+v", r.NewParts)
	}
	plan := DiskPlan(r)
	for _, want := range []string{"WD Black SN770, serial W123", "untouched  /dev/nvme0n1p3", "untouched  /dev/nvme0n1p6", "Samsung 990, serial S456", "untouched (LUKS encrypted volume /dev/nvme1n1p1)",
		"new        /dev/nvme0n1p7"} {
		if !strings.Contains(plan, want) {
			t.Errorf("disk plan lacks %q:\n%s", want, plan)
		}
	}
	// The boot menu lists Windows and the old Fedora: their ESP is
	// searched read-only.
	_, menu := mustFind(t, list, "basalt-installer other-systems")
	if !strings.Contains(menu.Command(), "/dev/nvme0n1p1=") {
		t.Errorf("the Windows ESP is not searched: %s", menu.Command())
	}
	// os-prober never runs (it mounts btrfs read-write). It cannot be
	// excluded: grub2-tools requires it on Fedora 44 (found in the VM).
	if _, dnfStep := mustFind(t, list, "dnf --assumeyes"); strings.Contains(dnfStep.Command(), "--exclude=os-prober") {
		t.Error("excluding os-prober makes grub2-tools uninstallable")
	}
	_, dg := mustFind(t, list, "/etc/default/grub")
	if !strings.Contains(dg.Write.Content, "GRUB_DISABLE_OS_PROBER=true") {
		t.Errorf("/etc/default/grub lets os-prober run:\n%s", dg.Write.Content)
	}
	_, mk := find(list, "grub2-mkconfig")
	if i, _ := find(list, "other-systems"); i < 0 || mk.Title == "" {
		t.Fatal("no grub2-mkconfig after the other systems")
	}
}

// Reusing the old Fedora root for the system formats exactly that
// partition and nothing else.
func TestCustomReuseFormatsOnlyTheChosenPartition(t *testing.T) {
	f := dualFacts()
	p := dualPlan()
	p.Target.System = "/dev/nvme0n1p6"
	p.Target.Boot = "/dev/nvme0n1p5"
	p.Target.ESP = "/dev/nvme0n1p1"
	// Sharing an ESP that carries another Fedora's boot loader is refused.
	if is := plan.Validate(p, &f, ""); !hasErr(is, "target.esp") {
		t.Fatalf("an ESP with another Fedora's EFI/fedora must not be shared: %v", is)
	}
	p.Target.ESP = ""
	r, list := generate(t, p, f)
	if r.SystemDev != "/dev/nvme0n1p6" || r.BootDev != "/dev/nvme0n1p5" || len(r.NewParts) != 1 || r.NewParts[0].Role != "esp" {
		t.Fatalf("resolved: system %s boot %s new %+v", r.SystemDev, r.BootDev, r.NewParts)
	}
	mustFind(t, list, "cryptsetup luksFormat --batch-mode --type luks2 --uuid "+r.LUKSUUID+" --label basalt --key-file /run/basalt-installer/luks.key /dev/nvme0n1p6")
	mustFind(t, list, "mkfs.ext4 -q -F -L boot -U "+r.BootUUID+" /dev/nvme0n1p5")
	for _, s := range list {
		for _, dev := range []string{"/dev/nvme0n1p3", "/dev/nvme0n1p4", "/dev/nvme1n1"} {
			if strings.Contains(s.Command(), dev) {
				t.Errorf("step %q names %s", s.Title, dev)
			}
		}
	}
	if dp := DiskPlan(r); !strings.Contains(dp, "FORMATTED  /dev/nvme0n1p6") || !strings.Contains(dp, "FORMATTED  /dev/nvme0n1p5") {
		t.Errorf("the disk plan does not show the formatted partitions:\n%s", dp)
	}
}

func hasErr(is plan.Issues, field string) bool {
	for _, i := range is {
		if i.Severity == plan.Error && i.Field == field {
			return true
		}
	}
	return false
}

// The validator refuses to format Windows, NTFS or BitLocker data, the
// ESP and the adopted /home; LUKS and Linux file systems need a warning.
func TestReuseValidation(t *testing.T) {
	f := dualFacts()
	for _, c := range []struct {
		dev  string
		err  bool
		what string
	}{
		{"/dev/nvme0n1p3", true, "BitLocker C:"},
		{"/dev/nvme0n1p4", true, "NTFS data"},
		{"/dev/nvme0n1p2", true, "Microsoft reserved"},
		{"/dev/nvme0n1p1", true, "the ESP"},
		{"/dev/nvme1n1p1", true, "a partition of another disk"},
		{"/dev/nvme0n1p6", false, "the old Linux root (warning)"},
	} {
		p := dualPlan()
		p.Target.System = c.dev
		is := plan.Validate(p, &f, "")
		if got := hasErr(is, "target.system"); got != c.err {
			t.Errorf("%s (%s): error %v, want %v: %v", c.dev, c.what, got, c.err, is)
		}
	}
	p := dualPlan()
	p.Target.System = "/dev/nvme0n1p6"
	warned := false
	for _, i := range plan.Validate(p, &f, "") {
		warned = warned || (i.Severity == plan.Warning && i.Field == "target.system" && strings.Contains(i.Message, "everything on it is lost"))
	}
	if !warned {
		t.Error("reusing a Linux root needs a warning that its files are lost")
	}
	// A LUKS volume on the target disk: a warning, it is chosen.
	f.Disks[0].Partitions[5].FSType = "crypto_LUKS"
	if hasErr(plan.Validate(p, &f, ""), "target.system") {
		t.Error("a chosen LUKS partition may be reused (with a warning)")
	}
	// Reuse with wipe is refused.
	p.Target.Wipe = true
	if !hasErr(plan.Validate(p, &f, ""), "target.boot") {
		t.Error("reuse together with wipe must be refused")
	}
}

// CheckSafety catches any step that would write to an unchosen partition,
// another disk, or rewrite the table of a disk that keeps its partitions.
func TestCheckSafetyRefuses(t *testing.T) {
	f := dualFacts()
	r, list := generate(t, dualPlan(), f)
	for _, bad := range []Step{
		{Title: "format Windows", Argv: []string{"mkfs.btrfs", "--force", "/dev/nvme0n1p3"}},
		{Title: "wipe the data disk", Argv: []string{"wipefs", "--all", "/dev/nvme1n1"}},
		{Title: "zap", Argv: []string{"sgdisk", "--zap-all", "/dev/nvme0n1"}},
		{Title: "delete Fedora", Argv: []string{"sgdisk", "--delete=6", "/dev/nvme0n1"}},
		{Title: "other table", Argv: []string{"sgdisk", "--new=2:0:+1G", "/dev/nvme1n1"}},
		{Title: "luks over the home", Argv: []string{"cryptsetup", "luksFormat", "/dev/nvme1n1p1"}},
		{Title: "enroll on the home", Argv: []string{"systemd-cryptenroll", "--tpm2-device=auto", "/dev/nvme1n1p1"}},
		{Title: "dd", Argv: []string{"dd", "if=/dev/zero", "of=/dev/nvme0n1p4"}},
		{Title: "boot order", Argv: []string{"efibootmgr", "--bootorder", "0001"}},
		{Title: "mount NTFS", Argv: []string{"mount", "/dev/nvme0n1p4", "/mnt"}},
		{Title: "in chroot", Argv: []string{"chroot", "/mnt/sysroot", "mkfs.ext4", "/dev/nvme0n1p5"}},
		{Title: "unknown tool", Argv: []string{"blkdiscard", "/dev/nvme1n1"}},
		{Title: "unknown tool in chroot", Argv: []string{"chroot", "/mnt/sysroot", "sh", "-c", "true"}},
		{Title: "partition editor", Argv: []string{"parted", "-s", "/dev/nvme0n1", "print"}},
	} {
		if err := CheckSafety(r, append(append([]Step{}, list...), bad)); err == nil {
			t.Errorf("%q passed the safety check", bad.Title)
		}
	}
	if err := CheckSafety(r, list); err != nil {
		t.Fatalf("the generated list itself: %v", err)
	}
}

// Erasing a disk that holds Windows says so, with model and serial.
func TestWipeNamesWhatIsLost(t *testing.T) {
	f := dualFacts()
	p := dualPlan()
	p.Target.Wipe = true
	found := false
	for _, i := range plan.Validate(p, &f, "") {
		found = found || (i.Field == "target.disk" && strings.Contains(i.Message, "WD Black SN770, serial W123") && strings.Contains(i.Message, "Windows"))
	}
	if !found {
		t.Error("no warning naming the disk and the system that is lost")
	}
	r, _ := generate(t, p, f)
	if dp := DiskPlan(r); !strings.Contains(dp, "ERASED") || !strings.Contains(dp, `lost: the system "Windows Boot Manager"`) {
		t.Errorf("disk plan:\n%s", dp)
	}
	// The other disk is untouched and its ESP-less LUKS volume is not
	// searched for boot loaders.
	for _, e := range r.OtherESPs {
		if e.Disk == p.Target.Disk {
			t.Errorf("the erased disk's ESP %s is searched", e.Path)
		}
	}
}

// Windows with TPM unlock: the review warns about PCR 7 changes; a db
// without Microsoft's certificates is reported.
func TestOtherSystemsWarnings(t *testing.T) {
	f := dualFacts()
	f.SecureBootDB = probe.SecureBootDB{Read: true}
	var fields []string
	for _, i := range plan.Validate(dualPlan(), &f, "") {
		fields = append(fields, i.Field+": "+i.Message)
	}
	all := strings.Join(fields, "\n")
	for _, want := range []string{"PCR 7", "no Microsoft Windows certificate", "no Microsoft UEFI CA"} {
		if !strings.Contains(all, want) {
			t.Errorf("missing %q in:\n%s", want, all)
		}
	}
}

func TestDesktopCmdlineEndsOnTheScreen(t *testing.T) {
	p := basePlan("/dev/vda")
	p.Edition = "desktop"
	f := facts("kvm", true)
	f.SerialConsole = true
	r, _ := generate(t, p, f)
	g := &gen{r: r}
	args := strings.Fields(g.kernelCmdline(false))
	last := ""
	for _, a := range args {
		if strings.HasPrefix(a, "console=") {
			last = a
		}
	}
	if last != "console=tty0" {
		t.Fatalf("desktop: last console is %q: %v", last, args)
	}
	p.Edition = "server"
	r, _ = generate(t, p, f)
	g = &gen{r: r}
	if !strings.HasSuffix(strings.Split(g.kernelCmdline(false), " lockdown")[0], "console=ttyS0,115200n8") {
		t.Fatalf("server: %s", g.kernelCmdline(false))
	}
}

// The serial console is on the command line and in GRUB only where it
// can work: a desktop without a UART (a laptop) has neither, so no serial
// login fails and restarts every 10 seconds; servers keep it; the plan's
// serial_console wins over both.
func TestSerialConsoleFollowsTheUART(t *testing.T) {
	const serial = "console=ttyS0,115200n8"
	cases := []struct {
		name    string
		edition string
		uart    bool
		plan    *bool
		want    bool
	}{
		{"desktop without a UART", "desktop", false, nil, false},
		{"desktop with a UART (QEMU, a PC with a COM port)", "desktop", true, nil, true},
		{"server without a UART", "server", false, nil, true},
		{"server with a UART", "server", true, nil, true},
		{"desktop, plan asks for it", "desktop", false, plan.Bool(true), true},
		{"desktop with a UART, plan turns it off", "desktop", true, plan.Bool(false), false},
		{"server, plan turns it off", "server", true, plan.Bool(false), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := basePlan("/dev/vda")
			p.Edition = c.edition
			p.SerialConsole = c.plan
			f := facts("kvm", true)
			f.SerialConsole = c.uart
			r, steps := generate(t, p, f)
			if r.SerialConsole != c.want || r.SerialConsoleReason == "" {
				t.Fatalf("resolved serial console %v (%q), want %v", r.SerialConsole, r.SerialConsoleReason, c.want)
			}
			g := &gen{r: r}
			for _, withRoot := range []bool{false, true} {
				line := g.kernelCmdline(withRoot)
				if got := strings.Contains(" "+line+" ", " "+serial+" "); got != c.want {
					t.Errorf("cmdline (root %v) has %s: %v, want %v: %s", withRoot, serial, got, c.want, line)
				}
				if !strings.Contains(" "+line+" ", " console=tty0 ") {
					t.Errorf("cmdline without console=tty0: %s", line)
				}
				if c.edition == "desktop" && !strings.Contains(line, "rhgb quiet plymouth.ignore-serial-consoles") {
					t.Errorf("desktop cmdline lost the splash: %s", line)
				}
			}
			grub := g.defaultGrub()
			if got := strings.Contains(grub, "GRUB_SERIAL_COMMAND=") && strings.Contains(grub, `GRUB_TERMINAL_OUTPUT="serial console"`); got != c.want {
				t.Errorf("GRUB serial terminal %v, want %v:\n%s", got, c.want, grub)
			}
			if !c.want && !strings.Contains(grub, `GRUB_TERMINAL_OUTPUT="console"`) {
				t.Errorf("GRUB without a terminal:\n%s", grub)
			}
			// The files the installation writes carry the same line.
			for _, st := range steps {
				if st.Write == nil {
					continue
				}
				switch {
				case strings.HasSuffix(st.Write.Path, "/etc/kernel/cmdline"), strings.HasSuffix(st.Write.Path, "/etc/default/grub"):
					if got := strings.Contains(st.Write.Content, serial); got != c.want {
						t.Errorf("%s has %s: %v, want %v", st.Write.Path, serial, got, c.want)
					}
				}
			}
		})
	}
}

func TestStandardDesktopPackagesAndLanguage(t *testing.T) {
	r := Resolved{Profile: "standard", Plan: plan.Plan{Edition: "desktop", Locale: "pt_BR.UTF-8"}}
	install, _ := Packages(r)
	have := map[string]bool{}
	for _, p := range install {
		have[p] = true
	}
	for _, want := range append(append([]string{"glibc-langpack-pt", "glibc-langpack-en", "basalt-gate", "basalt-security-activity", "basalt-audit-suite"},
		StandardPackages...), StandardDesktopPackages...) {
		if !have[want] {
			t.Errorf("missing %s", want)
		}
	}
	r.Profile = "minimal"
	install, exclude := Packages(r)
	for _, p := range install {
		for _, e := range exclude {
			if p == e || (strings.HasSuffix(e, "*") && strings.HasPrefix(p, strings.TrimSuffix(strings.TrimPrefix(e, "*"), "*"))) ||
				(strings.HasPrefix(e, "*") && strings.HasSuffix(p, strings.TrimPrefix(e, "*"))) {
				t.Errorf("minimal installs %s and excludes %s", p, e)
			}
		}
	}
	if Langpack("C.UTF-8") != "" || Langpack("de_DE.UTF-8") != "glibc-langpack-de" {
		t.Error("Langpack")
	}
}

func TestBrazilianKeyboard(t *testing.T) {
	p := basePlan("/dev/vda")
	p.Keymap = "br-abnt2" // the legacy name works too
	_, list := generate(t, p, facts("kvm", true))
	_, vc := mustFind(t, list, "vconsole.conf")
	if !strings.Contains(vc.Write.Content, "KEYMAP=br\n") || !strings.Contains(vc.Write.Content, "XKBLAYOUT=br\n") || !strings.Contains(vc.Write.Content, "XKBMODEL=abnt2") {
		t.Fatalf("vconsole.conf: %q", vc.Write.Content)
	}
	_, x := mustFind(t, list, "00-keyboard.conf")
	if !strings.Contains(x.Write.Content, `Option "XkbLayout" "br"`) || !x.Write.Parents {
		t.Fatalf("00-keyboard.conf: %q", x.Write.Content)
	}
}

// rm, chmod, chown and install act only in the target root and the
// installer's work directory, never on a device node, and btrfs only
// creates subvolumes on the new file system.
func TestCheckSafetyFileCommands(t *testing.T) {
	f := dualFacts()
	r, list := generate(t, dualPlan(), f)
	for _, bad := range []Step{
		{Title: "rm a device", Argv: []string{"rm", "-f", "/dev/nvme0n1p3"}},
		{Title: "rm the target's dev", Argv: []string{"rm", "-f", "/mnt/sysroot/dev/nvme0n1p3"}},
		{Title: "rm outside", Argv: []string{"rm", "-f", "/etc/fstab"}},
		{Title: "rm recursive", Argv: []string{"rm", "-rf", "/mnt/sysroot/var/tmp/x"}},
		{Title: "rm the target", Argv: []string{"rm", "-f", "/mnt/sysroot"}},
		{Title: "rm climbing", Argv: []string{"rm", "-f", "/mnt/sysroot/../../etc/passwd"}},
		{Title: "rm relative", Argv: []string{"rm", "-f", "luks.key"}},
		{Title: "chmod a device", Argv: []string{"chmod", "0666", "/dev/nvme1n1"}},
		{Title: "chmod recursive", Argv: []string{"chmod", "-R", "0777", "/mnt/sysroot/etc"}},
		{Title: "chown outside", Argv: []string{"chown", "root:root", "/home/edimar"}},
		{Title: "chown a device in chroot", Argv: []string{"chroot", "/mnt/sysroot", "chown", "ana:ana", "/dev/nvme0n1p4"}},
		{Title: "install a device", Argv: []string{"install", "-d", "-m", "0700", "/dev/nvme0n1p4"}},
		{Title: "install a copy", Argv: []string{"install", "-m", "0644", "/mnt/sysroot/a", "/mnt/sysroot/b"}},
		{Title: "install outside", Argv: []string{"install", "-d", "/srv/x"}},
		{Title: "chroot elsewhere", Argv: []string{"chroot", "/mnt/other", "rm", "-f", "/x"}},
		{Title: "btrfs delete", Argv: []string{"btrfs", "subvolume", "delete", "/run/basalt-installer/btrfs-top/root"}},
		{Title: "btrfs on another fs", Argv: []string{"btrfs", "subvolume", "create", "/mnt/fedora/root2"}},
		{Title: "btrfs device", Argv: []string{"btrfs", "device", "add", "/dev/nvme0n1p6", "/mnt/sysroot"}},
		{Title: "btrfs property", Argv: []string{"btrfs", "property", "set", "/mnt/sysroot", "ro", "true"}},
		{Title: "write outside", Write: &FileWrite{Path: "/etc/fstab", Content: "x"}},
	} {
		if err := CheckSafety(r, append(append([]Step{}, list...), bad)); err == nil {
			t.Errorf("%q passed the safety check", bad.Title)
		}
	}
	for _, ok := range []Step{
		{Title: "a key in the work directory", Argv: []string{"rm", "-f", "/run/basalt-installer/luks.key"}},
		{Title: "a directory in the target", Argv: []string{"install", "-d", "-m", "0700", "-o", "ana", "-g", "ana", "/mnt/sysroot/root/.ssh"}},
		{Title: "in chroot", Argv: []string{"chroot", "/mnt/sysroot", "chown", "ana:ana", "/home/ana/.ssh/authorized_keys"}},
	} {
		if err := CheckSafety(r, append(append([]Step{}, list...), ok)); err != nil {
			t.Errorf("%q: %v", ok.Title, err)
		}
	}
}

// On an adopted /home only the new user's ~/.ssh may be created or
// changed; nothing else there, the mount point included.
func TestCheckSafetyAdoptedHome(t *testing.T) {
	f := facts("kvm", true)
	f.Disks = append(f.Disks, homeDisk())
	p := basePlan("/dev/vda")
	p.Encryption.Enabled, p.Encryption.Scope = plan.Bool(false), ""
	p.Home.Existing = &plan.ExistingHome{Device: "/dev/sda1", Passphrase: "home passphrase 1"}
	p.Accounts.User = &plan.User{Name: "edimar", Password: "pw-1234567", HomeDir: "/home/edimar-basalt", SSHKeys: []string{key}}
	p.Layout.Subvolumes = nil
	p.ApplyDefaults()
	r, list := generate(t, p, f)
	mustFind(t, list, "install -d -m 0700 -o edimar -g edimar /home/edimar-basalt/.ssh")
	mustFind(t, list, "chown edimar:edimar /home/edimar-basalt/.ssh/authorized_keys")
	for _, bad := range []Step{
		{Title: "rm on the home", Argv: []string{"rm", "-f", "/mnt/sysroot/home/edimar/notes.txt"}},
		{Title: "chmod the home", Argv: []string{"chmod", "0700", "/mnt/sysroot/home"}},
		{Title: "chown in chroot", Argv: []string{"chroot", "/mnt/sysroot", "chown", "edimar:edimar", "/home/edimar"}},
		{Title: "install next to the user", Argv: []string{"chroot", "/mnt/sysroot", "install", "-d", "/home/other/.ssh"}},
		{Title: "write on the home", Write: &FileWrite{Path: "/mnt/sysroot/home/edimar/.bashrc", Content: "x"}},
		{Title: "relabel the home", Argv: []string{"chroot", "/mnt/sysroot", "setfiles", "-F", "-e", "/proc", "/etc/selinux/targeted/contexts/files/file_contexts", "/", "/home"}},
		{Title: "restorecon the whole home", Argv: []string{"chroot", "/mnt/sysroot", "restorecon", "-R", "-F", "/home"}},
		{Title: "restorecon another user", Argv: []string{"chroot", "/mnt/sysroot", "restorecon", "-R", "/home/edimar"}},
		{Title: "scan the home", KeepAttrsIn: []string{"/mnt/sysroot/home"}},
		{Title: "scan above the home", KeepAttrsIn: []string{"/mnt/sysroot"}},
	} {
		if err := CheckSafety(r, append(append([]Step{}, list...), bad)); err == nil {
			t.Errorf("%q passed the safety check", bad.Title)
		}
	}
}

// The relabel of a dual boot with an adopted /home: setfiles and its
// attribute scan stay on the new system, the existing /home is never a
// starting point and is skipped by name; only the new user's directory is
// labeled recursively.
func TestRelabelScopeAdoptedHome(t *testing.T) {
	f := facts("kvm", true)
	f.Disks = append(f.Disks, homeDisk())
	p := basePlan("/dev/vda")
	p.Encryption.Enabled, p.Encryption.Scope = plan.Bool(false), ""
	p.Home.Existing = &plan.ExistingHome{Device: "/dev/sda1", Passphrase: "home passphrase 1"}
	p.Accounts.User = &plan.User{Name: "edimar", Password: "pw-1234567", HomeDir: "/home/edimar-basalt"}
	p.Layout.Subvolumes = nil
	p.ApplyDefaults()
	_, list := generate(t, p, f)
	var relabel *Step
	for i := range list {
		if len(list[i].Argv) > 2 && list[i].Argv[2] == "setfiles" {
			relabel = &list[i]
		}
	}
	if relabel == nil {
		t.Fatal("no setfiles step")
	}
	for _, a := range relabel.Argv {
		if strings.HasPrefix(a, "/home") {
			t.Errorf("setfiles names %s: the adopted /home is not relabeled", a)
		}
	}
	if len(relabel.KeepAttrsIn) == 0 || relabel.KeepAttrsIn[0] != "/mnt/sysroot" {
		t.Fatalf("scan roots %v", relabel.KeepAttrsIn)
	}
	for _, r := range relabel.KeepAttrsIn {
		if strings.HasPrefix(r, "/mnt/sysroot/home") {
			t.Errorf("the attribute scan starts on the adopted /home: %s", r)
		}
	}
	found := false
	for _, x := range relabel.KeepAttrsSkip {
		found = found || x == "/mnt/sysroot/home"
	}
	if !found {
		t.Errorf("the adopted /home is not skipped by name: %v", relabel.KeepAttrsSkip)
	}
	mustFind(t, list, "chroot /mnt/sysroot restorecon -R -F /home/edimar-basalt")
	mustFind(t, list, "chroot /mnt/sysroot restorecon -F /home")
}

// A kept /home is labeled by the installed system, once, in the
// background: the installation writes the request into the new system
// before its relabel (which then labels the request file itself), never on
// the kept /home, and passes the safety check. Installations that create
// /home write no request.
func TestKeptHomeAsksForTheBackgroundRelabel(t *testing.T) {
	f := facts("kvm", true)
	f.Disks = append(f.Disks, homeDisk())
	p := basePlan("/dev/vda")
	p.Encryption.Enabled, p.Encryption.Scope = plan.Bool(false), ""
	p.Home.Existing = &plan.ExistingHome{Device: "/dev/sda1", Passphrase: "home passphrase 1"}
	p.Accounts.User = &plan.User{Name: "edimar", Password: "pw-1234567", HomeDir: "/home/edimar-basalt"}
	p.Layout.Subvolumes = nil
	p.ApplyDefaults()
	r, list := generate(t, p, f)
	want := "/mnt/sysroot" + HomeRelabelPending
	pending, setfiles := -1, -1
	for i, s := range list {
		if s.Write != nil && s.Write.Path == want {
			pending = i
			if !strings.HasPrefix(s.Write.Content, "installer: kept /home /dev/sda1") || s.Write.Mode != 0o644 {
				t.Errorf("request file: %q mode %o", s.Write.Content, s.Write.Mode)
			}
		}
		if len(s.Argv) > 2 && s.Argv[2] == "setfiles" {
			setfiles = i
		}
	}
	if pending < 0 {
		t.Fatal("no request for the background relabel of the kept /home")
	}
	if setfiles < pending {
		t.Errorf("the request (step %d) is written after the relabel (step %d): it would stay unlabeled", pending, setfiles)
	}
	if !strings.HasPrefix(HomeRelabelPending, "/var/lib/") {
		t.Errorf("the request lives in %s, not in the system's state", HomeRelabelPending)
	}
	if err := CheckSafety(r, list); err != nil {
		t.Fatal(err)
	}
	// basalt-release-server ships the unit; both editions install it.
	for _, edition := range []string{"server", "desktop"} {
		q := p
		q.Edition = edition
		install, _ := Packages(Resolved{Plan: q, Profile: r.Profile})
		if !slices.Contains(install, "basalt-release-server") {
			t.Errorf("%s: basalt-release-server (the unit that labels /home) is not installed", edition)
		}
	}

	for _, scope := range []string{"system", "home"} {
		p := basePlan("/dev/vda")
		p.Encryption.Scope = scope
		p.Layout.Subvolumes = nil
		p.ApplyDefaults()
		_, list := generate(t, p, facts("kvm", true))
		for _, s := range list {
			if s.Write != nil && strings.HasSuffix(s.Write.Path, HomeRelabelPending) {
				t.Errorf("scope %s: a new /home asks for a relabel", scope)
			}
		}
	}
}

// A /home encrypted by this installation is new: relabeled and scanned.
func TestRelabelScopeNewEncryptedHome(t *testing.T) {
	p := basePlan("/dev/vda")
	p.Encryption.Scope = "home"
	p.Layout.Subvolumes = nil
	p.ApplyDefaults()
	_, list := generate(t, p, facts("kvm", true))
	for _, s := range list {
		if len(s.Argv) > 2 && s.Argv[2] == "setfiles" {
			if s.Argv[len(s.Argv)-1] != "/home" && !strings.Contains(strings.Join(s.Argv, " "), " /home ") {
				t.Errorf("setfiles does not name the new /home: %v", s.Argv)
			}
			has := false
			for _, r := range s.KeepAttrsIn {
				has = has || r == "/mnt/sysroot/home"
			}
			if !has {
				t.Errorf("the scan does not include the new /home: %v", s.KeepAttrsIn)
			}
			return
		}
	}
	t.Fatal("no setfiles step")
}

// A desktop install enables Bluetooth (Basalt's preset leaves it off for
// servers); a server install does not.
func TestDesktopEnablesBluetooth(t *testing.T) {
	for _, ed := range []string{"desktop", "server"} {
		p := basePlan("/dev/vda")
		p.Edition = ed
		_, steps := generate(t, p, facts("kvm", true))
		found := false
		for _, st := range steps {
			if strings.Contains(strings.Join(st.Argv, " "), "systemctl enable bluetooth.service") {
				found = true
				if !st.Optional {
					t.Errorf("%s: the Bluetooth step must be optional (bluez may be missing)", ed)
				}
			}
		}
		if found != (ed == "desktop") {
			t.Errorf("%s: Bluetooth step present %v", ed, found)
		}
	}
}
