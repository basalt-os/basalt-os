package selinux

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/action"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/runner"
)

// auditFixture reads the AVCs of a journal export (journalctl -o json
// _TRANSPORT=audit), with their times.
func auditFixture(t *testing.T, name string) []AVC {
	t.Helper()
	var out []AVC
	for _, l := range strings.Split(strings.TrimSpace(fixture(t, name)), "\n") {
		var e struct {
			Message string `json:"MESSAGE"`
			TS      string `json:"__REALTIME_TIMESTAMP"`
		}
		if err := json.Unmarshal([]byte(l), &e); err != nil {
			t.Fatal(err)
		}
		a, ok := ParseAVC(e.Message)
		if !ok {
			t.Fatalf("not an AVC: %s", e.Message)
		}
		us, _ := strconv.ParseInt(e.TS, 10, 64)
		a.Time = time.UnixMicro(us).UTC()
		out = append(out, a)
	}
	return out
}

// Captured in a Basalt VM with SELinux enforcing: rootless podman runs
// with bind mounts without :z or :Z, of a home directory with 300 files
// (read and append), of a temporary directory removed afterwards, and of
// the tun device.
func TestContainerRealCapture(t *testing.T) {
	avcs := auditFixture(t, "podman-unlabelled.audit.json")
	if len(avcs) != 303 {
		t.Fatalf("%d denials in the fixture", len(avcs))
	}
	groups, rest := SplitContainer(avcs, ContainerWindow)
	if len(rest) != 0 {
		t.Fatalf("%d denials left for the per object analysis: %+v", len(rest), rest[0])
	}
	if len(groups) != 3 {
		t.Fatalf("%d groups, want one per container run (3)", len(groups))
	}
	by := map[string]ContainerGroup{}
	for _, g := range groups {
		if g.Domain != "container_t" || g.Run == "" || !strings.HasPrefix(g.Run, "s0:c") {
			t.Errorf("group %s run %q", g.Domain, g.Run)
		}
		by[strings.Join(g.Targets, ",")] = g
	}
	home := by["user_home_t"]
	if home.Count != 301 || len(home.Objects) != 300 || len(home.Examples) != ContainerExamples || home.Devices {
		t.Errorf("home run: %d denials, %d objects, %d examples, devices %v", home.Count, len(home.Objects), len(home.Examples), home.Devices)
	}
	if strings.Join(home.Perms, " ") != "append read" || strings.Join(home.Comms, ",") != "cat,sh" {
		t.Errorf("home run perms %v comms %v", home.Perms, home.Comms)
	}
	tmp := by["user_tmp_t"]
	if tmp.Count != 1 || len(tmp.Examples) != 1 || tmp.Examples[0] != "f1.py" {
		// The record's path is the path inside the container (/src/f1.py):
		// only its name is an example.
		t.Errorf("temporary directory run: %+v", tmp)
	}
	dev := by["tun_tap_device_t"]
	if !dev.Devices || dev.Count != 1 || strings.Join(dev.Classes, "") != "chr_file" {
		t.Errorf("device run: %+v", dev)
	}
	// Every group has its own key: one report per run.
	keys := map[string]bool{}
	for _, g := range groups {
		keys[g.Key()] = true
	}
	if len(keys) != 3 {
		t.Errorf("keys %v", keys)
	}
}

// Written from the denials of six hours on a person's computer: 22
// denials of containers (cp, pip, git, bash, haproxy, tailscaled; file,
// dir and chr_file; read, write, open, execute, read write) on user_home_t,
// user_tmp_t, unlabeled_t and the tun device, and one denial of a service.
func TestContainerSixHours(t *testing.T) {
	avcs := auditFixture(t, "container-denials-6h.audit.json")
	groups, rest := SplitContainer(avcs, ContainerWindow)
	if len(rest) != 1 || rest[0].SType() != "httpd_t" {
		t.Fatalf("rest %+v", rest)
	}
	total := 0
	for _, g := range groups {
		total += g.Count
	}
	if total != 22 {
		t.Errorf("%d denials in the groups, want 22", total)
	}
	// Runs A to D by their categories, and the container with a fixed
	// level grouped by time.
	if len(groups) != 5 {
		for _, g := range groups {
			t.Logf("%s %q %d", g.Domain, g.Run, g.Count)
		}
		t.Fatalf("%d groups, want 5", len(groups))
	}
	a := groups[0]
	if a.Run != "s0:c101,c702" || a.Count != 11 || len(a.Objects) != 11 || len(a.Examples) != ContainerExamples ||
		strings.Join(a.Perms, " ") != "execute open read write" || strings.Join(a.Comms, ",") != "bash,cp,git,pip" {
		t.Errorf("run A: %+v", a)
	}
	var unknown []ContainerGroup
	for _, g := range groups {
		if g.Run == "" {
			unknown = append(unknown, g)
		}
	}
	if len(unknown) != 1 || unknown[0].Count != 2 || !strings.Contains(unknown[0].Key(), ":window:") {
		t.Errorf("fixed level group: %+v", unknown)
	}
}

// Without a run, denials of one domain further apart than the window are
// separate reports; closer ones are one.
func TestContainerWindow(t *testing.T) {
	t0 := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	mk := func(d time.Duration, name string) AVC {
		a, _ := ParseAVC(fmt.Sprintf(`avc:  denied  { read } for  pid=1 comm="bash" name="%s" dev="dm-0" ino=%d scontext=system_u:system_r:container_t:s0 tcontext=unconfined_u:object_r:user_home_t:s0 tclass=file permissive=0`, name, len(name)+int(d.Minutes())))
		a.Time = t0.Add(d)
		return a
	}
	gs, _ := SplitContainer([]AVC{mk(0, "a"), mk(10*time.Minute, "b"), mk(39*time.Minute, "c"), mk(80*time.Minute, "d")}, ContainerWindow)
	if len(gs) != 2 || gs[0].Count != 3 || gs[1].Count != 1 {
		t.Fatalf("groups %+v", gs)
	}
}

// A thousand files make one group of bounded size with an exact count.
func TestContainerThousandFiles(t *testing.T) {
	var avcs []AVC
	for i := range 5000 {
		a, _ := ParseAVC(fmt.Sprintf(`avc:  denied  { read } for  pid=7 comm="cp" name="f%d" dev="dm-0" ino=%d scontext=system_u:system_r:container_t:s0:c1,c2 tcontext=unconfined_u:object_r:user_home_t:s0 tclass=file permissive=0`, i, 1000+i))
		avcs = append(avcs, a)
	}
	gs, _ := SplitContainer(avcs, ContainerWindow)
	if len(gs) != 1 || gs[0].Count != 5000 || len(gs[0].Objects) != MaxContainerObjects || len(gs[0].Examples) != ContainerExamples {
		t.Fatalf("groups %d, count %d, objects %d, examples %d", len(gs), gs[0].Count, len(gs[0].Objects), len(gs[0].Examples))
	}
	// A repeat of the same run adds to the counts, without repeating
	// examples.
	g := gs[0]
	g.Merge(gs[0])
	if g.Count != 10000 || len(g.Examples) != ContainerExamples || len(g.Objects) != MaxContainerObjects {
		t.Errorf("merged %d %d %d", g.Count, len(g.Examples), len(g.Objects))
	}
}

func TestContainerHostOnly(t *testing.T) {
	mk := func(src, tgt, class string) AVC {
		a, _ := ParseAVC(`avc:  denied  { read } for  pid=1 comm="x" name="y" scontext=system_u:system_r:` + src + `:s0:c1,c2 tcontext=system_u:object_r:` + tgt + `:s0 tclass=` + class + ` permissive=0`)
		return a
	}
	for _, c := range []struct {
		a    AVC
		want bool
	}{
		{mk("container_t", "user_home_t", "file"), true},
		{mk("container_init_t", "unlabeled_t", "dir"), true},
		{mk("container_t", "tun_tap_device_t", "chr_file"), true},
		{mk("container_t", "container_file_t", "file"), false}, // the container's own files
		{mk("container_t", "http_port_t", "tcp_socket"), false},
		{mk("spc_t", "user_home_t", "file"), false}, // not confined at all
		{mk("httpd_t", "user_home_t", "file"), false},
	} {
		if got := c.a.ContainerHost(); got != c.want {
			t.Errorf("%s -> %s (%s): %v, want %v", c.a.SType(), c.a.TType(), c.a.Class, got, c.want)
		}
	}
}

// fcontextRunner answers the queries of an httpd_t append denial on a log
// file with a generic label: a file context rule for httpd_log_t fits.
func fcontextRunner(p string, extra map[string]runner.Result) *runner.Fake {
	m := map[string]runner.Result{
		"matchpathcon -n " + p: {Out: "system_u:object_r:default_t:s0"},
		"sesearch -A -s httpd_t -t httpd_log_t -c file -p append": {Out: "allow httpd_t httpd_log_t:file { append getattr ioctl lock open };"},
	}
	for k, v := range extra {
		m[k] = v
	}
	return fake(m)
}

func httpdAppend(p string) Group {
	a, _ := ParseAVC(`avc:  denied  { append } for  pid=12 comm="nginx" path="` + p + `" dev="vda3" ino=257 scontext=system_u:system_r:httpd_t:s0 tcontext=unconfined_u:object_r:default_t:s0 tclass=file permissive=0`)
	return Group{AVC: a, Count: 1}
}

func hasKind(acts []action.Action, k string) bool {
	for _, a := range acts {
		if a.Kind == k {
			return true
		}
	}
	return false
}

// The control: a lasting place gets its label rule.
func TestFcontextForLastingPath(t *testing.T) {
	p := "/srv/app/logs/access.log"
	f := Analyzer{R: fcontextRunner(p, nil)}.Analyze(context.Background(), httpdAppend(p))
	if f.Class != ClassMissingFcontext || !hasKind(f.Actions, action.SELinuxFcontext) {
		t.Fatalf("class %s actions %+v features %v", f.Class, f.Actions, f.Features)
	}
}

// Never a persistent label rule for a temporary directory, whatever the
// class of the denial.
func TestNoFcontextForTemporaryPath(t *testing.T) {
	for _, p := range []string{"/tmp/build.zYNZSF/logs/access.log", "/var/tmp/app/access.log", "/dev/shm/x/access.log", "/run/user/1000/app/access.log"} {
		f := Analyzer{R: fcontextRunner(p, nil)}.Analyze(context.Background(), httpdAppend(p))
		if len(f.Actions) != 0 || !f.Features["transient_path"] {
			t.Errorf("%s: class %s actions %+v features %v", p, f.Class, f.Actions, f.Features)
		}
	}
	if TransientPath("/tmpfiles/x") || TransientPath("/run/user") || !TransientPath("/tmp") {
		t.Error("TransientPath boundaries")
	}
}

// Never a label change for a path that no longer exists.
func TestNoLabelChangeForMissingPath(t *testing.T) {
	p := "/srv/app/logs/access.log"
	r := fcontextRunner(p, map[string]runner.Result{"test -e " + p: {Code: 1}})
	f := Analyzer{R: r}.Analyze(context.Background(), httpdAppend(p))
	if len(f.Actions) != 0 || !f.Features["path_gone"] || f.Class == ClassMissingFcontext {
		t.Fatalf("class %s actions %+v features %v", f.Class, f.Actions, f.Features)
	}
	if !strings.Contains(f.Explanation, "no longer exists") {
		t.Errorf("explanation %q", f.Explanation)
	}
}

// A container's denial on a file of this computer: no label rule, no
// boolean, no policy change, even when a type exists that the container
// could use (container_file_t) and a boolean would allow it.
func TestContainerDenialNeverProposes(t *testing.T) {
	avcs := auditFixture(t, "podman-unlabelled.audit.json")
	r := fake(map[string]runner.Result{
		"sesearch -A -s container_t -t container_file_t -c file -p open": {Out: "allow container_t container_file_t:file { open read };"},
		"sesearch -A -s container_t -t user_tmp_t -c file -p open":       {Out: "allow container_t user_tmp_t:file { open read }; [ container_use_tmp ]:True"},
		"getsebool container_use_tmp":                                    {Out: "container_use_tmp --> off"},
	})
	for _, a := range avcs[:3] {
		f := Analyzer{R: r}.Analyze(context.Background(), Group{AVC: a, Count: 1})
		if len(f.Actions) != 0 || !f.Features["container_host"] || f.Class == ClassMissingFcontext || f.Class == ClassBoolean {
			t.Errorf("%s on %s: class %s actions %+v", a.SType(), a.TType(), f.Class, f.Actions)
		}
		if strings.Contains(f.Explanation, "no known fix") || !strings.Contains(f.Explanation, ":z or :Z") {
			t.Errorf("explanation %q", f.Explanation)
		}
	}
}
