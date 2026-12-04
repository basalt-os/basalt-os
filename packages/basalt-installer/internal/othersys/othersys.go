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
		fmt.Fprintf(&b, "menuentry '%s' %s {\n\tinsmod part_gpt\n\tinsmod fat\n\tinsmod chain\n"+
			"\tsearch --no-floppy --fs-uuid --set=root %s\n", strings.ReplaceAll(title, "'", ""), class, l.FSUUID)
		b.WriteString(chainBody(l))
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

// chainBody is the part of a menu entry that starts the loader (see Script).
func chainBody(l Loader) string {
	if l.Class != "os" || !isShim(l.Path) {
		return fmt.Sprintf("\tchainloader %s\n", l.Path)
	}
	grub := l.GRUB
	if grub == "" || !safeEFIPath.MatchString(grub) {
		grub = filepath.Dir(l.Path) + "/grubx64.efi"
	}
	return fmt.Sprintf("\tif [ -f %s ]; then\n\t\tchainloader %s\n", grub, grub) +
		"\telif [ \"${shim_lock}\" = y ]; then\n" +
		"\t\techo 'Secure Boot is on and this system has no GRUB of its own next to its shim.'\n" +
		"\t\techo 'Start it from the firmware boot menu: its shim would halt the machine from here.'\n" +
		"\t\tsleep --interruptible 10\n" +
		fmt.Sprintf("\telse\n\t\tchainloader %s\n\tfi\n", l.Path)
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
