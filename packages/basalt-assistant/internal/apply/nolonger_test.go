package apply

import (
	"context"
	"strings"
	"testing"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/proposal"
)

// A proposal closed because its problem went away (by hand, or not seen
// again) is never applied: the answer says so plainly.
func TestApplyNoLongerApplies(t *testing.T) {
	for _, st := range []string{proposal.Resolved, proposal.Expired} {
		p := &proposal.Proposal{ID: "p-0c0c0c", Status: st, Extra: map[string]string{"closed_because": "not seen again for 8 days"}}
		err := (&Applier{}).Apply(context.Background(), p, Options{})
		if err == nil || !strings.Contains(err.Error(), "p-0c0c0c no longer applies (not seen again for 8 days); nothing was changed") {
			t.Errorf("%s: %v", st, err)
		}
	}
}
