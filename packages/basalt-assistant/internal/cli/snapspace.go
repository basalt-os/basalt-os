package cli

// Space on the Snapshots page without btrfs quotas, and the kept
// snapshots' roles carried over to systems set up before them:
//
//	basalt snapshots measure        root (basalt-snapshots-report@space):
//	                                what the kept snapshots hold, measured
//	                                once with btrfs filesystem du, bounded
//	basalt snapshots keep-migrate   root (basalt-assistant's %posttrans):
//	                                give the snapshot "Undo the last update"
//	                                needs and the NVIDIA driver's rollback
//	                                snapshot their basalt-keep role, out of
//	                                snapper's number cleanup; never deletes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/apply"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/diag"
)

// statfsRoot is the root file system's size and free space (variable for
// tests).
var statfsRoot = func() (size, free int64) {
	var st syscall.Statfs_t
	if syscall.Statfs("/", &st) != nil {
		return 0, 0
	}
	return int64(st.Blocks) * int64(st.Bsize), int64(st.Bavail) * int64(st.Bsize)
}

// noticesPath is basalt-rollback's notices (a data volume, kept across
// rollbacks; variable for tests).
var noticesPath = "/var/log/basalt/snapshots.log"

// readNotices are the last 5 notices of the last 30 days.
func readNotices(now time.Time) []diag.Notice {
	b, err := os.ReadFile(noticesPath)
	if err != nil {
		return nil
	}
	var out []diag.Notice
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		ts, text, ok := strings.Cut(l, " ")
		t, err := time.Parse(time.RFC3339, ts)
		if !ok || err != nil || now.Sub(t) > 30*24*time.Hour {
			continue
		}
		out = append(out, diag.Notice{Time: t, Text: strings.TrimSpace(text)})
	}
	if len(out) > 5 {
		out = out[len(out)-5:]
	}
	return out
}

// osVersion is VERSION_ID of a root's os-release.
func osVersion(root string) string {
	b, err := os.ReadFile(filepath.Join(root, "etc/os-release"))
	if err != nil {
		b, err = os.ReadFile(filepath.Join(root, "usr/lib/os-release"))
	}
	if err != nil {
		return ""
	}
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, "VERSION_ID="); ok {
			return strings.Trim(strings.TrimSpace(v), `"`)
		}
	}
	return ""
}

// markOldReleases names the entries that hold a whole older release of the
// system (root reads the snapshots): kept after a release upgrade, the
// first snapshot holds a complete old system.
func (a *app) markOldReleases(p *diag.Page) {
	cur := osVersion(osRoot)
	if cur == "" {
		return
	}
	for i := range p.Entries {
		e := &p.Entries[i]
		if v := osVersion(filepath.Join(a.env.SnapshotDir, strconv.Itoa(e.Number), "snapshot")); v != "" && v != cur {
			e.OldRelease = v
		}
	}
}

// osRoot is "/" (tests point it elsewhere).
var osRoot = "/"

// keptForever are the keep rules of entries no cleanup ever deletes: what
// "measure space" measures.
var keptForever = map[string]bool{"initial": true, "manual": true, "undo": true, "driver": true, "rollback": true, "important": true, "unfinished": true}

// applyMeasure puts the last measurement on the page.
func applyMeasure(p *diag.Page, m *diag.SpaceMeasure) {
	if m == nil {
		return
	}
	p.Space.Measured = m
	for i := range p.Entries {
		e := &p.Entries[i]
		var sum int64
		all := len(e.Numbers) > 0
		for _, n := range e.Numbers {
			b, ok := m.Bytes[n]
			if !ok {
				all = false
				break
			}
			sum += b
		}
		if all {
			v := sum
			e.MeasuredBytes = &v
		}
	}
}

func (a *app) readMeasure() *diag.SpaceMeasure {
	b, err := os.ReadFile(a.snapCache("snapshots-space.json"))
	if err != nil {
		return nil
	}
	var m diag.SpaceMeasure
	if json.Unmarshal(b, &m) != nil {
		return nil
	}
	return &m
}

// measureBudget bounds one measurement (the unit's own timeout is 10
// minutes).
var measureBudget = 8 * time.Minute

// parseFiDu reads the exclusive bytes of `btrfs filesystem du -s --raw`.
func parseFiDu(out string) (int64, bool) {
	for _, l := range strings.Split(out, "\n") {
		f := strings.Fields(l)
		if len(f) >= 4 && f[0] != "Total" {
			if n, err := strconv.ParseInt(f[1], 10, 64); err == nil {
				return n, true
			}
		}
	}
	return 0, false
}

// snapshotsMeasure is `basalt snapshots measure`: one bounded walk of the
// kept snapshots (they are never deleted by a cleanup, and without quotas
// nothing else says what they hold). It never turns quotas on.
func (a *app) snapshotsMeasure(ctx context.Context) error {
	if !a.root {
		return errors.New("measuring the snapshots needs root (Settings starts basalt-snapshots-report@space.service)")
	}
	unlock, err := lockReports()
	if err != nil {
		return err
	}
	defer unlock()
	pg := a.buildPage(ctx)
	if pg.Reason != "" {
		return errors.New("snapshots are not available here: " + pg.Detail)
	}
	ctx, cancel := context.WithTimeout(ctx, measureBudget)
	defer cancel()
	m := diag.SpaceMeasure{Time: time.Now().UTC().Truncate(time.Second), Bytes: map[int]int64{}}
	for _, e := range pg.Entries {
		if !keptForever[e.Keep] && e.Role == "" && e.Kind != "initial" && e.Kind != "manual" {
			continue
		}
		for _, n := range e.Numbers {
			if ctx.Err() != nil {
				m.Partial = true
				break
			}
			res := a.env.R.Read(ctx, "btrfs", "filesystem", "du", "-s", "--raw", filepath.Join(a.env.SnapshotDir, strconv.Itoa(n), "snapshot"))
			if v, ok := parseFiDu(res.Out); ok && res.Code == 0 {
				m.Bytes[n] = v
			} else if ctx.Err() != nil {
				m.Partial = true
			}
		}
	}
	if err := diag.WriteJSONFile(a.snapCache("snapshots-space.json"), m, 0o600); err != nil {
		return err
	}
	pg = a.buildPage(context.Background())
	if err := a.writePage(pg); err != nil {
		return err
	}
	if a.o.json {
		return a.printJSON(m)
	}
	fmt.Fprintf(a.out, "Measured %d kept snapshots (partial: %v).\n", len(m.Bytes), m.Partial)
	return nil
}

// snapshotsKeepMigrate is `basalt snapshots keep-migrate` (root, run when
// basalt-assistant is installed or updated): systems set up before the
// basalt-keep roles have the snapshot "Undo the last update" needs, and the
// NVIDIA driver's rollback snapshot (named in basalt-nvidia's state), in
// snapper's number cleanup, which deletes them by itself. Each gets its
// role and no cleanup algorithm. Idempotent; it only modifies snapshots,
// never deletes one.
func (a *app) snapshotsKeepMigrate(ctx context.Context) error {
	if !a.root {
		return errors.New("keep-migrate runs as root")
	}
	if r, _ := unavailable(); r != "" {
		return nil
	}
	snaps := a.env.Snapshots(ctx)
	holders := a.protectedSnapshots(snaps)
	list := a.env.R.Read(ctx, "snapper", "--no-dbus", "-c", "root", "--csvout", "list", "--columns", "number,cleanup,userdata")
	if list.Code != 0 {
		return errors.New("snapper list: " + strings.TrimSpace(list.Out))
	}
	cleanup, userdata := map[int]string{}, map[int]string{}
	idList := ""
	for _, l := range strings.Split(list.Out, "\n") {
		f := strings.SplitN(l, ",", 3)
		if len(f) < 3 {
			continue
		}
		n, err := strconv.Atoi(f[0])
		if err != nil {
			continue
		}
		cleanup[n], userdata[n] = f[1], f[2]
		idList += f[0] + "," + f[2] + "\n"
	}
	changed := 0
	for n, role := range holders {
		if cleanup[n] == "" && strings.Contains(userdata[n], "basalt-keep="+role) {
			continue
		}
		for _, argv := range apply.KeepCommands(idList, role, n) {
			if r := a.env.R.Read(ctx, argv...); r.Code != 0 {
				fmt.Fprintf(a.out, "warning: %s: %s\n", strings.Join(argv, " "), strings.TrimSpace(r.Out))
			}
		}
		fmt.Fprintf(a.out, "snapshot %d: kept as the %s snapshot, out of snapper's number cleanup\n", n, role)
		changed++
	}
	if changed > 0 {
		_, _ = a.audit.Append("apply", fmt.Sprintf("keep-migrate: %d snapshot(s) kept out of snapper's number cleanup", changed),
			map[string]any{"holders": holders})
	}
	return nil
}
