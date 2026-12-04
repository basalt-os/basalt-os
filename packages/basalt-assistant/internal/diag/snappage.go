package diag

// The Snapshots page of the desktop's Settings (basalt-shell): one entry
// per change (a package transaction's pre and post snapshots are one
// entry), what made it, which snapshot the system runs from and which one
// the next start uses, the space each one holds, and the cleanup plan with
// its keep rules. Root's unit basalt-snapshots-report@list.service builds
// it (sizes from btrfs quota groups, package summaries from the snapshots'
// package databases) and caches it; the desktop reads the cache, so no
// rpm or btrfs runs in its read path.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// PageVersion is the format of the page report.
const PageVersion = 1

// KeepNewest is how many of the newest entries a cleanup never deletes.
const KeepNewest = 5

// ManualLimit is how many snapshots taken by hand may exist: they are
// never deleted automatically, so they cannot pile up silently.
const ManualLimit = 10

// MaxSummaries bounds the package summaries one refresh computes (each
// reads two package databases); the rest follow in the next refresh.
const MaxSummaries = 12

// PkgSummary is what a package transaction changed, counted.
type PkgSummary struct {
	Installed int      `json:"installed"`
	Updated   int      `json:"updated"`
	Removed   int      `json:"removed"`
	Names     []string `json:"names,omitempty"` // the first few package names
	Error     string   `json:"error,omitempty"`
}

// PageEntry is one entry of the page: a single snapshot, or a pre and
// post pair shown as one change.
type PageEntry struct {
	// Number is the snapshot a rollback of this entry returns to: the pre
	// snapshot of a pair (the state before the change), else the snapshot.
	Number int `json:"number"`
	// Post is the post snapshot of a pair (0: none).
	Post int `json:"post,omitempty"`
	// Numbers are every snapshot of the entry (what deleting it deletes).
	Numbers []int     `json:"numbers"`
	Time    time.Time `json:"time"`
	End     time.Time `json:"end,omitempty"`
	// Kind: packages (a dnf transaction), assistant (a change the system
	// assistant applied), manual (taken by hand), timeline, rollback (kept
	// by a rollback), initial (the first snapshot), other.
	Kind        string      `json:"kind"`
	Description string      `json:"description"`
	Proposal    string      `json:"proposal,omitempty"`
	Summary     *PkgSummary `json:"summary,omitempty"`
	// Running: the system runs from this entry's snapshot (after a
	// rollback the root is a snapshot). Default: the next start uses it.
	// Booted: started read-only from the boot menu.
	Running   bool `json:"running,omitempty"`
	Default   bool `json:"default,omitempty"`
	Booted    bool `json:"booted,omitempty"`
	Important bool `json:"important,omitempty"`
	// Unfinished: a pre snapshot without its post (a transaction still
	// running, or one that was interrupted).
	Unfinished bool `json:"unfinished,omitempty"`
	// AutoCleanup is snapper's own cleanup algorithm for the entry's
	// snapshots ("number", "timeline"; "" when snapper never deletes them
	// by itself): the page's keep rules do not stop snapper's cleanup.
	AutoCleanup string `json:"auto_cleanup,omitempty"`
	// Role: what still needs this snapshot ("undo", "driver"), from its
	// userdata basalt-keep.
	Role string `json:"role,omitempty"`
	// Keep says why a cleanup never deletes this entry ("" when it may):
	// running, default, booted, newest, important, initial, undo, driver,
	// manual, running-transaction.
	Keep string `json:"keep,omitempty"`
	// Exclusive is the space only this entry's snapshots hold, in bytes;
	// -1 when it is not measured.
	Exclusive int64 `json:"exclusive_bytes"`
	// MeasuredBytes: what "measure space" found only this entry's
	// snapshots hold (nil when not measured).
	MeasuredBytes *int64 `json:"measured_bytes,omitempty"`
	// OldRelease: the entry holds a whole older release of the system
	// (its os-release VERSION_ID, e.g. "43"), kept after a release upgrade.
	OldRelease string `json:"old_release,omitempty"`
}

// Space is what the snapshots hold.
type Space struct {
	// State: measured, quota_off (btrfs quotas are off: no sizes),
	// inconsistent (quotas need a rescan: sizes may be off), unknown
	// (not measured yet, or the measure failed).
	State string `json:"state"`
	Total int64  `json:"total_bytes"`
	Note  string `json:"note,omitempty"`
	// FreeBytes and SizeBytes: the root file system's free space and size
	// (statfs, readable by anyone), shown even when sizes are not.
	FreeBytes int64 `json:"free_bytes,omitempty"`
	SizeBytes int64 `json:"size_bytes,omitempty"`
	// Measured: the last "measure space" (btrfs filesystem du of the kept
	// snapshots, without quotas), when there was one.
	Measured *SpaceMeasure `json:"measured,omitempty"`
}

// SpaceMeasure is one bounded measurement of what the kept snapshots hold
// (basalt snapshots measure). Partial: it stopped at its time limit.
type SpaceMeasure struct {
	Time    time.Time     `json:"time"`
	Partial bool          `json:"partial,omitempty"`
	Bytes   map[int]int64 `json:"bytes"` // exclusive bytes by snapshot number
}

// Notice is a line of /var/log/basalt/snapshots.log (what basalt-rollback
// and its units did on their own: a boot entry changed, a relabel failed).
type Notice struct {
	Time time.Time `json:"time"`
	Text string    `json:"text"`
}

// Page is the page report.
type Page struct {
	Version int       `json:"version"`
	Time    time.Time `json:"time"`
	// Available: snapshots work here. Reason, when not: no_btrfs,
	// no_snapper, unreadable.
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
	Detail    string `json:"detail,omitempty"`
	// RunningNumber is the snapshot the root runs from (0: the original
	// root subvolume); DefaultNumber the one the next start uses (0: the
	// original root). RollbackPending: they differ.
	RunningNumber   int  `json:"running_number"`
	DefaultNumber   int  `json:"default_number"`
	RollbackPending bool `json:"rollback_pending"`
	// BootedNumber: started read-only from the boot menu (0: no).
	BootedNumber int `json:"booted_number,omitempty"`
	// Busy: a package transaction is running; changes wait. BusyReason
	// says what (the rpm lock, dnf, dracut); empty when only guessed from
	// a young unfinished snapshot.
	Busy       bool   `json:"busy"`
	BusyReason string `json:"busy_reason,omitempty"`
	// ReadOnly: started read-only from the boot menu's snapshot
	// BootedNumber: nothing can be stored; only keeping this state works.
	ReadOnly bool `json:"read_only,omitempty"`
	// Unsupported says why rollbacks cannot work on this layout (the list
	// is shown, no change is offered).
	Unsupported string `json:"unsupported,omitempty"`
	// NumberLimit and ImportantLimit: snapper's number cleanup keeps this
	// many snapshots (and important ones) and deletes older ones by itself.
	NumberLimit    string `json:"number_limit,omitempty"`
	ImportantLimit string `json:"important_limit,omitempty"`
	// Manual counts the snapshots taken by hand; ManualLimit is how many
	// may exist before one has to be deleted.
	Manual      int         `json:"manual"`
	ManualLimit int         `json:"manual_limit"`
	Entries     []PageEntry `json:"entries"`
	Space       Space       `json:"space"`
	// Cleanup is what a cleanup would delete now.
	Cleanup CleanupPlan `json:"cleanup"`
	// SummariesPending: package summaries not computed yet (the next
	// refresh computes more).
	SummariesPending int `json:"summaries_pending,omitempty"`
	// Cached: from the report root's unit wrote (Time is when); Fresh is
	// false when the list changed since (sizes and summaries of new
	// snapshots follow at the next refresh).
	Cached bool `json:"cached,omitempty"`
	// Notices: recent lines of /var/log/basalt/snapshots.log.
	Notices []Notice `json:"notices,omitempty"`
	Fresh   bool     `json:"fresh"`
	Keep    int      `json:"keep_newest"`
}

// CleanupPlan is what a cleanup deletes and frees.
type CleanupPlan struct {
	Snapshots []int `json:"snapshots"`
	Entries   int   `json:"entries"`
	// Frees is at least this many bytes (the sum of what each snapshot
	// alone holds; snapshots deleted together may free more); -1: not
	// measured.
	Frees int64 `json:"frees_bytes"`
}

// SubvolInfo is what btrfs says about the root's subvolumes (root only).
type SubvolInfo struct {
	RunningID, DefaultID int
	// Snapshot numbers by subvolume id (/.snapshots/N/snapshot).
	ByID map[int]int
	Err  string
}

var reSnapPath = regexp.MustCompile(`(?:^|/)\.snapshots/([0-9]+)/snapshot$`)

// ParseSubvolList reads `btrfs subvolume list /`: subvolume id -> snapshot
// number for the snapshot subvolumes.
func ParseSubvolList(out string) map[int]int {
	m := map[int]int{}
	for _, l := range strings.Split(out, "\n") {
		f := strings.Fields(l)
		if len(f) < 2 || f[0] != "ID" {
			continue
		}
		id, err := strconv.Atoi(f[1])
		if err != nil {
			continue
		}
		if mm := reSnapPath.FindStringSubmatch(f[len(f)-1]); mm != nil {
			n, _ := strconv.Atoi(mm[1])
			m[id] = n
		}
	}
	return m
}

// Subvols asks btrfs which subvolume runs and which starts next (root).
func (e *Env) Subvols(ctx context.Context) SubvolInfo {
	si := SubvolInfo{ByID: map[int]int{}}
	res := e.R.Read(ctx, "btrfs", "subvolume", "list", "/")
	if res.Code != 0 {
		si.Err = "btrfs subvolume list: " + firstLine(res.Out)
		return si
	}
	si.ByID = ParseSubvolList(res.Out)
	if f := strings.Fields(e.R.Read(ctx, "btrfs", "subvolume", "get-default", "/").Out); len(f) >= 2 {
		si.DefaultID, _ = strconv.Atoi(f[1])
	}
	si.RunningID, _ = strconv.Atoi(strings.TrimSpace(e.R.Read(ctx, "btrfs", "inspect-internal", "rootid", "/").Out))
	return si
}

// QgroupSizes is the exclusive size of each subvolume, from btrfs quota
// groups (`btrfs qgroup show --raw /`).
type QgroupSizes struct {
	Excl         map[int]int64
	Off          bool // quotas are not enabled
	Inconsistent bool // a rescan is recommended
	Err          string
}

// ParseQgroupShow reads `btrfs qgroup show --raw` output.
func ParseQgroupShow(out string, code int) QgroupSizes {
	q := QgroupSizes{Excl: map[int]int64{}}
	low := strings.ToLower(out)
	if strings.Contains(low, "quotas not enabled") || strings.Contains(low, "quota not enabled") {
		q.Off = true
		return q
	}
	if strings.Contains(low, "inconsistent") || strings.Contains(low, "rescan") {
		q.Inconsistent = true
	}
	for _, l := range strings.Split(out, "\n") {
		f := strings.Fields(l)
		if len(f) < 3 || !strings.HasPrefix(f[0], "0/") {
			continue
		}
		id, err1 := strconv.Atoi(strings.TrimPrefix(f[0], "0/"))
		x, err2 := strconv.ParseInt(f[2], 10, 64)
		if err1 == nil && err2 == nil {
			q.Excl[id] = x
		}
	}
	if code != 0 && len(q.Excl) == 0 {
		q.Err = "btrfs qgroup show: " + firstLine(out)
	}
	return q
}

// Qgroups measures the snapshots' exclusive sizes (root; fast: btrfs keeps
// the numbers when quotas are on).
func (e *Env) Qgroups(ctx context.Context) QgroupSizes {
	res := e.R.Read(ctx, "btrfs", "qgroup", "show", "--raw", "/")
	return ParseQgroupShow(res.Out, res.Code)
}

// BootedSnapshot is the snapshot started read-only from the boot menu
// (basalt.snapshot=N on the kernel command line), 0 when none.
func BootedSnapshot(cmdline string) int {
	for _, f := range strings.Fields(cmdline) {
		if v, ok := strings.CutPrefix(f, "basalt.snapshot="); ok {
			n, _ := strconv.Atoi(v)
			return n
		}
	}
	return 0
}

// entryKind says what made a snapshot.
func entryKind(s Snapshot) string {
	d := strings.ToLower(s.Description)
	switch {
	case s.Userdata["basalt"] == "manual":
		return "manual"
	case s.Userdata["basalt"] == "apply":
		return "assistant"
	case s.Userdata["basalt"] == "dnf":
		return "packages"
	case strings.Contains(d, "initial state") || strings.Contains(d, "first root filesystem"):
		return "initial"
	case strings.Contains(d, "rollback") || strings.Contains(d, "writable copy"):
		return "rollback"
	case s.Cleanup == "timeline":
		return "timeline"
	}
	return "other"
}

// GroupEntries groups the snapshots into page entries, newest first: a
// post joins its pre (when the pre exists), everything else stands alone.
func GroupEntries(snaps []Snapshot) []PageEntry {
	byNum := map[int]Snapshot{}
	for _, s := range snaps {
		byNum[s.Number] = s
	}
	postOf := map[int]Snapshot{}
	for _, s := range snaps {
		if s.Type == "post" && s.Pre > 0 {
			if _, ok := byNum[s.Pre]; ok {
				postOf[s.Pre] = s
			}
		}
	}
	var out []PageEntry
	for _, s := range snaps {
		if s.Type == "post" && s.Pre > 0 {
			if _, ok := byNum[s.Pre]; ok {
				continue // shown with its pre
			}
		}
		e := PageEntry{Number: s.Number, Numbers: []int{s.Number}, Time: s.Time, Kind: entryKind(s),
			Description: s.Description, Proposal: s.Userdata["proposal"], Exclusive: -1,
			Important: s.Userdata["important"] == "yes", AutoCleanup: s.Cleanup, Role: s.Userdata["basalt-keep"]}
		if s.Type == "pre" {
			if p, ok := postOf[s.Number]; ok {
				e.Post = p.Number
				e.Numbers = append(e.Numbers, p.Number)
				e.End = p.Time
				e.Important = e.Important || p.Userdata["important"] == "yes"
			} else {
				e.Unfinished = true
			}
		}
		out = append(out, e)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Number > out[j].Number })
	return out
}

// PageInput is what BuildPage needs beyond the snapshot list.
type PageInput struct {
	Snaps   []Snapshot
	Subvols SubvolInfo
	Sizes   *QgroupSizes // nil: not measured
	Booted  int
	Now     time.Time
	// Summaries of pairs by "pre-post" (cached).
	Summaries map[string]PkgSummary
	// Protected snapshot numbers and why (the undo of the last update,
	// the NVIDIA driver's rollback).
	Protected map[int]string
	// MinAge: a pre without post younger than this is a running
	// transaction.
	MinAge time.Duration
}

// PairKey names a pre and post pair in the summary cache.
func PairKey(pre, post int) string { return strconv.Itoa(pre) + "-" + strconv.Itoa(post) }

// BuildPage builds the page report from the list and what root measured.
func BuildPage(in PageInput) Page {
	p := Page{Version: PageVersion, Time: in.Now.UTC().Truncate(time.Second), Available: true, Fresh: true, Keep: KeepNewest,
		Space: Space{State: "unknown"}, Entries: GroupEntries(in.Snaps), BootedNumber: in.Booted}
	if in.MinAge == 0 {
		in.MinAge = 10 * time.Minute
	}
	sv := in.Subvols
	p.RunningNumber = sv.ByID[sv.RunningID]
	p.DefaultNumber = sv.ByID[sv.DefaultID]
	p.RollbackPending = sv.RunningID != 0 && sv.DefaultID != 0 && sv.RunningID != sv.DefaultID
	if in.Sizes != nil {
		switch {
		case in.Sizes.Off:
			p.Space.State = "quota_off"
		case in.Sizes.Err != "":
			p.Space.Note = in.Sizes.Err
		default:
			p.Space.State = "measured"
			if in.Sizes.Inconsistent {
				p.Space.State = "inconsistent"
			}
		}
	}
	idOf := map[int]int{}
	for id, n := range sv.ByID {
		idOf[n] = id
	}
	measured := p.Space.State == "measured" || p.Space.State == "inconsistent"
	for i := range p.Entries {
		e := &p.Entries[i]
		for _, n := range e.Numbers {
			if n == p.RunningNumber && n != 0 {
				e.Running = true
			}
			if n == p.DefaultNumber && n != 0 {
				e.Default = true
			}
			if n == in.Booted && n != 0 {
				e.Booted = true
			}
		}
		if measured {
			var sum int64
			ok := true
			for _, n := range e.Numbers {
				x, found := in.Sizes.Excl[idOf[n]]
				if !found || idOf[n] == 0 {
					ok = false
					break
				}
				sum += x
			}
			if ok {
				e.Exclusive = sum
				if !e.Running {
					p.Space.Total += sum
				}
			}
		}
		if e.Post != 0 && (e.Kind == "packages" || e.Kind == "assistant") {
			if s, ok := in.Summaries[PairKey(e.Number, e.Post)]; ok {
				s := s
				e.Summary = &s
			} else {
				p.SummariesPending++
			}
		}
		if e.Unfinished && !e.Time.IsZero() && in.Now.Sub(e.Time) < in.MinAge {
			p.Busy = true
		}
	}
	for _, e := range p.Entries {
		if e.Kind == "manual" {
			p.Manual++
		}
	}
	p.ManualLimit = ManualLimit
	keepRules(&p, in)
	p.Cleanup = planCleanup(p)
	return p
}

// keepRules marks the entries a cleanup never deletes.
func keepRules(p *Page, in PageInput) {
	kept := 0
	for i := range p.Entries {
		e := &p.Entries[i]
		why := ""
		switch {
		case e.Running:
			why = "running"
		case e.Default:
			why = "default"
		case e.Booted:
			why = "booted"
		case e.Unfinished && !e.Time.IsZero() && in.Now.Sub(e.Time) < in.MinAge:
			why = "running-transaction"
		case e.Unfinished:
			// A change that never got its "after" snapshot: never deleted
			// by a cleanup, only on its own, with the sheet saying so.
			why = "unfinished"
		case e.Role == "undo" || e.Role == "driver":
			why = e.Role
		case e.Kind == "initial":
			why = "initial"
		case e.Important:
			why = "important"
		case e.Kind == "manual":
			why = "manual"
		}
		if why == "" {
			for _, n := range e.Numbers {
				if w := in.Protected[n]; w != "" {
					why = w
					if w == "undo" || w == "driver" {
						e.Role = w
					}
					break
				}
			}
		}
		if why == "" && kept < KeepNewest {
			why = "newest"
		}
		// Every entry counts toward the newest ones kept, protected or not.
		kept++
		e.Keep = why
	}
}

// planCleanup lists every snapshot of the entries no rule keeps.
func planCleanup(p Page) CleanupPlan {
	c := CleanupPlan{Snapshots: []int{}, Frees: 0}
	for _, e := range p.Entries {
		if e.Keep != "" {
			continue
		}
		c.Entries++
		c.Snapshots = append(c.Snapshots, e.Numbers...)
		if e.Exclusive < 0 || c.Frees < 0 {
			c.Frees = -1
		} else {
			c.Frees += e.Exclusive
		}
	}
	if p.Space.State != "measured" && p.Space.State != "inconsistent" {
		c.Frees = -1
	}
	sort.Ints(c.Snapshots)
	return c
}

// Summarize counts a package diff for the page.
func Summarize(d PackageDiff) PkgSummary {
	if d.Error != "" {
		return PkgSummary{Error: d.Error}
	}
	s := PkgSummary{Installed: len(d.Added), Updated: len(d.Changed), Removed: len(d.Removed)}
	name := func(l string) string {
		l, _, _ = strings.Cut(l, " ")
		l, _, _ = strings.Cut(l, ":")
		if i := strings.LastIndex(l, "."); i > 0 {
			l = l[:i] // drop the architecture
		}
		return l
	}
	for _, group := range [][]string{d.Added, d.Changed, d.Removed} {
		for _, l := range group {
			if len(s.Names) >= 6 {
				return s
			}
			s.Names = append(s.Names, name(l))
		}
	}
	return s
}

// ParseNumbers reads "N,M,..." (snapshot numbers, at most 200).
func ParseNumbers(s string) ([]int, error) {
	if s == "" {
		return nil, errors.New("no snapshot numbers")
	}
	parts := strings.Split(s, ",")
	if len(parts) > 200 {
		return nil, errors.New("too many snapshots")
	}
	seen := map[int]bool{}
	var out []int
	for _, x := range parts {
		n, err := strconv.Atoi(x)
		if err != nil || n <= 0 || n > 9999999 || strconv.Itoa(n) != x {
			return nil, fmt.Errorf("%q is not a snapshot number", x)
		}
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	sort.Ints(out)
	return out, nil
}

// ReadPageCache reads a cached page report.
func ReadPageCache(path string) (Page, error) {
	var p Page
	b, err := os.ReadFile(path)
	if err != nil {
		return p, err
	}
	if err := json.Unmarshal(b, &p); err != nil {
		return p, fmt.Errorf("%s: %v", path, err)
	}
	if p.Version != PageVersion {
		return p, fmt.Errorf("%s: format %d, not %d", path, p.Version, PageVersion)
	}
	return p, nil
}

// WriteJSONFile writes v to path (a new file renamed over the old one).
func WriteJSONFile(path string, v any, mode os.FileMode) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), mode); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// FileChanges is the file view of a snapshot's details: `snapper status`
// between it and the running root, capped.
type FileChanges struct {
	Total int      `json:"total"`
	Lines []string `json:"lines"`
	Cap   int      `json:"cap"`
	Error string   `json:"error,omitempty"`
}

// MaxFileLines caps the file view.
const MaxFileLines = 500

// ListFiles runs snapper status N..0 (root) and keeps the first lines.
func (e *Env) ListFiles(ctx context.Context, n int) FileChanges {
	fc := FileChanges{Lines: []string{}, Cap: MaxFileLines}
	if e.Confined {
		fc.Error = "file comparison needs root (snapper status)"
		return fc
	}
	res := e.R.Read(ctx, "snapper", "--no-dbus", "-c", "root", "status", fmt.Sprintf("%d..0", n))
	if res.Code != 0 {
		fc.Error = "snapper status: " + firstLine(res.Out)
		return fc
	}
	fc.Total, fc.Lines = ParseSnapperStatus(res.Out, MaxFileLines)
	return fc
}

// reStatusLine is one changed file of `snapper status`: six flag
// characters (created, deleted, content, type, permissions, owner, group,
// extended attributes, ACL) and the path. snapper's own log lines (it
// prints them on the same output when btrfs send cannot be used) are not
// files.
var reStatusLine = regexp.MustCompile(`^[+\-ct.][.pugxa]{5}\s+/`)

// ParseSnapperStatus counts the changed files and keeps the first max lines.
func ParseSnapperStatus(out string, max int) (int, []string) {
	total, lines := 0, []string{}
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		if !reStatusLine.MatchString(l) {
			continue
		}
		total++
		if len(lines) < max {
			lines = append(lines, l)
		}
	}
	return total, lines
}
