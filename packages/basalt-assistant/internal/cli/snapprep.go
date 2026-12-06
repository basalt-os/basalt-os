package cli

// One path for every snapshot rollback, delete and update undo, whatever
// made the proposal: Settings, Snapshots; basalt snapshots rollback; basalt
// confirm (the daemon's and MCP clients' hints: the dnf failure's rollback,
// a disk report's delete, basalt_propose_action); basalt disk; basalt
// drivers rollback; basalt updates rollback. Before such a proposal is
// stored, prepareSnapshots checks it and names each snapshot by identity
// (number, creation date, subvolume UUID) with an expiry; a rollback gets
// the kernel it starts and the data volumes to relabel; a delete gets the
// role of its snapshot. proposal.Validate refuses to store or apply one
// without identities, and each one's first command is basalt snapshots
// guard, which checks them again when it is applied.

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/action"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/diag"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/proposal"
)

// snapPrep is what preparing a rollback found: the lines its sheet shows.
type snapPrep struct {
	Target diag.Snapshot
	Kernel diag.KernelPlan
	Notes  []string
}

// pendingChange is diag.PendingChange on the running root (variable for
// tests).
var pendingChange = func(ctx context.Context, a *app) string {
	return diag.PendingChange(ctx, a.env.R, "/")
}

// relabelMounts is diag.RelabelMounts from the running root (variable for
// tests).
var relabelMounts = func(target string) []string {
	return diag.RelabelMounts("/", target, procMountinfo())
}

func isRollback(kind string) bool {
	return kind == action.SnapshotRollback || kind == action.UpdateRollback
}

// hasSnapshotChange: the proposal carries a rollback, delete or undo.
func hasSnapshotChange(acts []action.Action) bool {
	for _, a := range acts {
		if action.IdentityRequired(a.Kind) {
			return true
		}
	}
	return false
}

// prepareProposal prepares p's snapshot actions in place (see
// prepareSnapshots); a rollback's notes become evidence when the proposal
// has none of them yet.
func (a *app) prepareProposal(ctx context.Context, p *proposal.Proposal) error {
	if !hasSnapshotChange(p.Actions) {
		return nil
	}
	acts, prep, err := a.prepareSnapshots(ctx, p.Actions)
	if err != nil {
		return err
	}
	p.Actions = acts
	for _, n := range prep.Notes {
		if !containsLine(p.Evidence, n) {
			p.Evidence = append(p.Evidence, n)
		}
	}
	return nil
}

func containsLine(ls []string, l string) bool {
	for _, x := range ls {
		if x == l {
			return true
		}
	}
	return false
}

// prepareSnapshots checks and completes a proposal's snapshot actions
// (root). It is idempotent: a second pass recomputes everything, refuses
// when a snapshot's identity changed, and keeps the earlier expiry.
func (a *app) prepareSnapshots(ctx context.Context, acts []action.Action) ([]action.Action, snapPrep, error) {
	var prep snapPrep
	if !a.root {
		return nil, prep, errors.New("a snapshot rollback or delete is prepared as root")
	}
	rollbacks, deletes := 0, []int{}
	for _, act := range acts {
		switch {
		case isRollback(act.Kind):
			rollbacks++
		case act.Kind == action.SnapshotDelete:
			n, err := strconv.Atoi(act.Params["snapshot"])
			if err != nil {
				return nil, prep, fmt.Errorf("snapshot %q", act.Params["snapshot"])
			}
			deletes = append(deletes, n)
		}
	}
	if rollbacks > 1 || rollbacks == 1 && len(deletes) > 0 {
		return nil, prep, errors.New("a rollback is stored on its own, without other snapshot changes")
	}
	pg, err := a.currentPage(ctx)
	if err != nil {
		return nil, prep, err
	}
	until := time.Now().Add(destructiveTTL).Unix()
	out := make([]action.Action, 0, len(acts))
	var roles map[int]string
	if len(deletes) > 0 {
		if err := changeAllowed(pg, "delete snapshots"); err != nil && !strings.HasPrefix(err.Error(), "rollbacks cannot work") {
			return nil, prep, err
		}
		if roles, err = deleteRoles(pg, deletes); err != nil {
			return nil, prep, err
		}
	}
	for _, act := range acts {
		if !action.IdentityRequired(act.Kind) {
			out = append(out, act)
			continue
		}
		p := map[string]string{}
		for k, v := range act.Params {
			p[k] = v
		}
		n, _ := strconv.Atoi(p["snapshot"])
		id, err := a.identity(ctx, n)
		if err != nil {
			return nil, prep, err
		}
		if old := p["id"]; old != "" && old != id {
			return nil, prep, fmt.Errorf("snapshot %d is no longer the snapshot this request named: ask again", n)
		}
		p["id"] = id
		if old, err := strconv.ParseInt(p["until"], 10, 64); err != nil || old > until {
			p["until"] = strconv.FormatInt(until, 10)
		}
		if isRollback(act.Kind) {
			if prep, err = a.prepareRollback(ctx, pg, n, p); err != nil {
				return nil, prep, err
			}
		} else {
			delete(p, "role")
			if r := roles[n]; r != "" {
				p["role"] = r
			}
		}
		act.Params = p
		if err := act.Validate(); err != nil {
			return nil, prep, err
		}
		out = append(out, act)
	}
	return out, prep, nil
}

// deleteRoles applies the delete rules to the snapshots named: never the
// running, default or started one, nor a running transaction; the undo's
// and the driver's snapshots and an unfinished change only on their own.
// It returns each snapshot's role ("undo", "driver", "unfinished").
func deleteRoles(pg diag.Page, nums []int) (map[int]string, error) {
	if _, err := checkDeletable(pg, nums); err != nil {
		return nil, err
	}
	byNum, _ := selection(pg, nums)
	roles := map[int]string{}
	for _, n := range nums {
		e := byNum[n]
		switch {
		case e.Role == "undo" || e.Role == "driver":
			roles[n] = e.Role
		case e.Unfinished:
			roles[n] = "unfinished"
		}
	}
	return roles, nil
}

// prepareRollback checks a rollback to snapshot n and sets its kernel and
// relabel parameters in p.
func (a *app) prepareRollback(ctx context.Context, pg diag.Page, n int, p map[string]string) (snapPrep, error) {
	var prep snapPrep
	if err := changeAllowed(pg, "roll back"); err != nil {
		return prep, err
	}
	if why := pendingChange(ctx, a); why != "" {
		return prep, errors.New(why + "; nothing was stored")
	}
	s, ok := a.snapshotExists(ctx, n)
	if !ok {
		return prep, fmt.Errorf("no snapshot %d", n)
	}
	if s.Type == "post" {
		return prep, fmt.Errorf("snapshot %d is the state after a change: roll back to the state before it, its pair %d", n, s.Pre)
	}
	for _, e := range pg.Entries {
		if e.Number == n && e.Unfinished {
			return prep, fmt.Errorf("snapshot %d was taken before a software change that never finished: rolling back to it is not offered", n)
		}
	}
	root := filepath.Join(a.env.SnapshotDir, strconv.Itoa(n), "snapshot")
	kp := diag.PlanKernels(root, diag.NvidiaInUse())
	if why := kp.Refusal(); why != "" {
		return prep, fmt.Errorf("snapshot %d cannot be started: %s", n, why)
	}
	p["kernel"] = kp.Use
	delete(p, "relabel")
	relabel := relabelMounts(root)
	if len(relabel) > 0 {
		p["relabel"] = strings.Join(relabel, ":")
	}
	prep.Target, prep.Kernel = s, kp
	prep.Notes = []string{
		"the system restarts into the state of that snapshot: the rollback takes effect at the next start; do not install updates before restarting",
		fmt.Sprintf("it starts kernel %s, the newest kernel on /boot whose complete modules are in that snapshot", kp.Use),
		etcGoesBack,
	}
	if kp.NvidiaMissing {
		prep.Notes = append(prep.Notes, "that snapshot has no NVIDIA module for kernel "+kp.Use+": the computer may start without graphics acceleration "+
			"(the open driver or a basic display), and the NVIDIA driver may need to be installed again from Settings, Additional drivers")
	}
	if dv := diag.DataVolumes(procMountinfo()); len(dv) > 0 {
		prep.Notes = append(prep.Notes, "not rolled back, they stay as they are now: "+strings.Join(dv, ", ")+
			"; data written by newer software (a database, containers) may not work with the older software")
	}
	if len(relabel) > 0 {
		prep.Notes = append(prep.Notes, "that snapshot's SELinux policy labels some data volumes differently: at the next start "+
			strings.Join(relabel, ", ")+" are relabeled for it, which can make that start slower")
	}
	if diag.OfflineUpdatePrepared(root) {
		prep.Notes = append(prep.Notes, "that snapshot had an update prepared for its next start: it is removed from the rolled-back system, not installed again")
	}
	prep.Notes = append(prep.Notes, "a snapshot of the current state is kept, so this can be undone by rolling back to it")
	return prep, nil
}
