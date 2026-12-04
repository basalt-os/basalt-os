package othersys

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func touch(t *testing.T, root string, paths ...string) {
	t.Helper()
	for _, p := range paths {
		full := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestScan(t *testing.T) {
	root := t.TempDir()
	// FAT keeps whatever case the writer used.
	touch(t, root, "EFI/Microsoft/Boot/bootmgfw.efi", "EFI/fedora/shimx64.efi", "EFI/fedora/grubx64.efi",
		"EFI/ubuntu/GRUBX64.EFI", "EFI/BOOT/BOOTX64.EFI", "EFI/Dell/logs.txt")
	got := Scan(root, "/dev/nvme0n1p1", "ABCD-1234", nil)
	var names []string
	for _, l := range got {
		names = append(names, l.Name+"="+l.Path)
	}
	want := "Windows Boot Manager=/EFI/Microsoft/Boot/bootmgfw.efi,Fedora=/EFI/fedora/shimx64.efi,Ubuntu=/EFI/ubuntu/GRUBX64.EFI"
	if strings.Join(names, ",") != want {
		t.Fatalf("got %s", strings.Join(names, ","))
	}
	// Basalt OS's own directory on a shared ESP is skipped.
	got = Scan(root, "/dev/nvme0n1p1", "ABCD-1234", []string{"fedora"})
	for _, l := range got {
		if l.Name == "Fedora" {
			t.Fatal("skipped directory listed")
		}
	}
	if s := Script(Scan(root, "/dev/sda1", "ABCD-1234", nil)); !strings.Contains(s, "menuentry 'Fedora (/dev/sda1)' --class os {") {
		t.Errorf("one class for a Linux entry:\n%s", s)
	}
	s := Script(got)
	for _, w := range []string{"menuentry 'Windows Boot Manager (/dev/nvme0n1p1)' --class windows", "search --no-floppy --fs-uuid --set=root ABCD-1234",
		"chainloader /EFI/Microsoft/Boot/bootmgfw.efi", "cat <<'EOF'"} {
		if !strings.Contains(s, w) {
			t.Errorf("script lacks %q:\n%s", w, s)
		}
	}
}

func TestParseArg(t *testing.T) {
	p, err := ParseArg("/dev/sda1=ABCD-1234:fedora,BOOT")
	if err != nil || p.Dev != "/dev/sda1" || p.FSUUID != "ABCD-1234" || len(p.Skip) != 2 {
		t.Fatalf("%+v %v", p, err)
	}
	if _, err := ParseArg("sda1"); err == nil {
		t.Fatal("not a device")
	}
}

// Names that could break out of the GRUB script are skipped, not escaped.
func TestScanSkipsUnsafeNames(t *testing.T) {
	root := t.TempDir()
	touch(t, root, "EFI/evil dir/shimx64.efi", "EFI/x;reboot/grubx64.efi", "EFI/q'uote/grubx64.efi", "EFI/ok-1.2/grubx64.efi")
	got := Scan(root, "/dev/sda1", "ABCD-1234", nil)
	if len(got) != 1 || got[0].Path != "/EFI/ok-1.2/grubx64.efi" {
		t.Fatalf("%+v", got)
	}
	s := Script([]Loader{{Name: "x", Dev: "/dev/sda1", FSUUID: "ABCD-1234", Path: "/EFI/a b/x.efi", Class: "os"},
		{Name: "y", Dev: "/dev/sda1", FSUUID: "AB$(x)", Path: "/EFI/y/y.efi", Class: "os"}})
	if strings.Contains(s, "menuentry") {
		t.Errorf("unsafe loader written:\n%s", s)
	}
}

// The entry per loader type. Windows: chainloaded as is. A Linux started
// by its shim: its own grubx64.efi when the file is there (a shim started
// from Basalt's shim-started GRUB halts the machine under Secure Boot),
// else a message under Secure Boot and its shim without. A GRUB or
// systemd-boot without shim: chainloaded as is.
func TestScriptEntryPerLoader(t *testing.T) {
	root := t.TempDir()
	touch(t, root, "EFI/Microsoft/Boot/bootmgfw.efi", "EFI/fedora/shimx64.efi", "EFI/fedora/grubx64.efi",
		"EFI/ubuntu/shimx64.efi", "EFI/arch/grubx64.efi", "EFI/systemd/systemd-bootx64.efi")
	s := Script(Scan(root, "/dev/sda1", "ABCD-1234", nil))
	entry := func(name string) string {
		i := strings.Index(s, "menuentry '"+name)
		if i < 0 {
			t.Fatalf("no entry %s:\n%s", name, s)
		}
		j := strings.Index(s[i:], "\n}\n")
		return s[i : i+j+3]
	}
	win := entry("Windows Boot Manager")
	if !strings.Contains(win, "\tchainloader /EFI/Microsoft/Boot/bootmgfw.efi\n") || strings.Contains(win, "shim_lock") {
		t.Errorf("windows entry:\n%s", win)
	}
	for _, v := range []string{"fedora", "ubuntu"} {
		name := map[string]string{"fedora": "Fedora", "ubuntu": "Ubuntu"}[v]
		e := entry(name)
		want := "\tif [ -f /EFI/" + v + "/grubx64.efi ]; then\n\t\tchainloader /EFI/" + v + "/grubx64.efi\n" +
			"\telif [ \"${shim_lock}\" = y ]; then\n"
		if !strings.Contains(e, want) || !strings.Contains(e, "firmware boot menu") ||
			!strings.Contains(e, "\telse\n\t\tchainloader /EFI/"+v+"/shimx64.efi\n\tfi\n") {
			t.Errorf("%s entry:\n%s", name, e)
		}
	}
	if e := entry("Arch Linux"); !strings.Contains(e, "\tchainloader /EFI/arch/grubx64.efi\n") || strings.Contains(e, "shim_lock") {
		t.Errorf("GRUB-only entry:\n%s", e)
	}
	if e := entry("Linux (systemd-boot)"); !strings.Contains(e, "\tchainloader /EFI/systemd/systemd-bootx64.efi\n") || strings.Contains(e, "shim_lock") {
		t.Errorf("systemd-boot entry:\n%s", e)
	}
	// A shim is only ever started from the branch Secure Boot does not take.
	for _, line := range strings.Split(s, "\n") {
		if strings.Contains(line, "chainloader") && strings.Contains(line, "shim") && line != "\t\tchainloader /EFI/fedora/shimx64.efi" &&
			line != "\t\tchainloader /EFI/ubuntu/shimx64.efi" {
			t.Errorf("a shim chainloaded outside the else branch: %q", line)
		}
	}
}
