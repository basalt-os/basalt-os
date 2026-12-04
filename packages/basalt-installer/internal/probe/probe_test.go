package probe

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseLsblk(t *testing.T) {
	data, err := os.ReadFile("testdata/lsblk.json")
	if err != nil {
		t.Fatal(err)
	}
	disks, err := ParseLsblk(data)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]Disk{}
	for _, d := range disks {
		byName[d.Name] = d
	}
	if _, ok := byName["loop0"]; ok {
		t.Fatal("loop devices are not disks")
	}
	if _, ok := byName["zram0"]; ok {
		t.Fatal("zram is not an install target")
	}
	if _, ok := byName["sr0"]; ok {
		t.Fatal("optical drives are not install targets")
	}
	vda := byName["vda"]
	if vda.Contents != "empty" || vda.InUse != "" || vda.Complex != "" || vda.SizeGiB() != 30 {
		t.Fatalf("vda: %+v", vda)
	}
	nv := byName["nvme0n1"]
	if !strings.Contains(nv.InUse, "crypt") || nv.Contents != "2 partitions: vfat, crypto_LUKS" || nv.Model != "Samsung SSD 980" || nv.Rotational {
		t.Fatalf("nvme0n1 (old-style string booleans): %+v", nv)
	}
	if byName["sda"].Complex != "member of a RAID array" {
		t.Fatalf("sda: %+v", byName["sda"])
	}
	if byName["sdb"].Complex != "iSCSI disk" {
		t.Fatalf("sdb: %+v", byName["sdb"])
	}
	sdc := byName["sdc"]
	if !sdc.Removable || !strings.Contains(sdc.InUse, "mounted on /run/media/key") {
		t.Fatalf("sdc: %+v", sdc)
	}
}

func TestParseKeyMedia(t *testing.T) {
	data, err := os.ReadFile("testdata/lsblk.json")
	if err != nil {
		t.Fatal(err)
	}
	media, err := ParseKeyMedia(data)
	if err != nil {
		t.Fatal(err)
	}
	// Only the USB stick's FAT partition: not the installer media (sr0,
	// BASALT-INST), not fixed disks, not a whole disk without a file system.
	if len(media) != 1 {
		t.Fatalf("key media: %+v", media)
	}
	m := media[0]
	if m.Path != "/dev/sdc1" || m.Disk != "/dev/sdc" || m.Label != "KEY" || m.FSType != "vfat" || m.Mountpoint != "/run/media/key" || m.Model != "USB Stick" {
		t.Fatalf("key medium: %+v", m)
	}
	if !strings.Contains(m.Describe(), "\"KEY\"") {
		t.Fatal(m.Describe())
	}
}

func TestHumanSize(t *testing.T) {
	for in, want := range map[int64]string{512: "512 B", 32212254720: "30.0 GiB", 1000204886016: "931.5 GiB"} {
		if got := HumanSize(in); got != want {
			t.Errorf("%d: %s, want %s", in, got, want)
		}
	}
}

func TestOSReleaseFedoraRelease(t *testing.T) {
	dir := t.TempDir()
	for _, c := range []struct {
		in   string
		want int
	}{
		{"NAME=\"Basalt OS\"\nVERSION_ID=44.0\nPLATFORM_ID=\"platform:f44\"\n", 44},
		{"VERSION_ID=\"45.1\"\n", 45},
		{"NAME=Fedora Linux\nVERSION_ID=44\n", 44},
		{"VERSION_ID=0.0.1\nPLATFORM_ID=\"platform:f44\"\n", 44},
		{"VERSION_ID=rawhide\nPLATFORM_ID=\"platform:f46\"\n", 46},
		{"NAME=x\n", 0},
	} {
		f := filepath.Join(dir, "os-release")
		if err := os.WriteFile(f, []byte(c.in), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := osRelease(f); got != c.want {
			t.Errorf("osRelease(%q) = %d, want %d", c.in, got, c.want)
		}
	}
}

// ttyS0 exists on every PC (the 8250 driver registers four ports); only a
// UART type other than 0 means there is a serial port behind it.
func TestSerialUART(t *testing.T) {
	dir := t.TempDir()
	write := func(name, s string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for _, c := range []struct {
		name, content string
		want          bool
	}{
		{"laptop", "0\n", false},       // PORT_UNKNOWN: no hardware
		{"qemu", "4\n", true},          // 16550A
		{"pc-com1", "4", true},         // a real COM port
		{"garbage", "serial\n", false}, // not a number
		{"empty", "", false},
	} {
		if got := SerialUART(write(c.name, c.content)); got != c.want {
			t.Errorf("%s (%q): %v, want %v", c.name, c.content, got, c.want)
		}
	}
	if SerialUART(filepath.Join(dir, "missing")) {
		t.Error("a missing type file reads as a UART")
	}
}
