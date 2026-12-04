package cli

import (
	"context"
	"fmt"
	"time"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/i18n"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/stale"
)

// recheck runs `basalt recheck ID`: whether a pending proposal still
// applies, by the same checks the daemon runs on its next round
// (internal/stale). It only reads: the proposal is not changed, the
// daemon closes it.
func (a *app) recheck(ctx context.Context) error {
	p, err := a.load()
	if err != nil {
		return err
	}
	v := stale.Check(ctx, a.env.R, p, stale.Options{SELinuxQuiet: a.cfg.SELinuxQuiet, MaxAge: a.cfg.StaleAfter, Now: time.Now()})
	if a.o.json {
		return a.printJSON(v)
	}
	var line string
	switch v.Verdict {
	case stale.Resolved:
		line = fmt.Sprintf(i18n.T("%s is resolved: %s. The assistant closes it on its next round."), p.ID, v.Reason)
	case stale.NoLonger:
		line = fmt.Sprintf(i18n.T("%s no longer applies: %s. The assistant closes it on its next round."), p.ID, v.Reason)
	case stale.OwnExpiry:
		line = fmt.Sprintf(i18n.T("%s is a snapshot rollback or delete: it expires on its own."), p.ID)
	case stale.Closed:
		line = fmt.Sprintf(i18n.T("%s is not pending (%s)."), p.ID, p.Status)
	default:
		line = fmt.Sprintf(i18n.T("%s still applies."), p.ID)
	}
	fmt.Fprintln(a.out, line)
	for _, c := range v.Checks {
		mark := "ok"
		if !c.OK {
			mark = "--"
		}
		fmt.Fprintf(a.out, "  [%s] %s: %s\n", mark, c.What, c.Output)
	}
	return nil
}
