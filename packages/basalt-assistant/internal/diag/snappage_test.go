package diag

import (
	"fmt"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func snap(n int, typ string, pre int, at time.Time, desc string, ud map[string]string) Snapshot {
	return Snapshot{Number: n, Type: typ, Pre: pre, Time: at, Date: at.Format("2006-01-02 15:04:05"), Description: desc, Userdata: ud}
}

// A system after the installer, two dnf transactions, a manual snapshot,
// an assistant apply and a rollback.
func sampleSnaps() []Snapshot {
	dnf := map[string]string{"basalt": "dnf"}
	return []Snapshot{
		snap(1, "single", 0, t0, "initial state", map[string]string{"important": "yes"}),
		snap(2, "pre", 0, t0.Add(time.Hour), "dnf5 install -y foo", dnf),
		snap(3, "post", 2, t0.Add(time.Hour+time.Minute), "dnf5 install -y foo", dnf),
		snap(4, "single", 0, t0.Add(2*time.Hour), "before trying things", map[string]string{"basalt": "manual"}),
		snap(5, "pre", 0, t0.Add(3*time.Hour), "basalt apply p-aaaaaa", map[string]string{"basalt": "apply", "proposal": "p-aaaaaa"}),
		snap(6, "post", 5, t0.Add(3*time.Hour+time.Minute), "basalt apply p-aaaaaa", map[string]string{"basalt": "apply", "proposal": "p-aaaaaa"}),
		snap(7, "pre", 0, t0.Add(4*time.Hour), "dnf5 upgrade", dnf),
		snap(8, "post", 7, t0.Add(4*time.Hour+time.Minute), "dnf5 upgrade", dnf),
		snap(9, "pre", 0, t0.Add(5*time.Hour), "dnf5 remove bar", dnf),
		snap(10, "post", 9, t0.Add(5*time.Hour+time.Minute), "dnf5 remove bar", dnf),
		snap(11, "pre", 0, t0.Add(6*time.Hour), "dnf5 install baz", dnf),
		snap(12, "post", 11, t0.Add(6*time.Hour+time.Minute), "dnf5 install baz", dnf),
		snap(13, "single", 0, t0.Add(7*time.Hour), "basalt-rollback", map[string]string{"important": "yes"}),
		snap(14, "single", 0, t0.Add(7*time.Hour), "writable copy of #7", nil),
		snap(15, "single", 0, t0.Add(8*time.Hour), "timeline", nil),
	}
}

func TestGroupEntries(t *testing.T) {
	es := GroupEntries(sampleSnaps())
	if len(es) != 10 {
		t.Fatalf("%d entries, want 10: %+v", len(es), es)
	}
	if es[0].Number != 15 || es[len(es)-1].Number != 1 {
		t.Errorf("not newest first: %d .. %d", es[0].Number, es[len(es)-1].Number)
	}
	kinds := map[int]string{}
	for _, e := range es {
		kinds[e.Number] = e.Kind
		if e.Number == 2 && (e.Post != 3 || fmt.Sprint(e.Numbers) != "[2 3]") {
			t.Errorf("pair 2+3: %+v", e)
		}
	}
	want := map[int]string{1: "initial", 2: "packages", 4: "manual", 5: "assistant", 13: "rollback", 14: "rollback"}
	for n, k := range want {
		if kinds[n] != k {
			t.Errorf("entry %d: kind %q, want %q", n, kinds[n], k)
		}
	}
}

func TestBuildPageKeepRulesAndCleanup(t *testing.T) {
	// The system runs from 14 (after a rollback); nothing is pending.
	sv := SubvolInfo{RunningID: 314, DefaultID: 314, ByID: map[int]int{}}
	for n := 1; n <= 15; n++ {
		sv.ByID[300+n] = n
	}
	q := &QgroupSizes{Excl: map[int]int64{}}
	for n := 1; n <= 15; n++ {
		q.Excl[300+n] = int64(n) << 20
	}
	p := BuildPage(PageInput{Snaps: sampleSnaps(), Subvols: sv, Sizes: q, Now: t0.Add(48 * time.Hour),
		Protected: map[int]string{5: "undo"}})
	if p.RunningNumber != 14 || p.DefaultNumber != 14 || p.RollbackPending {
		t.Errorf("running %d default %d pending %v", p.RunningNumber, p.DefaultNumber, p.RollbackPending)
	}
	keep := map[int]string{}
	for _, e := range p.Entries {
		keep[e.Number] = e.Keep
	}
	// Newest 5 entries: 15, 14 (running), 13, 11, 9. Then 7 is free, 5 is
	// the undo, 4 manual, 2 free, 1 initial.
	want := map[int]string{15: "newest", 14: "running", 13: "important", 11: "newest", 9: "newest", 7: "", 5: "undo", 4: "manual", 2: "", 1: "initial"}
	for n, w := range want {
		if keep[n] != w {
			t.Errorf("entry %d keep %q, want %q", n, keep[n], w)
		}
	}
	if fmt.Sprint(p.Cleanup.Snapshots) != "[2 3 7 8]" || p.Cleanup.Entries != 2 {
		t.Errorf("cleanup %+v", p.Cleanup)
	}
	if want := int64(2+3+7+8) << 20; p.Cleanup.Frees != want {
		t.Errorf("frees %d, want %d", p.Cleanup.Frees, want)
	}
	if p.Space.State != "measured" {
		t.Errorf("space %+v", p.Space)
	}
	// The running entry's own space is not counted as snapshots' space.
	var total int64
	for n := 1; n <= 15; n++ {
		if n != 14 {
			total += int64(n) << 20
		}
	}
	if p.Space.Total != total {
		t.Errorf("total %d, want %d", p.Space.Total, total)
	}
	if p.SummariesPending != 5 {
		t.Errorf("summaries pending %d, want 5 (pairs without a cached summary)", p.SummariesPending)
	}
}

func TestBuildPagePendingRollbackAndBusy(t *testing.T) {
	snaps := append(sampleSnaps(), snap(16, "pre", 0, t0.Add(9*time.Hour), "dnf5 upgrade", map[string]string{"basalt": "dnf"}))
	sv := SubvolInfo{RunningID: 5, DefaultID: 314, ByID: map[int]int{314: 14}}
	p := BuildPage(PageInput{Snaps: snaps, Subvols: sv, Now: t0.Add(9*time.Hour + time.Minute)})
	if !p.RollbackPending || p.RunningNumber != 0 || p.DefaultNumber != 14 {
		t.Errorf("pending %v running %d default %d", p.RollbackPending, p.RunningNumber, p.DefaultNumber)
	}
	if !p.Busy {
		t.Error("a pre snapshot of a minute ago without its post is a running transaction")
	}
	if p.Entries[0].Keep != "running-transaction" {
		t.Errorf("newest entry keep %q", p.Entries[0].Keep)
	}
	if p.Space.State != "unknown" || p.Cleanup.Frees != -1 {
		t.Errorf("no sizes: %+v %+v", p.Space, p.Cleanup)
	}
	for _, e := range p.Entries {
		if e.Number == 14 && !e.Default {
			t.Error("14 is the next start's")
		}
	}
}

func TestParseQgroupShow(t *testing.T) {
	out := `Qgroupid    Referenced    Exclusive   Path
--------    ----------    ---------   ----
0/5              16384        16384   <toplevel>
0/256       4294967296      1048576   root
0/263       4194304000     52428800   root/.snapshots/12/snapshot
`
	q := ParseQgroupShow(out, 0)
	if q.Off || q.Err != "" || q.Excl[263] != 52428800 || q.Excl[256] != 1048576 {
		t.Errorf("%+v", q)
	}
	q = ParseQgroupShow("ERROR: can't list qgroups: quotas not enabled\n", 1)
	if !q.Off {
		t.Errorf("quota off not seen: %+v", q)
	}
	q = ParseQgroupShow("WARNING: qgroup data inconsistent, rescan recommended\n0/263 1 2 x\n", 0)
	if !q.Inconsistent || q.Excl[263] != 2 {
		t.Errorf("inconsistent: %+v", q)
	}
}

func TestParseSubvolList(t *testing.T) {
	out := `ID 256 gen 100 top level 5 path root
ID 258 gen 90 top level 256 path .snapshots
ID 263 gen 99 top level 258 path .snapshots/12/snapshot
ID 270 gen 99 top level 258 path root/.snapshots/13/snapshot
ID 280 gen 99 top level 5 path home
`
	m := ParseSubvolList(out)
	if len(m) != 2 || m[263] != 12 || m[270] != 13 {
		t.Errorf("%v", m)
	}
}

func TestSummarize(t *testing.T) {
	s := Summarize(PackageDiff{Added: []string{"foo.x86_64 0:1-1"}, Changed: []string{"bar.noarch: 0:1-1 -> 0:2-1"}, Removed: []string{"baz.x86_64 0:3-1"}})
	if s.Installed != 1 || s.Updated != 1 || s.Removed != 1 || fmt.Sprint(s.Names) != "[foo bar baz]" {
		t.Errorf("%+v", s)
	}
	if s := Summarize(PackageDiff{Error: "rpm failed"}); s.Error == "" {
		t.Error("error lost")
	}
}

func TestParseNumbers(t *testing.T) {
	ns, err := ParseNumbers("12,3,12,7")
	if err != nil || fmt.Sprint(ns) != "[3 7 12]" {
		t.Errorf("%v %v", ns, err)
	}
	for _, bad := range []string{"", "1,,2", "-1", "0", "01", "1;2", "1 2", "a", "99999999"} {
		if _, err := ParseNumbers(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestBootedSnapshot(t *testing.T) {
	if n := BootedSnapshot("BOOT_IMAGE=/vmlinuz ro basalt.snapshot=42 quiet"); n != 42 {
		t.Errorf("%d", n)
	}
	if n := BootedSnapshot("BOOT_IMAGE=/vmlinuz ro quiet"); n != 0 {
		t.Errorf("%d", n)
	}
}

func TestParseSnapperStatus(t *testing.T) {
	out := `Fri Dec  4 08:22:13 2026 <3> Btrfs.cc(process):1341 not read-only snapshots
Fri Dec  4 08:22:13 2026 <3> Btrfs.cc(cmpDirs):1382 special btrfs cmpDirs failed, btrfs send/receive error
c..... /etc/ld.so.cache
+..... /usr/bin/jq
-..... /usr/bin/tree
.p.... /etc/shadow
`
	n, lines := ParseSnapperStatus(out, 2)
	if n != 4 || len(lines) != 2 || lines[0] != "c..... /etc/ld.so.cache" {
		t.Errorf("%d %q", n, lines)
	}
}
