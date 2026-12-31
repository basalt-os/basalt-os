package engine

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/action"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/audit"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/journal"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/report"
)

// The denials captured in a Basalt VM (rootless podman, bind mounts
// without :z or :Z: a home directory with 300 files, a temporary
// directory removed afterwards, the tun device) make one report per
// container run, none of them a label rule, and seeing them again only
// updates those reports.
func TestContainerDenialsOneReportPerRun(t *testing.T) {
	g, st, dir := newEngine(t, 20)
	b, err := os.ReadFile("../../testdata/podman-unlabelled.audit.json")
	if err != nil {
		t.Fatal(err)
	}
	feed := func() {
		for _, e := range journal.ParseAll(string(b)) {
			g.onEntry(e)
		}
		g.flush()
	}
	feed()
	ps, _ := st.List("")
	if len(ps) != 3 {
		for _, p := range ps {
			t.Log(p.Title)
		}
		t.Fatalf("%d reports for 303 denials of 3 container runs", len(ps))
	}
	seen := 0
	for _, p := range ps {
		if p.Kind != report.ContainerKind || len(p.Actions) != 0 || len(p.Hints) != 0 {
			t.Errorf("%s: kind %s actions %+v hints %+v", p.ID, p.Kind, p.Actions, p.Hints)
		}
		for _, a := range p.Actions {
			if a.Kind == action.SELinuxFcontext || a.Kind == action.SELinuxBoolean {
				t.Errorf("%s proposes %s", p.ID, a.Kind)
			}
		}
		if strings.Contains(p.Title, "no known fix") || strings.Contains(p.Title, "notes-") {
			t.Errorf("title %q", p.Title)
		}
		seen += p.Seen
	}
	if seen != 303 {
		t.Errorf("seen %d, want 303", seen)
	}
	// The audit log (basalt_audit_tail) names no file of the person.
	rs, _ := audit.Tail(dir+"/audit.jsonl", 0)
	for _, r := range rs {
		j, _ := json.Marshal(r)
		if strings.Contains(string(j), "notes-") || strings.Contains(string(j), "f1.py") {
			t.Errorf("audit record names a file: %s", j)
		}
	}

	feed()
	ps, _ = st.List("")
	seen = 0
	for _, p := range ps {
		seen += p.Seen
	}
	if len(ps) != 3 || seen != 606 {
		t.Errorf("after a repeat: %d reports, seen %d", len(ps), seen)
	}
}
