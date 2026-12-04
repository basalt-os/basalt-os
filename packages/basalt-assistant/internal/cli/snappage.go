package cli

// The Snapshots page of the desktop's Settings (docs/snapshots.md):
//
//	basalt snapshots page [--json] [--cached]   the page report (entries, sizes, keep rules, cleanup)
//	basalt snapshots refresh                    root: measure sizes and package summaries, cache the report
//	basalt snapshots changes N [--files] [--json] [--cached]
//	                                            what differs between snapshot N and the system now
//	basalt snapshots propose rollback N | delete N,M,... | cleanup --expect N,M,... |
//	                         create --description-hex HEX  [--json]
//	                                            store the proposal (root); the person applies it
//
// Root's unit basalt-snapshots-report@.service runs refresh and changes
// (basalt-apply-exec snapshots-report list|packages-N|files-N); the
// desktop's read helper asks with --cached, so no rpm or btrfs runs in
// its read path.

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/action"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/diag"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/proposal"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/report"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/runner"
)

// snapCache is where root keeps the page's reports; snapShared the
// administrators' copies (read without root).
func (a *app) snapCache(name string) string { return filepath.Join(a.cfg.StateDir, name) }

var snapShared = func(name string) string { return filepath.Join(diag.DefaultReportsDir, name) }

// rootFSType is the file system type of / (variable for tests).
var rootFSType = func() string {
	b, err := os.ReadFile("/proc/self/mounts")
	if err != nil {
		return ""
	}
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) >= 3 && f[1] == "/" {
			return f[2] // the last mount on / wins
		}
	}
	return ""
}

// procCmdline is the kernel command line (variable for tests).
var procCmdline = func() string {
	b, _ := os.ReadFile("/proc/cmdline")
	return string(b)
}

// snapperConfigured: snapper has a configuration for the root.
var snapperConfigured = func() bool {
	_, err := os.Stat("/etc/snapper/configs/root")
	return err == nil
}

// unavailable says why the page cannot work here ("" when it can).
func unavailable() (reason, detail string) {
	if t := rootFSType(); t != "" && t != "btrfs" {
		return "no_btrfs", "the root file system is " + t + ", not btrfs"
	}
	if !snapperConfigured() {
		return "no_snapper", "snapper has no configuration for the root (/etc/snapper/configs/root)"
	}
	return "", ""
}

// summaryCache is the package summaries of pairs, by diag.PairKey.
type summaryCache map[string]diag.PkgSummary

func (a *app) readSummaries() summaryCache {
	m := summaryCache{}
	if b, err := os.ReadFile(a.snapCache("snapshots-summaries.json")); err == nil {
		_ = json.Unmarshal(b, &m)
	}
	return m
}

// protectedSnapshots are the pre snapshots the assistant itself needs:
// the one "Undo the last update" returns to, and the one the NVIDIA
// driver's rollback returns to.
func (a *app) protectedSnapshots(snaps []diag.Snapshot) map[int]string {
	out := map[int]string{}
	lastUpdate, lastDriver := 0, 0
	for _, s := range snaps {
		if s.Type != "pre" || s.Userdata["basalt"] != "apply" || s.Userdata["proposal"] == "" {
			continue
		}
		p, err := a.store.Load(s.Userdata["proposal"])
		if err != nil || p == nil {
			continue
		}
		switch {
		case p.Kind == "update" && p.Subject != "rollback" && s.Number > lastUpdate:
			lastUpdate = s.Number
		case p.Kind == "driver" && s.Number > lastDriver:
			lastDriver = s.Number
		}
	}
	for _, s := range snaps {
		if r := s.Userdata["basalt-keep"]; r == "undo" || r == "driver" {
			out[s.Number] = r
		}
	}
	if lastUpdate > 0 && !hasRole(out, "undo") {
		out[lastUpdate] = "undo"
	}
	// basalt-nvidia records the snapshot its rollback returns to.
	if n, err := strconv.Atoi(nvidiaSnapshot()); err == nil && n > 0 && !hasRole(out, "driver") {
		for _, s := range snaps {
			if s.Number == n {
				out[n] = "driver"
			}
		}
	}
	if lastDriver > 0 && !hasRole(out, "driver") {
		out[lastDriver] = "driver"
	}
	return out
}

// nvidiaSnapshot is the snapshot basalt-nvidia's state names as the way
// back from the driver ("" when none; variable for tests).
var nvidiaSnapshot = func() string {
	b, err := os.ReadFile(diag.SafetyPaths.NvidiaState)
	if err != nil {
		return ""
	}
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, "snapshot="); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func hasRole(m map[int]string, role string) bool {
	for _, r := range m {
		if r == role {
			return true
		}
	}
	return false
}

// buildPage measures everything (root): sizes, the running and default
// subvolumes, and up to diag.MaxSummaries new package summaries.
func (a *app) buildPage(ctx context.Context) diag.Page {
	if r, d := unavailable(); r != "" {
		return diag.Page{Version: diag.PageVersion, Time: time.Now().UTC().Truncate(time.Second), Reason: r, Detail: d,
			Entries: []diag.PageEntry{}, Space: diag.Space{State: "unknown"}, Cleanup: diag.CleanupPlan{Snapshots: []int{}, Frees: -1}, Keep: diag.KeepNewest}
	}
	snaps := a.env.Snapshots(ctx)
	sums := a.readSummaries()
	computed := 0
	// The newest pairs first: they are the ones the page shows on top.
	for _, e := range diag.GroupEntries(snaps) {
		if e.Post == 0 || (e.Kind != "packages" && e.Kind != "assistant") {
			continue
		}
		k := diag.PairKey(e.Number, e.Post)
		if _, ok := sums[k]; ok || computed >= diag.MaxSummaries {
			continue
		}
		sums[k] = diag.Summarize(a.env.DiffPackages(ctx, e.Number, e.Post))
		computed++
	}
	// Forget the pairs whose snapshots are gone.
	live := map[string]bool{}
	for _, e := range diag.GroupEntries(snaps) {
		if e.Post != 0 {
			live[diag.PairKey(e.Number, e.Post)] = true
		}
	}
	for k := range sums {
		if !live[k] {
			delete(sums, k)
		}
	}
	if err := os.MkdirAll(a.cfg.StateDir, 0o700); err == nil {
		_ = diag.WriteJSONFile(a.snapCache("snapshots-summaries.json"), sums, 0o600)
	}
	q := a.env.Qgroups(ctx)
	p := diag.BuildPage(diag.PageInput{Snaps: snaps, Subvols: a.env.Subvols(ctx), Sizes: &q, Booted: diag.BootedSnapshot(procCmdline()),
		Now: time.Now(), Summaries: sums, Protected: a.protectedSnapshots(snaps)})
	decorate(&p)
	a.markOldReleases(&p)
	applyMeasure(&p, a.readMeasure())
	return p
}

// procMountinfo is /proc/self/mountinfo (variable for tests).
var procMountinfo = func() string {
	b, _ := os.ReadFile("/proc/self/mountinfo")
	return string(b)
}

// snapperLimits reads snapper's number cleanup limits of the root config
// (root may read it; empty otherwise).
var snapperLimits = func() (number, important string) {
	b, err := os.ReadFile("/etc/snapper/configs/root")
	if err != nil {
		return "", ""
	}
	for _, l := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(l), "=")
		if !ok {
			continue
		}
		v = strings.Trim(v, `"`)
		switch k {
		case "NUMBER_LIMIT":
			number = v
		case "NUMBER_LIMIT_IMPORTANT":
			important = v
		}
	}
	return number, important
}

// transactionBusy is diag.TransactionBusy (variable for tests).
var transactionBusy = diag.TransactionBusy

// decorate adds what is true right now: started read-only from the boot
// menu, a layout rollbacks cannot work on, a package change running.
func decorate(p *diag.Page) {
	cmd := procCmdline()
	if n := diag.BootedSnapshot(cmd); n > 0 {
		p.BootedNumber, p.ReadOnly = n, true
	}
	if p.Available {
		p.Unsupported = diag.LayoutProblem(cmd, procMountinfo())
	}
	if why := transactionBusy(); why != "" {
		p.Busy, p.BusyReason = true, why
	}
	if n, i := snapperLimits(); n != "" {
		p.NumberLimit, p.ImportantLimit = n, i
	}
	if size, free := statfsRoot(); size > 0 {
		p.Space.SizeBytes, p.Space.FreeBytes = size, free
	}
	p.Notices = readNotices(time.Now())
}

// writePage caches the page for root and publishes the administrators'
// copy.
func (a *app) writePage(p diag.Page) error {
	if err := os.MkdirAll(a.cfg.StateDir, 0o700); err != nil {
		return err
	}
	if err := diag.WriteJSONFile(a.snapCache("snapshots-page.json"), p, 0o600); err != nil {
		return err
	}
	if st, err := os.Stat(diag.DefaultReportsDir); err == nil && st.IsDir() {
		return diag.WriteJSONFile(snapShared("snapshots-page.json"), p, 0o640)
	}
	return nil
}

// cachedPage is the page from the cached report, brought up to date with
// the snapshot list as it is now: a snapshot taken or deleted since the
// last refresh shows at once (without its size or summary until the next
// refresh).
func (a *app) cachedPage(ctx context.Context) (diag.Page, error) {
	if r, d := unavailable(); r != "" {
		return diag.Page{Version: diag.PageVersion, Time: time.Now().UTC().Truncate(time.Second), Reason: r, Detail: d,
			Entries: []diag.PageEntry{}, Space: diag.Space{State: "unknown"}, Cleanup: diag.CleanupPlan{Snapshots: []int{}, Frees: -1}, Keep: diag.KeepNewest}, nil
	}
	view := a.env.SnapshotsView(ctx)
	if view.Unread != "" {
		return diag.Page{Version: diag.PageVersion, Time: time.Now().UTC().Truncate(time.Second), Reason: "unreadable", Detail: view.Unread,
			Entries: []diag.PageEntry{}, Space: diag.Space{State: "unknown"}, Cleanup: diag.CleanupPlan{Snapshots: []int{}, Frees: -1}, Keep: diag.KeepNewest}, nil
	}
	var cached diag.Page
	var err error
	if a.root {
		cached, err = diag.ReadPageCache(a.snapCache("snapshots-page.json"))
	} else {
		cached, err = diag.ReadPageCache(snapShared("snapshots-page.json"))
	}
	if diag.BootedSnapshot(procCmdline()) > 0 {
		// Started from a snapshot: its cache is that snapshot's old one.
		err = os.ErrNotExist
	}
	p := rebuildPage(view.Snapshots, cached, err == nil, a.protectedSnapshotsSafe(view.Snapshots), time.Now())
	if limits := cached.NumberLimit; err == nil && limits != "" {
		p.NumberLimit, p.ImportantLimit = cached.NumberLimit, cached.ImportantLimit
	}
	decorate(&p)
	return p, nil
}

// protectedSnapshotsSafe reads the proposals only where it may (root).
func (a *app) protectedSnapshotsSafe(snaps []diag.Snapshot) map[int]string {
	if !a.root {
		return nil
	}
	return a.protectedSnapshots(snaps)
}

// rebuildPage applies the cached measures (sizes, running and default
// snapshots, summaries) to the current list.
func rebuildPage(snaps []diag.Snapshot, cached diag.Page, haveCache bool, protected map[int]string, now time.Time) diag.Page {
	in := diag.PageInput{Snaps: snaps, Now: now, Summaries: map[string]diag.PkgSummary{}, Protected: protected}
	// Subvolume ids are not kept in the cache: number n stands for its own
	// id, and -1 for the original root subvolume.
	in.Subvols = diag.SubvolInfo{ByID: map[int]int{}}
	sizes := diag.QgroupSizes{Excl: map[int]int64{}}
	same := haveCache
	if haveCache {
		in.Booted = cached.BootedNumber
		in.Subvols.RunningID, in.Subvols.DefaultID = idFor(cached.RunningNumber), idFor(cached.DefaultNumber)
		for _, e := range cached.Entries {
			if e.Summary != nil && e.Post != 0 {
				in.Summaries[diag.PairKey(e.Number, e.Post)] = *e.Summary
			}
			if e.Exclusive >= 0 && len(e.Numbers) == 1 {
				sizes.Excl[e.Numbers[0]] = e.Exclusive
			}
			if e.Exclusive >= 0 && len(e.Numbers) == 2 {
				// A pair's size is kept as one number: on the pre.
				sizes.Excl[e.Numbers[0]] = e.Exclusive
				sizes.Excl[e.Numbers[1]] = 0
			}
		}
		if protected == nil {
			protected = map[int]string{}
			for _, e := range cached.Entries {
				if e.Keep == "undo" || e.Keep == "driver" {
					protected[e.Number] = e.Keep
				}
			}
			in.Protected = protected
		}
		switch cached.Space.State {
		case "quota_off":
			sizes.Off = true
		case "measured", "inconsistent":
			sizes.Inconsistent = cached.Space.State == "inconsistent"
		default:
			sizes.Err = "not measured"
		}
		in.Sizes = &sizes
		var numsNow, numsThen []int
		for _, s := range snaps {
			numsNow = append(numsNow, s.Number)
		}
		for _, e := range cached.Entries {
			numsThen = append(numsThen, e.Numbers...)
		}
		sort.Ints(numsThen)
		same = fmt.Sprint(numsNow) == fmt.Sprint(numsThen)
	}
	for _, s := range snaps {
		in.Subvols.ByID[s.Number] = s.Number
	}
	in.Subvols.ByID[-1] = 0
	p := diag.BuildPage(in)
	p.Cached = haveCache
	p.Fresh = same
	if haveCache {
		p.Time = cached.Time
		p.Space.Note = cached.Space.Note
		// What root measured and read in the snapshots stays with them.
		applyMeasure(&p, cached.Space.Measured)
		old := map[int]string{}
		for _, e := range cached.Entries {
			old[e.Number] = e.OldRelease
		}
		for i := range p.Entries {
			p.Entries[i].OldRelease = old[p.Entries[i].Number]
		}
		if !same {
			// New snapshots have no size yet: the total and the cleanup's
			// space are those of the measured ones.
			p.Space.Note = "sizes of the newest snapshots follow at the next refresh"
		}
	} else {
		p.Space = diag.Space{State: "unknown", Note: "not measured yet"}
		p.Cleanup.Frees = -1
	}
	return p
}

func idFor(n int) int {
	if n == 0 {
		return -1
	}
	return n
}

// snapshotsPage is `basalt snapshots page` and `basalt snapshots refresh`.
func (a *app) snapshotsPage(ctx context.Context, refresh bool) error {
	var p diag.Page
	switch {
	case refresh || (a.root && !a.o.cached):
		if !a.root {
			return errors.New("measuring the snapshots needs root: sudo basalt snapshots refresh (Settings starts basalt-snapshots-report@list.service)")
		}
		p = a.buildPage(ctx)
		if err := a.writePage(p); err != nil {
			fmt.Fprintln(os.Stderr, "basalt: cannot cache the snapshots page:", err)
		}
	default:
		var err error
		if p, err = a.cachedPage(ctx); err != nil {
			return err
		}
	}
	if a.o.json {
		return a.printJSON(p)
	}
	writePage(a, p)
	return nil
}

func writePage(a *app, p diag.Page) {
	say := func(f string, args ...any) { fmt.Fprintf(a.out, f+"\n", args...) }
	if p.Reason != "" {
		say("Snapshots are not available here: %s.", p.Detail)
		return
	}
	if p.RollbackPending {
		say("A rollback waits for the next start (snapshot %d).", p.DefaultNumber)
	}
	for _, e := range p.Entries {
		size := "-"
		if e.Exclusive >= 0 {
			size = diag.HumanBytes(e.Exclusive)
		}
		nums := strconv.Itoa(e.Number)
		if e.Post != 0 {
			nums += "+" + strconv.Itoa(e.Post)
		}
		mark := ""
		if e.Running {
			mark += " [running]"
		}
		if e.Default {
			mark += " [next start]"
		}
		say("%9s  %s  %-9s %8s  %s%s  keep: %s", nums, e.Time.Local().Format("2006-01-02 15:04"), e.Kind, size, e.Description, mark, orDash(e.Keep))
	}
	if p.Space.State == "measured" || p.Space.State == "inconsistent" {
		say("\nSnapshots hold %s.", diag.HumanBytes(p.Space.Total))
	} else {
		say("\nSizes: %s.", p.Space.State)
	}
	if len(p.Cleanup.Snapshots) > 0 {
		say("A cleanup would delete %d entries (snapshots %s).", p.Cleanup.Entries, joinInts(p.Cleanup.Snapshots))
	}
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func joinInts(ns []int) string {
	s := make([]string, len(ns))
	for i, n := range ns {
		s[i] = strconv.Itoa(n)
	}
	return strings.Join(s, ",")
}

// Changes is what differs between a snapshot and the system now.
type Changes struct {
	Snapshot int               `json:"snapshot"`
	Time     time.Time         `json:"time"`
	Packages *diag.PackageDiff `json:"packages,omitempty"`
	Files    *diag.FileChanges `json:"files,omitempty"`
}

// snapshotExists checks a number against the list.
func (a *app) snapshotExists(ctx context.Context, n int) (diag.Snapshot, bool) {
	for _, s := range a.env.SnapshotsView(ctx).Snapshots {
		if s.Number == n {
			return s, true
		}
	}
	return diag.Snapshot{}, false
}

// reportLock is held while one snapshot report is computed: any local
// administrator can start the report units, and each comparison walks a
// whole root, so they run one at a time.
var reportLock = "/run/lock/basalt-snapshots-report.lock"

// reportCooldown: a report younger than this is reused, not computed again.
var reportCooldown = 10 * time.Minute

// fileViewPrefixes are the paths the file view lists by name; changes
// elsewhere (/root, /var/lib, /home) are counted, never named.
var fileViewPrefixes = []string{"/usr/", "/etc/", "/opt/", "/boot/"}

// FilterFiles keeps the named lines under fileViewPrefixes.
func FilterFiles(fc diag.FileChanges) diag.FileChanges {
	out := diag.FileChanges{Total: fc.Total, Cap: fc.Cap, Error: fc.Error, Lines: []string{}}
	for _, l := range fc.Lines {
		// The path is everything after the flags column, spaces included:
		// "+..... /root/a /etc/x" is one file under /root.
		_, path, ok := strings.Cut(strings.TrimSpace(l), " ")
		if !ok {
			continue
		}
		path = strings.TrimLeft(path, " \t")
		for _, p := range fileViewPrefixes {
			if strings.HasPrefix(path, p) {
				out.Lines = append(out.Lines, l)
				break
			}
		}
	}
	return out
}

// snapshotsChanges is `basalt snapshots changes N [--files]`.
func (a *app) snapshotsChanges(ctx context.Context) error {
	if len(a.o.args) != 3 {
		return errors.New("usage: basalt snapshots changes N [--files] [--json] [--cached]")
	}
	n, err := strconv.Atoi(a.o.args[2])
	if err != nil || n <= 0 || strconv.Itoa(n) != a.o.args[2] {
		return fmt.Errorf("%q is not a snapshot number", a.o.args[2])
	}
	if _, ok := a.snapshotExists(ctx, n); !ok {
		return fmt.Errorf("no snapshot %d", n)
	}
	kind := "packages"
	if a.o.files {
		kind = "files"
	}
	name := fmt.Sprintf("snapshots-%s-%d.json", kind, n)
	var c Changes
	switch {
	case a.o.cached:
		// The package report is published for administrators; the file
		// report stays root's (paths of the system's files), read through
		// the desktop's read helper.
		path := snapShared(name)
		if a.root || kind == "files" {
			path = a.snapCache(name)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("no report of the %s of snapshot %d yet: it is written by basalt-snapshots-report@%s-%d.service", kind, n, kind, n)
		}
		if err := json.Unmarshal(b, &c); err != nil {
			return err
		}
	case !a.root:
		return errors.New("comparing a snapshot with the system reads its package database and files, which only root may: sudo basalt " + strings.Join(a.o.args, " "))
	default:
		unlock, err := lockReports()
		if err != nil {
			return err
		}
		defer unlock()
		if b, err := os.ReadFile(a.snapCache(name)); err == nil && json.Unmarshal(b, &c) == nil && c.Snapshot == n && time.Since(c.Time) < reportCooldown {
			break // fresh enough: not computed again
		}
		c = Changes{Snapshot: n, Time: time.Now().UTC().Truncate(time.Second)}
		if a.o.files {
			fc := FilterFiles(a.env.ListFiles(ctx, n))
			c.Files = &fc
		} else {
			pd := a.env.DiffPackages(ctx, n, 0)
			c.Packages = &pd
		}
		if err := os.MkdirAll(a.cfg.StateDir, 0o700); err == nil {
			pruneChanges(a.cfg.StateDir, kind)
			_ = diag.WriteJSONFile(a.snapCache(name), c, 0o600)
			if st, err := os.Stat(diag.DefaultReportsDir); err == nil && st.IsDir() && kind == "packages" {
				pruneChanges(diag.DefaultReportsDir, kind)
				_ = diag.WriteJSONFile(snapShared(name), c, 0o640)
			}
		}
	}
	if a.o.json {
		return a.printJSON(c)
	}
	if c.Packages != nil {
		pd := c.Packages
		if pd.Error != "" {
			fmt.Fprintf(a.out, "packages: %s\n", pd.Error)
		} else {
			fmt.Fprintf(a.out, "Since snapshot %d: %d installed, %d removed, %d other versions\n", n, len(pd.Added), len(pd.Removed), len(pd.Changed))
		}
	}
	if c.Files != nil {
		if c.Files.Error != "" {
			fmt.Fprintf(a.out, "files: %s\n", c.Files.Error)
		} else {
			fmt.Fprintf(a.out, "%d files differ; system files among the first %d:\n", c.Files.Total, c.Files.Cap)
			for _, l := range c.Files.Lines {
				fmt.Fprintln(a.out, "  "+l)
			}
		}
	}
	return nil
}

// lockReports takes reportLock (waits up to 15 minutes for the report
// being computed).
func lockReports() (func(), error) {
	_ = os.MkdirAll(filepath.Dir(reportLock), 0o755)
	f, err := os.OpenFile(reportLock, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(15 * time.Minute)
	for {
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
			return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, nil
		}
		if time.Now().After(deadline) {
			f.Close()
			return nil, errors.New("another snapshot report is being computed; try again later")
		}
		time.Sleep(time.Second)
	}
}

// pruneChanges keeps the newest few reports of a kind (each page visit
// may write one).
func pruneChanges(dir, kind string) {
	ms, _ := filepath.Glob(filepath.Join(dir, "snapshots-"+kind+"-*.json"))
	if len(ms) < 8 {
		return
	}
	sort.Slice(ms, func(i, j int) bool {
		a, _ := os.Stat(ms[i])
		b, _ := os.Stat(ms[j])
		return a != nil && b != nil && a.ModTime().Before(b.ModTime())
	})
	for _, f := range ms[:len(ms)-7] {
		_ = os.Remove(f)
	}
}

// snapshotsPropose is `basalt snapshots propose ...`.
func (a *app) snapshotsPropose(ctx context.Context) error {
	if len(a.o.args) < 3 {
		return errors.New("usage: basalt snapshots propose rollback N | delete N,M,... | cleanup --expect N,M,... | create --description-hex HEX")
	}
	if r, d := unavailable(); r != "" {
		return errors.New("snapshots are not available here: " + d)
	}
	var p *proposal.Proposal
	var err error
	switch a.o.args[2] {
	case "rollback":
		p, err = a.proposeRollback(ctx)
	case "delete":
		p, err = a.proposeDelete(ctx)
	case "cleanup":
		p, err = a.proposeCleanup(ctx)
	case "create":
		p, err = a.proposeCreate(ctx)
	default:
		err = fmt.Errorf("unknown: basalt snapshots propose %s", a.o.args[2])
	}
	if err != nil {
		return err
	}
	return a.storeAndPresent(ctx, p)
}

// currentPage is the page as it is now: the running and default snapshots
// asked to btrfs (root), never taken from a cache, and what is true now
// (read-only start, layout, a package change running).
func (a *app) currentPage(ctx context.Context) (diag.Page, error) {
	p, err := a.cachedPage(ctx)
	if err != nil {
		return p, err
	}
	if p.Reason != "" {
		return p, errors.New("snapshots are not available here: " + p.Detail)
	}
	if a.root {
		sv := a.env.Subvols(ctx)
		if sv.Err != "" {
			return p, errors.New(sv.Err)
		}
		p.RunningNumber, p.DefaultNumber = sv.ByID[sv.RunningID], sv.ByID[sv.DefaultID]
		p.RollbackPending = sv.RunningID != sv.DefaultID
		for i := range p.Entries {
			e := &p.Entries[i]
			e.Running, e.Default = false, false
			for _, n := range e.Numbers {
				e.Running = e.Running || (n == p.RunningNumber && n != 0)
				e.Default = e.Default || (n == p.DefaultNumber && n != 0)
			}
		}
	}
	return p, nil
}

// changeAllowed refuses every change while started read-only from the boot
// menu, on a layout rollbacks cannot work on, or while a package change
// runs.
func changeAllowed(pg diag.Page, what string) error {
	switch {
	case pg.ReadOnly:
		return fmt.Errorf("this start uses snapshot %d from the boot menu, read only: nothing can be stored. Keep this state (sudo basalt-rollback, then restart) or restart into the system", pg.BootedNumber)
	case pg.Unsupported != "":
		return errors.New("rollbacks cannot work on this system: " + pg.Unsupported)
	case pg.BusyReason != "":
		return fmt.Errorf("%s: %s after it ends", pg.BusyReason, what)
	case pg.Busy:
		return errors.New("a package change is running: " + what + " after it ends")
	}
	return nil
}

// destructiveTTL is how long a stored rollback or delete may wait for the
// person before it expires.
var destructiveTTL = 30 * time.Minute

func newSnapProposal(key, title, rep string, acts []action.Action, sev float64) (*proposal.Proposal, error) {
	for _, act := range acts {
		if err := act.Validate(); err != nil {
			return nil, err
		}
	}
	now := time.Now().UTC()
	return &proposal.Proposal{ID: proposal.NewID(), Created: now, Updated: now, LastSeen: now, Seen: 1, Source: "cli",
		Kind: "snapshot", Subject: key, Key: "snapshot:" + key + ":" + strconv.FormatInt(now.UnixNano(), 36), Status: proposal.Pending, Title: title, Report: rep,
		Actions: acts, Severity: sev}, nil
}

// identity reads a snapshot's identity (root), for the proposal.
func (a *app) identity(ctx context.Context, n int) (string, error) {
	id, err := a.env.Identity(ctx, n)
	if err != nil {
		return "", err
	}
	return id.String(), nil
}

// localTime is how the sheet shows a time: the person's local time, as the
// page shows it.
func localTime(t time.Time) string { return t.Local().Format("2006-01-02 15:04 MST") }

// etcGoesBack names what lives in /etc and goes back with a rollback.
const etcGoesBack = "/etc goes back to that snapshot too: passwords, users and groups, Wi-Fi and VPN connections, fstab and crypttab, the kernel command line"

func (a *app) proposeRollback(ctx context.Context) (*proposal.Proposal, error) {
	if len(a.o.args) != 4 {
		return nil, errors.New("usage: basalt snapshots propose rollback N")
	}
	n, err := strconv.Atoi(a.o.args[3])
	if err != nil || n <= 0 || strconv.Itoa(n) != a.o.args[3] {
		return nil, fmt.Errorf("%q is not a snapshot number", a.o.args[3])
	}
	acts, prep, err := a.prepareSnapshots(ctx, []action.Action{{Kind: action.SnapshotRollback, Params: map[string]string{"snapshot": strconv.Itoa(n)}}})
	if err != nil {
		return nil, err
	}
	s := prep.Target
	plan := &diag.RollbackPlan{Target: s, Files: diag.FileDiff{Skipped: "not compared (Settings, Snapshots, Details shows the system files on request)"},
		Actions: acts, Notes: prep.Notes}
	// What the rollback changes in packages: only a report measured just
	// now (the desktop runs basalt-snapshots-report@packages-N first); an
	// older one could tell something that is no longer true.
	plan.Packages = diag.PackageDiff{Error: "not measured"}
	if b, err := os.ReadFile(a.snapCache(fmt.Sprintf("snapshots-packages-%d.json", n))); err == nil {
		var c Changes
		if json.Unmarshal(b, &c) == nil && c.Packages != nil && c.Packages.Error == "" && time.Since(c.Time) < 10*time.Minute && c.Time.After(s.Time) {
			plan.Packages = invertDiff(*c.Packages)
		}
	}
	// The sheet shows the person's local time, as the page does.
	plan.Target.Date = s.Time.Local().Format("2006-01-02 15:04 MST")
	p := report.FromRollback("cli", plan, "Requested from Settings, Snapshots.", "")
	p.Key += ":" + strconv.FormatInt(time.Now().UnixNano(), 36)
	return p, nil
}

// invertDiff turns "from the snapshot to now" into "from now to the
// snapshot".
func invertDiff(d diag.PackageDiff) diag.PackageDiff {
	out := diag.PackageDiff{Added: d.Removed, Removed: d.Added, FromSize: d.ToSize, ToSize: d.FromSize}
	for _, l := range d.Changed {
		name, rest, ok := strings.Cut(l, ": ")
		old, nw, ok2 := strings.Cut(rest, " -> ")
		if ok && ok2 {
			out.Changed = append(out.Changed, name+": "+nw+" -> "+old)
		} else {
			out.Changed = append(out.Changed, l)
		}
	}
	return out
}

// selection is the entries a delete names.
func selection(pg diag.Page, nums []int) (map[int]diag.PageEntry, []diag.PageEntry) {
	byNum := map[int]diag.PageEntry{}
	for _, e := range pg.Entries {
		for _, n := range e.Numbers {
			byNum[n] = e
		}
	}
	seen := map[int]bool{}
	var entries []diag.PageEntry
	for _, n := range nums {
		if e, ok := byNum[n]; ok && !seen[e.Number] {
			seen[e.Number] = true
			entries = append(entries, e)
		}
	}
	return byNum, entries
}

// checkDeletable refuses what may never be deleted (the snapshot the
// system runs from, the one the next start uses, the one started from the
// boot menu, a transaction still running, numbers not in the list) and
// what must be deleted on its own: the snapshot "Undo the last update" or
// the NVIDIA driver's rollback needs, and an unfinished change. It returns
// the role of a lone protected entry.
func checkDeletable(pg diag.Page, nums []int) (string, error) {
	byNum, entries := selection(pg, nums)
	for _, n := range nums {
		e, ok := byNum[n]
		switch {
		case !ok:
			return "", fmt.Errorf("no snapshot %d", n)
		case n == pg.RunningNumber && n != 0:
			return "", fmt.Errorf("snapshot %d is the one the system runs from", n)
		case n == pg.DefaultNumber && n != 0:
			return "", fmt.Errorf("snapshot %d is the one the next start uses", n)
		case n == pg.BootedNumber && n != 0:
			return "", fmt.Errorf("snapshot %d is the one started from the boot menu", n)
		case e.Keep == "running-transaction":
			return "", fmt.Errorf("snapshot %d belongs to a package transaction that is still running", n)
		}
	}
	role := ""
	for _, e := range entries {
		alone := e.Role == "undo" || e.Role == "driver" || e.Unfinished
		if alone && len(entries) > 1 {
			return "", fmt.Errorf("snapshot %d (%s) is deleted on its own, not with others", e.Number, roleWords(e))
		}
		if e.Role == "undo" || e.Role == "driver" {
			role = e.Role
		}
	}
	return role, nil
}

// roleWords says, in words, what a snapshot is for.
func roleWords(e diag.PageEntry) string {
	switch {
	case e.Role == "undo":
		return "needed by Undo the last update, which can no longer be undone without it"
	case e.Role == "driver":
		return "the NVIDIA driver's rollback snapshot: the way back from the driver"
	case e.Unfinished:
		return "taken before a software change that never finished"
	case e.Kind == "manual":
		return "taken by hand: " + e.Description
	case e.Kind == "initial":
		return "the first snapshot of this system"
	case e.Kind == "rollback":
		return "kept by a rollback: the system as it was before it"
	case e.Kind == "assistant":
		return "taken around a change the system assistant applied"
	case e.Kind == "packages":
		return "taken around a software change"
	case e.Kind == "timeline":
		return "a scheduled snapshot"
	}
	return "a snapshot"
}

// deleteActions are the snapshot.delete actions of nums, oldest first (a
// pre before its post), prepared (identities, expiry, roles). Each delete's
// guard runs right before it: a post deleted first would leave its pre
// without a post, an unfinished change, which its own guard then refuses
// halfway through the pair.
func (a *app) deleteActions(ctx context.Context, nums []int) ([]action.Action, error) {
	sorted := append([]int(nil), nums...)
	sort.Ints(sorted)
	acts := make([]action.Action, 0, len(sorted))
	for _, n := range sorted {
		acts = append(acts, action.Action{Kind: action.SnapshotDelete, Params: map[string]string{"snapshot": strconv.Itoa(n)}})
	}
	acts, _, err := a.prepareSnapshots(ctx, acts)
	return acts, err
}

func (a *app) proposeDelete(ctx context.Context) (*proposal.Proposal, error) {
	if len(a.o.args) != 4 {
		return nil, errors.New("usage: basalt snapshots propose delete N,M,...")
	}
	nums, err := diag.ParseNumbers(a.o.args[3])
	if err != nil {
		return nil, err
	}
	pg, err := a.currentPage(ctx)
	if err != nil {
		return nil, err
	}
	if err := changeAllowed(pg, "delete snapshots"); err != nil && !strings.HasPrefix(err.Error(), "rollbacks cannot work") {
		return nil, err
	}
	role, err := checkDeletable(pg, nums)
	if err != nil {
		return nil, err
	}
	acts, err := a.deleteActions(ctx, nums)
	if err != nil {
		return nil, err
	}
	title := fmt.Sprintf("delete snapshot %d", nums[0])
	if len(nums) > 1 {
		title = fmt.Sprintf("delete %d snapshots (%s)", len(nums), joinInts(nums))
	}
	rep := "Requested from Settings, Snapshots. A deleted snapshot cannot be rolled back to; the space only it holds is freed."
	switch role {
	case "undo":
		rep += " After this, the last update can no longer be undone from Settings."
	case "driver":
		rep += " After this, the NVIDIA driver can no longer be rolled back to the system as it was before it; removing the driver still works."
	}
	p, err := newSnapProposal("delete:"+joinInts(nums), title, rep, acts, 2)
	if err != nil {
		return nil, err
	}
	p.Evidence = snapEvidence(pg, nums)
	return p, nil
}

// snapEvidence names each snapshot a proposal deletes, what it is for, when
// it was taken (local time), and what deleting frees.
func snapEvidence(pg diag.Page, nums []int) []string {
	_, entries := selection(pg, nums)
	var ev []string
	var frees int64
	measured := pg.Space.State == "measured" || pg.Space.State == "inconsistent"
	for _, e := range entries {
		ns := strconv.Itoa(e.Number)
		if e.Post != 0 {
			ns += " and " + strconv.Itoa(e.Post)
		}
		line := fmt.Sprintf("snapshot %s, %s: %s", ns, localTime(e.Time), roleWords(e))
		if e.Important {
			line += " (marked important)"
		}
		if e.Exclusive >= 0 {
			line += ", holds " + diag.HumanBytes(e.Exclusive)
			frees += e.Exclusive
		} else {
			measured = false
		}
		ev = append(ev, line)
	}
	if measured {
		ev = append(ev, "frees at least "+diag.HumanBytes(frees))
	}
	return ev
}

func (a *app) proposeCleanup(ctx context.Context) (*proposal.Proposal, error) {
	if len(a.o.args) != 3 {
		return nil, errors.New("usage: basalt snapshots propose cleanup --expect N,M,...")
	}
	expect, err := diag.ParseNumbers(a.o.kv["--expect"])
	if err != nil {
		return nil, errors.New("--expect: the snapshots the preview showed: " + err.Error())
	}
	pg, err := a.currentPage(ctx)
	if err != nil {
		return nil, err
	}
	if err := changeAllowed(pg, "clean up"); err != nil && !strings.HasPrefix(err.Error(), "rollbacks cannot work") {
		return nil, err
	}
	// The keep rules again, on the list as it is now.
	snaps := a.env.Snapshots(ctx)
	in := diag.PageInput{Snaps: snaps, Now: time.Now(), Protected: a.protectedSnapshots(snaps)}
	if a.root {
		in.Subvols = a.env.Subvols(ctx)
		in.Booted = diag.BootedSnapshot(procCmdline())
	} else {
		in.Subvols = diag.SubvolInfo{ByID: map[int]int{}}
	}
	plan := diag.BuildPage(in).Cleanup
	if fmt.Sprint(plan.Snapshots) != fmt.Sprint(expect) {
		return nil, fmt.Errorf("the snapshots to clean up changed since the preview (now %s): look again", joinInts(plan.Snapshots))
	}
	if len(plan.Snapshots) == 0 {
		return nil, errors.New("nothing to clean up: every snapshot is kept by a rule")
	}
	if _, err := checkDeletable(pg, plan.Snapshots); err != nil {
		return nil, err
	}
	// Each delete names its snapshot's identity: when the proposal is
	// applied, a number that now names another snapshot stops it.
	acts, err := a.deleteActions(ctx, plan.Snapshots)
	if err != nil {
		return nil, err
	}
	p, err := newSnapProposal("cleanup:"+joinInts(plan.Snapshots), fmt.Sprintf("clean up %d old snapshots", len(plan.Snapshots)),
		fmt.Sprintf("Requested from Settings, Snapshots. Keeps the snapshot the system runs from, the one the next start uses, the newest %d changes, "+
			"snapshots marked important, the ones taken by hand, unfinished changes, and the snapshots the undo of the last update and the NVIDIA driver's rollback need.",
			diag.KeepNewest), acts, 2)
	if err != nil {
		return nil, err
	}
	p.Evidence = snapEvidence(pg, plan.Snapshots)
	return p, nil
}

func (a *app) proposeCreate(ctx context.Context) (*proposal.Proposal, error) {
	if len(a.o.args) != 3 {
		return nil, errors.New("usage: basalt snapshots propose create --description-hex HEX")
	}
	raw, err := hex.DecodeString(a.o.kv["--description-hex"])
	if err != nil || len(raw) == 0 || len(raw) > 320 {
		return nil, errors.New("--description-hex: the description as hexadecimal UTF-8, 80 characters at most")
	}
	desc := string(raw)
	if err := action.CheckSnapshotDescription(desc); err != nil {
		return nil, err
	}
	pg, err := a.currentPage(ctx)
	if err != nil {
		return nil, err
	}
	if pg.ReadOnly {
		return nil, changeAllowed(pg, "")
	}
	if pg.Manual >= action.ManualLimit {
		return nil, fmt.Errorf("there are already %d snapshots taken by hand, the most this system keeps: delete one first", pg.Manual)
	}
	return newSnapProposal("create:"+hex.EncodeToString(raw), fmt.Sprintf("take a snapshot of the system now: %s", desc),
		"Requested from Settings, Snapshots. The snapshot is kept until it is deleted on the Snapshots page; neither a cleanup nor snapper's own cleanup deletes it.",
		[]action.Action{{Kind: action.SnapshotCreate, Params: map[string]string{"description": desc,
			"until": strconv.FormatInt(time.Now().Add(destructiveTTL).Unix(), 10)}}}, 1)
}

// snapshotsGuard is `basalt snapshots guard [--idle] [--until UNIX] [--id
// IDENTITY] [--role ROLE|none] [--manual-below N]`, the first step of
// every snapshot rollback, delete, update undo and snapshot taken by hand
// (action.snapGuard): it fails when a package change runs or an update is
// prepared for the next start, the proposal expired, the number now names
// another snapshot, the snapshot's role changed, or the snapshots taken by
// hand reached the limit.
func (a *app) snapshotsGuard(ctx context.Context) error {
	if !a.root {
		return errors.New("the guard reads the snapshots as root")
	}
	if a.o.idle {
		if why := transactionBusy(); why != "" {
			return errors.New(why + ": nothing was changed; try again after it ends")
		}
		if why := pendingChange(ctx, a); why != "" {
			return errors.New(why + "; nothing was changed")
		}
	}
	if u := a.o.kv["--until"]; u != "" {
		t, err := strconv.ParseInt(u, 10, 64)
		if err != nil || time.Now().Unix() > t {
			return errors.New("this request expired: nothing was changed; ask again")
		}
	}
	if s := a.o.kv["--id"]; s != "" {
		want, err := diag.ParseIdentity(s)
		if err != nil {
			return err
		}
		got, err := a.env.Identity(ctx, want.Number)
		if err != nil || got != want {
			return fmt.Errorf("snapshot %d is no longer the snapshot this request named: nothing was changed", want.Number)
		}
		if role := a.o.kv["--role"]; role != "" {
			pg, err := a.currentPage(ctx)
			if err != nil {
				return err
			}
			now, err := deleteRoles(pg, []int{want.Number})
			if err != nil {
				return errors.New(err.Error() + ": nothing was changed")
			}
			if r := now[want.Number]; r != strings.TrimSuffix(role, "none") && !(r == "" && role == "none") {
				return fmt.Errorf("snapshot %d now has another role (%s): nothing was changed; ask again", want.Number, orDash(r))
			}
		}
	}
	if lim := a.o.kv["--manual-below"]; lim != "" {
		max, err := strconv.Atoi(lim)
		if err != nil {
			return fmt.Errorf("--manual-below %q", lim)
		}
		n := 0
		for _, s := range a.env.Snapshots(ctx) {
			if s.Userdata["basalt"] == "manual" {
				n++
			}
		}
		if n >= max {
			return fmt.Errorf("there are already %d snapshots taken by hand, the most this system keeps: nothing was changed; delete one first", n)
		}
	}
	return nil
}

// snapshotsKeepBooted is `basalt snapshots keep-booted` (root, run by
// basalt-snapshot-keep.service): started read-only from the boot menu's
// snapshot, make it the system from the next start. Nothing is stored
// (the root is read-only); the audit log on /var/log records it.
func (a *app) snapshotsKeepBooted(ctx context.Context) error {
	if !a.root {
		return errors.New("keeping the snapshot this computer started from needs root: sudo basalt-rollback")
	}
	n := diag.BootedSnapshot(procCmdline())
	if n == 0 {
		return errors.New("this start does not use a snapshot from the boot menu: nothing to keep")
	}
	if why := transactionBusy(); why != "" {
		return errors.New(why)
	}
	res := runRollback(ctx)
	_, _ = a.audit.Append("apply", fmt.Sprintf("kept snapshot %d, started from the boot menu (basalt-rollback): ok=%v", n, res.OK()),
		map[string]any{"snapshot": n, "ok": res.OK(), "output": clipOut(res.Out, 2000)})
	fmt.Fprintln(a.out, strings.TrimSpace(res.Out))
	if !res.OK() {
		return errors.New("basalt-rollback failed: the system was not changed")
	}
	return nil
}

// runRollback runs basalt-rollback --yes (variable for tests).
var runRollback = func(ctx context.Context) runner.Result {
	return runner.Exec{Timeout: 10 * time.Minute}.Read(ctx, "basalt-rollback", "--yes")
}
