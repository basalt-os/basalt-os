package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func TestClearFileAttrsWithoutFlags(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "var/log"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "var/log/a"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Unprivileged tests cannot set the flags; the walk must still work
	// with the real system calls and change nothing.
	restore, n, err := clearFileAttrs(context.Background(), attrScope{Roots: []string{dir}}, sysAttrOps, func(string) {})
	if err != nil || n != 0 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if err := restore(); err != nil {
		t.Fatal(err)
	}
}

// fakeFS is a real directory tree with fake devices and flags: a path
// prefix maps to a device number (a mount point), and flags are kept in a
// map, so the scope rules can be tested without privileges.
type fakeFS struct {
	devs    map[string]uint64 // path prefix -> device; longest prefix wins
	flags   map[string]uint32
	visited map[string]bool
	sets    []string
}

func (f *fakeFS) dev(path string) uint64 {
	best, dev := -1, uint64(1)
	for p, d := range f.devs {
		if (path == p || strings.HasPrefix(path, p+"/")) && len(p) > best {
			best, dev = len(p), d
		}
	}
	return dev
}

func (f *fakeFS) ops() attrOps {
	return attrOps{
		stat: func(path string) (uint64, uint32, bool, error) {
			if _, err := os.Lstat(path); err != nil {
				return 0, 0, false, err
			}
			f.visited[path] = true
			return f.dev(path), f.flags[path], true, nil
		},
		get: func(path string) (uint32, error) { return f.flags[path], nil },
		set: func(path string, flags uint32) error {
			f.sets = append(f.sets, path)
			f.flags[path] = flags
			return nil
		},
	}
}

func mkTree(t *testing.T, root string, files ...string) {
	t.Helper()
	for _, p := range files {
		full := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// The target tree of a dual boot with an adopted /home: the system root
// (device 1), /var/log as its own subvolume (device 2), the adopted /home
// (device 9), /boot/efi (device 3). Immutable and append-only files sit on
// every one of them; only those on the relabel's starting points may be
// touched, and only for the step.
func TestClearFileAttrsScope(t *testing.T) {
	root := t.TempDir()
	sys := filepath.Join(root, "sysroot")
	mkTree(t, sys,
		"etc/a", "usr/lib/b",
		"var/log/basalt/audit.log", "var/log/basalt/sealed.log",
		"home/edimar/photo.jpg", "home/edimar/vault/locked", "home/edimar-basalt/.bashrc",
		"boot/efi/EFI/fedora/shimx64.efi", "boot/vmlinuz")
	j := func(p string) string { return filepath.Join(sys, p) }
	f := &fakeFS{
		devs: map[string]uint64{sys: 1, j("var/log"): 2, j("home"): 9, j("boot"): 4, j("boot/efi"): 3},
		flags: map[string]uint32{
			j("var/log/basalt/audit.log"):        fsAppendFl,
			j("var/log/basalt/sealed.log"):       fsImmutableFl,
			j("home/edimar/vault/locked"):        fsImmutableFl,
			j("home/edimar/photo.jpg"):           fsAppendFl,
			j("boot/efi/EFI/fedora/shimx64.efi"): fsImmutableFl,
		},
		visited: map[string]bool{},
	}
	var lines []string
	scope := attrScope{
		Roots: []string{sys, j("boot"), j("var/log")},
		Skip:  []string{j("proc"), j("boot/efi"), j("home")},
	}
	restore, n, err := clearFileAttrs(context.Background(), scope, f.ops(), func(l string) { lines = append(lines, l) })
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("cleared %d files, want 2 (the audit logs): %v", n, f.sets)
	}
	for p := range f.visited {
		if strings.HasPrefix(p, j("home")) {
			t.Errorf("the scan entered the adopted /home: %s", p)
		}
		if strings.HasPrefix(p, j("boot/efi")) {
			t.Errorf("the scan entered the EFI system partition: %s", p)
		}
	}
	if f.flags[j("var/log/basalt/audit.log")] != 0 || f.flags[j("var/log/basalt/sealed.log")] != 0 {
		t.Fatalf("flags not cleared for the step: %v", f.flags)
	}
	if !f.visited[j("boot/vmlinuz")] || !f.visited[j("usr/lib/b")] {
		t.Fatalf("a starting point was not scanned: %v", f.visited)
	}
	if err := restore(); err != nil {
		t.Fatal(err)
	}
	if f.flags[j("var/log/basalt/audit.log")] != fsAppendFl || f.flags[j("var/log/basalt/sealed.log")] != fsImmutableFl {
		t.Fatalf("flags not restored: %v", f.flags)
	}
	if f.flags[j("home/edimar/vault/locked")] != fsImmutableFl || f.flags[j("home/edimar/photo.jpg")] != fsAppendFl {
		t.Fatalf("the adopted /home was changed: %v", f.flags)
	}
	sort.Strings(f.sets)
	for _, p := range f.sets {
		if !strings.HasPrefix(p, j("var/log")) {
			t.Errorf("flags set outside the starting points: %s", p)
		}
	}
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "chattr +a "+j("var/log/basalt/audit.log")) {
		t.Errorf("the log does not say how to put the attribute back:\n%s", joined)
	}
}

// Without the explicit skip, the device rule alone keeps the scan out of
// a file system mounted below a root.
func TestClearFileAttrsStaysOnDevice(t *testing.T) {
	sys := t.TempDir()
	mkTree(t, sys, "etc/a", "home/u/locked")
	f := &fakeFS{
		devs:    map[string]uint64{sys: 1, filepath.Join(sys, "home"): 9},
		flags:   map[string]uint32{filepath.Join(sys, "home/u/locked"): fsImmutableFl},
		visited: map[string]bool{},
	}
	var lines []string
	_, n, err := clearFileAttrs(context.Background(), attrScope{Roots: []string{sys}}, f.ops(), func(l string) { lines = append(lines, l) })
	if err != nil || n != 0 {
		t.Fatalf("n=%d err=%v sets=%v", n, err, f.sets)
	}
	if f.visited[filepath.Join(sys, "home/u")] || f.visited[filepath.Join(sys, "home/u/locked")] {
		t.Fatal("the scan crossed into another file system")
	}
	if !strings.Contains(strings.Join(lines, "\n"), "1 mount point(s) of other file systems left alone") {
		t.Errorf("summary does not mention the mount point: %v", lines)
	}
}

// A cancelled scan restores what it cleared before it returns.
func TestClearFileAttrsCancelRestores(t *testing.T) {
	sys := t.TempDir()
	var files []string
	for i := 0; i < 600; i++ {
		files = append(files, filepath.Join("d", strings.Repeat("x", 1+i%7)+string(rune('a'+i%26)), "f"+strings.Repeat("y", i%5)))
	}
	mkTree(t, sys, files...)
	f := &fakeFS{devs: map[string]uint64{sys: 1}, flags: map[string]uint32{}, visited: map[string]bool{}}
	_ = filepath.WalkDir(sys, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			f.flags[p] = fsImmutableFl
		}
		return nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	ops := f.ops()
	inner := ops.set
	ops.set = func(p string, flags uint32) error {
		if len(f.sets) == 10 {
			cancel()
		}
		return inner(p, flags)
	}
	_, _, err := clearFileAttrs(ctx, attrScope{Roots: []string{sys}}, ops, func(string) {})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	for p, fl := range f.flags {
		if fl != fsImmutableFl {
			t.Fatalf("%s left without its attribute after the cancellation", p)
		}
	}
}
