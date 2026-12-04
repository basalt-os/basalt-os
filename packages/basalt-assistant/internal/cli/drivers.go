package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/action"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/drivers"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/i18n"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/proposal"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/report"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/sources"
)

// drivers: `basalt drivers` (Additional drivers, docs/nvidia.md).
//
//	basalt drivers [--json]                         the GPUs, the driver that fits, its state
//	basalt drivers license nvidia                   the NVIDIA Driver License Agreement
//	basalt drivers install nvidia [display|compute] [--license SHA256]
//	                                                the driver.install proposal (root stores it;
//	                                                --apply goes straight to the confirmation);
//	                                                --license: the SHA-256 of the Agreement the
//	                                                person accepted (the desktop sends it)
//	basalt drivers rollback                         back to the snapshot taken before the install
//	basalt drivers remove nvidia                    the driver.remove proposal
//	basalt drivers mok                              the mok.enroll proposal: the Basalt kernel module CA,
//	                                                with a new one-time password printed once
//	basalt drivers progress [--json]                a driver change being applied: its step
func (a *app) drivers(ctx context.Context) error {
	sys := drivers.Real(a.env.R)
	sub := ""
	if len(a.o.args) > 1 {
		sub = a.o.args[1]
	}
	switch sub {
	case "refresh":
		// basalt-drivers-refresh.service (root): the report the desktop
		// reads, so that no rpm or dnf runs in the desktop's read path.
		if !a.root {
			return errors.New("refreshing the drivers report needs root (basalt-drivers-refresh.service)")
		}
		r := drivers.Build(ctx, sys, true)
		if err := a.writeDriversCache(r); err != nil {
			return err
		}
		if a.o.json {
			return a.printJSON(r)
		}
		return nil
	case "":
		r, err := a.driversReport(ctx, sys, a.o.json)
		if err != nil {
			return err
		}
		if a.o.json {
			return a.printJSON(r)
		}
		a.writeDrivers(r)
		return nil
	case "license":
		if len(a.o.args) < 3 || a.o.args[2] != "nvidia" {
			return errors.New("usage: basalt drivers license nvidia")
		}
		fmt.Fprint(a.out, drivers.NvidiaLicense)
		return nil
	case "install":
		if len(a.o.args) < 3 || a.o.args[2] != "nvidia" {
			return errors.New("usage: basalt drivers install nvidia [display|compute]")
		}
		variant := ""
		if len(a.o.args) > 3 {
			variant = a.o.args[3]
			if variant != "display" && variant != "compute" {
				return errors.New("usage: basalt drivers install nvidia [display|compute]")
			}
		}
		accepted := a.o.kv["--license"]
		if err := drivers.CheckAccepted(accepted); err != nil {
			return err
		}
		r, err := a.driversReport(ctx, sys, false)
		if err != nil {
			return err
		}
		p, err := drivers.InstallProposal(r, "cli", variant, a.o.kv["--consent"])
		if err != nil {
			return err
		}
		if accepted != "" {
			p.Evidence = append(p.Evidence, drivers.LicenseEvidence(r.License.Name, accepted, requestedBy()))
		}
		p = a.keep(p)
		if a.o.json {
			return a.printJSON(storedRef(p, a.root))
		}
		return a.present(ctx, p)
	case "remove":
		if len(a.o.args) < 3 || a.o.args[2] != "nvidia" {
			return errors.New("usage: basalt drivers remove nvidia")
		}
		r, err := a.driversReport(ctx, sys, false)
		if err != nil {
			return err
		}
		p, err := drivers.RemoveProposal(r, "cli")
		if err != nil {
			return err
		}
		p = a.keep(p)
		if err := a.storeErr(); err != nil {
			return err
		}
		if a.o.json {
			return a.printJSON(storedRef(p, a.root))
		}
		return a.present(ctx, p)
	case "mok":
		// The password is useful only with a stored proposal: root only.
		if !a.root {
			return errors.New("enrolling the Basalt kernel module CA needs root: sudo basalt drivers mok (or Settings, Additional drivers)")
		}
		r, err := a.driversReport(ctx, sys, false)
		if err != nil {
			return err
		}
		p, otp, err := drivers.MOKProposal(r, "cli")
		if err != nil {
			return err
		}
		// A new password is a new proposal: the one waiting with the old
		// password is closed, never given the new hash under its id, so
		// whoever holds the old id (the page that showed the old password)
		// finds it closed instead of applying a hash it did not make.
		if old := a.store.FindOpen(p.Key); old != nil {
			old.Status = proposal.Ignored
			old.Evidence = append(old.Evidence, "closed: "+p.ID+" was asked for with a new one-time password ("+requestedBy()+")")
			if err := a.store.Save(old); err != nil {
				return fmt.Errorf("cannot close the earlier enrollment %s: %v", old.ID, err)
			}
			_, _ = a.audit.Append("ignore", old.ID+" closed: replaced by a new one-time password", map[string]any{"proposal": old.ID})
		}
		p = a.keep(p)
		check := p.Actions[0].Params["check"]
		if a.o.json {
			ref := storedRef(p, a.root)
			// Printed once to the one who asked; never stored.
			ref["one_time_password"] = otp
			// Shown with the password; the page compares it with the
			// stored proposal's before applying.
			ref["check"] = check
			return a.printJSON(ref)
		}
		fmt.Fprintf(a.out, i18n.T("One-time password: %s")+"\n", otp)
		fmt.Fprintf(a.out, i18n.T("Check code: %s (the approval shows the same code)")+"\n", check)
		fmt.Fprintln(a.out, report.Wrap(i18n.T("Write it down now: it is not stored and is shown only this once. Apply the proposal below, restart, and type it on the blue MokManager screen (Enroll MOK, Continue, Yes, the password, Reboot)."), "", report.Width))
		fmt.Fprintln(a.out)
		return a.present(ctx, p)
	case "progress":
		pr := a.driversProgress()
		if a.o.json {
			return a.printJSON(pr)
		}
		if !pr.Running {
			fmt.Fprintln(a.out, i18n.T("No driver change is being applied."))
			return nil
		}
		fmt.Fprintf(a.out, "%s: %d/%d %s\n", pr.Proposal, pr.Step, pr.Steps, pr.What)
		return nil
	case "rollback":
		r, err := a.driversReport(ctx, sys, false)
		if err != nil {
			return err
		}
		n, before := 0, r.State.Proposal
		if before != "" {
			n, _ = a.env.FindApplySnapshots(ctx, before)
		}
		if n == 0 {
			n, _ = strconv.Atoi(r.State.Snapshot)
		}
		if n == 0 {
			return errors.New(i18n.T("No snapshot from before the NVIDIA driver install is known on this system."))
		}
		env := a.env
		if a.o.cached {
			// The desktop's read path: the package comparison (rpm on the
			// snapshots) is left out; basalt snapshots diff shows it.
			e := *a.env
			e.Confined = true
			env = &e
		}
		plan, err := env.PlanRollback(ctx, n)
		if err != nil {
			return err
		}
		why := fmt.Sprintf("Undo the NVIDIA driver install: return the root to snapshot %d, taken just before it.", n)
		if r.State.Mode == "fallback" && r.State.Reason != "" {
			why = fmt.Sprintf("The NVIDIA driver did not work (%s). Return the root to snapshot %d, taken just before it was installed.", r.State.Reason, n)
		}
		p := a.keep(report.FromRollback("cli", plan, why, before))
		if err := a.storeErr(); err != nil {
			return err
		}
		if a.o.json {
			return a.printJSON(storedRef(p, a.root))
		}
		return a.present(ctx, p)
	}
	return fmt.Errorf("unknown: basalt drivers %s (basalt help)", sub)
}

// driversHelper is `basalt __drivers check CHANNEL KERNEL VARIANT`, the
// first step of a driver.install: it reads what the channel has and stops
// the apply, with the reason, before anything changes. Read only.
func (a *app) driversHelper(ctx context.Context) error {
	args := a.o.args
	if len(args) != 5 || args[1] != "check" {
		return errors.New("usage: basalt __drivers check CHANNEL KERNEL display|compute")
	}
	ch, kernel, variant := args[2], args[3], args[4]
	params := map[string]string{"driver": "nvidia", "variant": variant, "kernel": kernel, "license": action.NvidiaLicenseSHA256, "channel": ch}
	if ch == sources.ChanNonfreeTesting {
		params["consent"] = sources.TestingConsentToken
	}
	if err := (action.Action{Kind: action.DriverInstall, Params: params}).Validate(); err != nil {
		return err
	}
	pkg := "nvidia-driver"
	if variant == "compute" {
		pkg = "nvidia-driver-compute"
	}
	sys := drivers.Real(a.env.R)
	c := drivers.ChannelFor(sys, ch, "the channel of the proposal")
	rc := drivers.CheckChannel(ctx, sys.R, c)
	st := drivers.State{Kernels: drivers.InstalledKernels(ctx, sys.R), Channel: &c, Repo: &rc}
	if reason, notes := drivers.Gate(st, kernel, pkg); reason != "" {
		for _, n := range notes {
			fmt.Fprintln(a.out, report.Wrap(n, "", report.Width))
		}
		return fmt.Errorf("the NVIDIA driver cannot be installed now (%s); nothing was changed", reason)
	}
	fmt.Fprintf(a.out, "%s answers (%s) and has %s %s, basalt-nvidia, kmod-nvidia-open (follows %s) and the module for kernel %s\n",
		ch, c.URL, pkg, rc.Packages[pkg], rc.Follows, kernel)
	return nil
}

// requestedBy says who asked and how: the account behind pkexec (the
// desktop's helpers, which any program of that administrator can call) or
// sudo, or root itself.
func requestedBy() string {
	how := "as root"
	switch {
	case os.Getenv("PKEXEC_UID") != "":
		how = "through pkexec, the desktop's helper"
	case os.Getenv("SUDO_UID") != "":
		how = "with sudo"
	}
	return requester() + " " + how
}

// storedRef is the machine answer of a stored proposal. The confirmation
// code is not in it: the person (or the desktop's confirmation sheet)
// reads it from `basalt show ID`.
func storedRef(p *proposal.Proposal, root bool) map[string]any {
	cmds, _ := p.Commands()
	return map[string]any{"id": p.ID, "title": p.Title, "stored": root, "commands": cmds, "needs_review": p.NeedsReview}
}

func (a *app) writeDrivers(r drivers.Report) {
	say := func(s string) { fmt.Fprintln(a.out, s) }
	say(i18n.T("Graphics hardware"))
	if len(r.GPUs) == 0 {
		say("  " + i18n.T("No display controller was found."))
	}
	for _, g := range r.GPUs {
		line := fmt.Sprintf("  %s (%s:%s, PCI %s)", g.Name, g.VendorID, g.DeviceID, g.Slot)
		drv := g.Driver
		if drv == "" {
			drv = "-"
		}
		line += ", " + fmt.Sprintf(i18n.T("driver now: %s"), drv)
		if g.BootVGA {
			line += ", " + i18n.T("shows the boot screen")
		}
		say(line)
	}
	rec, st := r.Recommendation, r.State
	say("")
	switch rec.Action {
	case "install":
		say(fmt.Sprintf(i18n.T("Recommended: the NVIDIA driver %s (proprietary) for %s."), rec.Version, rec.GPU))
		say(i18n.T("What changes if you install it:"))
		for _, c := range rec.Changes {
			say(report.Wrap("- "+c, "  ", report.Width))
		}
		say(fmt.Sprintf(i18n.T("Packages: %s"), strings.Join(rec.Packages, " ")))
		if c := r.State.Channel; c != nil {
			say(fmt.Sprintf(i18n.T("From: %s (%s)"), c.ID, c.Why))
		}
	case "installed":
		say(fmt.Sprintf(i18n.T("The NVIDIA driver %s is installed (%s)."), st.Version, st.Installed))
	case "fallback":
		say(fmt.Sprintf(i18n.T("The NVIDIA driver %s is installed but switched off since %s: %s. nouveau is used."), st.Version, st.Since, st.Reason))
	case "unavailable":
		switch rec.Reason {
		case "", "no-definition":
			say(i18n.T("Driver installation is coming soon: the basalt-nonfree repository is not published yet."))
		default:
			say(fmt.Sprintf(i18n.T("The NVIDIA driver %s for %s cannot be installed now."), rec.Version, rec.GPU))
		}
	case "none":
		say(i18n.T("No NVIDIA GPU: the drivers already installed are the right ones."))
	}
	for _, n := range rec.Notes {
		say(report.Wrap(n, "", report.Width))
	}
	for _, b := range rec.Blockers {
		say(report.Wrap(i18n.T("Before installing:")+" "+b, "", report.Width))
	}
	if rec.Action == "installed" || rec.Action == "fallback" {
		var state string
		switch st.Mode {
		case "trial":
			state = i18n.T("waiting for the first start to check it")
		case "active":
			state = i18n.T("in use")
		case "fallback":
			state = i18n.T("off, nouveau is used")
		default:
			state = i18n.T("not set up")
		}
		say(fmt.Sprintf(i18n.T("State: %s."), state))
		if st.ThisBoot != "" {
			say(fmt.Sprintf(i18n.T("This start uses: %s %s"), st.ThisBoot, st.ThisBootReason))
		}
		if st.HeldKernel != "" {
			say(fmt.Sprintf(i18n.T("Kernel %s waits for its NVIDIA module; the computer keeps starting an older kernel."), st.HeldKernel))
		}
	}
	say(fmt.Sprintf(i18n.T("Secure Boot: %s."), drivers.SBWords(r.SecureBoot)))
	for _, n := range r.Notices {
		say(report.Wrap(n, "", report.Width))
	}
	say("")
	switch rec.Action {
	case "install":
		if len(rec.Blockers) == 0 {
			say(i18n.T("Read the license: basalt drivers license nvidia"))
			say(i18n.T("Install it: sudo basalt drivers install nvidia --apply"))
		}
	case "fallback":
		say(i18n.T("Return to the snapshot taken before the install: sudo basalt drivers rollback --apply"))
		say(i18n.T("Try the NVIDIA driver again at the next start: sudo basalt-nvidia retry"))
	}
	say(fmt.Sprintf(i18n.T("More: %s"), r.Docs))
}

// driversCachePath is the report basalt drivers refresh writes.
func (a *app) driversCachePath() string { return a.cfg.StateDir + "/drivers.json" }

func (a *app) writeDriversCache(r drivers.Report) error {
	b, err := json.MarshalIndent(r, "", " ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(a.cfg.StateDir, 0o700); err != nil {
		return err
	}
	tmp := a.driversCachePath() + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, a.driversCachePath()); err != nil {
		return err
	}
	// The administrators' copy, for the MCP server their MCP clients start
	// without root.
	return drivers.WriteShared(drivers.SharedCache, r)
}

// ErrNoDriversCache: no report from basalt drivers refresh yet.
var ErrNoDriversCache = errors.New("no drivers report yet: it is written by basalt-drivers-refresh.service (basalt drivers refresh as root)")

// driversReport is the live report, or with --cached the one root's
// executor wrote (no rpm, no dnf).
func (a *app) driversReport(ctx context.Context, sys drivers.Sys, withLicense bool) (drivers.Report, error) {
	if !a.o.cached {
		return drivers.Build(ctx, sys, withLicense), nil
	}
	var r drivers.Report
	b, err := os.ReadFile(a.driversCachePath())
	if err != nil {
		return r, ErrNoDriversCache
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return r, fmt.Errorf("%s: %v", a.driversCachePath(), err)
	}
	if !withLicense {
		r.License.Text = ""
	}
	// The trial is "this start" or "the next one": read now, not when the
	// report was written.
	r.Page = drivers.PageOf(r, drivers.BootID(sys))
	return r, nil
}

// DriversProgress is a driver change being applied (basalt drivers
// progress): the desktop shows its steps while the apply runs.
type DriversProgress struct {
	Running  bool   `json:"running"`
	Proposal string `json:"proposal,omitempty"`
	Kind     string `json:"kind,omitempty"` // the action: driver.install, driver.remove, mok.enroll, snapshot.rollback
	Step     int    `json:"step,omitempty"`
	Steps    int    `json:"steps,omitempty"`
	What     string `json:"what,omitempty"` // the step's description, English
	// Key names the step for the desktop's own words: snapshot, checks,
	// or the command's key (action.StepKey).
	Key string `json:"key,omitempty"`
}

func (a *app) driversProgress() DriversProgress {
	ps, _ := a.store.List("")
	for _, p := range ps {
		if len(p.Actions) != 1 {
			continue
		}
		act := p.Actions[0]
		switch act.Kind {
		case action.DriverInstall, action.DriverRemove, action.MOKEnroll, action.SnapshotRollback, action.RepoEnable:
		default:
			continue
		}
		pr, live := proposal.ReadProgress(p.ID)
		if !live {
			continue
		}
		return DriversProgress{Running: true, Proposal: p.ID, Kind: act.Kind, Step: pr.Step, Steps: pr.Steps, What: pr.What,
			Key: action.StepKey(act, pr.What)}
	}
	return DriversProgress{}
}
