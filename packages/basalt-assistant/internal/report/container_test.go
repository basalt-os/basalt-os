package report

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/diag"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/i18n"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/proposal"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/selinux"
)

// realGroups are the container runs of the denials captured in a Basalt VM
// (testdata/podman-unlabelled.audit.json: a home directory with 300
// files, a temporary directory removed afterwards, the tun device).
func realGroups(t *testing.T) map[string]selinux.ContainerGroup {
	t.Helper()
	b, err := os.ReadFile("../../testdata/podman-unlabelled.audit.json")
	if err != nil {
		t.Fatal(err)
	}
	var avcs []selinux.AVC
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var e struct {
			Message string `json:"MESSAGE"`
			TS      string `json:"__REALTIME_TIMESTAMP"`
		}
		if err := json.Unmarshal([]byte(l), &e); err != nil {
			t.Fatal(err)
		}
		a, _ := selinux.ParseAVC(e.Message)
		us, _ := strconv.ParseInt(e.TS, 10, 64)
		a.Time = time.UnixMicro(us).UTC()
		avcs = append(avcs, a)
	}
	gs, _ := selinux.SplitContainer(avcs, selinux.ContainerWindow)
	out := map[string]selinux.ContainerGroup{}
	for _, g := range gs {
		out[strings.Join(g.Targets, ",")] = g
	}
	return out
}

// The names of the person's files never reach what agents read: the
// title, the report text, the evidence, the daemon's log, MCP's text and
// JSON, the published pending list. The person's own view shows a few.
func TestContainerReportKeepsNamesFromAgents(t *testing.T) {
	gs := realGroups(t)
	p := FromContainer("daemon", gs["user_home_t"])
	if len(p.Actions) != 0 || len(p.Hints) != 0 || p.Kind != ContainerKind || !p.NeedsReview {
		t.Fatalf("a container report proposes nothing: %+v", p)
	}
	if want := "A container (container_t) could not use 300 files, folders or devices of this computer"; p.Title != want {
		t.Errorf("title %q", p.Title)
	}
	agent := p.ForAgents()
	mcpJSON, _ := json.Marshal(agent)
	pending, err := PendingJSON(i18n.Tr{}, []*proposal.Proposal{p})
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"title": p.Title, "report": p.Report, "evidence": strings.Join(p.Evidence, "\n"), "log": Render(p),
		"mcp text": RenderWith(agent, Options{NoCode: true}).String(), "mcp json": string(mcpJSON), "pending.json": string(pending),
	} {
		if strings.Contains(text, "notes-") {
			t.Errorf("%s names a file of the person:\n%s", name, text)
		}
	}
	person := RenderWith(p, Options{PersonOnly: true}).String()
	if !strings.Contains(person, "notes-1.txt") || !strings.Contains(person, "shown to you only") {
		t.Errorf("the person's view has no examples:\n%s", person)
	}
	if strings.Count(person, "notes-") != selinux.ContainerExamples {
		t.Errorf("%d example names, want %d", strings.Count(person, "notes-"), selinux.ContainerExamples)
	}
	flat := strings.Join(strings.Fields(person), " ")
	for _, want := range []string{"301 times", "300 files, folders or devices labeled user_home_t", ":z", ":Z", "home directory",
		"--security-opt label=disable", "nothing needs to be done", "Your files stay protected"} {
		if !strings.Contains(flat, want) {
			t.Errorf("missing %q:\n%s", want, person)
		}
	}
	for _, bad := range []string{"no known fix", "semanage", "setsebool", "restorecon", "no label rule for this place"} {
		if strings.Contains(person, bad) {
			t.Errorf("container report says %q:\n%s", bad, person)
		}
	}
}

func TestContainerReportDeviceAndTemporary(t *testing.T) {
	gs := realGroups(t)
	dev := strings.Join(strings.Fields(Render(FromContainer("daemon", gs["tun_tap_device_t"]))), " ")
	if !strings.Contains(dev, "A device keeps its label") || strings.Contains(dev, "relabel option on the volume") {
		t.Errorf("device report:\n%s", dev)
	}
	if want := "A container (container_t) could not use a folder or device of this computer"; FromContainer("daemon", gs["tun_tap_device_t"]).Title != want {
		t.Errorf("device title")
	}
	tmp := FromContainer("daemon", gs["user_tmp_t"])
	// The record's path was /src/f1.py, a path inside the container, in
	// a temporary directory of the host that is gone: no rule, no path.
	if len(tmp.Actions) != 0 || strings.Contains(Render(tmp), "/src") {
		t.Errorf("temporary directory report:\n%s", Render(tmp))
	}
}

// A repeat of the same run folds into the report: counts grow, the
// identity stays, the examples stay bounded.
func TestFoldContainer(t *testing.T) {
	g := realGroups(t)["user_home_t"]
	p := FromContainer("daemon", g)
	id := p.ID
	FoldContainer(p, g)
	if p.ID != id || p.Seen != 602 || p.Facts.V("count") != "602" || p.Facts.V("objects") != "300" {
		t.Errorf("folded: id %s seen %d facts %v", p.ID, p.Seen, p.Facts.Values)
	}
	if len(p.PersonOnly.Examples) != selinux.ContainerExamples {
		t.Errorf("examples %v", p.PersonOnly.Examples)
	}
	back := ContainerGroupOf(p)
	if back.Run != g.Run || back.Domain != g.Domain || strings.Join(back.Perms, " ") != "append read" || back.First.IsZero() {
		t.Errorf("read back %+v", back)
	}
}

// The command line and MCP get the same one report through SELinuxItem.
func TestFromSELinuxContainerItem(t *testing.T) {
	g := realGroups(t)["user_home_t"]
	p := FromSELinux("mcp", diag.SELinuxItem{Container: &g})
	if p.Kind != ContainerKind || len(p.Actions) != 0 {
		t.Fatalf("%+v", p)
	}
	it := diag.SELinuxItem{Container: &g}.ForAgents()
	if len(it.Container.Examples) != 0 || len(it.Container.Objects) != 0 || len(g.Examples) == 0 {
		t.Error("ForAgents keeps names, or changed the original")
	}
}

// groupsOf splits the denials of a fixture into its groups.
func groupsOf(t *testing.T, name string) []selinux.ContainerGroup {
	t.Helper()
	b, err := os.ReadFile("../../testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var avcs []selinux.AVC
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var e struct {
			Message string `json:"MESSAGE"`
			TS      string `json:"__REALTIME_TIMESTAMP"`
		}
		if err := json.Unmarshal([]byte(l), &e); err != nil {
			t.Fatal(err)
		}
		a, _ := selinux.ParseAVC(e.Message)
		us, _ := strconv.ParseInt(e.TS, 10, 64)
		a.Time = time.UnixMicro(us).UTC()
		avcs = append(avcs, a)
	}
	gs, rest := selinux.SplitContainer(avcs, selinux.ContainerWindow)
	if len(rest) != 0 {
		t.Fatalf("%s: %d denials not grouped", name, len(rest))
	}
	return gs
}

// A denial of the assistant itself says plainly that Basalt has a problem,
// never "looks deliberate", proposes nothing, and says what to send.
func TestBasaltDenialReport(t *testing.T) {
	gs := groupsOf(t, "assistant-log-dir.audit.json")
	p := FromContainer("daemon", gs[0])
	p.ID = "p-0a1b2c"
	if p.Kind != BasaltKind || len(p.Actions) != 0 || len(p.Hints) != 0 || p.Subject != "basalt_assistant_t" {
		t.Fatalf("%+v", p)
	}
	// Wrapped text, compared with single spaces.
	en := strings.Join(strings.Fields(RenderWith(p, Options{}).String()), " ")
	for _, want := range []string{
		"A Basalt component (basalt_assistant_t) was blocked by SELinux: a problem in Basalt",
		"This is a problem in Basalt, not something you did.",
		"SELinux denied it the permission write on dir labeled basalt_assistant_log_t 5 times",
		"https://github.com/basalt-os/basalt-os/issues",
		"To report it, send the output of:",
		"$ basalt show p-0a1b2c --verbose",
		"$ cat /etc/os-release",
		"$ rpm -qa 'basalt*' | sort",
	} {
		if !strings.Contains(en, want) {
			t.Errorf("missing %q in:\n%s", want, en)
		}
	}
	if strings.Contains(strings.ToLower(en), "deliberate") || strings.Contains(en, "no known fix") {
		t.Errorf("a denial of Basalt reported as deliberate or unknown:\n%s", en)
	}
	pt := strings.Join(strings.Fields(RenderWith(p, Options{Tr: ptBR(t)}).String()), " ")
	for _, want := range []string{
		"Um componente do Basalt (basalt_assistant_t) foi bloqueado pelo SELinux: um problema no Basalt",
		"É um problema no Basalt, não algo que você fez.",
		"Para informar, envie a saída de:",
	} {
		if !strings.Contains(pt, want) {
			t.Errorf("pt_BR: missing %q in:\n%s", want, pt)
		}
	}
	// Repeats fold into the same report.
	id := p.ID
	FoldContainer(p, gs[0])
	if p.ID != id || p.Seen != 10 || ContainerGroupOf(p).Kind != selinux.GroupBasalt || ContainerGroupOf(p).Raw == "" {
		t.Errorf("folded: %+v", p)
	}
}

// Runtime noise is one low note per shape that says nothing is broken:
// no proposal, no "no known fix", no review.
func TestRuntimeNoiseNote(t *testing.T) {
	for _, c := range []struct{ fixture, title, says, pt string }{
		{"pasta-fuse-probe.audit.json", "Container networking looked into a FUSE folder and was stopped; nothing is broken",
			"container networking works and the helper never needs those files", "a rede dos contêineres funciona"},
		{"container-stdio-pipe.audit.json", "A container could not change the owner of its output pipes; nothing is broken",
			"the container keeps reading and writing them as before", "o contêiner continua lendo e escrevendo neles"},
	} {
		gs := groupsOf(t, c.fixture)
		if len(gs) != 1 {
			t.Fatalf("%s: %d groups", c.fixture, len(gs))
		}
		p := FromContainer("daemon", gs[0])
		if p.Kind != RuntimeKind || len(p.Actions) != 0 || p.Severity != 1 || p.Facts.Review {
			t.Errorf("%s: kind %s actions %d severity %v review %v", c.fixture, p.Kind, len(p.Actions), p.Severity, p.Facts.Review)
		}
		en := strings.Join(strings.Fields(RenderWith(p, Options{}).String()), " ")
		if !strings.Contains(en, c.title) || !strings.Contains(en, c.says) || !strings.Contains(en, "Nothing needs to be done") {
			t.Errorf("%s:\n%s", c.fixture, en)
		}
		if strings.Contains(en, "no known fix") || strings.Contains(en, "review") {
			t.Errorf("%s: runtime noise asks for a review:\n%s", c.fixture, en)
		}
		if pt := strings.Join(strings.Fields(RenderWith(p, Options{Tr: ptBR(t)}).String()), " "); !strings.Contains(pt, c.pt) {
			t.Errorf("%s pt_BR:\n%s", c.fixture, pt)
		}
	}
}
