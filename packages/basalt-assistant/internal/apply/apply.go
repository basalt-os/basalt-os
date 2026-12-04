// Package apply is the only path that changes the system: it shows the
// exact commands of a proposal, asks for confirmation, takes a snapshot
// before and after, runs the commands, verifies the result and writes an
// audit record. It runs in the administrator's own session (`basalt apply`
// with sudo), never inside the confined daemon or the MCP server.
package apply

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"strconv"
	"strings"
	"time"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/action"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/audit"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/gatelink"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/i18n"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/proposal"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/report"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/runner"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/sources"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/titles"
)

// Applier carries what an apply needs.
type Applier struct {
	Store       proposal.Store
	Audit       *audit.Log
	Exec        runner.Exec
	In          io.Reader
	Out         io.Writer
	Interactive bool // stdin is a terminal
	Snapshots   bool // take pre/post snapshots when snapper is set up
	Settle      time.Duration
	// Gate is the approval gate (nil or Absent: the confirmation here, as
	// always; Observe: the confirmation here, told to the gate; Enforce:
	// the gate decides and basalt-gate-exec@ID.service applies).
	Gate *gatelink.Link
	// Follow is how often and how long the command line follows the
	// executor unit (tests shorten them).
	FollowEvery, FollowFor time.Duration

	decidedBy string    // who decided the apply in progress
	started   time.Time // when it started

	// OnUpdated runs after an update applied live (the updates report is
	// refreshed: the installed ones are gone from it).
	OnUpdated func()
	// StateDir holds the record of an offline update waiting for the next
	// start (default: next to the proposals).
	StateDir string
	// Tr is the language of what is printed for the person (the zero
	// value, English, in the executor units); the audit log stays English.
	Tr i18n.Tr
}

// ErrCancelled is returned when the person declines.
var ErrCancelled = errors.New("cancelled, nothing was changed")

// Options of one apply.
type Options struct {
	Yes     bool   // non-interactive
	Confirm string // the fingerprint typed by the person (required with Yes)
	// DecidedBy: the approval gate already decided (the executor,
	// basalt apply ID --gate, after claiming): no confirmation here; the
	// audit names who decided.
	DecidedBy string
}

func (a *Applier) printf(format string, args ...any) { fmt.Fprintf(a.Out, format, args...) }

// confirmed reads the person's answer to "Type yes to apply it": yes, or
// the word the reader's language uses for it.
func (a *Applier) confirmed() bool {
	line, _ := bufio.NewReader(a.In).ReadString('\n')
	ans := strings.ToLower(strings.TrimSpace(line))
	return ans == "yes" || ans == strings.ToLower(a.Tr.T("yes"))
}

// mark is the result of a step or a check.
func (a *Applier) mark(ok bool) string {
	if ok {
		return a.Tr.T("ok")
	}
	return a.Tr.T("FAIL")
}

// checkLine prints what a check proves and what it found.
func (a *Applier) checkLine(ok bool, what, detail string) {
	// The observed value is a phrase too when the check reports a state
	// ("enabled", "disabled"); paths and numbers stay as they are.
	a.printf("  [%s] %s: %s\n", a.mark(ok), titles.Phrase(a.Tr, what), titles.Phrase(a.Tr, detail))
}

// Apply runs a proposal after confirmation.
func (a *Applier) Apply(ctx context.Context, p *proposal.Proposal, o Options) error {
	// A proposal closed because its problem went away is never applied,
	// by anyone: say so plainly.
	if p.Status == proposal.Resolved || p.Status == proposal.Expired {
		why := ""
		if r := p.Extra["closed_because"]; r != "" {
			why = " (" + r + ")"
		}
		a.audit("refuse", "apply of "+p.ID+" refused: it no longer applies"+why, map[string]any{"proposal": p.ID, "status": p.Status})
		return fmt.Errorf("proposal %s no longer applies%s; nothing was changed", p.ID, why)
	}
	if os.Geteuid() != 0 {
		return errors.New("applying a change needs root: run it with sudo")
	}
	if p.Status != proposal.Pending && p.Status != proposal.Failed {
		return fmt.Errorf("proposal %s is %s; only pending or failed proposals can be applied", p.ID, p.Status)
	}
	if len(p.Actions) == 0 && len(p.Hints) > 0 {
		return fmt.Errorf("proposal %s is a hint from the confined view: confirm the snapshot first with `sudo basalt confirm %s`", p.ID, p.ID)
	}
	if len(p.Actions) == 0 {
		return fmt.Errorf("proposal %s is a report: it has no change to apply", p.ID)
	}
	if err := p.Validate(); err != nil {
		a.audit("refuse", "invalid proposal "+p.ID+": "+err.Error(), map[string]any{"proposal": p.ID, "source": p.Source, "actions": p.Actions})
		if errors.Is(err, proposal.ErrNeedsRootView) {
			return fmt.Errorf("proposal %s: %w (sudo basalt confirm %s)", p.ID, err, p.ID)
		}
		return fmt.Errorf("proposal %s: %w", p.ID, err)
	}
	var cmds []runner.Command
	for _, act := range p.Actions {
		cs, err := act.Commands()
		if err != nil {
			a.audit("refuse", "invalid action in "+p.ID+": "+err.Error(), map[string]any{"proposal": p.ID, "action": act})
			return fmt.Errorf("proposal %s: %w", p.ID, err)
		}
		cmds = append(cmds, cs...)
	}
	// A package change while a rollback waits for the restart goes into the
	// root the restart leaves, and a new kernel would become the default
	// boot entry with its modules only there.
	if ChangesPackages(cmds) {
		if why := RollbackWaiting(ctx, a.Exec); why != "" {
			a.audit("refuse", "proposal "+p.ID+" changes packages while "+why, map[string]any{"proposal": p.ID})
			return fmt.Errorf("%s: restart first, then apply %s; nothing was changed", why, p.ID)
		}
	}
	fp, _ := p.Fingerprint()

	a.printf("%s\n", report.RenderWith(p, report.Options{Tr: a.Tr}).String())
	snapNote := a.Tr.T("a snapshot is taken before and after")
	if createOnly(p.Actions) {
		snapNote = a.Tr.T("no extra snapshot: taking one is the change itself")
	} else if rollbackAction(p.Actions) {
		snapNote = a.Tr.T("no extra snapshot: the rollback works on snapshots itself")
	} else if len(p.Actions) > 0 && p.Actions[0].Kind == action.KeyboardSystem && toggleOnly(p.Actions) {
		snapNote = a.Tr.T("no snapshot: the system's keyboard is one setting, and choosing other layouts changes it back")
	} else if len(p.Actions) > 0 && (p.Actions[0].Kind == action.RiskAccept || p.Actions[0].Kind == action.RiskReview) && toggleOnly(p.Actions) {
		snapNote = a.Tr.T("no snapshot: an accepted risk is one setting, and Review again changes it back")
	} else if toggleOnly(p.Actions) {
		snapNote = a.Tr.T("no snapshot: turning a channel on or off changes one setting, and the next update takes its own snapshot")
	}
	what := a.Tr.T("the command shown above")
	if len(cmds) > 1 {
		what = fmt.Sprintf(a.Tr.T("the %d commands shown above, in that order"), len(cmds))
	}
	a.printf(a.Tr.T("Applying runs %s, as root (%s).")+"\n", what, snapNote)

	by := "root at a terminal"
	switch {
	case o.DecidedBy != "":
		by = "the approval gate (" + o.DecidedBy + ")"
	case a.Gate != nil && a.Gate.Mode == gatelink.Enforce:
		return a.throughGate(ctx, p, o, fp)
	case o.Yes:
		if o.Confirm != fp {
			a.audit("refuse", "confirmation code mismatch for "+p.ID, map[string]any{"proposal": p.ID, "expected": fp, "given": o.Confirm})
			a.Gate.Observe(p, "refused", "a wrong confirmation code")
			return fmt.Errorf("--yes needs --confirm %s (the code shown for exactly these commands); nothing was changed", fp)
		}
		by = "root with the confirmation code"
	case !a.Interactive:
		return fmt.Errorf("not a terminal: confirm with --yes --confirm %s", fp)
	default:
		a.printf("%s", a.Tr.T("Type yes to apply it, or anything else to cancel: "))
		if !a.confirmed() {
			a.audit("decline", "declined "+p.ID, map[string]any{"proposal": p.ID, "fingerprint": fp})
			a.Gate.Observe(p, "declined", by)
			return ErrCancelled
		}
	}
	if o.DecidedBy == "" {
		a.Gate.Observe(p, "approved", by)
	}
	a.audit("confirm", fmt.Sprintf("confirmed %s (%s) by %s", p.ID, fp, by), map[string]any{"proposal": p.ID, "fingerprint": fp,
		"commands": strs(cmds), "by": by})
	a.decidedBy = by
	return a.run(ctx, p, cmds, fp)
}

// progress records where a running apply is (the desktop's Updates page
// shows it as steps: the snapshot, each command, the checks), in
// proposal.ProgressDir, outside the snapshots. Best effort.
func (a *Applier) progress(p *proposal.Proposal, step, steps int, what string) {
	if a.started.IsZero() {
		a.started = time.Now()
	}
	proposal.WriteProgress(p.ID, step, steps, what, a.started)
}

// run takes the snapshots, runs the commands, verifies and records.
func (a *Applier) run(ctx context.Context, p *proposal.Proposal, cmds []runner.Command, fp string) error {

	start := time.Now()
	res := &proposal.Result{Time: start.UTC(), Fingerprint: fp}
	desc := "basalt apply " + p.ID
	// Commands that end the apply itself (the restart into an offline
	// update) are not run here: the person starts them after a warning
	// (Settings' countdown, or basalt updates restart), RunAfter.
	var now []runner.Command
	for _, c := range cmds {
		if !c.AfterRecord {
			now = append(now, c)
		}
	}
	cmds = now
	offline := OfflineUpdate(p.Actions)
	snap := a.Snapshots && snapperReady() && !rollbackAction(p.Actions) && !toggleOnly(p.Actions) && !createOnly(p.Actions)
	// Steps: the snapshot (when taken), each command, the checks.
	steps, step := len(cmds)+1, 0
	if snap {
		steps++
		step++
		a.progress(p, step, steps, "snapshot")
	}
	if snap {
		if n, err := a.snapper(ctx, "pre", 0, desc, p.ID); err == nil {
			res.PreSnapshot = n
			a.printf(a.Tr.T("Snapshot %d taken (before the change).")+"\n", n)
		} else {
			a.printf(a.Tr.T("Warning: no snapshot could be taken before the change: %v")+"\n", err)
		}
	}

	ok := true
	for _, c := range cmds {
		step++
		a.progress(p, step, steps, c.Description)
		a.printf("$ %s\n", c.String())
		r := a.Exec.Run(ctx, c)
		step := proposal.Step{What: c.String(), OK: r.OK(), Code: r.Code, Output: clip(r.Out, 4000)}
		if r.Err != nil {
			step.Output = strings.TrimSpace(step.Output + "\n" + r.Err.Error())
		}
		if r.Out != "" {
			a.printf("%s\n", indent(clip(r.Out, 2000)))
		}
		res.Steps = append(res.Steps, step)
		if !r.OK() {
			ok = false
			a.printf(a.Tr.T("That command failed (exit code %d), so the remaining ones were not run.")+"\n", r.Code)
			break
		}
	}

	// An offline update changes the system at the next start: the boot
	// takes the "after" snapshot once it is installed (FinishOffline).
	if snap && res.PreSnapshot > 0 && !offline {
		if n, err := a.snapper(ctx, "post", res.PreSnapshot, desc, p.ID); err == nil {
			res.PostSnapshot = n
			a.printf(a.Tr.T("Snapshot %d taken (after the change).")+"\n", n)
		}
	}

	if ok {
		step++
		a.progress(p, step, steps, "checks")
		if a.Settle > 0 {
			time.Sleep(a.Settle)
		}
		a.printf("\n%s\n", a.Tr.T("Checking that it worked"))
		for _, act := range p.Actions {
			for _, chk := range act.Verify(start) {
				good, detail := chk.Run(ctx, a.Exec)
				res.Checks = append(res.Checks, proposal.Step{What: chk.Description, OK: good, Output: detail})
				a.checkLine(good, chk.Description, detail)
				if !good {
					ok = false
				}
			}
		}
	}
	res.OK = ok
	a.progress(p, 0, 0, "")
	p.Result = res
	if ok {
		// A source keeps who added it (shown on its card).
		for _, act := range p.Actions {
			if act.Kind == action.SourceAdd {
				_ = sources.Stamp(action.SourcePaths, act.Params["id"], p.ID, a.decidedBy+actorSuffix())
			}
		}
		// The snapshot "Undo the last update" or the NVIDIA driver's
		// rollback returns to is kept out of snapper's number cleanup
		// while it is needed (KeepRole).
		if role := KeepRoleOf(p.Actions); role != "" && res.PreSnapshot > 0 {
			a.keepSnapshot(ctx, role, res.PreSnapshot)
		}
		if releasesDriver(p.Actions) {
			a.keepSnapshot(ctx, "driver", 0)
		}
	}
	typ := "apply"
	switch {
	case ok && offline:
		p.Status, typ = proposal.Scheduled, "schedule"
		if err := writePending(a.pendingPath(), Pending{Proposal: p.ID, PreSnapshot: res.PreSnapshot, Time: start.UTC()}); err != nil {
			a.printf(a.Tr.T("Warning: the boot will not finish the record: %v")+"\n", err)
		}
	case ok:
		p.Status = proposal.Applied
	default:
		p.Status = proposal.Failed
	}
	rec := a.audit(typ, fmt.Sprintf("%s %s: %s", p.ID, p.Status, p.Title), map[string]any{
		"proposal": p.ID, "title": p.Title, "actions": p.Actions, "result": res})
	res.AuditSeq = rec.Seq
	if err := a.Store.Save(p); err != nil {
		a.printf(a.Tr.T("Warning: could not update the proposal: %v")+"\n", err)
	}
	if ok && offline {
		a.printf("\n"+a.Tr.T("Ready: %s installs at the next start (audit record #%d).")+"\n", p.ID, rec.Seq)
		a.printf("%s\n", a.Tr.T("Restart to install it: Settings, Updates and channels, or sudo basalt updates restart"))
	} else if ok {
		a.printf("\n"+a.Tr.T("Done: %s is applied and every check passed (audit record #%d).")+"\n", p.ID, rec.Seq)
		if a.OnUpdated != nil && isUpdate(p.Actions) {
			a.OnUpdated()
		}
	} else {
		a.printf("\n"+a.Tr.T("%s did not work as expected: see the failed step or check above (audit record #%d).")+"\n", p.ID, rec.Seq)
	}
	if res.PreSnapshot > 0 {
		a.undoLine(p.ID, res.PreSnapshot)
	}
	if !ok {
		return fmt.Errorf("%s did not verify", p.ID)
	}
	return nil
}

// Ignore marks a proposal ignored.
func (a *Applier) Ignore(p *proposal.Proposal, why string) error {
	if p.Status != proposal.Pending {
		return fmt.Errorf("proposal %s is %s", p.ID, p.Status)
	}
	p.Status = proposal.Ignored
	if p.Extra == nil {
		p.Extra = map[string]string{}
	}
	p.Extra["ignored_because"] = why
	a.audit("ignore", "ignored "+p.ID+": "+p.Title, map[string]any{"proposal": p.ID, "reason": why})
	return a.Store.Save(p)
}

func (a *Applier) audit(typ, text string, data any) audit.Record {
	if a.Audit == nil {
		return audit.Record{}
	}
	r, err := a.Audit.Append(typ, text, data)
	if err != nil {
		a.printf(a.Tr.T("warning: audit log: %v")+"\n", err)
	}
	return r
}

func snapperReady() bool {
	if _, err := os.Stat("/etc/snapper/configs/root"); err != nil {
		return false
	}
	// A snapshot booted read-only from the menu cannot take snapshots.
	b, _ := os.ReadFile("/proc/cmdline")
	return !strings.Contains(string(b), "basalt.snapshot=")
}

// createOnly: a proposal that only takes snapshots by hand needs no
// snapshot around it.
func createOnly(as []action.Action) bool {
	for _, a := range as {
		if a.Kind != action.SnapshotCreate {
			return false
		}
	}
	return len(as) > 0
}

func rollbackAction(as []action.Action) bool {
	for _, a := range as {
		if a.Kind == action.SnapshotRollback || a.Kind == action.SnapshotDelete || a.Kind == action.UpdateRollback {
			return true
		}
	}
	return false
}

// toggleOnly: a proposal that only turns channels on or off, or sets the
// system's keyboard, needs no snapshot (one setting; every update takes
// its own).
func toggleOnly(as []action.Action) bool {
	for _, a := range as {
		if a.Kind == action.KeyboardSystem || a.Kind == action.RiskAccept || a.Kind == action.RiskReview {
			continue
		}
		if a.Kind != action.RepoEnable && a.Kind != action.RepoDisable {
			return false
		}
		if a.Params["definition"] != "" {
			return false
		}
	}
	return len(as) > 0
}

// actorSuffix names the person behind sudo or pkexec, when known.
func actorSuffix() string {
	if u := os.Getenv("SUDO_USER"); u != "" {
		return ", user " + u
	}
	if id := os.Getenv("PKEXEC_UID"); id != "" {
		if u, err := user.LookupId(id); err == nil {
			return ", user " + u.Username
		}
		return ", uid " + id
	}
	return ""
}

func (a *Applier) snapper(ctx context.Context, typ string, pre int, desc, id string) (int, error) {
	argv := []string{"snapper", "-c", "root", "create", "-t", typ, "-p", "-c", "number", "-d", desc,
		"-u", "basalt=apply,proposal=" + id}
	if typ == "post" {
		argv = append(argv, "--pre-number", strconv.Itoa(pre))
	}
	r := a.Exec.Read(ctx, argv...)
	if !r.OK() {
		return 0, fmt.Errorf("snapper: %s", strings.TrimSpace(r.Out))
	}
	return strconv.Atoi(strings.TrimSpace(r.Out))
}

func strs(cs []runner.Command) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = c.String()
	}
	return out
}

// clip keeps the start and the end of a long output: the end is where a
// failing command says why.
func clip(s string, n int) string {
	if len(s) > n {
		head := n / 4
		return s[:head] + "\n(truncated)\n" + s[len(s)-(n-head):]
	}
	return s
}

func indent(s string) string {
	return "  " + strings.ReplaceAll(strings.TrimRight(s, "\n"), "\n", "\n  ")
}

// undoLine says how to undo an applied proposal.
func (a *Applier) undoLine(id string, pre int) {
	a.printf(a.Tr.T("To undo it: %s   (back to snapshot %d, at the next boot)")+"\n", "sudo basalt snapshots rollback --before "+id, pre)
}

// RunAfter runs the commands of a proposal that wait for its recorded
// result and for the person (the restart into an offline update): basalt
// updates restart, after the desktop's countdown.
func (a *Applier) RunAfter(ctx context.Context, p *proposal.Proposal) error {
	var cmds []runner.Command
	for _, act := range p.Actions {
		cs, err := act.Commands()
		if err != nil {
			return err
		}
		for _, c := range cs {
			if c.AfterRecord {
				cmds = append(cmds, c)
			}
		}
	}
	if len(cmds) == 0 {
		return fmt.Errorf("%s has nothing to run at a restart", p.ID)
	}
	a.audit("restart", "restart to install "+p.ID+": "+p.Title, map[string]any{"proposal": p.ID, "commands": strs(cmds)})
	for _, c := range cmds {
		a.printf("$ %s\n", c.String())
		r := a.Exec.Run(ctx, c)
		if r.Out != "" {
			a.printf("%s\n", indent(clip(r.Out, 2000)))
		}
		if !r.OK() {
			a.printf(a.Tr.T("That command failed (exit code %d). The update stays prepared.")+"\n", r.Code)
			return fmt.Errorf("%s: exit code %d", c.String(), r.Code)
		}
	}
	return nil
}

// OfflineUpdate reports a proposal that installs an update at the next
// start.
func OfflineUpdate(as []action.Action) bool {
	for _, a := range as {
		if a.Kind == action.UpdateInstall && a.Params["mode"] == "offline" {
			return true
		}
	}
	return false
}

func isUpdate(as []action.Action) bool {
	for _, a := range as {
		if a.Kind == action.UpdateInstall {
			return true
		}
	}
	return false
}

// KeepRoleOf is the role the pre snapshot of a proposal takes: "undo" for
// an update (the newest one is what "Undo the last update" returns to),
// "driver" for the NVIDIA driver's install.
func KeepRoleOf(as []action.Action) string {
	for _, a := range as {
		switch a.Kind {
		case action.UpdateInstall:
			return "undo"
		case action.DriverInstall:
			return "driver"
		}
	}
	return ""
}

func releasesDriver(as []action.Action) bool {
	for _, a := range as {
		if a.Kind == "driver.remove" {
			return true
		}
	}
	return false
}

// keepSnapshot gives snapshot n the role (no cleanup algorithm, userdata
// basalt-keep=ROLE, so snapper's number cleanup never deletes it) and
// releases the snapshots that held the role before (back to the number
// cleanup). n == 0 only releases. Failures are reported, never fatal: the
// change itself is done.
func (a *Applier) keepSnapshot(ctx context.Context, role string, n int) {
	for _, argv := range KeepCommands(a.Exec.Read(ctx, "snapper", "--no-dbus", "-c", "root", "--csvout", "list", "--columns", "number,userdata").Out, role, n) {
		if r := a.Exec.Read(ctx, argv...); !r.OK() {
			a.printf(a.Tr.T("Warning: %s: %s")+"\n", strings.Join(argv, " "), strings.TrimSpace(r.Out))
		}
	}
}

// KeepCommands are the snapper commands that move role to snapshot n,
// given `snapper --csvout list --columns number,userdata`.
func KeepCommands(list, role string, n int) [][]string {
	var out [][]string
	for _, l := range strings.Split(list, "\n") {
		num, ud, ok := strings.Cut(l, ",")
		if !ok || num == strconv.Itoa(n) || !strings.Contains(ud, "basalt-keep="+role) {
			continue
		}
		if _, err := strconv.Atoi(num); err != nil {
			continue
		}
		out = append(out, []string{"snapper", "-c", "root", "modify", "--cleanup-algorithm", "number", "--userdata", "basalt-keep=", num})
	}
	if n > 0 {
		out = append(out, []string{"snapper", "-c", "root", "modify", "--cleanup-algorithm", "", "--userdata", "basalt-keep=" + role, strconv.Itoa(n)})
	}
	return out
}

// packageSubcommands are the dnf subcommands that change the installed
// packages.
var packageSubcommands = map[string]bool{"install": true, "upgrade": true, "update": true, "remove": true, "erase": true,
	"reinstall": true, "downgrade": true, "distro-sync": true, "swap": true, "offline": true, "system-upgrade": true,
	"autoremove": true, "group": true}

// ChangesPackages: one of the commands installs, updates or removes
// packages or kernels (dnf, rpm, kernel-install, akmods, dracut).
func ChangesPackages(cmds []runner.Command) bool {
	for _, c := range cmds {
		if len(c.Argv) == 0 {
			continue
		}
		switch c.Argv[0] {
		case "kernel-install", "akmods", "dracut", "rpm-ostree":
			return true
		case "rpm":
			for _, x := range c.Argv[1:] {
				if strings.HasPrefix(x, "-i") || strings.HasPrefix(x, "-U") || strings.HasPrefix(x, "-e") || strings.HasPrefix(x, "-F") ||
					x == "--install" || x == "--upgrade" || x == "--erase" || x == "--freshen" {
					return true
				}
			}
		case "dnf", "dnf5", "dnf-3", "yum":
			for _, x := range c.Argv[1:] {
				if strings.HasPrefix(x, "-") {
					continue
				}
				if packageSubcommands[x] {
					return true
				}
				break
			}
		}
	}
	return false
}

// RollbackWaiting says why packages must not change now ("" when they may):
// a snapshot rollback waits for the restart (the default subvolume is not
// the running root), or the system runs from a snapshot started from the
// boot menu. Variable for tests.
var RollbackWaiting = func(ctx context.Context, r runner.Reader) string {
	if b, err := os.ReadFile("/proc/cmdline"); err == nil && strings.Contains(" "+string(b), " basalt.snapshot=") {
		return "this computer runs from a snapshot started from the boot menu"
	}
	def := strings.Fields(r.Read(ctx, "btrfs", "subvolume", "get-default", "/").Out)
	run := strings.TrimSpace(r.Read(ctx, "btrfs", "inspect-internal", "rootid", "/").Out)
	if len(def) >= 2 && run != "" && def[1] != run {
		return "a snapshot rollback waits for the restart"
	}
	return ""
}
