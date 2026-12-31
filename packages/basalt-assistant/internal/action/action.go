// Package action is the closed set of changes the assistant can propose.
//
// A proposal never stores free-form commands that are executed later. It
// stores typed actions (kind + validated parameters); the exact commands are
// rebuilt from them by this package at preview time and at apply time, so a
// proposal file written by the confined daemon, by an MCP client or by hand
// can only ever express one of these changes, with parameters that pass the
// validators below.
package action

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/keymap"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/risks"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/runner"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/sources"
)

// Kinds of action.
const (
	SELinuxFcontext   = "selinux.fcontext"   // semanage fcontext -a + restorecon
	SELinuxRestorecon = "selinux.restorecon" // restorecon
	SELinuxPort       = "selinux.port"       // semanage port -a|-m
	SELinuxBoolean    = "selinux.boolean"    // setsebool -P
	UnitRestart       = "unit.restart"       // systemctl restart
	FileRestore       = "file.restore"       // copy one file back from a snapshot
	SnapshotRollback  = "snapshot.rollback"  // basalt-rollback N
	SnapshotDelete    = "snapshot.delete"    // snapper delete N
	SnapshotCreate    = "snapshot.create"    // snapper create: a snapshot taken by hand, with its description
	JournalVacuum     = "journal.vacuum"     // journalctl --vacuum-size
	DnfClean          = "dnf.clean"          // dnf clean packages
	DriverInstall     = "driver.install"     // a basalt-nonfree channel on, NVIDIA driver installed, trial boot armed
	UpdateCheck       = "update.check"       // dnf -y makecache --refresh, one repository at a time (look: run without a proposal)
	UpdateInstall     = "update.install"     // download, then install exactly the previewed updates
	UpdateRollback    = "update.rollback"    // basalt-rollback to the snapshot taken before an update
	RepoEnable        = "repo.enable"        // dnf config-manager setopt REPO.enabled=1
	RepoDisable       = "repo.disable"       // dnf config-manager setopt REPO.enabled=0
	SourceAdd         = "source.add"         // a new software source: its key becomes a trust root
	SourceRemove      = "source.remove"      // remove a source Basalt added
	KeyboardSystem    = "keyboard.system"    // localectl: the keyboard of the login screen, the console and new accounts
	AuditRun          = "audit.run"          // run the AI audit suite on this computer (installing it first when asked)
	RiskAccept        = "risk.accept"        // record that an administrator accepts a security risk (Security and Activity)
	RiskReview        = "risk.review"        // forget an accepted risk: it is shown as a warning again
	DesktopFallback   = "desktop.fallback"   // the display manager: GDM while GNOME is the fallback, greetd (Basalt) again
	DriverRemove      = "driver.remove"      // the NVIDIA driver and its modules removed, the basalt-nonfree channels off
	MOKEnroll         = "mok.enroll"         // queue the Basalt kernel module CA for shim's MOK list (confirmed at the console)
)

// ModuleCAFile is that certificate on the system.
var ModuleCAFile = "/usr/share/basalt/secureboot/basalt-module-ca.der"

// CertCN is the common name in openssl x509 -subject output ("" when none).
func CertCN(subject string) string {
	_, cn, ok := strings.Cut(subject, "CN")
	if !ok {
		return ""
	}
	cn = strings.TrimLeft(cn, " =")
	return strings.TrimSpace(strings.SplitN(cn, ",", 2)[0])
}

// MOKCheck is the check code of a mok.enroll hash: the first ten hex
// digits of its SHA-256. The desktop shows it next to the one-time
// password, the approval shows it as the check argument, and the desktop
// refuses to apply a proposal whose hash has another code, so a hash
// changed after the person wrote the password down cannot pass silently.
func MOKCheck(hash string) string {
	s := sha256.Sum256([]byte(hash))
	return hex.EncodeToString(s[:])[:10]
}

// ModuleCAName is the one certificate mok.enroll queues: the Basalt kernel
// module CA that basalt-security ships (docs/secure-boot.md).
const ModuleCAName = "basalt-module-ca"

// update.check, one repository at a time (internal/updates checkrun.go):
// reCheckRepo is a repository id it runs dnf with (the same rule as
// internal/updates ValidRepoID: no option, glob or separator), and dnf
// gives up on a server that sends nothing after CheckDNFTimeout seconds
// per try (dnf 5.4 tries a silent server four times: with its default of
// 30 seconds one repository took 120 s in the lab, six of them more than
// the unit's limit; with 20, 80 s), CheckDNFRetries retries for other
// failures.
var reCheckRepo = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,99}$`)

const (
	CheckDNFTimeout = 20
	CheckDNFRetries = 2
)

// UpdateCheckAllArgv is update.check over every enabled repository at
// once with skip_if_unavailable=0, leaving out the ids in exclude: the
// check's fallback when the list of repositories cannot be read.
func UpdateCheckAllArgv(exclude []string) []string {
	// "*.": a repository file's own skip_if_unavailable=True wins over the
	// global option; the glob sets it on every repository.
	argv := []string{"dnf", "-y", "makecache", "--refresh", "--setopt=*.skip_if_unavailable=0",
		"--setopt=timeout=" + strconv.Itoa(CheckDNFTimeout), "--setopt=retries=" + strconv.Itoa(CheckDNFRetries)}
	for _, id := range exclude {
		if reCheckRepo.MatchString(id) {
			argv = append(argv, "--disablerepo="+id)
		}
	}
	return argv
}

// reSHA512Crypt is a SHA-512 crypt hash with the default rounds, the form
// mokutil --hash-file reads: the one-time password itself is never stored.
var reSHA512Crypt = regexp.MustCompile(`^\$6\$[./0-9A-Za-z]{8,16}\$[./0-9A-Za-z]{86}$`)

// FallbackPaths are the files desktop.fallback checks (tests move them):
// GNOME's session and GDM's unit (both come with
// basalt-desktop-gnome-fallback), and the display-manager.service link
// systemctl enable writes.
var FallbackPaths = struct {
	GNOMESession   string
	GDMUnits       []string
	DisplayManager string
}{"/usr/share/wayland-sessions/gnome.desktop", []string{"/usr/lib/systemd/system/gdm.service", "/etc/systemd/system/gdm.service"},
	"/etc/systemd/system/display-manager.service"}

// FallbackInstalled reports whether GNOME and GDM are installed (the
// basalt-desktop-gnome-fallback package; no package query is needed, so
// the desktop's read helper may ask).
func FallbackInstalled() bool {
	if _, err := os.Stat(FallbackPaths.GNOMESession); err != nil {
		return false
	}
	for _, u := range FallbackPaths.GDMUnits {
		if _, err := os.Stat(u); err == nil {
			return true
		}
	}
	return false
}

// DisplayManager is the unit display-manager.service points at now
// ("greetd", "gdm"), "" when none is set.
func DisplayManager() string {
	t, err := os.Readlink(FallbackPaths.DisplayManager)
	if err != nil {
		return ""
	}
	return strings.TrimSuffix(path.Base(t), ".service")
}

// fallbackUnits are the display managers of each desktop.fallback target:
// the one turned on and the one turned off.
func fallbackUnits(target string) (on, off string) {
	if target == "gnome" {
		return "gdm", "greetd"
	}
	return "greetd", "gdm"
}

// AuditSuitePkg is the package of the AI audit suite, from the Basalt
// repositories (signed with the OpenBasalt release key).
const AuditSuitePkg = "basalt-audit-suite"

// AuditSuiteBin is the suite's entry point on Basalt OS.
var AuditSuiteBin = "/usr/bin/basalt-audit-suite"

// AuditDir keeps the results Security and Activity shows.
var AuditDir = "/var/lib/basalt-audit"

// reRun names one audit run: its start time.
var reRun = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}-[0-9]{6}$`)

// SourcePaths are the files the software source actions check (tests
// point them at a temporary directory).
var SourcePaths = sources.System

// MaxUpdatePackages bounds one update.install.
const MaxUpdatePackages = 1500

// NvidiaLicenseSHA256 is the SHA-256 of the NVIDIA Driver License Agreement
// that basalt-nonfree's driver ships (packages/nvidia/source.conf) and that
// the assistant shows before an install (internal/drivers). A
// driver.install carries it as the "license" parameter: the person was
// shown exactly this text.
const NvidiaLicenseSHA256 = "c692fb14ad4f499c6aee1b9e144e6905148c420e6225b17cb2937366c1e507ad"

// DriverChannel is the channel a driver.install takes the driver from.
func DriverChannel(p map[string]string) string {
	if p["channel"] == "" {
		return sources.ChanNonfree
	}
	return p["channel"]
}

// Driver variants of driver.install: the display stack and compute, or
// compute only (servers).
var driverPackages = map[string]string{"display": "nvidia-driver", "compute": "nvidia-driver-compute"}

// Action is one typed change.
type Action struct {
	Kind   string            `json:"kind"`
	Params map[string]string `json:"params"`
}

// NeedsRootView reports kinds whose safety rests on a snapshot the confined
// view cannot check: it sees snapshot metadata, not the file contents nor
// the package databases. From the confined daemon or the MCP server they
// are hints until the root command line confirms the snapshot
// (`basalt confirm ID`).
func NeedsRootView(kind string) bool {
	return kind == FileRestore || kind == SnapshotRollback || kind == UpdateRollback || kind == SnapshotDelete
}

// AnyNeedsRootView reports a list with such an action.
func AnyNeedsRootView(as []Action) bool {
	for _, a := range as {
		if NeedsRootView(a.Kind) {
			return true
		}
	}
	return false
}

// Hint is a change the confined view found plausible but may not propose:
// the actions (kept together, a restore and the restart that needs it) and
// why. `basalt confirm` checks it as root and turns it into a proposal.
type Hint struct {
	Actions []Action `json:"actions"`
	Reason  string   `json:"reason"`
}

// SnapshotDir is where snapper keeps the root snapshots.
var SnapshotDir = "/.snapshots"

var (
	// reUnit: never a leading "-", so a unit name is never read as an
	// option of the systemctl command it goes into ("-.mount" and
	// "-.slice" are never restarted).
	reUnit    = regexp.MustCompile(`^[A-Za-z0-9@_:\\][A-Za-z0-9@._:\\-]{0,199}\.(service|socket|timer|mount|path|target)$`)
	reType    = regexp.MustCompile(`^[a-z][a-z0-9_]{0,120}_t$`)
	reBoolean = regexp.MustCompile(`^[a-z][a-z0-9_]{0,120}$`)
	reSize    = regexp.MustCompile(`^[0-9]{1,6}[KMG]$`)
	rePathOK  = regexp.MustCompile(`^/[A-Za-z0-9._@+,:/ -]{1,1000}$`)
	reKernel  = regexp.MustCompile(`^[0-9][0-9A-Za-z._+-]{0,100}\.x86_64$`)
	// reNEVRA: name-[epoch:]version-release.arch, as dnf repoquery prints it.
	// The name starts with a letter, digit or "_": never read as an option
	// of the dnf command it goes into.
	reNEVRA  = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.+-]{0,199}-([0-9]{1,10}:)?[A-Za-z0-9._+~^]{1,100}-[A-Za-z0-9._+~^]{1,100}\.(x86_64|noarch|i686|aarch64)$`)
	reProp   = regexp.MustCompile(`^p-[0-9a-f]{6}$`)
	reDigest = regexp.MustCompile(`^[0-9a-f]{16}$`)
)

// UpdateDigest binds an update.install's package list: the first 16 hex
// digits of the SHA-256 of the list as stored.
func UpdateDigest(packages string) string {
	sum := sha256.Sum256([]byte(packages))
	return hex.EncodeToString(sum[:])[:16]
}

// corePrefixes are the packages that replace core parts of the running
// system: the kernel, systemd, dbus, glibc, the package manager itself,
// the SELinux policy, Basalt's session (shell, login screen, gate), Mesa
// and the session's compositor. An update that touches one of them is
// installed offline, at the next start, before the session runs.
var corePrefixes = []string{"kernel", "systemd", "dbus", "glibc", "dnf", "libdnf", "python3-dnf", "python3-libdnf", "rpm",
	"librepo", "libsolv", "selinux-policy", "basalt-shell", "basalt-greeter", "basalt-gate", "mesa", "sway", "niri",
	"quickshell", "wlroots", "greetd"}

// NEVRAName is the package name of name-[epoch:]version-release.arch.
func NEVRAName(nevra string) string {
	if i := strings.LastIndex(nevra, "."); i > 0 {
		nevra = nevra[:i]
	}
	parts := strings.Split(nevra, "-")
	if len(parts) < 3 {
		return nevra
	}
	return strings.Join(parts[:len(parts)-2], "-")
}

// IsCore reports a package whose update is installed offline.
func IsCore(name string) bool {
	for _, p := range corePrefixes {
		// Families whose names continue without a hyphen (swayfx, dnf5,
		// libdnf5, rpmlint) count as a whole.
		loose := p == "sway" || p == "kernel" || p == "rpm" || p == "dnf" || p == "libdnf"
		if name == p || strings.HasPrefix(name, p+"-") || loose && strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// CoreIn lists the core packages of an update.install's package list.
func CoreIn(packages string) []string {
	var out []string
	for _, n := range UpdatePackages(packages) {
		if name := NEVRAName(n); IsCore(name) {
			out = append(out, name)
		}
	}
	return out
}

// UpdatePackages splits an update.install's package list.
func UpdatePackages(packages string) []string { return strings.Fields(packages) }

// withoutEpoch is a NEVRA as rpm -q takes it.
func withoutEpoch(nevra string) string {
	if i := strings.LastIndex(nevra, ":"); i >= 0 {
		j := strings.LastIndex(nevra[:i], "-")
		if j >= 0 {
			return nevra[:j+1] + nevra[i+1:]
		}
	}
	return nevra
}

// repoParams checks a repo.enable or repo.disable: one of Basalt's
// toggleable channels, or a source Basalt added. basalt itself, Fedora's
// repositories and anything else are refused.
func repoParams(kind string, p map[string]string) error {
	repo := p["repo"]
	switch {
	case sources.Toggleable(repo):
	case sources.ReID.MatchString(repo) && !strings.HasPrefix(repo, "basalt") && sources.HasRecord(SourcePaths, repo):
	default:
		return fmt.Errorf("repository %q is not a channel or source that can be turned on or off here", repo)
	}
	if kind == RepoEnable && sources.Testing(repo) && p["consent"] != sources.TestingConsentToken {
		return fmt.Errorf("turning on %s needs the person's consent to preview builds (consent %q)", repo, sources.TestingConsentToken)
	}
	if kind == RepoDisable && p["consent"] != "" {
		return fmt.Errorf("repo.disable takes no consent")
	}
	switch p["definition"] {
	case "":
	case "install":
		if kind != RepoEnable || !strings.HasPrefix(repo, sources.ChanNonfree) {
			return fmt.Errorf("only a basalt-nonfree channel installs its definition")
		}
	default:
		return fmt.Errorf("definition %q", p["definition"])
	}
	return nil
}

func cleanPath(p string) (string, error) {
	if !rePathOK.MatchString(p) {
		return "", fmt.Errorf("path %q has characters outside the allowed set", p)
	}
	c := path.Clean(p)
	if c != p || strings.Contains(p, "/../") {
		return "", fmt.Errorf("path %q is not clean", p)
	}
	if c == "/" {
		return "", fmt.Errorf("refusing the root directory")
	}
	return c, nil
}

func snapNum(s string) (int, error) {
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 || n > 1000000 {
		return 0, fmt.Errorf("snapshot %q is not a snapshot number", s)
	}
	return n, nil
}

// FcontextSpec turns a directory into the regular expression semanage
// expects for "this directory and everything below it".
func FcontextSpec(dir string) string {
	return regexp.QuoteMeta(dir) + "(/.*)?"
}

// Validate checks parameters; Commands and Verify call it first.
func (a Action) Validate() error {
	p := a.Params
	switch a.Kind {
	case SELinuxFcontext:
		if _, err := cleanPath(p["path"]); err != nil {
			return err
		}
		if !reType.MatchString(p["type"]) {
			return fmt.Errorf("type %q is not an SELinux type", p["type"])
		}
	case SELinuxRestorecon:
		if _, err := cleanPath(p["path"]); err != nil {
			return err
		}
	case SELinuxPort:
		n, err := strconv.Atoi(p["port"])
		if err != nil || n < 1 || n > 65535 {
			return fmt.Errorf("port %q out of range", p["port"])
		}
		if p["proto"] != "tcp" && p["proto"] != "udp" && p["proto"] != "sctp" {
			return fmt.Errorf("protocol %q", p["proto"])
		}
		if !reType.MatchString(p["type"]) {
			return fmt.Errorf("type %q is not an SELinux type", p["type"])
		}
		if p["mode"] != "add" && p["mode"] != "modify" {
			return fmt.Errorf("mode %q", p["mode"])
		}
	case SELinuxBoolean:
		if !reBoolean.MatchString(p["name"]) {
			return fmt.Errorf("boolean %q", p["name"])
		}
		if p["value"] != "on" && p["value"] != "off" {
			return fmt.Errorf("boolean value %q", p["value"])
		}
	case UnitRestart:
		if !reUnit.MatchString(p["unit"]) {
			return fmt.Errorf("unit %q", p["unit"])
		}
	case FileRestore:
		c, err := cleanPath(p["path"])
		if err != nil {
			return err
		}
		if !strings.HasPrefix(c, "/etc/") {
			return fmt.Errorf("only files under /etc are restored from snapshots")
		}
		if _, err := snapNum(p["snapshot"]); err != nil {
			return err
		}
	case SnapshotRollback, SnapshotDelete:
		if _, err := snapNum(p["snapshot"]); err != nil {
			return err
		}
		if err := snapGuardParams(a.Kind, p); err != nil {
			return err
		}
	case SnapshotCreate:
		if err := CheckSnapshotDescription(p["description"]); err != nil {
			return err
		}
		if u := p["until"]; u != "" && !reUnix.MatchString(u) {
			return fmt.Errorf("until %q", u)
		}
	case JournalVacuum:
		if !reSize.MatchString(p["size"]) {
			return fmt.Errorf("size %q (use e.g. 200M)", p["size"])
		}
	case DnfClean:
	case DriverInstall:
		if p["driver"] != "nvidia" {
			return fmt.Errorf("driver %q (only nvidia)", p["driver"])
		}
		if _, ok := driverPackages[p["variant"]]; !ok {
			return fmt.Errorf("variant %q (display or compute)", p["variant"])
		}
		if !reKernel.MatchString(p["kernel"]) {
			return fmt.Errorf("kernel %q is not a kernel release", p["kernel"])
		}
		if p["license"] != NvidiaLicenseSHA256 {
			return fmt.Errorf("license %q is not the NVIDIA Driver License Agreement the assistant shows", p["license"])
		}
		// The channel the driver comes from: basalt-nonfree, or its
		// testing channel on a system that follows basalt-testing (the
		// person consented to preview builds there). A proposal stored
		// before channels existed has none and means basalt-nonfree.
		switch p["channel"] {
		case "", sources.ChanNonfree:
			if p["consent"] != "" {
				return fmt.Errorf("driver.install from basalt-nonfree takes no consent")
			}
		case sources.ChanNonfreeTesting:
			if p["consent"] != sources.TestingConsentToken {
				return fmt.Errorf("the NVIDIA driver from %s needs the person's consent to preview builds (consent %q)", p["channel"], sources.TestingConsentToken)
			}
		default:
			return fmt.Errorf("channel %q (basalt-nonfree or basalt-nonfree-testing)", p["channel"])
		}
	case DriverRemove:
		if p["driver"] != "nvidia" {
			return fmt.Errorf("driver %q (only nvidia)", p["driver"])
		}
		if _, ok := driverPackages[p["variant"]]; !ok {
			return fmt.Errorf("variant %q (display or compute)", p["variant"])
		}
	case MOKEnroll:
		if p["cert"] != ModuleCAName {
			return fmt.Errorf("certificate %q (only %s)", p["cert"], ModuleCAName)
		}
		if !reSHA512Crypt.MatchString(p["hash"]) {
			return errors.New("hash is not a SHA-512 crypt hash of a one-time password")
		}
		if c, ok := p["check"]; ok && c != MOKCheck(p["hash"]) {
			return errors.New("check is not the code of this hash")
		}
	case UpdateCheck:
		// One repository at a time (repo=ID), or every enabled one.
		if r, ok := p["repo"]; ok && !reCheckRepo.MatchString(r) {
			return fmt.Errorf("repo %q is not a repository id", r)
		}
	case UpdateInstall:
		if p["scope"] != "all" && p["scope"] != "security" {
			return fmt.Errorf("scope %q (all or security)", p["scope"])
		}
		pk := UpdatePackages(p["packages"])
		if len(pk) == 0 || len(pk) > MaxUpdatePackages {
			return fmt.Errorf("an update needs 1 to %d packages, not %d", MaxUpdatePackages, len(pk))
		}
		if strings.Join(pk, " ") != p["packages"] {
			return fmt.Errorf("the package list is not in its canonical form")
		}
		seen := map[string]bool{}
		for _, n := range pk {
			if !reNEVRA.MatchString(n) {
				return fmt.Errorf("package %q is not name-version-release.arch", n)
			}
			if seen[n] {
				return fmt.Errorf("package %q twice", n)
			}
			seen[n] = true
		}
		if p["count"] != strconv.Itoa(len(pk)) {
			return fmt.Errorf("count %q does not match the %d packages", p["count"], len(pk))
		}
		if !reDigest.MatchString(p["digest"]) || p["digest"] != UpdateDigest(p["packages"]) {
			return fmt.Errorf("digest %q does not match the package list", p["digest"])
		}
		switch p["mode"] {
		case "offline":
		case "live":
			if core := CoreIn(p["packages"]); len(core) > 0 {
				return fmt.Errorf("the update replaces core packages (%s): it installs offline, at the next start", strings.Join(core, ", "))
			}
		default:
			return fmt.Errorf("mode %q (live or offline)", p["mode"])
		}
	case UpdateRollback:
		if _, err := snapNum(p["snapshot"]); err != nil {
			return err
		}
		if err := snapGuardParams(SnapshotRollback, p); err != nil {
			return err
		}
		if !reProp.MatchString(p["proposal"]) {
			return fmt.Errorf("proposal %q is not an update proposal id", p["proposal"])
		}
	case RepoEnable, RepoDisable:
		return repoParams(a.Kind, p)
	case SourceAdd:
		return sources.FromMap(p).Validate()
	case SourceRemove:
		if !sources.ReID.MatchString(p["id"]) || !sources.HasRecord(SourcePaths, p["id"]) {
			return fmt.Errorf("%q is not a source Basalt added", p["id"])
		}
	case KeyboardSystem:
		return keyboardParams(p)
	case DesktopFallback:
		if err := onlyParams(a.Kind, p, "target"); err != nil {
			return err
		}
		switch p["target"] {
		case "gnome":
			if !FallbackInstalled() {
				return errors.New("GNOME and its login screen (GDM) are not installed: install basalt-desktop-gnome-fallback first")
			}
		case "basalt":
		default:
			return fmt.Errorf("target %q is not gnome or basalt", p["target"])
		}
	case AuditRun:
		if !reRun.MatchString(p["run"]) {
			return fmt.Errorf("run %q is not a time like 2026-10-08-101500", p["run"])
		}
		if p["install"] != "yes" && p["install"] != "no" {
			return errors.New("install must be yes or no")
		}
		return onlyParams(a.Kind, p, "run", "install")
	case RiskAccept:
		if !risks.ValidItem(p["item"]) {
			return fmt.Errorf("%q is not a risk that can be accepted", p["item"])
		}
		if !risks.ValidUser(p["by"]) {
			return fmt.Errorf("%q is not an account name", p["by"])
		}
		return onlyParams(a.Kind, p, "item", "by")
	case RiskReview:
		if !risks.ValidItem(p["item"]) {
			return fmt.Errorf("%q is not a risk that can be accepted", p["item"])
		}
		return onlyParams(a.Kind, p, "item")
	default:
		return fmt.Errorf("unknown action kind %q", a.Kind)
	}
	return nil
}

// Commands rebuilds the exact commands for an action.
func (a Action) Commands() ([]runner.Command, error) {
	if err := a.Validate(); err != nil {
		return nil, err
	}
	p := a.Params
	switch a.Kind {
	case SELinuxFcontext:
		return []runner.Command{
			{Argv: []string{"semanage", "fcontext", "-a", "-t", p["type"], FcontextSpec(p["path"])},
				Description: "label " + p["path"] + " and everything below it " + p["type"] + " (persistent rule)"},
			{Argv: []string{"restorecon", "-Rv", p["path"]}, Description: "apply the rule to the existing files"},
		}, nil
	case SELinuxRestorecon:
		argv := []string{"restorecon", "-v", p["path"]}
		if p["recursive"] == "yes" {
			argv = []string{"restorecon", "-Rv", p["path"]}
		}
		return []runner.Command{{Argv: argv, Description: "reset the label of " + p["path"] + " to the policy default"}}, nil
	case SELinuxPort:
		flag := "-a"
		if p["mode"] == "modify" {
			flag = "-m"
		}
		return []runner.Command{{Argv: []string{"semanage", "port", flag, "-t", p["type"], "-p", p["proto"], p["port"]},
			Description: "label " + p["proto"] + " port " + p["port"] + " " + p["type"]}}, nil
	case SELinuxBoolean:
		return []runner.Command{{Argv: []string{"setsebool", "-P", p["name"], p["value"]},
			Description: "set the boolean " + p["name"] + " " + p["value"] + " (persistent)"}}, nil
	case UnitRestart:
		return []runner.Command{{Argv: []string{"systemctl", "restart", p["unit"]}, Description: "restart " + p["unit"]}}, nil
	case FileRestore:
		src := SnapshotDir + "/" + p["snapshot"] + "/snapshot" + p["path"]
		return []runner.Command{
			{Argv: []string{"cp", "--preserve=mode,ownership,timestamps", src, p["path"]},
				Description: "restore " + p["path"] + " from snapshot " + p["snapshot"]},
			{Argv: []string{"restorecon", "-v", p["path"]}, Description: "label the restored file"},
		}, nil
	case SnapshotRollback:
		argv := []string{"basalt-rollback", "--yes"}
		desc := "make snapshot " + p["snapshot"] + " the root at the next boot (data subvolumes untouched)"
		if p["kernel"] != "" {
			argv = append(argv, "--kernel", p["kernel"])
			desc += ", starting kernel " + p["kernel"]
		}
		if p["relabel"] != "" {
			argv = append(argv, "--relabel", p["relabel"])
		}
		return append(snapGuard(a.Kind, p), runner.Command{Argv: append(argv, p["snapshot"]), Description: desc, Step: "rollback"}), nil
	case SnapshotDelete:
		cmds := append(snapGuard(a.Kind, p), runner.Command{Argv: []string{"snapper", "-c", "root", "delete", p["snapshot"]},
			Description: "delete snapshot " + p["snapshot"] + " and free the space only it holds", Step: "delete"})
		if p["role"] == "driver" {
			// basalt-nvidia remembers this snapshot as the way back from the
			// driver: it forgets it, so nothing points at a missing snapshot.
			cmds = append(cmds, runner.Command{Argv: []string{"basalt-nvidia", "forget-snapshot", p["snapshot"]},
				Description: "the NVIDIA driver no longer offers a rollback to snapshot " + p["snapshot"], Step: "forget"})
		}
		return cmds, nil
	case SnapshotCreate:
		// No cleanup algorithm: snapper never deletes it on its own; the
		// person deletes it on the Snapshots page or with snapper.
		return append(snapGuard(a.Kind, p), runner.Command{Argv: []string{"snapper", "-c", "root", "create", "-t", "single", "--userdata", "basalt=manual",
			"-d", p["description"]}, Description: "take a snapshot of the system now: " + p["description"], Step: "create"}), nil
	case JournalVacuum:
		return []runner.Command{{Argv: []string{"journalctl", "--vacuum-size=" + p["size"]},
			Description: "shrink archived journal files to " + p["size"]}}, nil
	case DnfClean:
		return []runner.Command{{Argv: []string{"dnf", "clean", "packages"}, Description: "remove cached package files"}}, nil
	case DriverInstall:
		pkg := driverPackages[p["variant"]]
		ch := DriverChannel(p)
		return []runner.Command{
			// Read only: the channel answers and has every package the
			// install needs, for this kernel. It stops the apply with a
			// plain message before anything changes.
			{Argv: []string{"basalt", "__drivers", "check", ch, p["kernel"], p["variant"]},
				Description: "check that the " + ch + " repository answers and has " + pkg + " and the module for kernel " + p["kernel"] + " (nothing changes)", Step: "check"},
			{Argv: []string{"dnf", "-y", "install", "basalt-nonfree-release"},
				Description: "install the definition of the basalt-nonfree channels (they come off)", Step: "definition"},
			{Argv: []string{"dnf", "config-manager", "setopt", ch + ".enabled=1"},
				Description: "turn the " + ch + " repository on", Step: "channel"},
			// No --skip-unavailable: a package that is missing stops here,
			// with dnf's own message, instead of an install that did nothing.
			{Argv: []string{"dnf", "-y", "install", pkg, "kmod-nvidia-open-" + p["kernel"]},
				Description: "install " + pkg + " (NVIDIA's userspace, unmodified, and the signed open kernel modules; nouveau goes off) and the module for the running kernel " + p["kernel"], Step: "packages"},
			{Argv: []string{"basalt-nvidia", "arm"},
				Description: "make the next start a trial: it checks the driver and goes back to nouveau if it fails", Step: "arm"},
		}, nil
	case DriverRemove:
		pkg := driverPackages[p["variant"]]
		return []runner.Command{
			{Argv: []string{"dnf", "-y", "remove", pkg, "basalt-nvidia", "kmod-nvidia-open*"},
				Description: "remove " + pkg + ", basalt-nvidia and the NVIDIA kernel modules (nouveau is used again from the next start)", Step: "packages"},
			{Argv: []string{"dnf", "config-manager", "setopt", sources.ChanNonfree + ".enabled=0", sources.ChanNonfreeTesting + ".enabled=0"},
				Description: "turn the basalt-nonfree channels off", Step: "channels-off"},
		}, nil
	case MOKEnroll:
		// The hash, never the password: basalt-secureboot hands it to
		// mokutil --hash-file through a file under /run it removes again.
		return []runner.Command{
			{Argv: []string{"basalt-secureboot", "enroll-mok", "--yes", "--password-hash=" + p["hash"]},
				Description: "ask shim to enroll the Basalt kernel module CA at the next start: the MokManager screen asks to confirm it with the one-time password", Step: "queue"},
		}, nil
	case UpdateCheck:
		// -y: dnf keeps the keys that check repository metadata in a
		// keyring of its own and asks before it adds a key there; without
		// a terminal that question is answered no, the repository is
		// skipped (skip_if_unavailable) and dnf still exits 0. The keys it
		// adds come only from the repositories' gpgkey files on this
		// system (basalt-release's for the Basalt repositories).
		//
		// repo=ID: that repository alone, with skip_if_unavailable=0 for
		// this run, so that a repository dnf cannot verify or reach fails
		// the command instead of being left out with exit status 0 (the
		// check runs it for each enabled repository, internal/updates
		// check.go).
		// timeout and retries bound how long dnf waits on a server that
		// sends nothing (internal/updates checkrun.go).
		if r := p["repo"]; r != "" {
			return []runner.Command{{Argv: []string{"dnf", "-y", "makecache", "--refresh", "--repo=" + r, "--setopt=" + r + ".skip_if_unavailable=0",
				"--setopt=timeout=" + strconv.Itoa(CheckDNFTimeout), "--setopt=retries=" + strconv.Itoa(CheckDNFRetries)},
				Description: "download the newest list of packages of the " + r + " repository (nothing is installed)"}}, nil
		}
		return []runner.Command{{Argv: []string{"dnf", "-y", "makecache", "--refresh"},
			Description: "download the newest list of packages from every enabled repository (nothing is installed)"}}, nil
	case UpdateInstall:
		pk := UpdatePackages(p["packages"])
		what := p["count"] + " updates"
		if p["scope"] == "security" {
			what = p["count"] + " security updates"
		}
		if p["mode"] == "offline" {
			return []runner.Command{
				{Argv: append([]string{"dnf", "-y", "upgrade", "--offline"}, pk...),
					Description: "download " + what + " (checked against the repositories' signing keys) and prepare them to install at the next start"},
				{Argv: []string{"dnf", "-y", "offline", "reboot"}, AfterRecord: true,
					Description: "restart into them (after the desktop's countdown, or sudo basalt updates restart): they install before the desktop starts"},
			}, nil
		}
		return []runner.Command{
			{Argv: append([]string{"dnf", "-y", "upgrade", "--downloadonly"}, pk...),
				Description: "download " + what + " (checked against the repositories' signing keys)"},
			{Argv: append([]string{"dnf", "-y", "upgrade"}, pk...),
				Description: "install " + what + ", exactly the versions shown"},
		}, nil
	case UpdateRollback:
		argv := []string{"basalt-rollback", "--yes"}
		if p["kernel"] != "" {
			argv = append(argv, "--kernel", p["kernel"])
		}
		if p["relabel"] != "" {
			argv = append(argv, "--relabel", p["relabel"])
		}
		return append(snapGuard(a.Kind, p), runner.Command{Argv: append(argv, p["snapshot"]),
			Description: "undo the update " + p["proposal"] + ": make snapshot " + p["snapshot"] + ", taken just before it, the root at the next boot (your files untouched)",
			Step:        "rollback"}), nil
	case RepoEnable, RepoDisable:
		var out []runner.Command
		if p["definition"] == "install" {
			out = append(out,
				runner.Command{Argv: []string{"dnf", "-y", "install", sources.NonfreeReleasePkg},
					Description: "install the definition of the basalt-nonfree channels (they come off)", Step: "definition"},
				runner.Command{Argv: []string{"dnf", "-y", "upgrade", sources.NonfreeReleasePkg},
					Description: "bring that definition up to date (it gains the testing channel)", Step: "definition"})
		}
		val, verb := "1", "turn the "+p["repo"]+" channel on"
		if a.Kind == RepoDisable {
			val, verb = "0", "turn the "+p["repo"]+" channel off"
		}
		return append(out, runner.Command{Argv: []string{"dnf", "config-manager", "setopt", p["repo"] + ".enabled=" + val},
			Description: verb, Step: "channel"}), nil
	case SourceAdd:
		sp := sources.FromMap(p)
		return []runner.Command{{Argv: sp.Argv(),
			Description: "add the source " + sp.Name + " (" + sp.URL + "), trusting its signing key " + sources.Spaced(sp.Fingerprint) + " after checking it again"}}, nil
	case SourceRemove:
		return []runner.Command{{Argv: []string{"basalt", "__source", "remove", "--id", p["id"]},
			Description: "remove the source " + p["id"] + " (and its key, when no other repository of it is left)"}}, nil
	case DesktopFallback:
		on, off := fallbackUnits(p["target"])
		// The new display manager first: when enabling it fails, the
		// old one still starts. --force moves the display-manager.service
		// link the other display manager holds.
		return []runner.Command{
			{Argv: []string{"systemctl", "enable", "--force", on + ".service"}, Description: "make " + on + " the login screen from the next start"},
			{Argv: []string{"systemctl", "disable", off + ".service"}, Description: "turn off " + off + " as the login screen"},
		}, nil
	case KeyboardSystem:
		cs, _ := keymap.ParseLayouts(p["layouts"])
		layout, variant := keymap.XKBLists(cs)
		return []runner.Command{
			{Argv: []string{"localectl", "set-x11-keymap", "--no-convert", layout, p["model"], variant, p["options"]},
				Description: "make " + p["layouts"] + " the keyboard layouts of the login screen and of new accounts"},
			{Argv: []string{"localectl", "set-keymap", "--no-convert", p["keymap"]},
				Description: "use the keymap " + p["keymap"] + " in the text console"},
		}, nil
	case AuditRun:
		var out []runner.Command
		if p["install"] == "yes" {
			out = append(out, runner.Command{Argv: []string{"dnf", "-y", "install", AuditSuitePkg},
				Description: "install the AI audit suite (" + AuditSuitePkg + ") from the Basalt repositories, checked against their signing key"})
		}
		return append(out, runner.Command{Argv: []string{AuditSuiteBin, "run", "--out", AuditDir + "/" + p["run"]},
			Description: "run the AI audit suite on this computer, as its own unprivileged account, and keep the results in " + AuditDir + "/" + p["run"]}), nil
	case RiskAccept:
		return []runner.Command{{Argv: []string{"basalt", "__risk", "accept", p["item"], p["by"]},
			Description: "record that " + p["by"] + " accepts the risk of " + p["item"] + " on this computer (" + risks.DefaultPath + ")"}}, nil
	case RiskReview:
		return []runner.Command{{Argv: []string{"basalt", "__risk", "clear", p["item"]},
			Description: "forget the accepted risk of " + p["item"] + ": it shows as a warning again"}}, nil
	}
	return nil, fmt.Errorf("unknown action kind %q", a.Kind)
}

// Check is one verification step after an apply.
type Check struct {
	Description string   `json:"description"`
	Argv        []string `json:"argv,omitempty"`
	// Want: every string must appear in the output (empty: exit 0 is enough).
	Want []string `json:"want,omitempty"`
	// Absent: none of these may appear.
	Absent []string `json:"absent,omitempty"`
	// Func, when set, replaces Argv (checks that compare two outputs).
	Func func(ctx context.Context, r runner.Reader) (bool, string) `json:"-"`
}

// Run evaluates a check.
func (c Check) Run(ctx context.Context, r runner.Reader) (bool, string) {
	if c.Func != nil {
		return c.Func(ctx, r)
	}
	res := r.Read(ctx, c.Argv...)
	if res.Err != nil {
		return false, res.Err.Error()
	}
	if len(c.Want) == 0 && len(c.Absent) == 0 && res.Code != 0 {
		return false, fmt.Sprintf("exit %d: %s", res.Code, firstLine(res.Out))
	}
	for _, w := range c.Want {
		if !strings.Contains(res.Out, w) {
			return false, fmt.Sprintf("%q not in output: %s", w, firstLine(res.Out))
		}
	}
	for _, w := range c.Absent {
		if strings.Contains(res.Out, w) {
			return false, fmt.Sprintf("%q still in output", w)
		}
	}
	return true, firstLine(res.Out)
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// Verify returns the checks that prove an action worked. since is when the
// apply started (used to look for new denials).
func (a Action) Verify(since time.Time) []Check {
	if a.Validate() != nil {
		return nil
	}
	p := a.Params
	switch a.Kind {
	case SELinuxFcontext:
		return []Check{
			{Description: "the policy default for " + p["path"] + " is " + p["type"],
				Argv: []string{"matchpathcon", "-n", p["path"]}, Want: []string{":" + p["type"] + ":"}},
			{Description: p["path"] + " carries its default label",
				Argv: []string{"matchpathcon", "-V", p["path"]}, Want: []string{"verified"}},
		}
	case SELinuxRestorecon:
		return []Check{{Description: p["path"] + " carries its default label",
			Argv: []string{"matchpathcon", "-V", p["path"]}, Want: []string{"verified"}}}
	case SELinuxPort:
		return []Check{{Description: p["proto"] + " port " + p["port"] + " is " + p["type"],
			Func: func(ctx context.Context, r runner.Reader) (bool, string) {
				res := r.Read(ctx, "semanage", "port", "-l", "-C")
				for _, line := range strings.Split(res.Out, "\n") {
					f := strings.Fields(line)
					if len(f) >= 3 && f[0] == p["type"] && f[1] == p["proto"] && portListHas(strings.Join(f[2:], ""), p["port"]) {
						return true, strings.TrimSpace(line)
					}
				}
				return false, "no local port rule found"
			}}}
	case SELinuxBoolean:
		return []Check{{Description: p["name"] + " is " + p["value"],
			Argv: []string{"getsebool", p["name"]}, Want: []string{"--> " + p["value"]}}}
	case UnitRestart:
		return []Check{
			{Description: p["unit"] + " is active", Argv: []string{"systemctl", "is-active", p["unit"]}, Want: []string{"active"}, Absent: []string{"inactive", "failed", "activating"}},
			{Description: "no new SELinux denials since the change",
				Func: func(ctx context.Context, r runner.Reader) (bool, string) {
					res := r.Read(ctx, "journalctl", "--no-pager", "-o", "cat", "_TRANSPORT=audit",
						"--since", "@"+strconv.FormatInt(since.Unix(), 10))
					n := strings.Count(res.Out, "avc:  denied")
					return n == 0, fmt.Sprintf("%d denials", n)
				}},
		}
	case FileRestore:
		src := SnapshotDir + "/" + p["snapshot"] + "/snapshot" + p["path"]
		return []Check{{Description: p["path"] + " matches snapshot " + p["snapshot"], Argv: []string{"cmp", src, p["path"]}}}
	case SnapshotRollback:
		return []Check{{Description: "a rollback is pending: the next boot uses a copy of snapshot " + p["snapshot"],
			Func: func(ctx context.Context, r runner.Reader) (bool, string) {
				def := r.Read(ctx, "btrfs", "subvolume", "get-default", "/").Out
				root := strings.TrimSpace(r.Read(ctx, "btrfs", "inspect-internal", "rootid", "/").Out)
				f := strings.Fields(def)
				if len(f) >= 2 && f[1] != root {
					return true, "default subvolume " + strings.TrimSpace(def) + ", running root id " + root
				}
				return false, "default subvolume is still the running root"
			}}}
	case SnapshotCreate:
		return []Check{{Description: "a snapshot taken by hand is listed: " + p["description"],
			Func: func(ctx context.Context, r runner.Reader) (bool, string) {
				res := r.Read(ctx, "snapper", "--no-dbus", "--iso", "-c", "root", "--csvout", "list", "--columns", "number,date,userdata,description")
				if n, ok := NewManualSnapshot(res.Out, p["description"], since); ok {
					return true, "snapshot " + strconv.Itoa(n)
				}
				return false, "no snapshot with this description was taken by this request"
			}}}
	case SnapshotDelete:
		return []Check{{Description: "deleted subvolumes cleaned up (space released)", Argv: []string{"btrfs", "subvolume", "sync", "/"}},
			{Description: "snapshot " + p["snapshot"] + " is gone",
				Func: func(ctx context.Context, r runner.Reader) (bool, string) {
					res := r.Read(ctx, "test", "-e", SnapshotDir+"/"+p["snapshot"])
					return res.Code != 0, ""
				}}}
	case JournalVacuum:
		return []Check{{Description: "journal disk usage", Argv: []string{"journalctl", "--disk-usage"}}}
	case DnfClean:
		return []Check{{Description: "dnf cache cleaned", Argv: []string{"true"}}}
	case DriverInstall:
		pkg := driverPackages[p["variant"]]
		return []Check{
			{Description: "the " + DriverChannel(p) + " repository is on", Argv: []string{"dnf", "repo", "list", "--enabled"}, Want: []string{DriverChannel(p)}},
			{Description: pkg + " is installed", Argv: []string{"rpm", "-q", pkg}},
			{Description: "nouveau is off from the next start", Argv: []string{"modprobe", "-c"}, Want: []string{"blacklist nouveau"}},
			{Description: "an installed kernel has the signed NVIDIA module", Argv: []string{"basalt-nvidia", "status", "--json"}, Absent: []string{`"kernels_with_module":""`}},
			{Description: "the next start is a trial of the NVIDIA driver", Argv: []string{"basalt-nvidia", "status", "--json"}, Want: []string{`"mode":"trial"`}},
		}
	case DriverRemove:
		pkg := driverPackages[p["variant"]]
		return []Check{
			{Description: pkg + " is not installed", Func: func(ctx context.Context, r runner.Reader) (bool, string) {
				res := r.Read(ctx, "rpm", "-q", pkg, "basalt-nvidia")
				return res.Code != 0 && !strings.Contains(res.Out, pkg+"-") && !strings.Contains(res.Out, "basalt-nvidia-"), firstLine(res.Out)
			}},
			{Description: "nouveau is used again from the next start", Argv: []string{"modprobe", "-c"}, Absent: []string{"blacklist nouveau"}},
		}
	case MOKEnroll:
		return []Check{{Description: "the Basalt kernel module CA waits for its confirmation at the next start",
			Func: func(ctx context.Context, r runner.Reader) (bool, string) {
				cn := CertCN(r.Read(ctx, "openssl", "x509", "-inform", "DER", "-in", ModuleCAFile, "-noout", "-subject").Out)
				res := r.Read(ctx, "mokutil", "--list-new")
				if cn != "" && strings.Contains(res.Out, cn) {
					return true, cn
				}
				return false, firstLine(res.Out)
			}}}
	case UpdateCheck:
		return nil
	case UpdateInstall:
		if p["mode"] == "offline" {
			return []Check{{Description: "the updates wait for the next start",
				Argv: []string{"dnf", "offline", "status"}, Want: []string{"offline transaction was initiated"}}}
		}
		return a.InstalledChecks()
	}
	return a.verifyOther(since)
}

// InstalledChecks prove that an update.install's packages are installed
// (after a live install, or at the start after an offline one).
func (a Action) InstalledChecks() []Check {
	p := a.Params
	switch a.Kind {
	case UpdateInstall:
		pk := UpdatePackages(p["packages"])
		return []Check{{Description: "the " + p["count"] + " updates are installed",
			Func: func(ctx context.Context, r runner.Reader) (bool, string) {
				q := make([]string, len(pk))
				for i, n := range pk {
					q[i] = withoutEpoch(n)
				}
				res := r.Read(ctx, append([]string{"rpm", "-q"}, q...)...)
				missing := strings.Count(res.Out, "is not installed")
				if missing > 0 {
					return false, fmt.Sprintf("%d of %d not installed", missing, len(pk))
				}
				return res.Code == 0, fmt.Sprintf("%d installed", len(pk))
			}}}
	}
	return nil
}

func (a Action) verifyOther(since time.Time) []Check {
	p := a.Params
	switch a.Kind {
	case AuditRun:
		res := AuditDir + "/" + p["run"] + "/results.json"
		return []Check{{Description: "the audit wrote its results (" + res + ")", Argv: []string{"test", "-s", res}}}
	case RiskAccept, RiskReview:
		want := a.Kind == RiskAccept
		return []Check{{Description: fmt.Sprintf("the risk of %s is %s", p["item"], map[bool]string{true: "accepted", false: "no longer accepted"}[want]),
			Func: func(ctx context.Context, r runner.Reader) (bool, string) {
				f, err := risks.Load()
				if err != nil {
					return false, err.Error()
				}
				_, ok := f.Risks[p["item"]]
				return ok == want, risks.Path
			}}}
	case UpdateRollback:
		return Action{Kind: SnapshotRollback, Params: map[string]string{"snapshot": p["snapshot"]}}.Verify(since)
	case RepoEnable, RepoDisable:
		want := a.Kind == RepoEnable
		return []Check{{Description: fmt.Sprintf("the %s channel is %s", p["repo"], map[bool]string{true: "on", false: "off"}[want]),
			Func: func(ctx context.Context, r runner.Reader) (bool, string) {
				res := r.Read(ctx, "dnf", "repo", "list", "--enabled")
				on := false
				for _, line := range strings.Split(res.Out, "\n") {
					if f := strings.Fields(line); len(f) > 0 && f[0] == p["repo"] {
						on = true
					}
				}
				return on == want, map[bool]string{true: "enabled", false: "disabled"}[on]
			}}}
	case SourceAdd:
		sp := sources.FromMap(p)
		return []Check{{Description: "the source " + sp.ID + " is recorded with its key",
			Func: func(ctx context.Context, r runner.Reader) (bool, string) {
				return sources.HasRecord(SourcePaths, sp.ID), SourcePaths.RecordPath(sp.ID)
			}}}
	case DesktopFallback:
		on, off := fallbackUnits(p["target"])
		return []Check{{Description: "the login screen from the next start is " + on,
			Func: func(ctx context.Context, r runner.Reader) (bool, string) {
				dm := DisplayManager()
				return dm == on, dm
			}},
			{Description: off + " is off", Argv: []string{"systemctl", "is-enabled", off + ".service"},
				Want: []string{"disabled"}}}
	case KeyboardSystem:
		cs, _ := keymap.ParseLayouts(p["layouts"])
		layout, variant := keymap.XKBLists(cs)
		return []Check{{Description: "the system's keyboard is " + p["layouts"] + ", console keymap " + p["keymap"],
			Func: func(ctx context.Context, r runner.Reader) (bool, string) {
				cur := keymap.ReadCurrent()
				l, v := keymap.XKBLists(cur.Layouts)
				ok := l == layout && v == variant && cur.Console == p["keymap"] && strings.Join(cur.Options, ",") == p["options"]
				return ok, "X11 " + l + " (" + v + "), console " + cur.Console
			}}}
	case SourceRemove:
		id := p["id"]
		return []Check{{Description: "the source " + id + " is gone",
			Func: func(ctx context.Context, r runner.Reader) (bool, string) {
				_, err := os.Stat(SourcePaths.RepoPath(id))
				return !sources.HasRecord(SourcePaths, id) && os.IsNotExist(err), ""
			}}}
	}
	return nil
}

// keyboardParams checks a keyboard.system: layouts, variants and options
// the system's XKB registry lists, in their canonical form, a model name
// and a console keymap kbd has.
func keyboardParams(p map[string]string) error {
	for k := range p {
		switch k {
		case "layouts", "options", "model", "keymap":
		default:
			return fmt.Errorf("keyboard.system takes no %q", k)
		}
	}
	cs, err := keymap.ParseLayouts(p["layouts"])
	if err != nil {
		return err
	}
	if keymap.FormatLayouts(cs) != p["layouts"] {
		return fmt.Errorf("the layouts %q are not in their canonical form", p["layouts"])
	}
	opts, err := keymap.ParseOptions(p["options"])
	if err != nil {
		return err
	}
	if err := keymap.CheckModel(p["model"]); err != nil {
		return err
	}
	reg, err := keyboardRegistry()
	if err != nil {
		return err
	}
	if err := reg.Check(cs, opts); err != nil {
		return err
	}
	if !keymap.KeymapExists(p["keymap"]) {
		return fmt.Errorf("%q is not a console keymap of this system", p["keymap"])
	}
	return nil
}

// keyboardRegistry loads the XKB registry once per set of paths (tests
// change them).
var (
	kbdRegMu  sync.Mutex
	kbdRegKey string
	kbdReg    *keymap.Registry
	kbdRegErr error
)

func keyboardRegistry() (*keymap.Registry, error) {
	kbdRegMu.Lock()
	defer kbdRegMu.Unlock()
	key := strings.Join(keymap.RegistryPaths, "\x00")
	if kbdRegKey != key || (kbdReg == nil && kbdRegErr == nil) {
		kbdReg, kbdRegErr = keymap.LoadRegistry()
		kbdRegKey = key
	}
	return kbdReg, kbdRegErr
}

// portListHas reads "8080,8081-8090" style lists from semanage port -l.
func portListHas(list, port string) bool {
	n, _ := strconv.Atoi(port)
	for _, part := range strings.Split(list, ",") {
		if lo, hi, ok := strings.Cut(part, "-"); ok {
			l, _ := strconv.Atoi(lo)
			h, _ := strconv.Atoi(hi)
			if n >= l && n <= h {
				return true
			}
		} else if part == port {
			return true
		}
	}
	return false
}

// onlyParams refuses parameters a kind does not take.
func onlyParams(kind string, p map[string]string, names ...string) error {
	for k := range p {
		ok := false
		for _, n := range names {
			ok = ok || k == n
		}
		if !ok {
			return fmt.Errorf("%s takes no %q", kind, k)
		}
	}
	return nil
}

// Describe is a one-line summary of an action.
func (a Action) Describe() string {
	cmds, err := a.Commands()
	if err != nil {
		return a.Kind + " (invalid: " + err.Error() + ")"
	}
	// The guard step checks, it changes nothing: titles say the change.
	parts := make([]string, 0, len(cmds))
	for _, c := range cmds {
		if c.Step != "guard" {
			parts = append(parts, c.Description)
		}
	}
	return strings.Join(parts, "; ")
}

// CheckSnapshotDescription validates the description of a snapshot taken
// by hand (snapshot.create): letters, digits, spaces and common
// punctuation, 1 to 80 characters, not starting with a dash. It reaches
// snapper as one argument, never through a shell.
func CheckSnapshotDescription(d string) error {
	if !utf8.ValidString(d) || d == "" || strings.TrimSpace(d) != d {
		return errors.New("description: empty, not valid text, or starts or ends with a space")
	}
	if utf8.RuneCountInString(d) > 80 {
		return errors.New("description: longer than 80 characters")
	}
	if strings.HasPrefix(d, "-") {
		return errors.New("description: may not start with a dash")
	}
	for _, r := range d {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == ' ' || strings.ContainsRune(".,:;()'!?-_/+#&@", r) {
			continue
		}
		return fmt.Errorf("description: %q is not allowed", r)
	}
	return nil
}

// Parameters of snapshot.rollback and snapshot.delete as the Snapshots
// page stores them: id (the snapshot's identity, N@YYYYMMDDhhmmss@UUID:
// snapper reuses numbers), until (the proposal's expiry, Unix seconds),
// kernel (the kernel a rollback starts), relabel (a rollback across SELinux
// policies relabels the data volumes at the next start), role (the
// snapshot the update's undo or the NVIDIA driver's rollback needs).
var (
	reSnapID    = regexp.MustCompile(`^([1-9][0-9]{0,6})@[0-9]{14}@[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	reUnix      = regexp.MustCompile(`^[1-9][0-9]{9,11}$`)
	reKernelRel = regexp.MustCompile(`^[0-9][0-9A-Za-z._+-]{0,100}$`)
)

var reRelabel = regexp.MustCompile(`^/(var|srv)(/[A-Za-z0-9._+@-]+)*(:/(var|srv)(/[A-Za-z0-9._+@-]+)*)*$`)

func snapGuardParams(kind string, p map[string]string) error {
	if id := p["id"]; id != "" {
		m := reSnapID.FindStringSubmatch(id)
		if m == nil || m[1] != p["snapshot"] {
			return fmt.Errorf("snapshot identity %q does not name snapshot %s", id, p["snapshot"])
		}
	}
	if u := p["until"]; u != "" && !reUnix.MatchString(u) {
		return fmt.Errorf("until %q", u)
	}
	if kind == SnapshotRollback {
		if k := p["kernel"]; k != "" && !reKernelRel.MatchString(k) {
			return fmt.Errorf("kernel %q is not a kernel release", k)
		}
		if r := p["relabel"]; r != "" && (!reRelabel.MatchString(r) || strings.Contains(r, "..")) {
			return fmt.Errorf("relabel %q: data volumes under /var or /srv, separated by colons", r)
		}
	}
	if kind == SnapshotDelete {
		if r := p["role"]; r != "" && r != "undo" && r != "driver" && r != "unfinished" {
			return fmt.Errorf("role %q", r)
		}
	}
	return nil
}

// ManualLimit is how many snapshots taken by hand may exist at a time.
const ManualLimit = 10

// IdentityRequired are the kinds a stored proposal must name by identity
// and expiry: whatever made the proposal (Settings, the command line, a
// diagnosis, an MCP client through basalt confirm), they pass the guard.
func IdentityRequired(kind string) bool {
	return kind == SnapshotRollback || kind == SnapshotDelete || kind == UpdateRollback
}

// ErrNoIdentity: a rollback or delete stored without the snapshot's
// identity (an older version stored it): it is never applied.
var ErrNoIdentity = errors.New("stored without the snapshot's identity and expiry (by an older version): nothing was changed; ask again")

// snapGuard is the first step of every snapshot rollback, delete and
// update undo, and of a snapshot taken by hand: basalt snapshots guard
// checks, when the proposal is applied, that nothing changes the installed
// system (a package transaction, an update prepared for the next start),
// that the proposal has not expired, that the snapshot is still the one it
// names and still has the role it had (a delete), and that fewer than
// ManualLimit snapshots taken by hand exist (a create).
func snapGuard(kind string, p map[string]string) []runner.Command {
	argv := []string{"basalt", "snapshots", "guard", "--idle"}
	if p["until"] != "" {
		argv = append(argv, "--until", p["until"])
	}
	desc := ""
	switch kind {
	case SnapshotCreate:
		argv = append(argv, "--manual-below", strconv.Itoa(ManualLimit))
		desc = fmt.Sprintf("check that the request has not expired, fewer than %d snapshots taken by hand exist, and no package change is running", ManualLimit)
	case SnapshotDelete:
		role := p["role"]
		if role == "" {
			role = "none"
		}
		// A preview (not stored yet) has no identity: proposal.Validate
		// never stores or applies one without it.
		if p["id"] != "" {
			argv = append(argv, "--id", p["id"], "--role", role)
		}
		desc = "check that snapshot " + p["snapshot"] + " is still the one shown, with the same role, the request has not expired, and no package change is running"
	default:
		if p["id"] != "" {
			argv = append(argv, "--id", p["id"])
		}
		desc = "check that snapshot " + p["snapshot"] + " is still the one shown, the request has not expired, and no package change is running"
	}
	return []runner.Command{{Argv: argv, Description: desc, Step: "guard"}}
}

// NewManualSnapshot finds, in `snapper --csvout list --columns
// number,date,userdata,description`, the snapshot taken by hand with this
// description at or after since (snapper's dates are local time, to the
// second): an older one with the same description is not this request's.
func NewManualSnapshot(csv, desc string, since time.Time) (int, bool) {
	for _, l := range strings.Split(csv, "\n") {
		f := strings.SplitN(l, ",", 4)
		if len(f) < 4 || !strings.Contains(f[2], "basalt=manual") || strings.Trim(f[3], `"`) != desc {
			continue
		}
		n, err := strconv.Atoi(f[0])
		if err != nil {
			continue
		}
		t, err := parseSnapperDate(f[1])
		if err != nil || t.Before(since.Truncate(time.Second)) {
			continue
		}
		return n, true
	}
	return 0, false
}

func parseSnapperDate(s string) (time.Time, error) {
	s = strings.Trim(s, `"`)
	for _, layout := range []string{"2006-01-02 15:04:05", "Mon 02 Jan 2006 03:04:05 PM MST", "Mon Jan  2 15:04:05 2006", time.RFC3339} {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("date %q", s)
}

// StepKey names the step of a running apply whose description is what:
// "snapshot" and "checks" (the applier's own steps), or the Step of the
// action's command with that description: what the command is for, named
// where Commands builds it, never taken from its position (a guard step
// before a rollback does not shift the others). "" when unknown. The
// desktop words each key in the person's language and shows the English
// description otherwise.
func StepKey(a Action, what string) string {
	if what == "snapshot" || what == "checks" {
		return what
	}
	cmds, err := a.Commands()
	if err != nil {
		return ""
	}
	for _, c := range cmds {
		if c.Description == what {
			return c.Step
		}
	}
	return ""
}
