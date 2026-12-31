package engine

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/action"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/audit"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/drivers"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/proposal"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/runner"
)

func stored(t *testing.T, st proposal.Store, id, kind, source string, seenAgo time.Duration, acts ...action.Action) {
	t.Helper()
	now := time.Now().UTC()
	p := &proposal.Proposal{ID: id, Kind: kind, Source: source, Key: kind + ":" + id, Title: "t " + id, Status: proposal.Pending,
		Created: now.Add(-seenAgo), LastSeen: now.Add(-seenAgo), Seen: 1, Actions: acts}
	if err := st.Save(p); err != nil {
		t.Fatal(err)
	}
}

func status(t *testing.T, st proposal.Store, id string) *proposal.Proposal {
	t.Helper()
	p, err := st.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// The daemon closes what went away: an SELinux port proposal whose port
// was labeled by hand, an MCP proposal already in place, one not seen for
// the age limit; a recent one and a snapshot one stay.
func TestRecheckClosesStaleProposals(t *testing.T) {
	g, st, dir := newEngine(t, 20)
	g.Env.R = &runner.Fake{Default: &runner.Result{}, Answers: map[string]runner.Result{
		"seinfo --portcon=8443": {Out: "   portcon tcp 8443 system_u:object_r:http_port_t:s0\n"},
		"seinfo --portcon=9443": {Out: "   portcon tcp 1024-32767 system_u:object_r:unreserved_port_t:s0\n"},
	}}
	port := action.Action{Kind: action.SELinuxPort, Params: map[string]string{"type": "http_port_t", "proto": "tcp", "port": "8443", "mode": "add"}}
	other := action.Action{Kind: action.SELinuxPort, Params: map[string]string{"type": "http_port_t", "proto": "tcp", "port": "9443", "mode": "add"}}
	stored(t, st, "p-000001", "selinux", "daemon", 7*time.Hour, port)     // quiet, fixed by hand
	stored(t, st, "p-000002", "action", "mcp", time.Minute, port)         // in place already
	stored(t, st, "p-000003", "selinux", "daemon", 8*24*time.Hour, other) // not seen for 8 days
	stored(t, st, "p-000004", "selinux", "daemon", 30*time.Minute, other) // recent
	stored(t, st, "p-000005", "snapshot", "cli", 30*24*time.Hour)         // its own expiry
	stored(t, st, "p-000006", "selinux", "daemon", 30*time.Minute, port)  // fixed, denials still coming
	g.recheckPending(context.Background())

	want := map[string]string{"p-000001": proposal.Resolved, "p-000002": proposal.Resolved, "p-000003": proposal.Expired,
		"p-000004": proposal.Pending, "p-000005": proposal.Pending, "p-000006": proposal.Pending}
	for id, w := range want {
		if p := status(t, st, id); p.Status != w {
			t.Errorf("%s: %s, want %s", id, p.Status, w)
		} else if w != proposal.Pending && p.Extra["closed_because"] == "" {
			t.Errorf("%s: closed without a reason", id)
		}
	}
	rs, _ := audit.Tail(dir+"/audit.jsonl", 0)
	types := map[string]int{}
	for _, r := range rs {
		types[r.Type]++
	}
	if types["resolve"] != 2 || types["expire"] != 1 {
		t.Errorf("audit records %v", types)
	}
	// Nothing left to close: a second round changes nothing.
	before := len(rs)
	g.recheckPending(context.Background())
	if rs, _ = audit.Tail(dir+"/audit.jsonl", 0); len(rs) != before {
		t.Errorf("a second round wrote %d records", len(rs)-before)
	}
}

// A unit that is still failed is seen again (once an hour), so the age
// limit never closes a problem that is still there.
func TestStillFailedUnitIsSeenAgain(t *testing.T) {
	g, st, _ := newEngine(t, 20)
	g.Env.R = &runner.Fake{Answers: map[string]runner.Result{"systemctl is-active -- nginx.service": {Out: "failed\n"}}}
	stored(t, st, "p-000007", "unit", "daemon", 2*time.Hour)
	p := status(t, st, "p-000007")
	p.Subject = "nginx.service"
	if err := st.Save(p); err != nil {
		t.Fatal(err)
	}
	g.resolveUnits(context.Background())
	if p := status(t, st, "p-000007"); p.Status != proposal.Pending || time.Since(p.LastSeen) > time.Minute {
		t.Fatalf("status %s, last seen %s", p.Status, p.LastSeen)
	}
}

func TestPendingListIsPublished(t *testing.T) {
	g, st, dir := newEngine(t, 20)
	g.PendingPath = dir + "/pending.json"
	read := func() []map[string]any {
		t.Helper()
		b, err := os.ReadFile(g.PendingPath)
		if err != nil {
			t.Fatal(err)
		}
		var ps []map[string]any
		if err := json.Unmarshal(b, &ps); err != nil {
			t.Fatalf("%v: %s", err, b)
		}
		return ps
	}
	// At start, even without proposals: an empty list, not a missing file.
	g.publishPending()
	if ps := read(); len(ps) != 0 {
		t.Fatalf("%v", ps)
	}
	if st, _ := os.Stat(g.PendingPath); st.Mode().Perm() != 0o640 {
		t.Errorf("mode %v", st.Mode().Perm())
	}
	// A new proposal: published on the next look.
	hash := drivers.SHA512Crypt("12345678", "abcdefgh")
	mok := action.Action{Kind: action.MOKEnroll, Params: map[string]string{"cert": action.ModuleCAName, "hash": hash, "check": action.MOKCheck(hash)}}
	if err := mok.Validate(); err != nil {
		t.Fatal(err)
	}
	stored(t, st, "p-00000a", "secureboot", "cli", 0, mok)
	g.publishPendingIfChanged()
	ps := read()
	if len(ps) != 1 || ps[0]["id"] != "p-00000a" {
		t.Fatalf("%v", ps)
	}
	b, _ := os.ReadFile(g.PendingPath)
	if strings.Contains(string(b), hash) || !strings.Contains(string(b), `"hash": "(withheld)"`) {
		t.Fatalf("the one-time password's hash was published:\n%s", b)
	}
	// Nothing changed: the file is not written again.
	st1, _ := os.Stat(g.PendingPath)
	time.Sleep(20 * time.Millisecond)
	g.publishPendingIfChanged()
	g.publishPending()
	if st2, _ := os.Stat(g.PendingPath); !st2.ModTime().Equal(st1.ModTime()) {
		t.Error("rewritten without a change")
	}
	// Ignored by a person on the command line: gone from the list.
	p := status(t, st, "p-00000a")
	p.Status = proposal.Ignored
	if err := st.Save(p); err != nil {
		t.Fatal(err)
	}
	g.publishPendingIfChanged()
	if ps := read(); len(ps) != 0 {
		t.Fatalf("an ignored proposal is still published: %v", ps)
	}
}
