package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/action"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/audit"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/config"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/decide"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/diag"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/proposal"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/runner"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/selinux"
)

// guard records every program the command line starts and answers
// nothing.
type guard struct{ ran []string }

func (g *guard) Read(ctx context.Context, argv ...string) runner.Result {
	g.ran = append(g.ran, strings.Join(argv, " "))
	return runner.Result{Code: 1}
}

// The desktop's read helper (libexec/assistant-read in basalt-shell) runs
// these as root in the desktop's domain: none of them may start rpm or
// dnf. Package queries run only in the assistant's executors
// (basalt-updates-check, basalt-drivers-refresh, basalt-apply@).
func TestReadHelperCommandsRunNoRPMOrDNF(t *testing.T) {
	d := t.TempDir()
	cache := `{"gpus":[],"recommendation":{"action":"none"},"state":{},"secure_boot":{},"license":{"name":"x"},"docs":"d"}`
	if err := os.WriteFile(filepath.Join(d, "drivers.json"), []byte(cache), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(d, "updates.json"), []byte(`{"checked":"2026-10-06T00:00:00Z","updates":[{"name":"tzdata","nevra":"tzdata-2026c-1.fc44.noarch","group":"system"}]}`), 0o600)
	// Exactly the forms the read helper allows (with the --cached it adds).
	for _, argv := range [][]string{
		{"drivers", "--json", "--cached"},
		{"drivers", "install", "nvidia", "--json", "--cached"},
		{"drivers", "rollback", "--json", "--cached"},
		{"drivers", "install", "nvidia", "--license", "c692fb14ad4f499c6aee1b9e144e6905148c420e6225b17cb2937366c1e507ad", "--json", "--cached"},
		{"drivers", "remove", "nvidia", "--json", "--cached"},
		{"drivers", "mok", "--json", "--cached"},
		{"drivers", "progress", "--json"},
		{"updates", "--json"},
		{"updates", "status", "--json"},
		{"updates", "install", "--json"},
		{"updates", "install", "--security", "--json"},
		{"updates", "rollback", "--json"},
		{"channels", "--json"},
		{"pending", "--json"},
		{"status", "--json"},
		{"disk", "--json"},
		{"snapshots", "--json"},
		{"why", "nginx.service", "--json"},
		{"fix", "selinux", "--json"},
		{"audit", "20"},
		{"keyboard", "--json"},
		{"keyboard", "set", "br,us(intl)", "--json"},
		{"keyboard", "set", "br", "--options", "grp:alt_shift_toggle", "--json"},
		{"fallback", "--json"},
		{"fallback", "gnome", "--json"},
		{"fallback", "basalt", "--json"},
	} {
		g := &guard{}
		o, err := parse(argv)
		if err != nil {
			t.Fatal(err)
		}
		cfg := config.Defaults()
		cfg.StateDir, cfg.AuditPath = d, filepath.Join(d, "audit.jsonl")
		layer := decide.FromConfigFull(cfg.DecideConfig(), nil, cfg.Thresholds, cfg.DefaultThreshold)
		env := diag.Real(false, layer)
		env.R, env.Policy, env.Isolate = g, selinux.NewPolicy(g), nil
		env.Glob = func(string) []string { return nil }
		env.SnapshotDir = filepath.Join(d, "snap")
		env.HistoryPath = filepath.Join(d, "history.jsonl")
		env.SnapperConfig, env.SnapshotIndexPath = filepath.Join(d, "snapper-root"), filepath.Join(d, "snapshots.json")
		a := &app{o: o, cfg: cfg, env: env, layer: layer, store: proposal.Store{Dir: filepath.Join(d, "proposals")},
			audit: audit.New(cfg.AuditPath, "basalt"), out: &bytes.Buffer{}}
		_ = a.dispatch(context.Background())
		for _, r := range g.ran {
			// Nor localectl: the system's keyboard changes only when the
			// person applies the keyboard.system proposal (the executor).
			// Nor systemctl: the display manager changes only when the
			// person applies the desktop.fallback proposal.
			// Nor mokutil: a key is queued only by the mok.enroll the person
			// applied.
			if p := strings.Fields(r)[0]; p == "rpm" || p == "dnf" || p == "dnf5" || p == "rpmkeys" || p == "localectl" || p == "mokutil" ||
				p == "basalt-secureboot" || p == "systemctl" && strings.Contains(r, "able") {
				t.Errorf("basalt %s ran %q", strings.Join(argv, " "), r)
			}
		}
	}
}

// Settings, Additional drivers asks the assistant through the read
// helper: the license the person accepted must be the Agreement's, the
// one-time password of a MOK enrollment comes back once and is never
// stored, and the page state is read for this start.
func TestDesktopDriverRequests(t *testing.T) {
	d := t.TempDir()
	cache := `{"gpus":[{"slot":"0000:01:00.0","vendor":"nvidia","vendor_id":"10de","device_id":"28a0","name":"NVIDIA GeForce RTX 4060 Laptop GPU","class":"3d","support":"supported"}],` +
		`"recommendation":{"action":"install","driver":"nvidia","version":"595.104.02","variant":"display","kernel":"7.3.6-200.fc44.x86_64","gpu":"NVIDIA GeForce RTX 4060 Laptop GPU",` +
		`"blockers":["Secure Boot is on and the Basalt kernel module CA is not enrolled"]},` +
		`"state":{"mode":"none","nonfree_available":true},"secure_boot":{"efi":true,"enabled":true},"license":{"name":"NVIDIA Driver License Agreement"},"docs":"d"}`
	if err := os.WriteFile(filepath.Join(d, "drivers.json"), []byte(cache), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(argv ...string) (string, error) {
		o, err := parse(argv)
		if err != nil {
			t.Fatal(err)
		}
		cfg := config.Defaults()
		cfg.StateDir, cfg.AuditPath = d, filepath.Join(d, "audit.jsonl")
		layer := decide.FromConfigFull(cfg.DecideConfig(), nil, cfg.Thresholds, cfg.DefaultThreshold)
		env := diag.Real(false, layer)
		g := &guard{}
		env.R, env.Policy, env.Isolate = g, selinux.NewPolicy(g), nil
		env.SnapperConfig, env.SnapshotIndexPath = filepath.Join(d, "snapper-root"), filepath.Join(d, "snapshots.json")
		env.HistoryPath = filepath.Join(d, "history.jsonl")
		var out bytes.Buffer
		al := audit.New(cfg.AuditPath, "basalt")
		al.Journal = false
		a := &app{o: o, cfg: cfg, env: env, layer: layer, store: proposal.Store{Dir: filepath.Join(d, "proposals")},
			audit: al, out: &out, root: true}
		err = a.dispatch(context.Background())
		return out.String(), err
	}
	out, err := run("drivers", "--json", "--cached")
	if err != nil || !strings.Contains(out, `"state": "ready"`) || !strings.Contains(out, `"mok": "needed"`) || !strings.Contains(out, `"can_install": false`) {
		t.Fatalf("report: %v\n%s", err, out)
	}
	if _, err := run("drivers", "install", "nvidia", "--license", strings.Repeat("0", 64), "--json", "--cached"); err == nil ||
		!strings.Contains(err.Error(), "license accepted is not") {
		t.Errorf("another license accepted: %v", err)
	}
	out, err = run("drivers", "mok", "--json", "--cached")
	if err != nil {
		t.Fatal(err)
	}
	var ref struct {
		ID    string `json:"id"`
		OTP   string `json:"one_time_password"`
		Check string `json:"check"`
	}
	if err := json.Unmarshal([]byte(out), &ref); err != nil || len(ref.OTP) != 8 || ref.ID == "" {
		t.Fatalf("%v %s", err, out)
	}
	_ = filepath.Walk(d, func(p string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() {
			if b, _ := os.ReadFile(p); strings.Contains(string(b), ref.OTP) {
				t.Errorf("%s holds the one-time password", p)
			}
		}
		return nil
	})
	st := proposal.Store{Dir: filepath.Join(d, "proposals")}
	first, err := st.Load(ref.ID)
	if err != nil || ref.Check == "" || first.Actions[0].Params["check"] != ref.Check || action.MOKCheck(first.Actions[0].Params["hash"]) != ref.Check {
		t.Fatalf("check code %q, stored %+v %v", ref.Check, first, err)
	}
	// A second request (any administrator's program may make one) gets a
	// new proposal and closes the first: the id the page holds never gets
	// another hash, and one enrollment stays open.
	out, _ = run("drivers", "mok", "--json", "--cached")
	var ref2 struct {
		ID    string `json:"id"`
		Check string `json:"check"`
	}
	_ = json.Unmarshal([]byte(out), &ref2)
	if ref2.ID == ref.ID || ref2.Check == ref.Check {
		t.Errorf("the second enrollment reused the first: %s %s", ref.ID, ref2.ID)
	}
	if old, err := st.Load(ref.ID); err != nil || old.Status != proposal.Ignored || old.Actions[0].Params["hash"] != first.Actions[0].Params["hash"] {
		t.Errorf("the first enrollment was not closed as it was: %+v %v", old, err)
	}
	if open, _ := st.List(proposal.Pending); len(open) != 1 || open[0].ID != ref2.ID {
		t.Errorf("open enrollments: %v", open)
	}
	if out, err := run("drivers", "progress", "--json"); err != nil || !strings.Contains(out, `"running": false`) {
		t.Errorf("progress: %v %s", err, out)
	}
}
