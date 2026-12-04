// Package othersys finds the boot loaders of the other systems on the
// machine (Windows' boot manager, other distributions' shim or GRUB) on
// their EFI system partitions and writes GRUB menu entries that chainload
// them. It only reads: each partition is mounted read-only (FAT has no
// journal to replay), nothing on it is written, and other file systems
// are never mounted. This replaces os-prober, which mounts btrfs volumes
// read-write.
package othersys

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Loader is one boot loader found on an EFI system partition.
type Loader struct {
	Name   string `json:"name"`
	Dev    string `json:"dev"`
	FSUUID string `json:"fs_uuid"` // the FAT volume ID (XXXX-XXXX)
	Path   string `json:"path"`    // /EFI/Microsoft/Boot/bootmgfw.efi
	Class  string `json:"class"`   // windows, os
	// GRUB is the vendor's own grubx64.efi next to its shim, if any: what
	// the entry starts under Secure Boot (see Script).
	GRUB string `json:"grub,omitempty"`
}

// names of well-known EFI vendor directories.
var names = map[string]string{
	"microsoft": "Windows Boot Manager", "fedora": "Fedora", "ubuntu": "Ubuntu", "debian": "Debian",
	"opensuse": "openSUSE", "sles": "SUSE Linux Enterprise", "redhat": "Red Hat Enterprise Linux",
	"centos": "CentOS", "rocky": "Rocky Linux", "almalinux": "AlmaLinux", "arch": "Arch Linux",
	"manjaro": "Manjaro", "pop": "Pop!_OS", "linuxmint": "Linux Mint", "systemd": "Linux (systemd-boot)",
	"nixos": "NixOS", "elementary": "elementary OS", "kali": "Kali Linux", "gentoo": "Gentoo",
}

// safeName is what a directory or file name on an ESP may be to reach the
// GRUB script: it is written unquoted after chainloader and inside the
// entry title, so anything else (spaces, quotes, $, ;, newlines) is
// skipped, never escaped.
var safeName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// loaders in order of preference inside a vendor directory: shim first, so
// a Secure Boot chain stays the vendor's.
var loaders = []string{"shimx64.efi", "grubx64.efi", "systemd-bootx64.efi"}

// Scan lists the boot loaders under root (a mounted EFI system partition).
// skip names vendor directories that belong to Basalt OS itself (fedora on
// a shared ESP). The fallback directory EFI/BOOT is never listed: it only
// repeats one of the others.
func Scan(root, dev, fsUUID string, skip []string) []Loader {
	efi := findDir(root, "EFI")
	if efi == "" {
		return nil
	}
	entries, err := os.ReadDir(efi)
	if err != nil {
		return nil
	}
	var out []Loader
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		vendor := strings.ToLower(e.Name())
		if !safeName.MatchString(e.Name()) || vendor == "boot" || contains(skip, vendor) {
			continue
		}
		dir := filepath.Join(efi, e.Name())
		if vendor == "microsoft" {
			if b := findDir(dir, "Boot"); b != "" && safeName.MatchString(filepath.Base(b)) {
				if f := findFile(b, "bootmgfw.efi"); f != "" {
					out = append(out, Loader{Name: names[vendor], Dev: dev, FSUUID: fsUUID, Class: "windows",
						Path: "/EFI/" + e.Name() + "/" + filepath.Base(b) + "/" + filepath.Base(f)})
				}
			}
			continue
		}
		for _, l := range loaders {
			if f := findFile(dir, l); f != "" {
				name := names[vendor]
				if name == "" {
					name = e.Name()
				}
				ld := Loader{Name: name, Dev: dev, FSUUID: fsUUID, Class: "os", Path: "/EFI/" + e.Name() + "/" + filepath.Base(f)}
				if g := findFile(dir, "grubx64.efi"); g != "" {
					ld.GRUB = "/EFI/" + e.Name() + "/" + filepath.Base(g)
				}
				out = append(out, ld)
				break
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Class == "windows" && out[j].Class != "windows" })
	return out
}

// FAT is case-insensitive; the names on it are not always the case we
// expect.
func findDir(parent, name string) string {
	return findEntry(parent, name, true)
}

func findFile(parent, name string) string {
	return findEntry(parent, name, false)
}

func findEntry(parent, name string, dir bool) string {
	entries, err := os.ReadDir(parent)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		if strings.EqualFold(e.Name(), name) && e.IsDir() == dir && safeName.MatchString(e.Name()) {
			return filepath.Join(parent, e.Name())
		}
	}
	return ""
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if strings.EqualFold(x, s) {
			return true
		}
	}
	return false
}

// Script is the /etc/grub.d script that adds a chainload entry for each
// loader (grub2-mkconfig runs it and copies its output into grub.cfg).
//
// Secure Boot: Basalt's GRUB was started by shim, and shim checks at
// ExitBootServices that the loader it started verified what it boots
// through shim's own protocol. A second shim chainloaded from this menu
// installs its protocol over the first one's, the other system's GRUB
// verifies its kernel with that one, and the first shim then halts the
// machine ("Bootloader has not verified loaded image. System is
// compromised. halting."). So an entry for a system started by its shim
// starts that system's own grubx64.efi instead, with or without Secure
// Boot: Basalt's shim verifies it (it is signed by a key that shim trusts:
// Fedora's own, the firmware's db or the MOK list) and it then verifies
// its kernel through the same shim, the chain Basalt itself boots with.
// The file is looked for when the entry is chosen; without it, the entry
// says to use the firmware boot menu when Secure Boot is on (the shim
// would halt the machine) and starts the shim when it is off. Other
// loaders (a GRUB or systemd-boot without shim) are chainloaded as they
// are, and so is Windows' boot manager, which does not use shim.
func Script(list []Loader) string {
	var b strings.Builder
	b.WriteString("#!/usr/bin/sh\n# Written by the Basalt OS installer: the other systems found on this machine's\n" +
		"# EFI system partitions when Basalt OS was installed (read-only search).\n# Remove this file to drop them from the boot menu.\nset -e\ncat <<'EOF'\n")
	for _, l := range list {
		if !regexp.MustCompile(`^[A-Za-z0-9 ._()!-]{1,64}$`).MatchString(l.Name) ||
			!safeEFIPath.MatchString(l.Path) ||
			!regexp.MustCompile(`^[0-9A-Fa-f-]{4,40}$`).MatchString(l.FSUUID) || !regexp.MustCompile(`^/dev/[A-Za-z0-9/_-]+$`).MatchString(l.Dev) {
			continue // written unquoted into a shell heredoc and a GRUB script
		}
		title := fmt.Sprintf("%s (%s)", l.Name, l.Dev)
		class := "--class os"
		if l.Class != "os" {
			class = "--class " + l.Class + " " + class
		}
		fmt.Fprintf(&b, "menuentry '%s' %s {\n\tinsmod part_gpt\n\tinsmod fat\n\tinsmod chain\n", strings.ReplaceAll(title, "'", ""), class)
		if l.Class == "os" && isShim(l.Path) {
			b.WriteString(shimBody(l))
		} else {
			fmt.Fprintf(&b, "\tsearch --no-floppy --fs-uuid --set=root %s\n\tchainloader %s\n", l.FSUUID, l.Path)
		}
		b.WriteString("}\n")
	}
	b.WriteString("EOF\n")
	return b.String()
}

var safeEFIPath = regexp.MustCompile(`^/EFI(/[A-Za-z0-9._-]{1,64}){1,3}$`)

// isShim reports whether a loader path names a shim (shimx64.efi, shim.efi).
func isShim(path string) bool {
	return strings.HasPrefix(strings.ToLower(filepath.Base(path)), "shim")
}

// shimBody is the body of an entry for a system started by its shim (see
// Script). The partition is searched into a variable of its own, so a
// partition that is not there is reported as such and never falls back to
// the current root (which could hold Basalt's own EFI/fedora).
func shimBody(l Loader) string {
	grub := l.GRUB
	if grub == "" || !safeEFIPath.MatchString(grub) {
		grub = filepath.Dir(l.Path) + "/grubx64.efi"
	}
	return "\tunset basalt_other_root\n" +
		fmt.Sprintf("\tsearch --no-floppy --fs-uuid --set=basalt_other_root %s\n", l.FSUUID) +
		"\tif [ -z \"${basalt_other_root}\" ]; then\n" +
		fmt.Sprintf("\t\techo 'The EFI system partition of this system (%s) was not found.'\n", l.FSUUID) +
		"\t\tsleep --interruptible 10\n" +
		"\telse\n" +
		"\t\tset root=\"${basalt_other_root}\"\n" +
		fmt.Sprintf("\t\tif [ -f %s ]; then\n\t\t\tchainloader %s\n", grub, grub) +
		"\t\telif [ \"${shim_lock}\" = y ]; then\n" +
		"\t\t\techo 'Secure Boot is on and this system has no GRUB of its own next to its shim.'\n" +
		"\t\t\techo 'Start it from the firmware boot menu: its shim would halt the machine from here.'\n" +
		"\t\t\tsleep --interruptible 10\n" +
		fmt.Sprintf("\t\telse\n\t\t\tchainloader %s\n\t\tfi\n", l.Path) +
		"\tfi\n"
}

// Partition is an EFI system partition to search: device, FAT volume ID
// and the vendor directories to skip on it.
type Partition struct {
	Dev, FSUUID string
	Skip        []string
}

// ParseArg reads DEV=UUID[:skip1,skip2].
func ParseArg(s string) (Partition, error) {
	dev, rest, ok := strings.Cut(s, "=")
	if !ok || !strings.HasPrefix(dev, "/dev/") {
		return Partition{}, fmt.Errorf("want DEV=FSUUID[:skip,...], got %q", s)
	}
	uuid, skip, _ := strings.Cut(rest, ":")
	p := Partition{Dev: dev, FSUUID: uuid}
	if skip != "" {
		p.Skip = strings.Split(skip, ",")
	}
	return p, nil
}

// Find mounts each partition read-only under work, scans it and unmounts
// it. A partition that cannot be mounted is reported and skipped.
func Find(ctx context.Context, work string, parts []Partition, logf func(string, ...any)) []Loader {
	var out []Loader
	for i, p := range parts {
		dir := filepath.Join(work, fmt.Sprintf("other-esp-%d", i))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			logf("%s: %v", p.Dev, err)
			continue
		}
		if b, err := exec.CommandContext(ctx, "mount", "-t", "vfat", "-o", "ro,nosuid,nodev,noexec", p.Dev, dir).CombinedOutput(); err != nil {
			logf("%s: not searched: %v: %s", p.Dev, err, strings.TrimSpace(string(b)))
			_ = os.Remove(dir)
			continue
		}
		found := Scan(dir, p.Dev, p.FSUUID, p.Skip)
		for _, l := range found {
			logf("found %s: %s on %s", l.Name, l.Path, l.Dev)
		}
		out = append(out, found...)
		if b, err := exec.CommandContext(ctx, "umount", dir).CombinedOutput(); err != nil {
			logf("%s: unmount: %v: %s", p.Dev, err, strings.TrimSpace(string(b)))
			continue
		}
		_ = os.Remove(dir)
	}
	return out
}

// HasVendorDir mounts an EFI system partition read-only under work and
// reports whether EFI/<vendor> exists on it (any case), then unmounts it.
// The installer refuses to share an ESP that already holds another
// Fedora's EFI/fedora: its boot files would be replaced.
func HasVendorDir(ctx context.Context, work, dev, vendor string) (bool, error) {
	if err := os.MkdirAll(work, 0o700); err != nil {
		return false, err
	}
	dir, err := os.MkdirTemp(work, "esp-check-")
	if err != nil {
		return false, err
	}
	defer os.Remove(dir)
	if b, err := exec.CommandContext(ctx, "mount", "-t", "vfat", "-o", "ro,nosuid,nodev,noexec", dev, dir).CombinedOutput(); err != nil {
		return false, fmt.Errorf("%s could not be read: %v: %s", dev, err, strings.TrimSpace(string(b)))
	}
	found := false
	if efi := findDir(dir, "EFI"); efi != "" {
		found = findEntry(efi, vendor, true) != ""
	}
	if b, err := exec.CommandContext(ctx, "umount", dir).CombinedOutput(); err != nil {
		return found, fmt.Errorf("unmount %s: %v: %s", dir, err, strings.TrimSpace(string(b)))
	}
	return found, nil
}

// fedoraStub finds the /boot UUID in Fedora's ESP stub grub.cfg
// ("search --no-floppy --fs-uuid --set=dev UUID").
var fedoraStub = regexp.MustCompile(`(?m)^\s*search\s.*--fs-uuid\s+--set=dev\s+([0-9A-Fa-f-]{4,40})\s*$`)

// ESPState is what an EFI system partition holds, for recognizing the ESP
// of an installation that a new one replaces.
type ESPState struct {
	// StubBoot is the file system UUID of the /boot that EFI/fedora/grub.cfg
	// boots from, "" when there is no such stub.
	StubBoot string
	// Unfinished is true when the ESP holds no working boot loader: no EFI
	// directory, an empty one, or only EFI/BOOT and EFI/fedora without the
	// grub.cfg stub, which is what an installation cut off before its boot
	// loader step leaves (the shim package writes both directories; the
	// stub comes later). Any other vendor directory, or a stub, makes it
	// false.
	Unfinished bool
}

// ReadESP mounts an EFI system partition read-only under work, reads its
// state and unmounts it.
func ReadESP(ctx context.Context, work, dev string) (ESPState, error) {
	if err := os.MkdirAll(work, 0o700); err != nil {
		return ESPState{}, err
	}
	dir, err := os.MkdirTemp(work, "esp-stub-")
	if err != nil {
		return ESPState{}, err
	}
	defer os.Remove(dir)
	if b, err := exec.CommandContext(ctx, "mount", "-t", "vfat", "-o", "ro,nosuid,nodev,noexec", dev, dir).CombinedOutput(); err != nil {
		return ESPState{}, fmt.Errorf("%s could not be read: %v: %s", dev, err, strings.TrimSpace(string(b)))
	}
	st := StateOf(dir)
	if b, err := exec.CommandContext(ctx, "umount", dir).CombinedOutput(); err != nil {
		return st, fmt.Errorf("unmount %s: %v: %s", dir, err, strings.TrimSpace(string(b)))
	}
	return st, nil
}

// StateOf reads the state of an EFI system partition mounted at root.
func StateOf(root string) ESPState {
	var st ESPState
	efi := findDir(root, "EFI")
	if efi == "" {
		st.Unfinished = true
		return st
	}
	if fed := findEntry(efi, "fedora", true); fed != "" {
		if cfg := findFile(fed, "grub.cfg"); cfg != "" {
			st.StubBoot = StubBootUUID(cfg)
		}
	}
	entries, err := os.ReadDir(efi)
	if err != nil {
		return st
	}
	st.Unfinished = st.StubBoot == ""
	for _, e := range entries {
		n := strings.ToLower(e.Name())
		if !e.IsDir() || (n != "boot" && n != "fedora") {
			st.Unfinished = false
		}
	}
	if fed := findEntry(efi, "fedora", true); fed != "" && findFile(fed, "grub.cfg") != "" {
		// A grub.cfg that is not a stub is a working configuration.
		st.Unfinished = false
	}
	return st
}

// StubBootUUID reads the /boot UUID from a Fedora ESP stub grub.cfg file.
func StubBootUUID(path string) string {
	b, err := os.ReadFile(path)
	if err != nil || len(b) > 64<<10 {
		return ""
	}
	if m := fedoraStub.FindSubmatch(b); m != nil {
		return string(m[1])
	}
	return ""
}

// FindBootEntry returns the number (Boot0003 -> "0003") of a firmware boot
// entry in `efibootmgr -v` output that has this label and starts this
// loader from the partition with this PARTUUID, or "". Both output styles
// are read: "HD(...)/\EFI\fedora\shimx64.efi" and "HD(...)/File(\EFI\...)".
func FindBootEntry(out, label, partUUID, loader string) string {
	partUUID, loader = strings.ToLower(partUUID), strings.ToLower(loader)
	for _, line := range strings.Split(out, "\n") {
		m := bootLine.FindStringSubmatch(line)
		if m == nil || strings.TrimSpace(m[2]) != label {
			continue
		}
		rest := strings.ToLower(m[3])
		if partUUID != "" && strings.Contains(rest, ","+partUUID+",") && strings.Contains(rest, loader) {
			return m[1]
		}
	}
	return ""
}

var bootLine = regexp.MustCompile(`^Boot([0-9A-Fa-f]{4})\*?\s+([^\t]*?)\s*\t(.*)$`)
