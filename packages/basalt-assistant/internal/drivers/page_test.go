package drivers

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/action"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/runner"
)

// Every reason an install cannot work gets its own page state, the facts
// the desktop's sentences need, what the person can do, and never an
// Install button.
func TestPageForEveryReason(t *testing.T) {
	notFound := runner.Result{Code: 1, Out: ">>> Status code: 404 for https://obpkg.org/basalt-nonfree/44/x86_64/repodata/repomd.xml\n"}
	cases := []struct {
		name, reason string
		testing      bool
		running      string
		installed    []string
		res          runner.Result
		remedies     []string
		check        func(Page) bool
	}{
		{"not published", "repo-not-published", false, k736, []string{k736}, notFound, []string{RemedyWaitPublish},
			func(p Page) bool { return p.Channel == "basalt-nonfree" && !p.TestingOffer }},
		{"not answering", "repo-unreachable", true, k736, []string{k736},
			runner.Result{Code: 1, Out: ">>> Curl error (6): Couldn't resolve host name for https://obpkg.org/basalt-nonfree-testing/44/x86_64/repodata/repomd.xml\n"},
			[]string{RemedyCheckNetwork}, func(p Page) bool { return strings.Contains(p.Detail, "Curl error (6)") }},
		{"packages missing", "packages-missing", true, k736, []string{k736},
			runner.Result{Out: "BASALT-PKG kmod-nvidia-open 595.104.02 7.3.6.200.1.fc44\nBASALT-PKG kmod-nvidia-open-" + k736 + " 595.104.02 1.fc44\n"},
			[]string{RemedyReportPackaging}, func(p Page) bool { return strings.Join(p.Missing, " ") == "nvidia-driver basalt-nvidia" }},
		{"no module", "no-module", true, k736, []string{k736}, publishedToday, []string{RemedyWaitModule},
			func(p Page) bool { return p.Kernel == k736 && len(p.ModuleKernels) == 4 && p.OlderKernel == "" }},
		{"no module, older kernel has one", "no-module", true, k736, []string{k734, k736}, publishedToday,
			[]string{RemedyWaitModule, RemedyOlderKernel},
			func(p Page) bool { return p.OlderKernel == k734 && strings.Join(p.NewerKernels, " ") == k736 }},
		{"newer kernel", "kernel-newer", true, k734, []string{k734, k736}, publishedToday, []string{RemedyWaitModule, RemedyRemoveNewer},
			func(p Page) bool { return p.Follows == k734 && strings.Join(p.NewerKernels, " ") == k736 }},
	}
	for _, c := range cases {
		s := laptop(t, c.testing, c.running, c.installed...)
		fakeChannel(s, c.res)
		r := Build(context.Background(), s, false)
		pg := r.Page
		if pg.State != PageUnavailable || pg.Reason != c.reason || pg.CanInstall {
			t.Errorf("%s: %+v", c.name, pg)
			continue
		}
		if strings.Join(pg.Remedies, ",") != strings.Join(c.remedies, ",") {
			t.Errorf("%s: remedies %v, want %v", c.name, pg.Remedies, c.remedies)
		}
		if !c.check(pg) {
			t.Errorf("%s: facts %+v", c.name, pg)
		}
	}
	// No definition at all: the repository is not published yet.
	r := Build(context.Background(), fakeSys(t, []dev{intelIGPU, rtx4060Laptop}, nil, map[string]runner.Result{repoquery: {Out: ""}}), false)
	if r.Page.State != PageUnavailable || r.Page.Reason != "no-definition" || r.Page.CanInstall || r.Page.Remedies[0] != RemedyWaitPublish {
		t.Errorf("no definition: %+v", r.Page)
	}
}

// basalt-nonfree is not published but basalt-nonfree-testing has the
// driver: the page offers that channel, with the consent the CLI needs.
func TestPageOffersTheTestingChannel(t *testing.T) {
	s := laptop(t, false, k736, k736)
	f := s.R.(*runner.Fake)
	f.Prefixes["dnf -y repoquery --repo=basalt-nonfree "] = runner.Result{Code: 1, Out: ">>> Status code: 404 for x\n"}
	f.Prefixes["dnf -y repoquery --repo=basalt-nonfree-testing"] = runner.Result{Out: channelHas(k736, k736)}
	pg := Build(context.Background(), s, false).Page
	if pg.State != PageUnavailable || pg.Reason != "repo-not-published" || !pg.TestingOffer || pg.Consent != "preview-builds-1" ||
		pg.Remedies[0] != RemedyEnableTesting || pg.CanInstall {
		t.Errorf("%+v", pg)
	}
}

func TestPageReadyAndSecureBoot(t *testing.T) {
	s := laptop(t, true, k736, k736)
	fakeChannel(s, runner.Result{Out: channelHas(k736, k736)})
	pg := Build(context.Background(), s, false).Page
	if pg.State != PageReady || !pg.CanInstall || pg.MOK != "not-needed" || len(pg.Remedies) != 0 || pg.Channel != "basalt-nonfree-testing" {
		t.Errorf("ready: %+v", pg)
	}
	sb := func(sb SecureBoot) Page {
		r := Report{Recommendation: Recommendation{Action: "install"}, SecureBoot: sb}
		if sb.Enabled && !sb.CAEnrolled && !sb.CAPending {
			r.Recommendation.Blockers = []string{"enroll"}
		}
		return PageOf(r, "")
	}
	if p := sb(SecureBoot{EFI: true, Enabled: true}); p.MOK != "needed" || p.CanInstall || p.Remedies[0] != RemedyEnrollMOK {
		t.Errorf("MOK needed: %+v", p)
	}
	if p := sb(SecureBoot{EFI: true, Enabled: true, CAPending: true}); p.MOK != "pending" || !p.CanInstall || p.Remedies[0] != RemedyRestartForMOK {
		t.Errorf("MOK pending: %+v", p)
	}
	if p := sb(SecureBoot{EFI: true, Enabled: true, CAEnrolled: true}); p.MOK != "enrolled" || !p.CanInstall {
		t.Errorf("MOK enrolled: %+v", p)
	}
	if p := sb(SecureBoot{EFI: true}); p.MOK != "not-needed" {
		t.Errorf("Secure Boot off: %+v", p)
	}
}

// After the install: waiting for the restart, the trial start itself,
// in use, fell back (and why).
func TestPageAfterInstall(t *testing.T) {
	boot := "6d0b1a7c-8e4f-4b2a-9c1d-2f3e4a5b6c7d"
	st := func(mode, trialBoot, reason string) Report {
		return Report{Recommendation: Recommendation{Action: map[bool]string{true: "fallback", false: "installed"}[mode == "fallback"]},
			State: State{Installed: "nvidia-driver", Mode: mode, TrialBoot: trialBoot, Reason: reason, Snapshot: "42", Proposal: "p-1a2b3c"}}
	}
	if p := PageOf(st("trial", "", ""), boot); p.State != PageRestart || p.Remedies[0] != RemedyRollback {
		t.Errorf("restart: %+v", p)
	}
	if p := PageOf(st("trial", strings.ReplaceAll(boot, "-", ""), ""), boot); p.State != PageTrial {
		t.Errorf("trial: %+v", p)
	}
	if p := PageOf(st("trial", "0000", ""), boot); p.State != PageRestart {
		t.Errorf("trial of another start: %+v", p)
	}
	if p := PageOf(st("active", "", ""), boot); p.State != PageActive || p.Snapshot != "42" {
		t.Errorf("active: %+v", p)
	}
	for reason, kind := range map[string]string{
		"no NVIDIA GPU that this driver supports was found":                                                                  FallbackNoGPU,
		"the kernel refused the signature of the NVIDIA module (is the Basalt module CA enrolled? basalt-secureboot status)": FallbackSignature,
		"no NVIDIA module for the running kernel 7.3.7-200.fc44.x86_64":                                                      FallbackNoModule,
		"the NVIDIA module for kernel x (1) does not match the installed driver (2)":                                         FallbackMismatch,
		"the previous start with the NVIDIA driver did not finish (it hung or was switched off)":                             FallbackHung,
		"nvidia-smi does not answer: timeout":                                                                                FallbackCheck,
		"something else":                                                                                                     FallbackOther,
	} {
		p := PageOf(st("fallback", "", reason), boot)
		if p.State != PageFallback || p.FallbackKind != kind || p.FallbackDetail != reason ||
			strings.Join(p.Remedies, ",") != RemedyRollback+","+RemedyRetry {
			t.Errorf("%s: %+v", reason, p)
		}
	}
	r := st("fallback", "", "the kernel refused the signature of the NVIDIA module")
	r.SecureBoot = SecureBoot{EFI: true, Enabled: true}
	if p := PageOf(r, boot); p.Remedies[0] != RemedyEnrollMOK {
		t.Errorf("signature refused, CA not enrolled: %+v", p)
	}
}

func TestPageWithoutDriver(t *testing.T) {
	for action, want := range map[string]string{"none": PageNone, "guided": PageUnsupported, "unsupported": PageUnsupported, "unknown": PageUnsupported} {
		if p := PageOf(Report{Recommendation: Recommendation{Action: action}}, ""); p.State != want || p.CanInstall {
			t.Errorf("%s: %+v", action, p)
		}
	}
	if p := PageOf(Report{Recommendation: Recommendation{Action: "unknown", Blockers: []string{NotCheckedHere}}}, ""); p.State != PageUnchecked {
		t.Errorf("confined: %+v", p)
	}
}

// The SHA-512 crypt hash matches crypt(3) (openssl passwd -6), which is
// what mokutil --hash-file reads.
func TestSHA512Crypt(t *testing.T) {
	for _, c := range []struct{ pw, salt, want string }{
		{"Hello world!", "saltstring", "$6$saltstring$svn8UoSVapNtMuq1ukKS4tPQd8iKwSMHWjl/O817G3uBnIFNjnQJuesI68u4OTLiBFdcbYEdFCoEOfaS35inz1"},
		{"48219037", "Ab3./xY9qwertyui", "$6$Ab3./xY9qwertyui$AJD.LgxEEoiNODtckYKmZ00ks3hplBSBeOnaMcNVzmzVfV7IGLn8YGrK.CUeWI/bHPSFEgiATa281LUmPGrX51"},
		{"1", "aa", "$6$aa$MIsV/tfoDMfIqYXGLP4hdkMuB8066pMnxHb5G8l2mXyYkfHAoaBqKwc4am7xR4c/yHzpGFq0ZB2lW7uDbefCB/"},
	} {
		if got := SHA512Crypt(c.pw, c.salt); got != c.want {
			t.Errorf("%q %q:\n got %s\nwant %s", c.pw, c.salt, got, c.want)
		}
	}
	otp, err := NewOTP()
	if err != nil || len(otp) != OTPDigits || strings.Trim(otp, "0123456789") != "" {
		t.Errorf("otp %q %v", otp, err)
	}
}

// The mok.enroll proposal carries the hash and never the password, which
// only the caller gets back.
func TestMOKProposal(t *testing.T) {
	r := Report{SecureBoot: SecureBoot{EFI: true, Enabled: true}}
	p, otp, err := MOKProposal(r, "cli")
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	a := p.Actions[0]
	if a.Kind != action.MOKEnroll || a.Params["cert"] != "basalt-module-ca" || !strings.HasPrefix(a.Params["hash"], "$6$") {
		t.Errorf("%+v", a)
	}
	salt := strings.Split(a.Params["hash"], "$")[2]
	if SHA512Crypt(otp, salt) != a.Params["hash"] {
		t.Error("the hash is not the hash of the password returned")
	}
	b, _ := json.Marshal(p)
	cmds, _ := p.Commands()
	if strings.Contains(string(b), otp) || strings.Contains(strings.Join(cmds, " "), otp) {
		t.Errorf("the one-time password is stored: %s", b)
	}
	if strings.Join(cmds, " ") != "basalt-secureboot enroll-mok --yes '--password-hash="+a.Params["hash"]+"'" {
		t.Errorf("commands %v", cmds)
	}
	if a.Params["check"] != action.MOKCheck(a.Params["hash"]) || len(a.Params["check"]) != 10 {
		t.Errorf("check code %q", a.Params["check"])
	}
	bad := action.Action{Kind: action.MOKEnroll, Params: map[string]string{"cert": a.Params["cert"], "hash": a.Params["hash"], "check": "0000000000"}}
	if bad.Validate() == nil {
		t.Error("a check code that is not the hash's was accepted")
	}
	if ev := LicenseEvidence("NVIDIA Driver License Agreement", LicenseSHA256(), "uid 1000 through pkexec"); strings.Contains(ev, "accepted it") ||
		!strings.Contains(ev, "uid 1000 through pkexec") || !strings.Contains(ev, "accepts it by approving") {
		t.Errorf("license evidence: %s", ev)
	}
	if q, _, _ := MOKProposal(r, "desktop"); !q.NeedsReview {
		t.Error("a proposal the command line did not make needs review")
	}
	for _, sb := range []SecureBoot{{}, {EFI: true}, {EFI: true, Enabled: true, CAEnrolled: true}} {
		if _, _, err := MOKProposal(Report{SecureBoot: sb}, "cli"); err == nil {
			t.Errorf("%+v: proposed", sb)
		}
	}
	// A pending enrollment may be replaced by a new password.
	if _, _, err := MOKProposal(Report{SecureBoot: SecureBoot{EFI: true, Enabled: true, CAPending: true}}, "cli"); err != nil {
		t.Error(err)
	}
}

func TestLicenseAccepted(t *testing.T) {
	if CheckAccepted("") != nil || CheckAccepted(LicenseSHA256()) != nil {
		t.Error("the Agreement's own hash refused")
	}
	if CheckAccepted(strings.Repeat("0", 64)) != ErrLicense {
		t.Error("another text accepted")
	}
}

func TestRemoveProposal(t *testing.T) {
	if _, err := RemoveProposal(Report{}, "cli"); err == nil {
		t.Error("removed nothing")
	}
	p, err := RemoveProposal(Report{State: State{Installed: "nvidia-driver", Version: "595.104.02", Mode: "fallback", Snapshot: "42"}}, "cli")
	if err != nil {
		t.Fatal(err)
	}
	cmds, _ := p.Commands()
	want := "dnf -y remove nvidia-driver basalt-nvidia 'kmod-nvidia-open*'\ndnf config-manager setopt basalt-nonfree.enabled=0 basalt-nonfree-testing.enabled=0"
	if strings.Join(cmds, "\n") != want || p.Title != "remove the NVIDIA driver 595.104.02" {
		t.Errorf("%s\n%s", p.Title, strings.Join(cmds, "\n"))
	}
	p, _ = RemoveProposal(Report{State: State{Installed: "nvidia-driver-compute", Version: "595.104.02"}}, "cli")
	if p.Actions[0].Params["variant"] != "compute" {
		t.Errorf("%+v", p.Actions[0])
	}
	p, _ = RemoveProposal(Report{State: State{Installed: "nvidia-driver", Version: "595.104.02", RemoveAlso: []string{"cuda-toolkit-13-0-1.x86_64"}}}, "cli")
	if !strings.Contains(strings.Join(p.Evidence, "\n"), "dnf also removes these installed packages, which need the driver: cuda-toolkit-13-0-1.x86_64") {
		t.Errorf("evidence %v", p.Evidence)
	}
}

// What a removal takes with it, from rpm's own dependency check.
func TestRemovalDependents(t *testing.T) {
	test := runner.Join([]string{"rpm", "-e", "--test", "nvidia-driver", "basalt-nvidia", "kmod-nvidia-open-7.3.6-200.fc44.x86_64"})
	f := &runner.Fake{Answers: map[string]runner.Result{
		runner.Join([]string{"rpm", "-qa", "--qf", "%{NAME}\n", "kmod-nvidia-open*"}): {Out: "kmod-nvidia-open-7.3.6-200.fc44.x86_64\n"},
		test: {Code: 1, Out: "error: Failed dependencies:\n" +
			"\tnvidia-driver is needed by (installed) basalt-nvidia-0.1.0-1.fc44.noarch\n" +
			"\tlibnvidia-ml.so.1()(64bit) is needed by (installed) nvtop-3.2.0-1.fc44.x86_64\n" +
			"\tlibcuda.so.1()(64bit) is needed by (installed) nvtop-3.2.0-1.fc44.x86_64\n"}},
		Default: &runner.Result{Code: 1}}
	deps, known := removalDependents(context.Background(), f, "nvidia-driver")
	if !known || strings.Join(deps, " ") != "nvtop-3.2.0-1.fc44.x86_64" {
		t.Errorf("%v %v", deps, known)
	}
	f.Answers[test] = runner.Result{}
	if deps, known := removalDependents(context.Background(), f, "nvidia-driver"); !known || len(deps) != 0 {
		t.Errorf("nothing else: %v %v", deps, known)
	}
	f.Answers[test] = runner.Result{Code: 1, Out: "error: can't create transaction lock"}
	if _, known := removalDependents(context.Background(), f, "nvidia-driver"); known {
		t.Error("an rpm error read as no dependents")
	}
}

func TestStepKeys(t *testing.T) {
	inst := action.Action{Kind: action.DriverInstall, Params: map[string]string{"driver": "nvidia", "variant": "display", "kernel": k736,
		"license": action.NvidiaLicenseSHA256, "channel": "basalt-nonfree-testing", "consent": "preview-builds-1"}}
	cmds, _ := inst.Commands()
	var keys []string
	for _, c := range cmds {
		keys = append(keys, action.StepKey(inst, c.Description))
	}
	if strings.Join(keys, ",") != "check,definition,channel,packages,arm" {
		t.Errorf("%v", keys)
	}
	if action.StepKey(inst, "snapshot") != "snapshot" || action.StepKey(inst, "checks") != "checks" || action.StepKey(inst, "other") != "" {
		t.Error("applier steps")
	}
}

// After the driver is removed, the state file basalt-nvidia leaves behind
// says nothing: the page offers the install again.
func TestRemovedDriverStateIgnored(t *testing.T) {
	s := laptop(t, true, k736, k736)
	fakeChannel(s, runner.Result{Out: channelHas(k736, k736)})
	if err := os.MkdirAll(filepath.Join(s.Root, filepath.Dir(StateFile)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.Root, StateFile), []byte("mode=fallback\nreason=no NVIDIA GPU that this driver supports was found\nsnapshot=6\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := Build(context.Background(), s, false)
	if r.State.Mode != "none" || r.State.Reason != "" || r.Page.State != PageReady {
		t.Errorf("%+v %+v", r.State, r.Page)
	}
}
