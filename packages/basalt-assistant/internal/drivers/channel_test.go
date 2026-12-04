package drivers

import (
	"context"
	"strings"
	"testing"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/action"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/runner"
)

// The state of a laptop installed from a testing image on 2026-12-03:
// basalt-testing on through the installer's override, basalt-nonfree-release
// installed, basalt-nonfree turned on by an earlier failed install, kernel
// 7.3.6 from Fedora's updates, and basalt-nonfree-testing with modules for
// older kernels only.
const nonfreeRepoFile = `[basalt-nonfree]
baseurl=$basalt_nonfree_url/$releasever/$basearch/
enabled=0
[basalt-nonfree-source]
baseurl=$basalt_nonfree_url/$releasever/source/
enabled=0
[basalt-nonfree-testing]
baseurl=$basalt_nonfree_testing_url/$releasever/$basearch/
enabled=0
`

func laptopFiles(testing bool) map[string]string {
	f := map[string]string{
		RepoFile:                                  nonfreeRepoFile,
		"etc/yum.repos.d/basalt.repo":             "[basalt]\nbaseurl=$basalt_repo_url/$releasever/$basearch/\n[basalt-testing]\nbaseurl=$basalt_testing_url/$releasever/$basearch/\nenabled=0\n",
		"etc/dnf/vars/basalt_nonfree_url":         "https://obpkg.org/basalt-nonfree\n",
		"etc/dnf/vars/basalt_nonfree_testing_url": "https://obpkg.org/basalt-nonfree-testing\n",
		"etc/os-release":                          "NAME=\"Basalt OS\"\nVERSION_ID=44.0\nPLATFORM_ID=\"platform:f44\"\n",
		RepoOverride + "/99-config_manager.repo":  "[basalt-nonfree]\nenabled=1\n",
	}
	if testing {
		f[RepoOverride+"/80-basalt-installer.repo"] = "# Written by the Basalt OS installer.\n[basalt-testing]\nenabled=1\n"
	}
	return f
}

const (
	k619  = "6.19.10-300.fc44.x86_64"
	k734  = "7.3.4-200.fc44.x86_64"
	k736  = "7.3.6-200.fc44.x86_64"
	k737  = "7.3.7-200.fc44.x86_64"
	rpmNF = "rpm -q --qf '%{NAME} %{VERSION}\n' nvidia-driver nvidia-driver-compute basalt-nonfree-release"
)

// laptop is the RTX 4060 laptop running kernel, with installed kernels.
func laptop(t *testing.T, testing bool, kernel string, installed ...string) Sys {
	t.Helper()
	s := fakeSys(t, []dev{intelIGPU, rtx4060Laptop}, laptopFiles(testing), map[string]runner.Result{
		rpmNF:        {Code: 1, Out: "package nvidia-driver is not installed\npackage nvidia-driver-compute is not installed\nbasalt-nonfree-release 1\n"},
		kernelsQuery: {Out: strings.Join(installed, "\n") + "\n"},
	})
	s.Kernel = func() string { return kernel }
	return s
}

// What the channel offers today: modules up to 7.3.4, which
// kmod-nvidia-open follows.
var publishedToday = runner.Result{Out: channelHas(k734, k619, "7.2.9-200.fc44.x86_64", "7.2.15-200.fc44.x86_64", k734)}

func TestChannelFollowsTheSystem(t *testing.T) {
	stable := PickChannel(laptop(t, false, k736, k736))
	if stable.ID != "basalt-nonfree" || stable.Testing || !stable.Defined || stable.URL != "https://obpkg.org/basalt-nonfree/44/x86_64/" {
		t.Errorf("stable system: %+v", stable)
	}
	tst := PickChannel(laptop(t, true, k736, k736))
	if tst.ID != "basalt-nonfree-testing" || !tst.Testing || tst.Why != "this system follows basalt-testing" ||
		tst.URL != "https://obpkg.org/basalt-nonfree-testing/44/x86_64/" {
		t.Errorf("testing system: %+v", tst)
	}
	// The testing channel turned on by hand wins too.
	files := laptopFiles(false)
	files[RepoOverride+"/99-config_manager.repo"] = "[basalt-nonfree-testing]\nenabled=1\n"
	s := fakeSys(t, []dev{rtx4060Laptop}, files, nil)
	if c := PickChannel(s); c.ID != "basalt-nonfree-testing" || c.Why != "basalt-nonfree-testing is on" {
		t.Errorf("nonfree-testing on: %+v", c)
	}
	// No definition installed: the default URL, and the check names the
	// repository with the release key itself.
	bare := fakeSys(t, []dev{rtx4060Laptop}, map[string]string{"etc/os-release": "VERSION_ID=44.0\n"}, nil)
	c := PickChannel(bare)
	if c.Defined || c.URL != "https://obpkg.org/basalt-nonfree/44/x86_64/" {
		t.Errorf("no definition: %+v", c)
	}
	argv := strings.Join(CheckArgv(c), " ")
	for _, w := range []string{"--repofrompath=basalt-nonfree,https://obpkg.org/basalt-nonfree/44/x86_64/", "--repo=basalt-nonfree",
		"basalt-nonfree.repo_gpgcheck=1", "gpgkey=file:///etc/pki/rpm-gpg/RPM-GPG-KEY-basalt", "basalt-nonfree.skip_if_unavailable=0"} {
		if !strings.Contains(argv, w) {
			t.Errorf("check lacks %q: %s", w, argv)
		}
	}
	if a := strings.Join(CheckArgv(tst), " "); strings.Contains(a, "repofrompath") || !strings.Contains(a, "--repo=basalt-nonfree-testing") {
		t.Errorf("defined channel: %s", a)
	}
}

// The three causes of the failed install each get their own plain
// message, and no proposal: the repository the install would turn on is
// not published, the channel has no module for the running kernel, and a
// channel without the driver at all.
func TestInstallRefusedWithTheReason(t *testing.T) {
	notFound := runner.Result{Code: 1, Out: "Updating and loading repositories:\n" +
		">>> Status code: 404 for https://obpkg.org/basalt-nonfree/44/x86_64/repodata/repomd.xml (IP: 2606:4700::1) - https://obpkg.org/basalt-nonfree/44/x86_64/repodata/repomd.xml\n" +
		">>> Usable URL not found\nFailed to download metadata for repo \"basalt-nonfree\"\n"}
	cases := []struct {
		name, reason, want string
		testing            bool
		res                runner.Result
		installed          []string
	}{
		{"stable channel not published", "repo-not-published", "basalt-nonfree: that repository is not published yet (https://obpkg.org/basalt-nonfree/44/x86_64/repodata/repomd.xml answers 404", false, notFound, []string{k736}},
		{"no module for the running kernel", "no-module", "No NVIDIA module for your kernel 7.3.6-200.fc44.x86_64 yet: basalt-nonfree-testing has the driver with modules for kernels 6.19.10-300.fc44.x86_64, 7.2.9-200.fc44.x86_64, 7.2.15-200.fc44.x86_64, 7.3.4-200.fc44.x86_64", true, publishedToday, []string{k736}},
		{"repository does not answer", "repo-unreachable", "did not answer (Curl error (6): Couldn't resolve host name", true,
			runner.Result{Code: 1, Out: ">>> Curl error (6): Couldn't resolve host name for https://obpkg.org/basalt-nonfree-testing/44/x86_64/repodata/repomd.xml\n"}, []string{k736}},
		{"driver missing in the channel", "packages-missing", "does not have nvidia-driver, basalt-nvidia", true,
			runner.Result{Out: "BASALT-PKG kmod-nvidia-open 595.104.02 7.3.6.200.1.fc44\nBASALT-PKG kmod-nvidia-open-" + k736 + " 595.104.02 1.fc44\n"}, []string{k736}},
		{"a newer kernel installed", "kernel-newer", "Kernel 7.3.6-200.fc44.x86_64 is installed and newer than the kernel the driver follows (7.3.4-200.fc44.x86_64)", true, publishedToday, []string{k734, k736}},
	}
	for _, c := range cases {
		running := k736
		if c.reason == "kernel-newer" {
			running = k734
		}
		s := laptop(t, c.testing, running, c.installed...)
		fakeChannel(s, c.res)
		r := Build(context.Background(), s, false)
		rec := r.Recommendation
		if rec.Action != "unavailable" || rec.Reason != c.reason || len(rec.Packages) != 0 || len(rec.Changes) != 0 {
			t.Errorf("%s: %+v", c.name, rec)
			continue
		}
		if !strings.Contains(strings.Join(rec.Notes, " "), c.want) {
			t.Errorf("%s: notes %q lack %q", c.name, rec.Notes, c.want)
		}
		_, err := InstallProposal(r, "cli", "", "")
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: proposal not refused with the reason: %v", c.name, err)
		}
	}
}

// basalt-nonfree is not published: when basalt-nonfree-testing has the
// driver, the person is told how to use it.
func TestStableNotPublishedPointsAtTesting(t *testing.T) {
	s := laptop(t, false, k736, k736)
	f := s.R.(*runner.Fake)
	f.Prefixes["dnf -y repoquery --repo=basalt-nonfree "] = runner.Result{Code: 1, Out: ">>> Status code: 404 for x\n"}
	f.Prefixes["dnf -y repoquery --repofrompath=basalt-nonfree-testing"] = runner.Result{Out: channelHas(k736, k736)}
	f.Prefixes["dnf -y repoquery --repo=basalt-nonfree-testing"] = runner.Result{Out: channelHas(k736, k736)}
	r := Build(context.Background(), s, false)
	notes := strings.Join(r.Recommendation.Notes, " ")
	if r.Recommendation.Reason != "repo-not-published" || r.State.TestingRepo == nil ||
		!strings.Contains(notes, "sudo basalt channels enable basalt-nonfree-testing --consent preview-builds-1") {
		t.Errorf("%+v %q", r.Recommendation, notes)
	}
}

// Once the module for the running kernel is published, the install from
// the testing channel is offered: it carries the channel and the consent,
// and its first step is the read-only check.
func TestInstallFromTestingChannel(t *testing.T) {
	s := laptop(t, true, k736, k736)
	fakeChannel(s, runner.Result{Out: channelHas(k736, k619, k734, k736, k737)})
	r := Build(context.Background(), s, false)
	rec := r.Recommendation
	if rec.Action != "install" || rec.Channel != "basalt-nonfree-testing" || rec.Reason != "" {
		t.Fatalf("%+v", rec)
	}
	if !strings.Contains(rec.Changes[0], "basalt-nonfree-testing channel is turned on, because this system follows basalt-testing") {
		t.Errorf("changes: %v", rec.Changes)
	}
	// Following basalt-testing is not consent to preview builds of the
	// driver: without the person's token the install is refused, and the
	// page asks for it.
	if _, err := InstallProposal(r, "cli", "", ""); err == nil || !strings.Contains(err.Error(), "consent") {
		t.Errorf("an install from the preview channel without consent: %v", err)
	}
	if pg := PageOf(r, ""); pg.InstallConsent != "preview-builds-1" || !pg.CanInstall {
		t.Errorf("page: %+v", pg)
	}
	p, err := InstallProposal(r, "cli", "", "preview-builds-1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(p.Evidence, "\n"), "consent to preview builds of the NVIDIA driver (preview-builds-1): sent with this request") {
		t.Errorf("evidence: %v", p.Evidence)
	}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	a := p.Actions[0]
	if a.Params["channel"] != "basalt-nonfree-testing" || a.Params["consent"] != "preview-builds-1" {
		t.Errorf("params %v", a.Params)
	}
	lines, _ := p.Commands()
	want := []string{"basalt __drivers check basalt-nonfree-testing 7.3.6-200.fc44.x86_64 display",
		"dnf -y install basalt-nonfree-release", "dnf config-manager setopt basalt-nonfree-testing.enabled=1",
		"dnf -y install nvidia-driver kmod-nvidia-open-7.3.6-200.fc44.x86_64", "basalt-nvidia arm"}
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Errorf("commands:\n%s", strings.Join(lines, "\n"))
	}
	ev := strings.Join(p.Evidence, "\n")
	if !strings.Contains(ev, "channel: basalt-nonfree-testing (this system follows basalt-testing)") || !strings.Contains(ev, "modules for kernels") {
		t.Errorf("evidence:\n%s", ev)
	}
	checks := a.Verify(p.Created)
	if checks[0].Want[0] != "basalt-nonfree-testing" {
		t.Errorf("verify: %+v", checks[0])
	}
}

// An older installed kernel with a module is offered as the way to use
// the driver before the running kernel's module is published.
func TestNoModuleOlderKernelPath(t *testing.T) {
	s := laptop(t, true, k736, k734, k736)
	fakeChannel(s, publishedToday)
	r := Build(context.Background(), s, false)
	notes := strings.Join(r.Recommendation.Notes, " ")
	if r.Recommendation.Reason != "no-module" || !strings.Contains(notes, "Kernel 7.3.4-200.fc44.x86_64, also installed, has a module") ||
		!strings.Contains(notes, "sudo dnf remove kernel-core-7.3.6-200.fc44.x86_64") {
		t.Errorf("%+v %q", r.Recommendation, notes)
	}
}

// An installed driver is never checked against the network.
func TestInstalledDriverNoCheck(t *testing.T) {
	s := laptop(t, true, k736, k736)
	s.R.(*runner.Fake).Answers[rpmNF] = runner.Result{Out: "nvidia-driver 595.104.02\nbasalt-nonfree-release 1\n"}
	r := Build(context.Background(), s, false)
	for _, q := range s.R.(*runner.Fake).Asked {
		if strings.Contains(q, "repoquery --repo") || strings.Contains(q, "kernel-core") {
			t.Errorf("asked %s", q)
		}
	}
	if r.Recommendation.Action != "installed" {
		t.Errorf("%+v", r.Recommendation)
	}
}

func TestDriverInstallChannelValidation(t *testing.T) {
	base := func() map[string]string {
		return map[string]string{"driver": "nvidia", "variant": "display", "kernel": k736, "license": action.NvidiaLicenseSHA256}
	}
	ok := []map[string]string{base(), base(), base()}
	ok[1]["channel"] = "basalt-nonfree"
	ok[2]["channel"], ok[2]["consent"] = "basalt-nonfree-testing", "preview-builds-1"
	for _, p := range ok {
		if err := (action.Action{Kind: action.DriverInstall, Params: p}).Validate(); err != nil {
			t.Errorf("%v: %v", p, err)
		}
	}
	bad := []map[string]string{base(), base(), base()}
	bad[0]["channel"] = "basalt-testing"
	bad[1]["channel"] = "basalt-nonfree-testing"
	bad[2]["channel"], bad[2]["consent"] = "basalt-nonfree", "preview-builds-1"
	for _, p := range bad {
		if err := (action.Action{Kind: action.DriverInstall, Params: p}).Validate(); err == nil {
			t.Errorf("%v accepted", p)
		}
	}
}

func TestKernelOrderAndFollower(t *testing.T) {
	order := []string{k619, "7.2.9-200.fc44.x86_64", "7.2.15-200.fc44.x86_64", k734, k736, "7.3.6-201.fc44.x86_64", k737, "7.10.1-100.fc44.x86_64"}
	for i := 0; i+1 < len(order); i++ {
		if KernelCompare(order[i], order[i+1]) >= 0 || KernelCompare(order[i+1], order[i]) <= 0 {
			t.Errorf("%s < %s", order[i], order[i+1])
		}
	}
	if KernelCompare(k736, k736) != 0 {
		t.Error("equal kernels")
	}
	for rel, want := range map[string]string{"7.3.6.200.1.fc44": k736, "6.19.10.300.1.fc44": k619, "7.2.8.200.12.fc44": "7.2.8-200.fc44.x86_64", "bogus": "", "1.fc44": ""} {
		if got := followedKernel(rel); got != want {
			t.Errorf("%s: %q, want %q", rel, got, want)
		}
	}
	rc := CheckChannel(context.Background(), &runner.Fake{Default: &publishedToday}, Channel{ID: "basalt-nonfree-testing"})
	if rc.Status != RepoOK || rc.Follows != k734 || len(rc.ModuleKernels) != 4 || rc.ModuleKernels[3] != k734 || rc.ModuleKernels[2] != "7.2.15-200.fc44.x86_64" {
		t.Errorf("%+v", rc)
	}
}
