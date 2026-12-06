package drivers

import (
	"strings"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/sources"
)

// Page is the Additional drivers page in machine terms: one state, the
// reason when an install cannot work, what the person can do about it,
// and the facts the page's own sentences need (kernel versions, the
// channel). The desktop words every state in the person's language from
// these codes; the English notes of the recommendation stay the
// reference. Page is computed from the report, never from the system, so
// it is the same for `basalt drivers --json` and the desktop.
type Page struct {
	// State is one of the Page* constants.
	State string `json:"state"`
	// Reason: why an install cannot work now (Recommendation.Reason).
	Reason string `json:"reason,omitempty"`
	// Remedies: what the person can do, most useful first (Remedy*).
	Remedies []string `json:"remedies,omitempty"`
	// CanInstall: the Install button may show. False whenever State is not
	// PageReady, and while Secure Boot waits for the module CA (MOK).
	CanInstall bool `json:"can_install"`
	// MOK: the Basalt kernel module CA as the driver needs it: not-needed
	// (Secure Boot off, or no UEFI), enrolled, pending (waits for the
	// confirmation at the next start), needed (not enrolled).
	MOK string `json:"mok"`
	// TestingOffer: the stable channel is not published and the testing
	// channel has the driver: the page offers to turn that channel on,
	// with the consent Consent names.
	TestingOffer bool   `json:"testing_offer"`
	Consent      string `json:"consent,omitempty"`
	// InstallConsent: the install would come from the preview channel
	// (basalt-nonfree-testing). The page asks the person to agree to
	// preview builds of the NVIDIA driver and, only when they do, passes
	// this token with the install (basalt drivers install nvidia --consent
	// TOKEN): it is never inferred from the channels the system follows.
	InstallConsent string `json:"install_consent,omitempty"`
	// The facts the page's sentences need.
	Channel       string   `json:"channel,omitempty"`
	Kernel        string   `json:"kernel,omitempty"`
	ModuleKernels []string `json:"module_kernels,omitempty"`
	NewerKernels  []string `json:"newer_kernels,omitempty"`
	OlderKernel   string   `json:"older_kernel,omitempty"` // installed, has a module
	Follows       string   `json:"follows,omitempty"`
	Missing       []string `json:"missing,omitempty"`
	Detail        string   `json:"detail,omitempty"` // dnf's own words for a repository error
	HeldKernel    string   `json:"held_kernel,omitempty"`
	// After an install: the snapshot taken before it, and why the driver
	// fell back (FallbackKind is one of the Fallback* constants; the
	// reason basalt-nvidia recorded is FallbackDetail).
	Snapshot       string `json:"snapshot,omitempty"`
	FallbackKind   string `json:"fallback_kind,omitempty"`
	FallbackDetail string `json:"fallback_detail,omitempty"`
}

// Page states.
const (
	PageNone        = "none"        // no NVIDIA GPU: nothing to do
	PageUnsupported = "unsupported" // an NVIDIA GPU this driver does not cover (legacy, old, unknown)
	PageUnchecked   = "unchecked"   // the confined view without root's report
	PageUnavailable = "unavailable" // the driver fits, but an install cannot work now (Reason)
	PageReady       = "ready"       // the driver fits and can be installed
	PageRestart     = "restart"     // installed: the next start is its trial
	PageTrial       = "trial"       // this start is the trial; the check runs after the login screen
	PageActive      = "active"      // in use
	PageFallback    = "fallback"    // installed but switched off since a failed start
)

// Remedies.
const (
	RemedyWaitModule      = "wait-module"      // a new kernel gets its module once it is built and signed
	RemedyOlderKernel     = "older-kernel"     // start the older kernel that has a module, remove the newer ones
	RemedyRemoveNewer     = "remove-newer"     // remove the newer kernel, or wait for its module
	RemedyEnableTesting   = "enable-testing"   // turn basalt-nonfree-testing on (consent to preview builds)
	RemedyWaitPublish     = "wait-publish"     // the repository is not published yet
	RemedyCheckNetwork    = "check-network"    // the repository did not answer
	RemedyEnrollMOK       = "enroll-mok"       // Secure Boot needs the Basalt module CA first
	RemedyRestartForMOK   = "restart-for-mok"  // the CA waits for its confirmation at the next start
	RemedyRollback        = "rollback"         // return to the snapshot taken before the install
	RemedyRetry           = "retry"            // try the NVIDIA driver again at the next start
	RemedyReportPackaging = "report-packaging" // the channel lacks a package: a packaging problem
)

// Fallback kinds: why the NVIDIA driver did not start, from the reason
// basalt-nvidia recorded (its sentences, packages/nvidia/basalt-nvidia).
const (
	FallbackNoGPU     = "no-gpu"    // no NVIDIA GPU this driver supports was found
	FallbackSignature = "signature" // the kernel refused the module's signature (MOK)
	FallbackNoModule  = "no-module" // no module for the kernel that started
	FallbackMismatch  = "mismatch"  // the module does not match the installed driver
	FallbackHung      = "hung"      // the start with the driver did not finish
	FallbackCheck     = "check"     // loaded, but nvidia-smi or the display check failed
	FallbackOther     = "other"
)

// FallbackKindOf classifies basalt-nvidia's fallback reason.
func FallbackKindOf(reason string) string {
	r := strings.ToLower(reason)
	switch {
	case r == "":
		return ""
	case strings.Contains(r, "no nvidia gpu"):
		return FallbackNoGPU
	case strings.Contains(r, "signature"):
		return FallbackSignature
	case strings.Contains(r, "no nvidia module"):
		return FallbackNoModule
	case strings.Contains(r, "does not match"):
		return FallbackMismatch
	case strings.Contains(r, "did not finish"):
		return FallbackHung
	case strings.Contains(r, "nvidia-smi"), strings.Contains(r, "not loaded"), strings.Contains(r, "display"),
		strings.Contains(r, "login screen"), strings.Contains(r, "nvidia_drm"), strings.Contains(r, "mode setting"):
		return FallbackCheck
	}
	return FallbackOther
}

// mokState is the module CA as the driver needs it.
func mokState(sb SecureBoot) string {
	switch {
	case !sb.EFI || !sb.Enabled:
		return "not-needed"
	case sb.CAEnrolled:
		return "enrolled"
	case sb.CAPending:
		return "pending"
	}
	return "needed"
}

// PageOf maps a report to the page. bootID is this start's id
// (/proc/sys/kernel/random/boot_id, dashes or not): a trial recorded for
// this start is "trial", one not started yet is "restart".
func PageOf(r Report, bootID string) Page {
	rec, st := r.Recommendation, r.State
	pg := Page{MOK: mokState(r.SecureBoot), Kernel: rec.Kernel, Channel: rec.Channel, HeldKernel: st.HeldKernel, Snapshot: st.Snapshot}
	if st.Channel != nil && pg.Channel == "" {
		pg.Channel = st.Channel.ID
	}
	switch rec.Action {
	case "none":
		pg.State = PageNone
		return pg
	case "guided", "unsupported":
		pg.State = PageUnsupported
		return pg
	case "unknown":
		pg.State = PageUnsupported
		for _, b := range rec.Blockers {
			if b == NotCheckedHere {
				pg.State = PageUnchecked
			}
		}
		return pg
	case "unavailable":
		pg.State, pg.Reason = PageUnavailable, rec.Reason
		pageReason(&pg, st)
		return pg
	case "fallback":
		pg.State = PageFallback
		pg.FallbackDetail = st.Reason
		pg.FallbackKind = FallbackKindOf(st.Reason)
		if st.Snapshot != "" || st.Proposal != "" {
			pg.Remedies = append(pg.Remedies, RemedyRollback)
		}
		pg.Remedies = append(pg.Remedies, RemedyRetry)
		if pg.FallbackKind == FallbackSignature && pg.MOK == "needed" {
			pg.Remedies = append([]string{RemedyEnrollMOK}, pg.Remedies...)
		}
		return pg
	case "installed":
		switch {
		case st.Mode == "trial" && st.TrialBoot != "" && sameBoot(st.TrialBoot, bootID):
			pg.State = PageTrial
		case st.Mode == "trial":
			pg.State = PageRestart
		default:
			pg.State = PageActive
		}
		if st.Snapshot != "" || st.Proposal != "" {
			pg.Remedies = append(pg.Remedies, RemedyRollback)
		}
		return pg
	case "install":
		pg.State = PageReady
		switch pg.MOK {
		case "needed":
			pg.Remedies = []string{RemedyEnrollMOK}
		case "pending":
			// The install may go ahead: the module loads once the CA is
			// confirmed at the next start, which the install needs anyway.
			pg.Remedies = []string{RemedyRestartForMOK}
		}
		pg.CanInstall = len(rec.Blockers) == 0
		if st.Channel != nil && st.Channel.Testing {
			pg.InstallConsent = sources.TestingConsentToken
		}
		return pg
	}
	pg.State = PageUnsupported
	return pg
}

func sameBoot(a, b string) bool {
	norm := func(s string) string { return strings.ToLower(strings.ReplaceAll(strings.TrimSpace(s), "-", "")) }
	return norm(a) != "" && norm(a) == norm(b)
}

// pageReason fills in the facts and remedies of an unavailable install,
// the same cases Gate words in English.
func pageReason(pg *Page, st State) {
	rc := st.Repo
	if rc != nil {
		pg.Channel, pg.Detail, pg.ModuleKernels, pg.Follows = rc.Channel, rc.Detail, rc.ModuleKernels, rc.Follows
	}
	switch pg.Reason {
	case "no-definition":
		pg.Remedies = []string{RemedyWaitPublish}
	case "repo-not-published":
		if t := st.TestingRepo; t != nil && t.Status == RepoOK && t.Packages["nvidia-driver"] != "" && t.Packages["kmod-nvidia-open"] != "" {
			pg.TestingOffer, pg.Consent = true, sources.TestingConsentToken
			pg.Remedies = []string{RemedyEnableTesting, RemedyWaitPublish}
		} else {
			pg.Remedies = []string{RemedyWaitPublish}
		}
	case "repo-unreachable":
		pg.Remedies = []string{RemedyCheckNetwork}
	case "packages-missing":
		if rc != nil {
			for _, n := range []string{"nvidia-driver", "basalt-nvidia", "kmod-nvidia-open"} {
				if rc.Packages[n] == "" {
					pg.Missing = append(pg.Missing, n)
				}
			}
		}
		pg.Remedies = []string{RemedyReportPackaging}
	case "no-module":
		pg.Remedies = []string{RemedyWaitModule}
		if rc != nil {
			if alt := olderKernelWithModule(st, pg.Kernel); alt != "" {
				pg.OlderKernel = alt
				pg.NewerKernels = kernelsNewerThan(st.Kernels, alt)
				pg.Remedies = append(pg.Remedies, RemedyOlderKernel)
			}
		}
	case "kernel-newer":
		if rc != nil && rc.Follows != "" {
			pg.NewerKernels = kernelsNewerThan(st.Kernels, rc.Follows)
		}
		pg.Remedies = []string{RemedyWaitModule, RemedyRemoveNewer}
	}
}
