package diag

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/decide"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/runner"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/selinux"
)

// SELinuxItem is one denial group with its fix and decision, or the
// denials of one container run on objects of this computer (Container:
// then Fix and Decision are empty, nothing is analyzed or proposed).
type SELinuxItem struct {
	Fix       selinux.Fix             `json:"fix"`
	Decision  decide.Decision         `json:"decision"`
	Container *selinux.ContainerGroup `json:"container,omitempty"`
}

// ForAgents is the item as agents may read it: a container group without
// the names and identities of the person's files.
func (it SELinuxItem) ForAgents() SELinuxItem {
	if it.Container != nil {
		c := *it.Container
		c.Examples, c.Objects = nil, nil
		it.Container = &c
	}
	return it
}

// FixSELinux analyzes the denials since a time. Denials of containers on
// files, folders or devices of this computer come first, one item per
// container run.
func (e *Env) FixSELinux(ctx context.Context, since time.Time) []SELinuxItem {
	var out []SELinuxItem
	cgs, avcs := selinux.SplitContainer(e.CollectAVCs(ctx, since), selinux.ContainerWindow)
	for i := range cgs {
		out = append(out, SELinuxItem{Container: &cgs[i]})
	}
	groups := selinux.GroupAVCs(avcs)
	e.PrefetchAVCs(ctx, groups)
	for _, g := range groups {
		f := e.AnalyzeAVC(ctx, g)
		q := decide.AVCClass(g.AVC.Key(), f.Features)
		e.MarkView(&q)
		d := e.ask(ctx, q)
		out = append(out, SELinuxItem{Fix: f, Decision: d})
	}
	return out
}

// Status is the health summary.
type Status struct {
	OS          OSRelease `json:"os"`
	SELinux     string    `json:"selinux"`
	FailedUnits []string  `json:"failed_units"`
	Denials24h  int       `json:"denials_24h"`
	Disk        FSStat    `json:"disk"`
	DiskPct     float64   `json:"disk_pct"`
	Snapshots   int       `json:"snapshots"`
	// SnapshotsUnreadable: the snapshot list could not be read (a normal
	// user cannot list /.snapshots and the list basalt-assistantd
	// publishes was not readable either); Snapshots is then not a count.
	SnapshotsUnreadable bool `json:"snapshots_unreadable,omitempty"`
	// SnapshotsSource is where the list came from when it was not read
	// from /.snapshots (the list basalt-assistantd published, and when).
	SnapshotsSource string   `json:"snapshots_source,omitempty"`
	SnapshotsOff    string   `json:"snapshots_off,omitempty"`
	LastSnapshot    string   `json:"last_snapshot"`
	OrphanPre       []int    `json:"unfinished_transactions,omitempty"`
	RollbackState   string   `json:"rollback_state"`
	Daemon          string   `json:"daemon"`
	Pending         int      `json:"pending"`
	Problems        []string `json:"problems"`
	// NotRead lists what this process could not read, and why (a denied
	// query, a file only root may read). A part named here is unknown, not
	// healthy: an empty FailedUnits with "failed services" in NotRead says
	// nothing about the services.
	NotRead []string `json:"not_read,omitempty"`
}

// Unknown says whether a part of the status could not be read.
func (s Status) Unknown(part string) bool {
	for _, n := range s.NotRead {
		if strings.HasPrefix(n, part+": ") {
			return true
		}
	}
	return false
}

// Parts of the status that NotRead names.
const (
	PartFailedUnits = "failed services"
	PartDenials     = "SELinux denials"
	PartSnapshots   = "snapshots"
	PartDaemon      = "assistant service"
	PartPending     = "proposals"
)

// SetPendingUnread records that the proposals could not be read: Pending
// is then not a count.
func (s *Status) SetPendingUnread(err error) {
	s.NotRead = append(s.NotRead, PartPending+": "+err.Error())
}

func (s *Status) notRead(part, why string) {
	s.NotRead = append(s.NotRead, part+": "+why)
}

// unitStates are the answers of systemctl is-active.
var unitStates = map[string]bool{"active": true, "inactive": true, "failed": true, "activating": true,
	"deactivating": true, "reloading": true, "maintenance": true, "refreshing": true}

// GetStatus collects the summary (read-only, no root needed for most).
func (e *Env) GetStatus(ctx context.Context, pending int) Status {
	s := Status{Pending: pending, OS: e.osRelease()}
	s.SELinux = strings.TrimSpace(e.R.Read(ctx, "getenforce").Out)
	if s.SELinux != "Enforcing" {
		s.Problems = append(s.Problems, "SELinux is "+orDash(s.SELinux)+", not Enforcing, so it is not protecting the system")
	}
	// A query that did not run (no access to systemd, a timeout) must never
	// read as a list: its error text is not a unit name.
	res := e.R.Read(ctx, "systemctl", "list-units", "--failed", "--plain", "--no-legend", "--no-pager")
	if why := runner.Failure(res); why != "" {
		s.notRead(PartFailedUnits, "systemctl list-units: "+why)
	} else {
		s.FailedUnits = ParseFailedUnits(res.Out)
	}
	if len(s.FailedUnits) > 0 {
		for _, u := range s.FailedUnits {
			s.Problems = append(s.Problems, u+" has failed. See why: basalt why "+u)
		}
	}
	if why := e.JournalUnreadable(); why != "" {
		s.notRead(PartDenials, why)
	}
	s.Denials24h = len(e.CollectAVCs(ctx, e.now().Add(-24*time.Hour)))
	if s.Denials24h > 0 {
		s.Problems = append(s.Problems, fmt.Sprintf("SELinux blocked something %s in the last 24 hours. See what: basalt fix selinux --since 24h", times(s.Denials24h)))
	}
	if st, err := e.Statfs("/"); err == nil {
		s.Disk, s.DiskPct = st, st.UsedPct()
		if s.DiskPct >= DefaultDiskThresholds.WarnPct {
			s.Problems = append(s.Problems, fmt.Sprintf("The root file system is %.0f %% full. See what uses it: basalt disk", s.DiskPct))
		}
	}
	view := e.SnapshotsView(ctx)
	snaps := view.Snapshots
	s.Snapshots, s.SnapshotsSource = len(snaps), view.Source
	if view.Unread != "" {
		s.SnapshotsUnreadable = true
		s.notRead(PartSnapshots, view.Unread)
	}
	if len(snaps) > 0 {
		last := snaps[len(snaps)-1]
		s.LastSnapshot = fmt.Sprintf("%d (%s, %s, %q)", last.Number, last.Date, last.Type, last.Description)
	}
	if off := e.SnapshotsOff(ctx); off != "" {
		s.SnapshotsOff = off
		s.Problems = append(s.Problems, off)
	}
	for _, o := range OrphanPre(snaps, e.now(), 10*time.Minute) {
		s.OrphanPre = append(s.OrphanPre, o.Number)
	}
	if len(s.OrphanPre) > 0 {
		s.Problems = append(s.Problems, fmt.Sprintf("A package transaction did not finish (snapshot %s has no matching post snapshot). See: basalt snapshots", joinInts(s.OrphanPre)))
	}
	s.RollbackState = "none"
	if !e.Confined {
		if pending, known := e.rollbackPending(ctx); !known {
			s.RollbackState = "unknown"
		} else if pending {
			s.RollbackState = "pending: reboot to use the rolled-back root"
			s.Problems = append(s.Problems, "A rollback is waiting: it takes effect at the next boot")
		}
	}
	// is-active exits non-zero for every state but active: only its answer
	// tells a state from a failed query.
	d := e.R.Read(ctx, "systemctl", "is-active", "basalt-assistantd.service")
	if st := strings.TrimSpace(d.Out); d.Err == nil && unitStates[st] {
		s.Daemon = st
	} else {
		s.Daemon = "unknown"
		why := runner.Failure(d)
		if why == "" {
			why = "unexpected answer " + strconv.Quote(firstLine(d.Out))
		}
		s.notRead(PartDaemon, "systemctl is-active: "+why)
	}
	if pending > 0 {
		s.Problems = append(s.Problems, fmt.Sprintf("%s waiting for your decision. See: basalt pending", plural(pending, "proposal is", "proposals are")))
	}
	return s
}

// ParseFailedUnits reads `systemctl list-units --failed --plain
// --no-legend`: the first field of each line that names a unit.
func ParseFailedUnits(out string) []string {
	var units []string
	for _, l := range strings.Split(out, "\n") {
		f := strings.Fields(l)
		if len(f) > 0 && strings.Contains(f[0], ".") {
			units = append(units, f[0])
		}
	}
	return units
}

// rollbackPending compares the default btrfs subvolume (the root used at
// the next boot) with the running root. known is false when either query
// failed: without root, btrfs answers with an error ("Operation not
// permitted"), which must never read as a subvolume id.
func (e *Env) rollbackPending(ctx context.Context) (pending, known bool) {
	def := e.R.Read(ctx, "btrfs", "subvolume", "get-default", "/")
	rid := e.R.Read(ctx, "btrfs", "inspect-internal", "rootid", "/")
	if def.Err != nil || def.Code != 0 || rid.Err != nil || rid.Code != 0 {
		return false, false
	}
	// "ID 256 gen 1234 top level 5 path root"
	f := strings.Fields(def.Out)
	root := strings.TrimSpace(rid.Out)
	if len(f) < 2 || f[0] != "ID" || !allDigits(f[1]) || !allDigits(root) {
		return false, false
	}
	return f[1] != root, true
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// SnapshotsOff says why package transactions take no snapshots of the
// root, or "" when they do (or on a live system, which has nothing to
// keep). A Fedora install that got the Basalt packages afterwards has no
// snapper configuration: basalt-snapshots-auto.service sets it up at the
// next boot when the root is a btrfs subvolume booted by GRUB.
func (e *Env) SnapshotsOff(ctx context.Context) string {
	if e.SnapperConfig == "" || e.Inode == nil {
		return ""
	}
	if _, ok := e.Inode(e.SnapperConfig); ok {
		return ""
	}
	fs := strings.TrimSpace(e.R.Read(ctx, "findmnt", "-no", "FSTYPE", "/").Out)
	switch fs {
	case "overlay", "squashfs", "tmpfs", "iso9660":
		return "" // a live system
	case "btrfs":
		return "Snapshots are off: the root file system has no snapper configuration yet, so updates cannot be undone. " +
			"They are set up at the next start (basalt-snapshots-auto.service), or now with: sudo basalt-snapshots-setup. " +
			"If they still are not, see why: journalctl -u basalt-snapshots-auto"
	case "":
		return "Snapshots are off: the root file system has no snapper configuration, so updates cannot be undone. " +
			"See why: journalctl -u basalt-snapshots-auto"
	}
	return fmt.Sprintf("Snapshots are off: the root file system is %s, not btrfs, so updates cannot be undone from a snapshot. "+
		"Basalt OS snapshots need btrfs (a new install of Basalt OS sets it up)", fs)
}

func times(n int) string {
	if n == 1 {
		return "once"
	}
	return fmt.Sprintf("%d times", n)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

func joinInts(ns []int) string {
	var ss []string
	for _, n := range ns {
		ss = append(ss, strconv.Itoa(n))
	}
	return strings.Join(ss, ", ")
}
