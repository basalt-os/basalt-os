// Package cli implements the `basalt` command.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/action"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/apply"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/audit"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/config"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/decide"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/diag"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/explain"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/gatelink"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/i18n"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/proposal"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/report"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/runner"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/titles"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/updates"
)

const usage = `basalt: the Basalt OS system assistant

It looks at the system, explains what is wrong in plain words and proposes
a fix. It never changes anything until you apply a proposal yourself.

Look (no changes, no confirmation):
  basalt status                       a health summary
  basalt why UNIT                     why a service is not running (log, SELinux, ports, disk, config)
  basalt fix selinux [--since 1h]     recent SELinux denials and the known fix for each
  basalt snapshots [list]             snapshots of the system
  basalt snapshots diff A [B]         packages and files that differ (B: 0 or left out = now)
  basalt snapshots page [--cached]    Settings, Snapshots: entries, sizes, keep rules, cleanup
  basalt snapshots changes N [--files] what differs between snapshot N and now (root, or --cached)
  basalt snapshots propose rollback N | delete N,M | cleanup --expect N,M | create --description-hex HEX
  basalt disk                         what uses the disk, and when it will be full
  basalt pending [--all]              proposals waiting for your decision
  basalt show ID                      one proposal in full
  basalt audit [N] | audit verify     the audit log (tamper-evident, checked across rotated files)
  basalt drivers                      the graphics hardware and the driver that fits (Additional drivers)
  basalt drivers license nvidia       the NVIDIA Driver License Agreement
  basalt updates                      the updates the last check found, grouped, the restart state, history
  basalt updates check                download the newest package lists (update.check; as root)
  basalt channels                     Basalt's channels, added software sources, their signing keys
  basalt keyboard                     the system's keyboard (the login screen, the console, new accounts)
  basalt fallback                     GNOME as a fallback: installed? which login screen starts next?
  basalt security risks               the security risks an administrator accepted (Security and Activity)

Change (as root; you see the exact commands first and confirm them):
  basalt apply ID [--yes --confirm CODE]
                                      with the approval gate deciding (docs/gate.md): the proposal is
                                      queued there, your yes or the code is your decision, and
                                      basalt-gate-exec@REQUEST.service applies it
  basalt submit ID [--json]           queue a proposal in the approval gate (a person decides there)
  basalt ignore ID [--reason TEXT]
  basalt confirm ID                   check, as root, a hint of the background service (a file
                                      restore, a rollback) and turn it into a proposal
  basalt snapshots rollback N | --before ID
  basalt drivers install nvidia [display|compute]
                                      the NVIDIA driver from basalt-nonfree (Turing and newer GPUs)
  basalt drivers rollback             back to the snapshot taken before the NVIDIA driver install
  basalt updates install [--security] install the updates shown, a snapshot first (update.install)
  basalt updates rollback             undo the last update: back to its snapshot (update.rollback)
  basalt channels enable|disable NAME basalt-tools, basalt-testing, basalt-nonfree-testing or an added
                                      source (repo.enable, repo.disable; testing channels need
                                      --consent preview-builds-1)
  basalt channels add ENTRY | copr --id OWNER/PROJECT | custom --repo-url URL
                  | custom --baseurl URL --key-url URL --name NAME
                                      a software source; its signing key becomes trusted (source.add)
  basalt channels remove SOURCE       remove a source added through Basalt (source.remove)
  basalt keyboard set LAYOUTS [--options OPTIONS]
                                      the keyboard of the login screen, the console and new accounts,
                                      e.g. br,us(intl) (keyboard.system; people's own settings stay)
  basalt fallback gnome|basalt        GDM as the login screen while GNOME is the fallback (it can lock
                                      the screen), or the Basalt login screen again (desktop.fallback;
                                      from the next start)
  basalt security audit               run the AI audit suite on this computer (audit.run; installs it first)
  basalt security accept|review ITEM  accept the risk of a warning, or count it again (risk.accept,
                                      risk.review; ITEM: encryption, secure_boot, tpm, audit, ledger)
  basalt audit rotate [--force]       seal the audit log and continue in a new file
  basalt why UNIT --apply, basalt fix selinux --apply, basalt disk --apply
                                      store the proposal and go straight to the confirmation

Ask in your own words (optional: needs the local model service basalt-llm
and [translator] enabled = yes in /etc/basalt/assistant.conf):
  basalt ask "why did nginx stop?"    read-only requests run; a change is printed, never run

Everyday questions about this computer, answered without a model or the network
(time, date, day of the week, time zone, battery, uptime, free disk space, network,
system version, processor and memory; English and Brazilian Portuguese):
  basalt answer [--lang LANG] [--json] "what time is it?"

Tell the Basalt OS project what broke or what you wish it did (opt-in; you
see exactly what will be sent and confirm it first):
  basalt feedback ["MESSAGE"] [--kind bug|idea|other] [--email ADDRESS]
                  [--include os,packages,hardware,findings|all|none] [--preview]

Other Basalt tools: basalt NAME ... runs basalt-NAME from /usr/libexec/basalt
or /usr/bin (never from PATH), e.g. basalt ledger summary --since today.

Options: --json (machine-readable), --verbose (all evidence and decisions),
--plain (template text even when [humanize] is on), --config FILE.
Run as root, a diagnosis that finds a fix stores it as a pending proposal.
`

// opts are the parsed flags.
type opts struct {
	json, apply, yes, all bool
	gate                  bool // basalt apply REQUEST --gate: the gate's executor
	dryRun, force         bool
	verbose, plain        bool
	since                 time.Duration
	confirm, reason       string
	before, config        string
	args                  []string

	// basalt feedback
	kind, email, source string
	include             string
	includeSet, preview bool

	// basalt updates, basalt channels and basalt __source
	security bool
	// --cached: from the report root's executor keeps (drivers): no rpm
	// or dnf runs (the desktop's read helper asks this way).
	cached bool
	// --files: basalt snapshots changes N --files (the file view).
	files bool
	// --idle: basalt snapshots guard checks that no package change runs.
	idle bool
	kv   map[string]string
}

// valueOpts are the options of basalt channels and basalt __source that
// take a value (kept in opts.kv).
var valueOpts = map[string]bool{"--consent": true, "--repo-url": true, "--baseurl": true, "--key-url": true, "--name": true,
	"--expect": true, "--description-hex": true, "--until": true, "--role": true, "--manual-below": true,
	"--id": true, "--options": true, "--url-type": true, "--url": true, "--fingerprint": true, "--repo-gpgcheck": true, "--catalog": true, "--group": true,
	"--license": true, "--lang": true}

func parse(argv []string) (opts, error) {
	o := opts{since: time.Hour, config: config.DefaultPath, kv: map[string]string{}}
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		val := func() (string, error) {
			if k, v, ok := strings.Cut(a, "="); ok && strings.HasPrefix(k, "--") {
				return v, nil
			}
			if i+1 >= len(argv) {
				return "", fmt.Errorf("%s needs a value", a)
			}
			i++
			return argv[i], nil
		}
		if a == "--" {
			// Everything after -- is the request, even words that start
			// with a dash.
			o.args = append(o.args, argv[i+1:]...)
			break
		}
		name, _, _ := strings.Cut(a, "=")
		var err error
		var v string
		switch name {
		case "--json":
			o.json = true
		case "--apply":
			o.apply = true
		case "--gate":
			o.gate = true
		case "--yes", "-y":
			o.yes = true
		case "--all":
			o.all = true
		case "--verbose", "-v":
			o.verbose = true
		case "--plain":
			o.plain = true
		case "--dry-run":
			o.dryRun = true
		case "--force":
			o.force = true
		case "--since":
			if v, err = val(); err == nil {
				o.since, err = time.ParseDuration(v)
			}
		case "--confirm":
			o.confirm, err = val()
		case "--reason":
			o.reason, err = val()
		case "--before":
			o.before, err = val()
		case "--config":
			o.config, err = val()
		case "--kind":
			o.kind, err = val()
		case "--email":
			o.email, err = val()
		case "--include":
			o.include, err = val()
			o.includeSet = true
		case "--preview":
			o.preview = true
		case "--security":
			o.security = true
		case "--cached":
			o.cached = true
		case "--files":
			o.files = true
		case "--idle":
			o.idle = true
		case "--source":
			o.source, err = val()
		case "-h", "--help":
			o.args = append([]string{"help"}, o.args...)
		default:
			if valueOpts[name] {
				o.kv[name], err = val()
				break
			}
			if strings.HasPrefix(a, "-") && a != "-" {
				return o, fmt.Errorf("unknown option %s", a)
			}
			o.args = append(o.args, a)
		}
		if err != nil {
			return o, err
		}
	}
	return o, nil
}

// app is the wired-up CLI.
type app struct {
	o     opts
	cfg   config.Config
	env   *diag.Env
	store proposal.Store
	audit *audit.Log
	layer *decide.Layer
	out   io.Writer
	root  bool
	tty   bool // stdout is a terminal

	version string
	// saveErr: a proposal could not be stored (a read-only root, a full
	// disk). Never reported as stored; the command fails.
	saveErr error
}

// Main runs the CLI and returns the exit code.
func Main(argv []string, version string) int {
	o, err := parse(argv)
	if err != nil {
		fmt.Fprintln(os.Stderr, "basalt:", err)
		return 2
	}
	if len(o.args) == 0 || o.args[0] == "help" {
		fmt.Print(usage)
		return 0
	}
	if o.args[0] == "version" {
		fmt.Println("basalt", version)
		return 0
	}
	if o.args[0] == "answer" {
		// Before the configuration and the decision layer: an answer
		// needs neither, and the desktop asks on every request.
		return answerMain(o, os.Stdout)
	}
	cfg, err := config.Load(o.config)
	if err != nil {
		fmt.Fprintln(os.Stderr, "basalt:", err)
		return 2
	}
	a := &app{o: o, cfg: cfg, out: os.Stdout, root: os.Geteuid() == 0, version: version}
	if st, err := os.Stdout.Stat(); err == nil && st.Mode()&os.ModeCharDevice != 0 {
		a.tty = true
	}
	a.store = proposal.Store{Dir: cfg.StateDir + "/proposals"}
	a.audit = audit.New(cfg.AuditPath, "basalt")
	var logger decide.Logger
	if a.root {
		logger = a.audit
	}
	a.layer = decide.FromConfigFull(cfg.DecideConfig(), logger, cfg.Thresholds, cfg.DefaultThreshold)
	a.env = diag.Real(false, a.layer)
	a.env.HistoryPath = cfg.StateDir + "/disk-history.jsonl"

	ctx := context.Background()
	err = a.dispatch(ctx)
	if err == nil && a.saveErr != nil {
		err = fmt.Errorf("the proposal could not be stored: %v", a.saveErr)
	}
	if err != nil {
		if errors.Is(err, errNotSent) {
			return 1 // the reason was already shown
		}
		if errors.Is(err, apply.ErrCancelled) {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Fprintln(os.Stderr, "basalt:", err)
		return 1
	}
	return 0
}

// dispatch runs the command in a.o.args.
func (a *app) dispatch(ctx context.Context) error {
	switch a.o.args[0] {
	case "status":
		return a.status(ctx)
	case "why":
		return a.why(ctx)
	case "fix":
		return a.fix(ctx)
	case "snapshots", "snapshot":
		return a.snapshots(ctx)
	case "disk":
		return a.disk(ctx)
	case "pending":
		return a.pending()
	case "show":
		return a.show()
	case "apply":
		return a.applyCmd(ctx)
	case "submit":
		return a.submit()
	case "ignore":
		return a.ignore()
	case "confirm":
		return a.confirm(ctx)
	case "audit":
		return a.auditCmd()
	case "ask":
		return a.ask(ctx)
	case "feedback":
		return a.feedback(ctx)
	case "drivers":
		return a.drivers(ctx)
	case "updates", "update":
		return a.updates(ctx)
	case "channels", "channel":
		return a.channels(ctx)
	case "keyboard":
		return a.keyboard(ctx)
	case "fallback":
		return a.fallback(ctx)
	case "security":
		return a.security(ctx)
	case "__risk":
		return a.riskHelper()
	case "__source":
		return a.sourceHelper(ctx)
	case "__drivers":
		return a.driversHelper(ctx)
	case "__offline-finish":
		return a.offlineFinish(ctx)
	}
	return fmt.Errorf("unknown command %q (basalt help)", a.o.args[0])
}

func (a *app) printJSON(v any) error {
	enc := json.NewEncoder(a.out)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func (a *app) applier() *apply.Applier {
	st, _ := os.Stdin.Stat()
	interactive := st != nil && st.Mode()&os.ModeCharDevice != 0
	ap := &apply.Applier{Store: a.store, Audit: a.audit, Exec: runner.Exec{}, In: os.Stdin, Out: a.out,
		Interactive: interactive, Snapshots: true, Settle: 2 * time.Second,
		// What the person reads (the report, the prompt, the steps and
		// checks) in their language, and their word for yes; the audit
		// log stays English. The executor units run without a locale,
		// so they print English as before.
		Tr: i18n.Local()}
	if a.root {
		// The approval gate, when installed: it decides (enforce) or is told
		// what was decided here (shadow mode); without it, nothing changes.
		ap.Gate = gatelink.Detect("requester")
		ap.StateDir = a.cfg.StateDir
		// After an update: the report drops what is installed now.
		ap.OnUpdated = func() { updates.Refresh(context.Background(), a.updatesSys(), time.Time{}) }
	}
	return ap
}

// storeErr is the error of the last keep ("could not be stored").
func (a *app) storeErr() error {
	if a.saveErr != nil {
		return fmt.Errorf("the proposal could not be stored: %v", a.saveErr)
	}
	return nil
}

// keep stores a proposal (root only), reusing an open one with the same
// key so repeated diagnoses do not pile up. Decisions are logged here.
func (a *app) keep(p *proposal.Proposal) *proposal.Proposal {
	if !a.root || len(p.Actions) == 0 {
		return p
	}
	if old := a.store.FindOpen(p.Key); old != nil {
		p.ID, p.Created, p.Seen = old.ID, old.Created, old.Seen+1
	}
	// Every snapshot rollback, delete and update undo, whatever diagnosis
	// or request made it, takes the one path (prepareSnapshots).
	if err := a.prepareProposal(context.Background(), p); err != nil {
		a.saveErr = err
		return p
	}
	for i := range p.Decisions {
		p.Decisions[i] = a.layer.Record(p.Decisions[i], "propose "+p.ID+" (cli)")
	}
	if err := a.store.Save(p); err != nil {
		a.saveErr = err
		return p
	}
	cmds, _ := p.Commands()
	_, _ = a.audit.Append("proposal", p.ID+" from cli: "+p.Title, map[string]any{"proposal": p.ID, "actions": p.Actions, "commands": cmds})
	return p
}

// present prints a proposal and, with --apply, runs the confirmation.
func (a *app) present(ctx context.Context, p *proposal.Proposal) error {
	if len(p.Actions) > 0 && !a.root {
		p.ID = "preview"
		a.render(ctx, p)
		fmt.Fprintln(a.out, "\n"+i18n.T("This is a preview. Run the same command with sudo to store the proposal and apply it."))
		return nil
	}
	if a.o.apply && len(p.Actions) > 0 {
		if a.o.yes {
			return errors.New("--apply asks interactively; for a non-interactive apply use `basalt apply ID --yes --confirm CODE` with the id and code printed by this command without --apply")
		}
		return a.applier().Apply(ctx, p, apply.Options{})
	}
	if !a.root || len(p.Actions) == 0 {
		// Not stored: render with a neutral id.
		if len(p.Actions) == 0 {
			p.ID = "report"
		}
	}
	a.render(ctx, p)
	return nil
}

func (a *app) status(ctx context.Context) error {
	ps, perr := a.store.List(proposal.Pending)
	s := a.env.GetStatus(ctx, len(ps))
	if perr != nil {
		s.SetPendingUnread(perr)
	}
	if a.o.json {
		return a.printJSON(statusLocalized(s))
	}
	n, err := audit.Verify(a.cfg.AuditPath)
	if err != nil && (os.IsNotExist(err) || os.IsPermission(err)) {
		n, err = -1, nil
	}
	writeStatus(a.out, s, n, err)
	return nil
}

// writeStatus prints the health summary in the reader's language
// (`basalt status`, the command bar's "system status"); auditN < 0: the
// audit log was not readable here. The problems are stored in English
// (the JSON and MCP answers keep them so) and translated as phrases.
func writeStatus(w io.Writer, s diag.Status, auditN int64, auditErr error) {
	tr := i18n.Local()
	if len(s.Problems) == 0 {
		fmt.Fprintln(w, i18n.T("Everything looks fine."))
	} else {
		fmt.Fprintf(w, i18n.N("%d thing needs your attention:", "%d things need your attention:", len(s.Problems))+"\n", len(s.Problems))
		for _, p := range s.Problems {
			fmt.Fprintln(w, "  - "+titles.Phrase(tr, p))
		}
	}
	fmt.Fprintln(w)
	// The rows are printed once all are known, so the values line up
	// whatever the length of the translated labels (counted in runes:
	// "Serviços" is 8 letters, 9 bytes).
	type statusRow struct{ label, value string }
	var rows []statusRow
	row := func(label, value string) { rows = append(rows, statusRow{label, value}) }
	defer func() {
		width := 11
		for _, r := range rows {
			width = max(width, utf8.RuneCountInString(r.label))
		}
		for _, r := range rows {
			fmt.Fprintf(w, "  %s%s %s\n", r.label, strings.Repeat(" ", width-utf8.RuneCountInString(r.label)), r.value)
		}
	}()
	row(i18n.T("System"), s.OS.String())
	selinux := s.SELinux
	if s.SELinux == "Enforcing" {
		selinux = fmt.Sprintf(i18n.T("%s (protecting the system)"), s.SELinux)
	}
	row("SELinux", orNoneT(selinux))
	// A part that could not be read here is said so, never shown as "none".
	notRead := i18n.T("could not be read here (sudo basalt status)")
	if s.Unknown(diag.PartFailedUnits) {
		row(i18n.T("Services"), notRead)
	} else if len(s.FailedUnits) == 0 {
		row(i18n.T("Services"), i18n.T("none failed"))
	} else {
		row(i18n.T("Services"), fmt.Sprintf(i18n.T("failed: %s"), strings.Join(s.FailedUnits, " ")))
	}
	if s.Unknown(diag.PartDenials) {
		row(i18n.T("Denials"), notRead)
	} else if s.Denials24h == 0 {
		row(i18n.T("Denials"), i18n.T("none in the last 24 hours"))
	} else {
		row(i18n.T("Denials"), fmt.Sprintf(i18n.T("%d in the last 24 hours"), s.Denials24h))
	}
	row(i18n.T("Disk /"), fmt.Sprintf(i18n.T("%.1f %% used, %s free"), s.DiskPct, diag.HumanBytes(int64(s.Disk.Free))))
	switch {
	case s.SnapshotsUnreadable:
		row(i18n.T("Snapshots"), i18n.T("only root can list them (sudo basalt status)"))
	case s.Snapshots == 0:
		row(i18n.T("Snapshots"), i18n.T("none"))
	default:
		row(i18n.T("Snapshots"), fmt.Sprintf(i18n.T("%d, newest %s"), s.Snapshots, s.LastSnapshot))
	}
	rb := s.RollbackState
	switch {
	case rb == "none":
		rb = i18n.T("none waiting")
	case rb == "unknown":
		rb = i18n.T("only root can check (sudo basalt status)")
	case strings.HasPrefix(rb, "pending"):
		rb = i18n.T("pending: reboot to use the rolled-back root")
	}
	row(i18n.T("Rollback"), rb)
	daemon := orNoneT(s.Daemon)
	switch s.Daemon {
	case "active":
		daemon = i18n.T("active")
	case "inactive":
		daemon = i18n.T("inactive")
	case "failed":
		daemon = i18n.T("failed")
	case "unknown":
		daemon = notRead
	}
	if s.Unknown(diag.PartPending) {
		row(i18n.T("Assistant"), fmt.Sprintf(i18n.T("background service %s, proposals readable by root only (sudo basalt pending)"), daemon))
	} else {
		row(i18n.T("Assistant"), fmt.Sprintf(i18n.N("background service %s, %d proposal waiting", "background service %s, %d proposals waiting", s.Pending), daemon, s.Pending))
	}
	switch {
	case auditErr != nil:
		row(i18n.T("Audit log"), fmt.Sprintf(i18n.T("CHAIN BROKEN: %v (basalt audit verify)"), auditErr))
	case auditN >= 0:
		row(i18n.T("Audit log"), fmt.Sprintf(i18n.N("%d record, chain intact", "%d records, chain intact", int(auditN)), auditN))
	}
}

// statusShown is basalt status --json: the English status (the machine
// reference, the same for MCP) and, when the reader's language translates
// them, problems_local in the order of problems, for the desktop.
type statusShown struct {
	diag.Status
	ProblemsLocal []string `json:"problems_local,omitempty"`
}

func statusLocalized(s diag.Status) statusShown {
	out := statusShown{Status: s}
	tr := i18n.Local()
	if tr.English() {
		return out
	}
	changed := false
	for _, p := range s.Problems {
		l := titles.Phrase(tr, p)
		changed = changed || l != p
		out.ProblemsLocal = append(out.ProblemsLocal, l)
	}
	if !changed {
		out.ProblemsLocal = nil
	}
	return out
}

// orNoneT is orNone in the reader's language.
func orNoneT(s string) string {
	if s == "" {
		return i18n.T("none")
	}
	return s
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

func (a *app) why(ctx context.Context) error {
	if len(a.o.args) < 2 {
		return errors.New("usage: basalt why UNIT")
	}
	rep, err := diag.WhyUnit(ctx, a.env, a.o.args[1])
	if err != nil {
		return err
	}
	if a.o.json {
		if err := a.printJSON(rep); err != nil {
			return err
		}
		return incomplete(rep.Errors)
	}
	p := a.keep(report.FromUnit("cli", rep))
	if err := a.present(ctx, p); err != nil {
		return err
	}
	return incomplete(rep.Errors)
}

// incomplete turns probe errors into the command's error: a diagnosis that
// could not query the SELinux policy is not a clean answer.
func incomplete(errs []string) error {
	if len(errs) == 0 {
		return nil
	}
	return fmt.Errorf("the diagnosis is incomplete: %s", strings.Join(errs, "; "))
}

func (a *app) fix(ctx context.Context) error {
	if len(a.o.args) < 2 || a.o.args[1] != "selinux" {
		return errors.New("usage: basalt fix selinux [--since 1h] [--apply]")
	}
	items := a.env.FixSELinux(ctx, time.Now().Add(-a.o.since))
	var errs []string
	for _, it := range items {
		errs = append(errs, it.Fix.Errors...)
	}
	if a.o.json {
		if err := a.printJSON(items); err != nil {
			return err
		}
		return incomplete(errs)
	}
	if len(items) == 0 {
		fmt.Fprintf(a.out, i18n.T("SELinux blocked nothing in the last %s. Nothing to do.")+"\n", humanIn(i18n.Local(), a.o.since))
		return nil
	}
	fmt.Fprintf(a.out, i18n.N("SELinux blocked %d kind of access in the last %s. Each one is explained below.",
		"SELinux blocked %d kinds of access in the last %s. Each one is explained below.", len(items))+"\n\n", len(items), humanIn(i18n.Local(), a.o.since))
	for _, it := range items {
		p := a.keep(report.FromSELinux("cli", it))
		if err := a.present(ctx, p); err != nil {
			return err
		}
		fmt.Fprintln(a.out)
	}
	return incomplete(errs)
}

// confirm checks a hint of the confined view as root (the snapshot exists,
// a restored copy passes the service's config checker, what a rollback
// changes) and stores it as a new proposal from the command line; the hint
// is closed as resolved. Proposals of older versions whose confined source
// carried a restore or a rollback as actions are confirmed the same way.
func (a *app) confirm(ctx context.Context) error {
	if len(a.o.args) < 2 {
		return errors.New("usage: basalt confirm ID")
	}
	if !a.root {
		return errors.New("confirming a hint needs the root view: run it with sudo")
	}
	p, err := a.store.Load(a.o.args[1])
	if err != nil {
		return err
	}
	if p.Status != proposal.Pending {
		return fmt.Errorf("proposal %s is %s", p.ID, p.Status)
	}
	hints := p.Hints
	if len(hints) == 0 && p.FromConfinedView() && action.AnyNeedsRootView(p.Actions) {
		hints = []action.Hint{{Actions: p.Actions, Reason: "proposed by " + p.Source + " before hints existed"}}
	}
	if len(hints) == 0 {
		return fmt.Errorf("proposal %s has no hint to confirm", p.ID)
	}
	unit := ""
	if p.Kind == "unit" {
		unit = p.Subject
	}
	var acts []action.Action
	var evidence []string
	review := false
	for _, h := range hints {
		ev, rv, err := a.env.ConfirmHint(ctx, unit, h.Actions)
		if err != nil {
			_, _ = a.audit.Append("refuse", "hint "+p.ID+" not confirmed: "+err.Error(), map[string]any{"proposal": p.ID, "hint": h})
			return fmt.Errorf("hint of %s not confirmed: %w", p.ID, err)
		}
		acts = append(acts, h.Actions...)
		evidence = append(evidence, ev...)
		review = review || rv
	}
	now := time.Now().UTC()
	q := &proposal.Proposal{ID: proposal.NewID(), Created: now, Updated: now, LastSeen: now, Seen: 1, Source: "cli",
		Kind: p.Kind, Subject: p.Subject, Key: p.Key, Title: p.Title, Actions: acts, Decisions: p.Decisions,
		Severity: p.Severity, Status: proposal.Pending, NeedsReview: p.NeedsReview || review,
		Report: p.Report + " Confirmed as root: " + hints[0].Reason + ".", Facts: confirmedFacts(p),
		Evidence: append(append([]string{}, p.Evidence...), evidence...),
		Extra:    map[string]string{"confirms": p.ID, "origin": p.Source}}
	if err := a.prepareProposal(ctx, q); err != nil {
		_, _ = a.audit.Append("refuse", "hint "+p.ID+" not confirmed: "+err.Error(), map[string]any{"proposal": p.ID})
		return fmt.Errorf("hint of %s not confirmed: %w", p.ID, err)
	}
	if err := a.store.Save(q); err != nil {
		return err
	}
	p.Status = proposal.Resolved
	if p.Extra == nil {
		p.Extra = map[string]string{}
	}
	p.Extra["confirmed_as"] = q.ID
	if err := a.store.Save(p); err != nil {
		return err
	}
	cmds, _ := q.Commands()
	_, _ = a.audit.Append("proposal", q.ID+" from cli: confirms the hint of "+p.ID+": "+q.Title,
		map[string]any{"proposal": q.ID, "confirms": p.ID, "actions": q.Actions, "commands": cmds, "evidence": evidence})
	fmt.Fprintf(a.out, i18n.T("Checked as root. The hint %s is closed and stored as proposal %s, which you can apply.")+"\n\n", p.ID, q.ID)
	return a.present(ctx, q)
}

func (a *app) disk(ctx context.Context) error {
	rep, err := a.env.Disk(ctx, a.cfg.Disk, 50)
	if err != nil {
		return err
	}
	if a.o.json {
		return a.printJSON(rep)
	}
	writeDisk(a.out, rep, a.o.verbose)
	p := report.FromDisk("cli", rep)
	if len(p.Actions) == 0 {
		p.ID = "report"
		a.render(ctx, p)
		return nil
	}
	return a.present(ctx, a.keep(p))
}

// writeDisk prints the measurements of a disk report.
func writeDisk(w io.Writer, rep *diag.DiskReport, verbose bool) {
	fmt.Fprintf(w, "Disk usage of /\n  %s used of %s (%.1f %%), %s free\n", diag.HumanBytes(int64(rep.FS.Total-rep.FS.Free)),
		diag.HumanBytes(int64(rep.FS.Total)), rep.UsedPct, diag.HumanBytes(int64(rep.FS.Free)))
	if b := rep.Btrfs; len(b) > 0 && verbose {
		fmt.Fprintf(w, "  btrfs: device %s, allocated %s, used %s, free (estimated) %s, data ratio %.2f\n",
			diag.HumanBytes(b["device_size"]), diag.HumanBytes(b["device_allocated"]), diag.HumanBytes(b["used"]),
			diag.HumanBytes(b["free_estimated"]), float64(b["data_ratio"])/100)
	}
	fmt.Fprintf(w, "  system journal %s, cached packages %s\n", diag.HumanBytes(rep.Journal), diag.HumanBytes(rep.PkgCache))
	if len(rep.Snapshots) > 0 {
		fmt.Fprintf(w, "  snapshots hold %s that nothing else uses; the largest:\n", diag.HumanBytes(rep.SnapshotTotal))
		for i, s := range rep.Snapshots {
			if i >= 5 && !verbose {
				break
			}
			fmt.Fprintf(w, "    %4d  %-10s %s  %s\n", s.Snapshot.Number, diag.HumanBytes(s.Exclusive), s.Snapshot.Date, s.Snapshot.Description)
		}
	}
	fmt.Fprintf(w, "  forecast: %s\n\n", forecastText(rep.Forecast))
}

func (a *app) snapshots(ctx context.Context) error {
	sub := "list"
	if len(a.o.args) > 1 {
		sub = a.o.args[1]
	}
	switch sub {
	case "page", "refresh":
		return a.snapshotsPage(ctx, sub == "refresh")
	case "changes":
		return a.snapshotsChanges(ctx)
	case "propose":
		return a.snapshotsPropose(ctx)
	case "guard":
		return a.snapshotsGuard(ctx)
	case "keep-booted":
		return a.snapshotsKeepBooted(ctx)
	case "measure":
		return a.snapshotsMeasure(ctx)
	case "keep-migrate":
		return a.snapshotsKeepMigrate(ctx)
	case "list":
		view := a.env.SnapshotsView(ctx)
		if view.Unread != "" {
			// Not "no snapshots": the list was not read.
			return errors.New("could not read the snapshots: " + view.Unread + " (sudo basalt snapshots)")
		}
		snaps := view.Snapshots
		if a.o.json {
			return a.printJSON(snaps)
		}
		if view.Source != "" {
			fmt.Fprintf(a.out, "From %s.\n", view.Source)
		}
		writeSnapshots(a.out, snaps, diag.OrphanPre(snaps, time.Now(), 10*time.Minute))
		return nil
	case "diff":
		if len(a.o.args) < 3 {
			return errors.New("usage: basalt snapshots diff A [B]")
		}
		if !a.root {
			return errors.New("comparing snapshots reads their package databases and files, which only root may: sudo basalt " + strings.Join(a.o.args, " "))
		}
		from, err := strconv.Atoi(a.o.args[2])
		if err != nil {
			return err
		}
		to := 0
		if len(a.o.args) > 3 {
			if to, err = strconv.Atoi(a.o.args[3]); err != nil {
				return err
			}
		}
		pd := a.env.DiffPackages(ctx, from, to)
		fd := a.env.DiffFiles(ctx, from, to)
		if a.o.json {
			return a.printJSON(map[string]any{"packages": pd, "files": fd})
		}
		name := func(n int) string {
			if n == 0 {
				return "now"
			}
			return "snapshot " + strconv.Itoa(n)
		}
		fmt.Fprintf(a.out, "What changed from %s to %s\n", name(from), name(to))
		if pd.Error != "" {
			fmt.Fprintf(a.out, "packages: %s\n", pd.Error)
		} else {
			fmt.Fprintf(a.out, "packages: %d added (+), %d removed (-), %d changed version (~); %d before, %d after\n",
				len(pd.Added), len(pd.Removed), len(pd.Changed), pd.FromSize, pd.ToSize)
			for _, l := range pd.Added {
				fmt.Fprintf(a.out, "  + %s\n", l)
			}
			for _, l := range pd.Removed {
				fmt.Fprintf(a.out, "  - %s\n", l)
			}
			for _, l := range pd.Changed {
				fmt.Fprintf(a.out, "  ~ %s\n", l)
			}
		}
		if fd.Skipped != "" {
			fmt.Fprintf(a.out, "files: %s\n", fd.Skipped)
		} else {
			fmt.Fprintf(a.out, "files: %d changed, by directory:\n", fd.Total)
			for top, n := range fd.ByTop {
				fmt.Fprintf(a.out, "  %-24s %d\n", top, n)
			}
			for _, l := range fd.Etc {
				fmt.Fprintf(a.out, "  %s\n", l)
			}
		}
		return nil
	case "rollback":
		n := 0
		why, before := "Requested from the command line.", ""
		if a.o.before != "" {
			pre, _ := a.env.FindApplySnapshots(ctx, a.o.before)
			if pre == 0 {
				return fmt.Errorf("no pre snapshot recorded for %s", a.o.before)
			}
			n = pre
			why = fmt.Sprintf("Undo %s: return the root to snapshot %d, taken just before it was applied.", a.o.before, pre)
			before = a.o.before
		} else if len(a.o.args) > 2 {
			var err error
			if n, err = strconv.Atoi(a.o.args[2]); err != nil {
				return err
			}
		} else {
			return errors.New("usage: basalt snapshots rollback N | --before PROPOSAL")
		}
		plan, err := a.env.PlanRollback(ctx, n)
		if err != nil {
			return err
		}
		if a.o.json {
			return a.printJSON(plan)
		}
		p := a.keep(report.FromRollback("cli", plan, why, before))
		if !a.root {
			return a.present(ctx, p)
		}
		if err := a.storeErr(); err != nil {
			return err
		}
		if a.o.yes && a.o.confirm == "" {
			// Non-interactive: store it and print the id and the code to
			// confirm with (`basalt apply ID --yes --confirm CODE`).
			a.render(ctx, p)
			return nil
		}
		if a.o.yes {
			return a.applier().Apply(ctx, p, apply.Options{Yes: true, Confirm: a.o.confirm})
		}
		return a.applier().Apply(ctx, p, apply.Options{})
	}
	return fmt.Errorf("unknown: basalt snapshots %s", sub)
}

func (a *app) pending() error {
	st := proposal.Pending
	if a.o.all {
		st = ""
	}
	ps, err := a.store.List(st)
	if err != nil {
		if errors.Is(err, fs.ErrPermission) {
			return errors.New("the proposals are readable by root only: sudo basalt pending (the desktop shows them without it)")
		}
		return err
	}
	if a.o.json {
		out := make([]shown, len(ps))
		for i, p := range ps {
			out[i] = localized(p)
		}
		return a.printJSON(out)
	}
	if len(ps) == 0 {
		if a.o.all {
			fmt.Fprintln(a.out, i18n.T("There are no proposals."))
		} else {
			fmt.Fprintln(a.out, i18n.T("Nothing is waiting for your decision."))
		}
		return nil
	}
	tr := i18n.Local()
	for _, p := range ps {
		fmt.Fprintln(a.out, report.LineIn(tr, p))
	}
	fmt.Fprintln(a.out, "\n"+i18n.T("[review]: the assistant is not sure, read it first. [hint]: confirm it as root first. [report]: nothing to apply."))
	fmt.Fprintln(a.out, i18n.T("Details: basalt show ID.   Then: sudo basalt apply ID, or sudo basalt ignore ID."))
	return nil
}

// shown is a proposal as pending --json and show --json print it: the
// stored proposal, whose text stays the English reference for machines,
// and, where the reader's language translates it, the same text in that
// language for the desktop to show: title_local (the title), report_local
// (what is wrong, why and what applying will do, written from the facts),
// status_local (the status word) and checks_local (what each check of
// the result proves, in the order of result.checks) with
// checks_output_local (what each check observed, when that is a known word
// such as "enabled").
type shown struct {
	*proposal.Proposal
	TitleLocal  string   `json:"title_local,omitempty"`
	ReportLocal string   `json:"report_local,omitempty"`
	StatusLocal string   `json:"status_local,omitempty"`
	ChecksLocal []string `json:"checks_local,omitempty"`
	// ChecksOutputLocal is result.checks[].output in the reader's
	// language, in the same order (a path or number stays as it is).
	ChecksOutputLocal []string `json:"checks_output_local,omitempty"`
}

func localized(p *proposal.Proposal) shown {
	tr := i18n.Local()
	s := shown{Proposal: p}
	if tr.English() {
		return s
	}
	if t := titles.In(tr, p.Title); t != p.Title {
		s.TitleLocal = t
	}
	if r := report.Prose(tr, p); r != "" && r != report.Prose(i18n.Tr{}, p) {
		s.ReportLocal = r
	}
	if w := report.StatusWord(tr, p.Status); w != p.Status {
		s.StatusLocal = w
	}
	if p.Result != nil {
		changed := false
		cs := make([]string, len(p.Result.Checks))
		for i, c := range p.Result.Checks {
			cs[i] = titles.Phrase(tr, c.What)
			changed = changed || cs[i] != c.What
		}
		if changed {
			s.ChecksLocal = cs
		}
		changed = false
		outs := make([]string, len(p.Result.Checks))
		for i, c := range p.Result.Checks {
			outs[i] = titles.Phrase(tr, c.Output)
			changed = changed || outs[i] != c.Output
		}
		if changed {
			s.ChecksOutputLocal = outs
		}
	}
	return s
}

func (a *app) load() (*proposal.Proposal, error) {
	if len(a.o.args) < 2 {
		return nil, fmt.Errorf("usage: basalt %s ID", a.o.args[0])
	}
	return a.store.Load(a.o.args[1])
}

func (a *app) show() error {
	p, err := a.load()
	if err != nil {
		return err
	}
	if a.o.json {
		return a.printJSON(localized(p))
	}
	a.render(context.Background(), p)
	if r := p.Result; r != nil {
		writeResult(a.out, i18n.Local(), r)
	}
	return nil
}

// writeResult prints the result of an apply: the verdict, then each
// command and each check (what a check proves in the reader's language;
// commands and their output as they are).
func writeResult(w io.Writer, tr i18n.Tr, r *proposal.Result) {
	verdict := tr.T("it worked and every check passed")
	if !r.OK {
		verdict = tr.T("it did NOT verify")
	}
	fmt.Fprintf(w, "\n"+tr.T("Applied on %s UTC: %s (snapshots %d before, %d after; audit record #%d)")+"\n",
		r.Time.Format("2006-01-02 15:04"), verdict, r.PreSnapshot, r.PostSnapshot, r.AuditSeq)
	line := func(s proposal.Step, what string) {
		fmt.Fprintf(w, "  [%s] %s %s\n", okMarkIn(tr, s.OK), what, strings.ReplaceAll(strings.TrimSpace(s.Output), "\n", " | "))
	}
	for _, s := range r.Steps {
		line(s, s.What)
	}
	for _, s := range r.Checks {
		line(s, titles.Phrase(tr, s.What))
	}
}

func (a *app) applyCmd(ctx context.Context) error {
	if a.o.gate {
		// The executor unit basalt-gate-exec@REQUEST.service: REQUEST is
		// the gate's request id; the decision is already made there.
		if !a.root || len(a.o.args) < 2 {
			return errors.New("usage (root, from basalt-gate-exec@.service): basalt apply REQUEST --gate")
		}
		ap := a.applier()
		defer ap.Gate.Close()
		return ap.Execute(ctx, a.o.args[1])
	}
	p, err := a.load()
	if err != nil {
		return err
	}
	return a.applier().Apply(ctx, p, apply.Options{Yes: a.o.yes, Confirm: a.o.confirm})
}

// submit queues a proposal in the approval gate (the desktop shell asks
// for it through its read helper before the person decides on the sheet).
func (a *app) submit() error {
	if !a.root {
		return errors.New("queueing a proposal needs root (the proposals are root's)")
	}
	p, err := a.load()
	if err != nil {
		return err
	}
	if err := p.Validate(); err != nil {
		return err
	}
	if p.Status != proposal.Pending && p.Status != proposal.Failed {
		return fmt.Errorf("proposal %s is %s", p.ID, p.Status)
	}
	if len(p.Actions) == 0 {
		return fmt.Errorf("proposal %s has no change to apply", p.ID)
	}
	l := gatelink.Detect("requester")
	defer l.Close()
	if l.Mode == gatelink.Absent {
		return errors.New("the approval gate is not running")
	}
	rep, err := l.Submit(p)
	if err != nil {
		return err
	}
	_, _ = a.audit.Append("propose", p.ID+" queued in the approval gate as "+rep.ID, map[string]any{"proposal": p.ID,
		"gate_id": rep.ID, "decision": rep.Decision, "by": rep.By})
	out := map[string]any{"proposal": p.ID, "id": rep.ID, "decision": rep.Decision, "class": rep.Class, "reason": rep.Reason,
		"by": rep.By, "enforced": l.Mode == gatelink.Enforce}
	if a.o.json {
		return a.printJSON(out)
	}
	fmt.Fprintf(a.out, "%s is request %s in the approval gate: %s (%s)\n", p.ID, rep.ID, rep.Decision, rep.Reason)
	return nil
}

func (a *app) ignore() error {
	if !a.root {
		return errors.New("ignoring a proposal needs root (it is recorded in the audit log)")
	}
	p, err := a.load()
	if err != nil {
		return err
	}
	why := a.o.reason
	if why == "" {
		why = "ignored by the administrator"
	}
	if err := a.applier().Ignore(p, why); err != nil {
		return err
	}
	fmt.Fprintf(a.out, i18n.T("%s is closed without changing anything (recorded in the audit log).")+"\n", p.ID)
	return nil
}

func (a *app) auditCmd() error {
	if len(a.o.args) > 1 && a.o.args[1] == "verify" {
		sum, err := audit.VerifyChain(a.cfg.AuditPath)
		if a.o.json {
			out := map[string]any{"summary": sum, "ok": err == nil}
			if err != nil {
				out["error"] = err.Error()
			}
			if perr := a.printJSON(out); perr != nil {
				return perr
			}
			if err != nil {
				return fmt.Errorf("audit chain broken after record %d: %w", sum.LastSeq, err)
			}
			return nil
		}
		if err != nil {
			return fmt.Errorf("audit chain broken after record %d: %w", sum.LastSeq, err)
		}
		fmt.Fprintf(a.out, "The audit log is intact: records %d to %d, %s, %s, nothing edited, removed or reordered (%s).\n",
			sum.FirstSeq, sum.LastSeq, plural(len(sum.Files), "file", "files"), plural(sum.Seals, "seal", "seals"), a.cfg.AuditPath)
		if sum.Truncated {
			fmt.Fprintf(a.out, "Note: the oldest file left continues from one that was removed, so records before %d cannot be checked.\n", sum.FirstSeq)
		}
		if sum.Unsealed {
			fmt.Fprintln(a.out, "Note: the current file ends with a seal, so a rotation did not finish. Finish it: sudo basalt audit rotate")
		}
		return nil
	}
	if len(a.o.args) > 1 && a.o.args[1] == "rotate" {
		return a.auditRotate()
	}
	n := 20
	if len(a.o.args) > 1 {
		if v, err := strconv.Atoi(a.o.args[1]); err == nil {
			n = v
		}
	}
	rs, err := audit.Tail(a.cfg.AuditPath, n)
	if err != nil {
		return err
	}
	if a.o.json {
		return a.printJSON(rs)
	}
	for _, r := range rs {
		who := r.Actor.Program
		if r.Actor.SudoUser != "" {
			who += " (" + r.Actor.SudoUser + ")"
		}
		fmt.Fprintf(a.out, "#%-4d %s %-22s %-9s %s\n", r.Seq, r.Time.Local().Format("2006-01-02 15:04:05"), who, r.Type, r.Text)
	}
	return nil
}

// auditRotate seals the audit log and starts the next file (root only:
// the files are append-only and immutable, see audit.Rotate).
func (a *app) auditRotate() error {
	if !a.root {
		return errors.New("rotating the audit log needs root")
	}
	minSize := a.cfg.AuditRotateSize
	if a.o.force {
		minSize = 0
	}
	res, err := a.audit.Rotate(audit.RotateOptions{MinSize: minSize, Attrs: true})
	if err != nil {
		return err
	}
	if a.o.json {
		return a.printJSON(res)
	}
	if !res.Rotated {
		fmt.Fprintf(a.out, "The audit log was not rotated: %s.\n", res.Reason)
		return nil
	}
	fmt.Fprintf(a.out, "The audit log is sealed at record %d and kept as %s; it continues at record %d in %s.\n",
		res.Seal.Seq, res.Sealed, res.Continue.Seq, a.cfg.AuditPath)
	return nil
}

func okMarkIn(tr i18n.Tr, ok bool) string {
	if ok {
		return tr.T("ok")
	}
	return tr.T("FAILED")
}

// human prints a duration the way people say it (1h, 30m, 24h).
func human(d time.Duration) string { return humanIn(i18n.Tr{}, d) }

func humanIn(tr i18n.Tr, d time.Duration) string {
	switch {
	case d%time.Hour == 0 && d >= time.Hour:
		n := int(d / time.Hour)
		return fmt.Sprintf(tr.N("%d hour", "%d hours", n), n)
	case d%time.Minute == 0 && d >= time.Minute:
		n := int(d / time.Minute)
		return fmt.Sprintf(tr.N("%d minute", "%d minutes", n), n)
	}
	return d.String()
}

func forecastText(f diag.Forecast) string {
	switch {
	case f.Samples < 2:
		return "not enough history yet to tell"
	case f.DaysToFull > 0:
		when := "within a day"
		if d := math.Round(f.DaysToFull); d >= 2 {
			when = fmt.Sprintf("in about %.0f days", d)
		} else if d == 1 {
			when = "in about a day"
		}
		return fmt.Sprintf("at the current rate, full %s (%d samples over %.1f hours)", when, f.Samples, f.SpanHours)
	}
	return fmt.Sprintf("not growing (%d samples over %.1f hours)", f.Samples, f.SpanHours)
}

// confirmedFacts are a confirmed hint's facts: no longer a hint.
func confirmedFacts(p *proposal.Proposal) *explain.Facts {
	if p.Facts == nil {
		return nil
	}
	f := *p.Facts
	f.Hint = false
	return &f
}

// writeSnapshots lists the root snapshots; o are the unfinished ones.
func writeSnapshots(w io.Writer, snaps []diag.Snapshot, o []diag.Snapshot) {
	if len(snaps) == 0 {
		fmt.Fprintln(w, "There are no snapshots of the system yet.")
		return
	}
	fmt.Fprintf(w, "%5s  %-19s  %-6s  %s\n", "#", "date (UTC)", "kind", "what it was taken for")
	for _, s := range snaps {
		kind := map[string]string{"single": "single", "pre": "before", "post": "after"}[s.Type]
		if kind == "" {
			kind = s.Type
		}
		desc := s.Description
		if s.Type == "post" && s.Pre > 0 {
			desc += " (pairs with " + strconv.Itoa(s.Pre) + ")"
		}
		if s.Userdata["basalt"] == "apply" {
			desc += "  [proposal " + s.Userdata["proposal"] + "]"
		}
		fmt.Fprintf(w, "%5d  %-19s  %-6s  %s\n", s.Number, s.Date, kind, desc)
	}
	if len(o) > 0 {
		var ns []string
		for _, s := range o {
			ns = append(ns, strconv.Itoa(s.Number))
		}
		fmt.Fprintf(w, "\nA package transaction did not finish: snapshot %s has no matching \"after\" snapshot.\n", strings.Join(ns, ", "))
	}
	fmt.Fprintln(w, "\nCompare one with now: basalt snapshots diff N.   Go back to one: sudo basalt snapshots rollback N")
}
