package engine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Linux inode flags (FS_IOC_GETFLAGS / FS_IOC_SETFLAGS, linux/fs.h).
const (
	fsIocGetFlags = 0x80086601
	fsIocSetFlags = 0x40086602
	fsAppendFl    = 0x00000020
	fsImmutableFl = 0x00000010
)

// attrScope says which files the attribute scan of a step may look at.
//
// The rule: the scan visits exactly what the step's relabel visits. Each
// root is walked without leaving its file system (a btrfs subvolume
// counts as one, as for setfiles), so a file system mounted below a root
// (the adopted /home, /boot/efi, /proc, /sys, /dev, /run) is never
// entered. Skip names paths that are never entered even when they are on
// the same file system; the generator puts the adopted /home there too,
// so a mistake in one rule is caught by the other.
type attrScope struct {
	Roots []string
	Skip  []string
}

// attrOps is the file system access of the scan: the real system calls
// in production, a fake in the tests (which cannot create a second file
// system or set the flags without privileges).
type attrOps struct {
	// stat returns the device of path (not following a symbolic link)
	// and its attribute flags when the file system reports them.
	stat func(path string) (dev uint64, flags uint32, known bool, err error)
	// get and set read and write the inode flags.
	get func(path string) (uint32, error)
	set func(path string, flags uint32) error
}

// sysAttrOps uses statx (no open: a scan of a large tree costs one system
// call per entry) and the FS_IOC_GETFLAGS/SETFLAGS ioctls.
var sysAttrOps = attrOps{
	stat: func(path string) (uint64, uint32, bool, error) {
		var st unix.Statx_t
		err := unix.Statx(unix.AT_FDCWD, path, unix.AT_SYMLINK_NOFOLLOW|unix.AT_STATX_DONT_SYNC, unix.STATX_TYPE, &st)
		if err != nil {
			return 0, 0, false, err
		}
		const want = unix.STATX_ATTR_APPEND | unix.STATX_ATTR_IMMUTABLE
		var flags uint32
		if st.Attributes&unix.STATX_ATTR_APPEND != 0 {
			flags |= fsAppendFl
		}
		if st.Attributes&unix.STATX_ATTR_IMMUTABLE != 0 {
			flags |= fsImmutableFl
		}
		return unix.Mkdev(st.Dev_major, st.Dev_minor), flags, st.Attributes_mask&want == want, nil
	},
	get: func(path string) (uint32, error) { return fileFlags(path, nil) },
	set: func(path string, flags uint32) error { _, err := fileFlags(path, &flags); return err },
}

func fileFlags(path string, set *uint32) (uint32, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	var flags uint32
	req, arg := uintptr(fsIocGetFlags), uintptr(unsafe.Pointer(&flags))
	if set != nil {
		flags = *set
		req = fsIocSetFlags
	}
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), req, arg); e != 0 {
		return 0, e
	}
	return flags, nil
}

// attrReportEvery is how often a running scan reports how far it got.
var attrReportEvery = 5 * time.Second

// clearFileAttrs removes the append-only and immutable attributes from
// the regular files and directories in scope and returns a function that
// puts them back. out receives a line every attrReportEvery while the
// scan runs, one line per changed file (the install log then says what to
// put back by hand if the machine loses power before the restore) and a
// summary. A cancelled ctx stops the scan; what was cleared until then is
// restored before it returns.
func clearFileAttrs(ctx context.Context, scope attrScope, ops attrOps, out func(string)) (func() error, int, error) {
	type saved struct {
		path  string
		flags uint32
	}
	var changed []saved
	restore := func() error {
		var errs []error
		for _, c := range changed {
			if err := ops.set(c.path, c.flags); err != nil {
				errs = append(errs, err)
			}
		}
		return errors.Join(errs...)
	}
	skip := map[string]bool{}
	for _, p := range scope.Skip {
		skip[filepath.Clean(p)] = true
	}
	seen := map[string]bool{}
	start, last := time.Now(), time.Now()
	checked, outside := 0, 0
	for _, root := range scope.Roots {
		root = filepath.Clean(root)
		if skip[root] {
			continue
		}
		rootDev, _, _, err := ops.stat(root)
		if err != nil {
			continue // not there: nothing to relabel either
		}
		err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if skip[path] {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if !d.Type().IsRegular() && !d.IsDir() {
				return nil
			}
			if checked%256 == 0 {
				if err := ctx.Err(); err != nil {
					return err
				}
				if time.Since(last) >= attrReportEvery {
					last = time.Now()
					out(fmt.Sprintf("checked %d files and directories for the append-only or immutable attribute (%s)", checked, time.Since(start).Round(time.Second)))
				}
			}
			dev, flags, known, err := ops.stat(path)
			if err != nil {
				return nil
			}
			if dev != rootDev {
				// Another file system mounted here: not part of this
				// root, and setfiles does not enter it either.
				outside++
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			checked++
			if seen[path] {
				return nil
			}
			seen[path] = true
			if known && flags&(fsAppendFl|fsImmutableFl) == 0 {
				return nil
			}
			if flags, err = ops.get(path); err != nil || flags&(fsAppendFl|fsImmutableFl) == 0 {
				return nil
			}
			cleared := flags &^ (fsAppendFl | fsImmutableFl)
			if err := ops.set(path, cleared); err != nil {
				return err
			}
			changed = append(changed, saved{path, flags})
			if len(changed) <= 50 {
				out(fmt.Sprintf("cleared %s of %s for this step (put back afterwards: chattr %s %s)", attrNames(flags), path, attrChattr(flags), path))
			}
			return nil
		})
		if err != nil {
			_ = restore()
			return nil, 0, err
		}
	}
	summary := fmt.Sprintf("checked %d files and directories in %s (%s)", checked, time.Since(start).Round(100*time.Millisecond), strings.Join(scope.Roots, " "))
	if outside > 0 {
		summary += fmt.Sprintf("; %d mount point(s) of other file systems left alone", outside)
	}
	out(summary)
	return restore, len(changed), nil
}

func attrNames(flags uint32) string {
	var n []string
	if flags&fsAppendFl != 0 {
		n = append(n, "append-only")
	}
	if flags&fsImmutableFl != 0 {
		n = append(n, "immutable")
	}
	return strings.Join(n, " and ")
}

func attrChattr(flags uint32) string {
	s := "+"
	if flags&fsAppendFl != 0 {
		s += "a"
	}
	if flags&fsImmutableFl != 0 {
		s += "i"
	}
	return s
}
