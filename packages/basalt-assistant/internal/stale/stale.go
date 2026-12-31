// Package stale decides whether a pending proposal still applies. A
// problem can go away without `basalt apply`: someone fixed it by hand
// (opened the port, set the boolean, restarted the service), or it was
// a one-off that never came back. The daemon asks this package about
// every pending proposal from time to time (engine), and `basalt recheck
// ID` asks it about one, without changing anything.
//
// Two outcomes close a proposal:
//
//   - resolved: the problem is gone. A unit proposal whose unit is active
//     again; an SELinux proposal whose denials stopped (none for
//     Options.SELinuxQuiet) and whose fix is already in place; any other
//     proposal (filed by `basalt` or through MCP) whose every change is a
//     state that already holds (a port label, a boolean, a file context, a
//     channel on or off, the keyboard, an accepted risk, the login screen,
//     a software source).
//   - no longer applies: the problem was not seen again for Options.MaxAge
//     (last_seen, which every sighting updates, else created).
//
// Snapshot rollbacks and deletes and the undo of an update name their
// snapshot by identity and expire on their own (action.IdentityRequired);
// they are never closed here, so their rules stay exactly as they are.
// Disk and unfinished-transaction proposals are closed by the engine's own
// checks (the disk is below its threshold again, the transaction got its
// post snapshot); the age limit applies to them too.
package stale

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/action"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/proposal"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/runner"
)

// Verdicts.
const (
	Still     = "still_applies"
	Resolved  = "resolved"
	NoLonger  = "no_longer_applies"
	OwnExpiry = "own_expiry" // a snapshot rollback or delete: closed by its own expiry
	Closed    = "closed"     // not pending any more
)

// Defaults of the configuration ([events] selinux_quiet, stale_after).
const (
	DefaultSELinuxQuiet = 6 * time.Hour
	DefaultMaxAge       = 7 * 24 * time.Hour
)

// Options are the limits.
type Options struct {
	SELinuxQuiet time.Duration
	MaxAge       time.Duration
	Now          time.Time
	// Confined: the checks run in the daemon's confined domain, which may
	// only query the loaded policy (seinfo, getsebool). Only SELinux port
	// and boolean changes are checked there; every other change is left
	// to the age limit (and to `basalt recheck` as root), so the daemon
	// never trips a denial of its own.
	Confined bool
}

// CheckResult is one check of a fix that is or is not in place.
type CheckResult struct {
	What   string `json:"what"`
	OK     bool   `json:"ok"`
	Output string `json:"output,omitempty"`
}

// Verdict is what the re-check found.
type Verdict struct {
	ID       string        `json:"id"`
	Kind     string        `json:"kind"`
	Status   string        `json:"status"`
	Verdict  string        `json:"verdict"`
	Reason   string        `json:"reason"`
	LastSeen time.Time     `json:"last_seen"`
	Checks   []CheckResult `json:"checks,omitempty"`
}

// stateKinds are the actions whose result is a state that can be read
// back: when every check of such an action passes, the change is in
// place, whoever made it. Changes that are events (a restart, a
// restore, a rollback, an install, a cleanup, an audit run) are not.
// confinedKinds are the state kinds the confined daemon can check.
var confinedKinds = map[string]bool{action.SELinuxPort: true, action.SELinuxBoolean: true}

var stateKinds = map[string]bool{
	action.SELinuxFcontext: true, action.SELinuxRestorecon: true, action.SELinuxPort: true, action.SELinuxBoolean: true,
	action.RepoEnable: true, action.RepoDisable: true, action.KeyboardSystem: true, action.RiskAccept: true, action.RiskReview: true,
	action.DesktopFallback: true, action.SourceAdd: true, action.SourceRemove: true,
}

// OwnExpiryProposal reports a proposal with a change that names its
// snapshot by identity and expires on its own.
func OwnExpiryProposal(p *proposal.Proposal) bool {
	if p.Kind == "snapshot" {
		return true
	}
	for _, a := range p.Actions {
		if action.IdentityRequired(a.Kind) {
			return true
		}
	}
	for _, h := range p.Hints {
		for _, a := range h.Actions {
			if action.IdentityRequired(a.Kind) {
				return true
			}
		}
	}
	return false
}

// LastSeen is when the problem was last seen (created for a proposal
// stored without it).
func LastSeen(p *proposal.Proposal) time.Time {
	if !p.LastSeen.IsZero() {
		return p.LastSeen
	}
	return p.Created
}

// InPlace runs the checks of a proposal's changes: ok when there is at
// least one change, every change is a state (one the confined view can
// read, when confined), and every check passes.
func InPlace(ctx context.Context, r runner.Reader, acts []action.Action, confined bool) (bool, []CheckResult) {
	if len(acts) == 0 {
		return false, nil
	}
	var out []CheckResult
	for _, a := range acts {
		if !stateKinds[a.Kind] || (confined && !confinedKinds[a.Kind]) || a.Validate() != nil {
			return false, out
		}
		cs := a.Verify(time.Now())
		if a.Kind == action.SELinuxPort {
			// The loaded policy has every port rule, local ones
			// included; seinfo reads it in the confined view too.
			cs = []action.Check{portCheck(a.Params)}
		}
		if len(cs) == 0 {
			return false, out
		}
		for _, c := range cs {
			ok, detail := c.Run(ctx, r)
			out = append(out, CheckResult{What: c.Description, OK: ok, Output: detail})
			if !ok {
				return false, out
			}
		}
	}
	return true, out
}

var rePortcon = regexp.MustCompile(`portcon\s+(\w+)\s+(\d+)(?:-(\d+))?\s+\S+:\S+:(\w+):`)

// portCheck: the most specific port rule of the loaded policy for the
// port gives it the type the proposal asks for.
func portCheck(p map[string]string) action.Check {
	return action.Check{Description: p["proto"] + " port " + p["port"] + " is " + p["type"],
		Func: func(ctx context.Context, r runner.Reader) (bool, string) {
			port, _ := strconv.Atoi(p["port"])
			res := r.Read(ctx, "seinfo", "--portcon="+p["port"])
			best, width := "", 1<<30
			for _, m := range rePortcon.FindAllStringSubmatch(res.Out, -1) {
				if m[1] != p["proto"] {
					continue
				}
				lo, _ := strconv.Atoi(m[2])
				hi := lo
				if m[3] != "" {
					hi, _ = strconv.Atoi(m[3])
				}
				if port >= lo && port <= hi && hi-lo < width {
					best, width = m[4], hi-lo
				}
			}
			if best == "" {
				return false, "no port rule found"
			}
			return best == p["type"], best
		}}
}

func hours(d time.Duration) string {
	if d >= 48*time.Hour && d%(24*time.Hour) == 0 {
		return fmt.Sprintf("%d days", int(d/(24*time.Hour)))
	}
	return strings.TrimSuffix(strings.TrimSuffix(d.Round(time.Minute).String(), "0s"), "0m")
}

// Check decides about one proposal. It only reads (the checks run through
// r); the caller closes the proposal.
func Check(ctx context.Context, r runner.Reader, p *proposal.Proposal, o Options) Verdict {
	if o.Now.IsZero() {
		o.Now = time.Now()
	}
	if o.SELinuxQuiet <= 0 {
		o.SELinuxQuiet = DefaultSELinuxQuiet
	}
	if o.MaxAge <= 0 {
		o.MaxAge = DefaultMaxAge
	}
	last := LastSeen(p)
	v := Verdict{ID: p.ID, Kind: p.Kind, Status: p.Status, Verdict: Still, LastSeen: last}
	if p.Status != proposal.Pending {
		v.Verdict, v.Reason = Closed, "the proposal is "+p.Status
		return v
	}
	if OwnExpiryProposal(p) {
		v.Verdict, v.Reason = OwnExpiry, "a snapshot rollback or delete expires on its own"
		return v
	}
	quiet := o.Now.Sub(last)
	switch p.Kind {
	case "unit":
		if p.Subject != "" && strings.TrimSpace(r.Read(ctx, "systemctl", "is-active", "--", p.Subject).Out) == "active" {
			v.Verdict, v.Reason = Resolved, p.Subject+" is active again"
			return v
		}
	case "selinux":
		if quiet >= o.SELinuxQuiet {
			ok, cs := InPlace(ctx, r, p.Actions, o.Confined)
			v.Checks = cs
			if ok {
				v.Verdict, v.Reason = Resolved, "no denial for "+hours(quiet)+" and the fix is in place"
				return v
			}
		}
	case "selinux-container", "selinux-runtime", "selinux-basalt":
		// Denials of one container run, harmless runtime noise, or a
		// denial of a Basalt domain (internal/report FromContainer):
		// nothing to apply; a group that stays quiet is over.
		if quiet >= o.SELinuxQuiet {
			v.Verdict, v.Reason = NoLonger, "no such denial for "+hours(quiet)
			return v
		}
	case "disk", "dnf":
		// The engine's own checks (disk usage, the post snapshot).
	default:
		ok, cs := InPlace(ctx, r, p.Actions, o.Confined)
		v.Checks = cs
		if ok {
			v.Verdict, v.Reason = Resolved, "the change is already in place"
			return v
		}
	}
	if quiet >= o.MaxAge {
		v.Verdict, v.Reason = NoLonger, "not seen again for "+hours(quiet)
	}
	return v
}

// Close records a verdict on the proposal (resolved or expired) and
// reports whether it changed it. The caller saves it.
func Close(p *proposal.Proposal, v Verdict) bool {
	if p.Status != proposal.Pending {
		return false
	}
	switch v.Verdict {
	case Resolved:
		p.Status = proposal.Resolved
	case NoLonger:
		p.Status = proposal.Expired
	default:
		return false
	}
	if p.Extra == nil {
		p.Extra = map[string]string{}
	}
	p.Extra["closed_because"] = v.Reason
	return true
}
