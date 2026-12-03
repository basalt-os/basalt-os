package drivers

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"unicode"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/runner"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/sources"
)

// Default base URLs of the basalt-nonfree channels, as basalt-nonfree-release
// ships them (/etc/dnf/vars); used when the definition is not installed yet.
var DefaultURLs = map[string]string{
	sources.ChanNonfree:        "https://obpkg.org/basalt-nonfree",
	sources.ChanNonfreeTesting: "https://obpkg.org/basalt-nonfree-testing",
}

// ReleaseKeyFile is the OpenBasalt release key basalt-release installs.
const ReleaseKeyFile = "/etc/pki/rpm-gpg/RPM-GPG-KEY-basalt"

// Channel is the basalt-nonfree channel a driver install uses on this
// system. It follows the system's own channel: a system that follows
// basalt-testing (turned on by the person, or by the installer of a
// testing image) gets the driver from basalt-nonfree-testing, where every
// new build of it is published first; any other system from
// basalt-nonfree.
type Channel struct {
	ID      string `json:"id"`
	Why     string `json:"why"`
	URL     string `json:"url"`     // the base URL of this release and architecture
	Defined bool   `json:"defined"` // basalt-nonfree-release defines it here
	// Testing: the person consented to preview builds (basalt-testing or
	// basalt-nonfree-testing is on), so driver.install carries the consent.
	Testing bool `json:"testing"`
}

// Repo check states.
const (
	RepoOK           = "ok"
	RepoNotPublished = "not-published" // the server answers 404 for the metadata
	RepoUnreachable  = "unreachable"   // network, DNS, TLS, a signature that does not verify
)

// RepoCheck is what the channel offers, read before anything changes.
type RepoCheck struct {
	Channel string `json:"channel"`
	URL     string `json:"url"`
	Status  string `json:"status"`
	Detail  string `json:"detail,omitempty"`
	// Packages: the driver packages the channel has (name -> version-release).
	Packages map[string]string `json:"packages,omitempty"`
	// ModuleKernels: kernels with a kmod-nvidia-open-<kernel> there.
	ModuleKernels []string `json:"module_kernels,omitempty"`
	// Follows: the kernel the newest kmod-nvidia-open follows; it holds
	// every newer kernel-core.
	Follows string `json:"follows,omitempty"`
}

// HasModule reports a module for the kernel in the channel.
func (c RepoCheck) HasModule(kernel string) bool {
	for _, k := range c.ModuleKernels {
		if k == kernel {
			return true
		}
	}
	return false
}

// sourcePaths are the dnf repository files under s.Root.
func (s Sys) sourcePaths() sources.Paths {
	j := func(p string) string { return filepath.Join(s.Root, p) }
	return sources.Paths{RepoDir: j(sources.System.RepoDir), OverrideDir: j(sources.System.OverrideDir),
		VendorOverrideDir: j(sources.System.VendorOverrideDir), VarsDir: j(sources.System.VarsDir)}
}

// PickChannel decides the basalt-nonfree channel from the repository files
// (and dnf's overrides, where the installer and config-manager write).
func PickChannel(s Sys) Channel {
	repos := sources.ReadRepos(s.sourcePaths())
	on := func(id string) bool { r, ok := repos[id]; return ok && r.Enabled() }
	switch {
	case on(sources.ChanNonfreeTesting):
		return ChannelFor(s, sources.ChanNonfreeTesting, "basalt-nonfree-testing is on")
	case on(sources.ChanTesting):
		return ChannelFor(s, sources.ChanNonfreeTesting, "this system follows basalt-testing")
	}
	return ChannelFor(s, sources.ChanNonfree, "this system follows the stable channels")
}

// ChannelFor is one basalt-nonfree channel with its URL on this system.
func ChannelFor(s Sys, id, why string) Channel {
	c := Channel{ID: id, Why: why, Testing: id == sources.ChanNonfreeTesting}
	base := DefaultURLs[id] + "/$releasever/$basearch/"
	if r, ok := sources.ReadRepos(s.sourcePaths())[id]; ok && r.Keys["baseurl"] != "" {
		c.Defined, base = true, r.Keys["baseurl"]
	}
	c.URL = s.expandVars(base)
	return c
}

// expandVars fills in dnf's variables: $releasever, $basearch and the
// files of /etc/dnf/vars (basalt_nonfree_url and the others).
func (s Sys) expandVars(u string) string {
	vars := map[string]string{"releasever": s.releasever(), "basearch": basearch()}
	files, _ := filepath.Glob(filepath.Join(s.Root, sources.System.VarsDir, "*"))
	for _, f := range files {
		rel, _ := filepath.Rel(s.Root, f)
		if v := s.read(rel); v != "" {
			vars[filepath.Base(f)] = strings.SplitN(v, "\n", 2)[0]
		}
	}
	names := make([]string, 0, len(vars))
	for n := range vars {
		names = append(names, n)
	}
	// Longest first: $basalt_nonfree_testing_url before $basalt_nonfree_url.
	sort.Slice(names, func(i, j int) bool { return len(names[i]) > len(names[j]) })
	for _, n := range names {
		u = strings.ReplaceAll(u, "${"+n+"}", vars[n])
		u = strings.ReplaceAll(u, "$"+n, vars[n])
	}
	return u
}

// releasever is the Fedora release: PLATFORM_ID of os-release
// ("platform:f44"), else the major number of VERSION_ID.
func (s Sys) releasever() string {
	kv := keyValues(s.read("etc/os-release"))
	if p := strings.Trim(kv["PLATFORM_ID"], `"`); strings.HasPrefix(p, "platform:f") {
		return strings.TrimPrefix(p, "platform:f")
	}
	return strings.SplitN(strings.Trim(kv["VERSION_ID"], `"`), ".", 2)[0]
}

func basearch() string {
	switch runtime.GOARCH {
	case "arm64":
		return "aarch64"
	case "amd64":
		return "x86_64"
	}
	return runtime.GOARCH
}

// checkMark starts each package line of the check, apart from dnf's
// progress lines (not quiet: only then does dnf print the HTTP status of a
// repository that does not answer).
const checkMark = "BASALT-PKG "

// CheckArgv is the read-only query of a channel: dnf reads only that
// repository (signatures checked as on any install), fails instead of
// skipping it when it does not answer, and lists the driver packages.
// -y lets dnf import the release key named by the repository's gpgkey
// for the metadata signature check.
func CheckArgv(c Channel) []string {
	id := c.ID
	argv := []string{"dnf", "-y", "repoquery"}
	if !c.Defined {
		argv = append(argv, "--repofrompath="+id+","+c.URL, "--setopt="+id+".gpgcheck=1", "--setopt="+id+".repo_gpgcheck=1",
			"--setopt="+id+".gpgkey=file://"+ReleaseKeyFile)
	}
	return append(argv, "--repo="+id, "--setopt="+id+".skip_if_unavailable=0",
		"--queryformat", checkMark+"%{name} %{version} %{release}\n",
		"nvidia-driver", "nvidia-driver-compute", "basalt-nvidia", "kmod-nvidia-open", "kmod-nvidia-open-*")
}

// CheckChannel asks the channel what it has. It changes nothing on the
// system (dnf may refresh its metadata cache).
func CheckChannel(ctx context.Context, r runner.Reader, c Channel) RepoCheck {
	rc := RepoCheck{Channel: c.ID, URL: c.URL, Packages: map[string]string{}}
	res := r.Read(ctx, CheckArgv(c)...)
	if !res.OK() {
		rc.Status, rc.Detail = RepoUnreachable, firstProblem(res)
		if strings.Contains(res.Out, "Status code: 404") {
			rc.Status, rc.Detail = RepoNotPublished, c.URL+"repodata/repomd.xml answers 404 (not found)"
		}
		return rc
	}
	rc.Status = RepoOK
	follower := ""
	for _, l := range strings.Split(res.Out, "\n") {
		if !strings.HasPrefix(l, checkMark) {
			continue
		}
		f := strings.Fields(strings.TrimPrefix(l, checkMark))
		if len(f) != 3 {
			continue
		}
		name, vr := f[0], f[1]+"-"+f[2]
		if old, ok := rc.Packages[name]; !ok || vercmp(vr, old) > 0 {
			rc.Packages[name] = vr
		}
		switch {
		case name == "kmod-nvidia-open":
			if k := followedKernel(f[2]); k != "" && (follower == "" || KernelCompare(k, follower) > 0) {
				follower = k
			}
		case strings.HasPrefix(name, "kmod-nvidia-open-"):
			k := strings.TrimPrefix(name, "kmod-nvidia-open-")
			if !contains(rc.ModuleKernels, k) {
				rc.ModuleKernels = append(rc.ModuleKernels, k)
			}
		}
	}
	sort.Slice(rc.ModuleKernels, func(i, j int) bool { return KernelCompare(rc.ModuleKernels[i], rc.ModuleKernels[j]) < 0 })
	rc.Follows = follower
	return rc
}

// firstProblem is the line of dnf's output that says what went wrong.
func firstProblem(res runner.Result) string {
	if res.Err != nil {
		return res.Err.Error()
	}
	var last string
	for _, l := range strings.Split(res.Out, "\n") {
		l = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(l), ">>>"))
		if l == "" {
			continue
		}
		if strings.Contains(l, "Curl error") || strings.Contains(l, "Status code") || strings.Contains(l, "signature") ||
			strings.Contains(l, "Failed to download") || strings.Contains(l, "not found") {
			return l
		}
		last = l
	}
	if last == "" {
		return fmt.Sprintf("dnf exited with code %d", res.Code)
	}
	return last
}

// followedKernel reads the kernel kmod-nvidia-open follows from its
// release: <kernel version>.<kernel release>.<counter>.fcNN
// (packages/nvidia/kmod-nvidia-open.spec), "7.3.6.200.1.fc44" for
// 7.3.6-200.fc44.x86_64.
func followedKernel(release string) string {
	i := strings.LastIndex(release, ".fc")
	if i < 0 {
		return ""
	}
	dist, parts := release[i+1:], strings.Split(release[:i], ".")
	if len(parts) < 3 {
		return ""
	}
	v, r := strings.Join(parts[:len(parts)-2], "."), parts[len(parts)-2]
	return v + "-" + r + "." + dist + "." + basearch()
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// KernelCompare orders kernel releases (uname -r form) like rpm: the
// version, then the release.
func KernelCompare(a, b string) int {
	a, b = strings.TrimSuffix(a, "."+basearch()), strings.TrimSuffix(b, "."+basearch())
	av, ar, _ := strings.Cut(a, "-")
	bv, br, _ := strings.Cut(b, "-")
	if c := vercmp(av, bv); c != 0 {
		return c
	}
	return vercmp(ar, br)
}

// vercmp is rpm's rpmvercmp for the strings kernels and these packages
// use: alternating runs of digits and letters, separators ignored,
// numbers compared as numbers, a number newer than letters.
func vercmp(a, b string) int {
	seg := func(s string) []string {
		var out []string
		for i := 0; i < len(s); {
			r := rune(s[i])
			if !unicode.IsDigit(r) && !unicode.IsLetter(r) {
				i++
				continue
			}
			j := i
			for j < len(s) {
				c := rune(s[j])
				if unicode.IsDigit(r) && !unicode.IsDigit(c) || !unicode.IsDigit(r) && !unicode.IsLetter(c) {
					break
				}
				j++
			}
			out = append(out, s[i:j])
			i = j
		}
		return out
	}
	as, bs := seg(a), seg(b)
	for i := 0; i < len(as) && i < len(bs); i++ {
		x, y := as[i], bs[i]
		xd, yd := unicode.IsDigit(rune(x[0])), unicode.IsDigit(rune(y[0]))
		switch {
		case xd && !yd:
			return 1
		case !xd && yd:
			return -1
		case xd:
			x, y = strings.TrimLeft(x, "0"), strings.TrimLeft(y, "0")
			if len(x) != len(y) {
				if len(x) > len(y) {
					return 1
				}
				return -1
			}
		}
		if c := strings.Compare(x, y); c != 0 {
			return c
		}
	}
	switch {
	case len(as) > len(bs):
		return 1
	case len(as) < len(bs):
		return -1
	}
	return 0
}
