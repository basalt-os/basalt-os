package report

import (
	"strings"
	"testing"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/decide"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/diag"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/selinux"
)

// A denial of an agent is its confinement holding, as designed: never
// "looks deliberate" (the agents' domains are Basalt's own), never a
// review of the policy.
func TestAgentDenialIsNotDeliberate(t *testing.T) {
	a, ok := selinux.ParseAVC(`AVC avc:  denied  { read } for  pid=7 comm="python3" name="notes.txt" dev="vda4" ino=7 scontext=unconfined_u:unconfined_r:basalt_agent_t:s0 tcontext=unconfined_u:object_r:user_home_t:s0 tclass=file permissive=0`)
	if !ok {
		t.Fatal("fixture")
	}
	it := diag.SELinuxItem{
		Fix:      selinux.Fix{Group: selinux.Group{AVC: a, Count: 1}, Class: selinux.ClassSuspicious, Features: map[string]bool{"sensitive_target": true}},
		Decision: decide.Decision{Answer: decide.Answer{Top: selinux.ClassSuspicious, Confidence: 0.99}, Confident: true},
	}
	p := FromSELinux("daemon", it)
	got := strings.Join(strings.Fields(RenderWith(p, Options{}).String()), " ")
	if !strings.Contains(p.Title, "an agent was kept out") || strings.Contains(strings.ToLower(got), "deliberate") || len(p.Actions) != 0 {
		t.Errorf("title %q:\n%s", p.Title, got)
	}
	if !strings.Contains(got, "its confinement held, as designed") {
		t.Errorf("%s", got)
	}
}
