package updates

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
)

// The check for updates, one repository at a time.
//
// The Basalt repositories ship with skip_if_unavailable=True (dnf's
// defaults in basalt-release), so a single `dnf makecache --refresh` that
// cannot verify or reach one of them prints an error, leaves that
// repository out and still exits 0. The check therefore loads each enabled
// repository on its own, with skip_if_unavailable=0 for that run only:
// dnf then exits 1 for exactly the repository that failed and says why
// ("Failed to download metadata (...) for repository "ID": ..."). Every
// failure is classified here from dnf's own words, and the outcome of each
// repository is kept in the report with when it last worked.

// Causes of a repository that could not be checked.
const (
	CauseSignatureExpired     = "signature_expired"       // the package list's signature is past its expiry
	CauseSignatureNotYetValid = "signature_not_yet_valid" // the signature starts after this computer's date
	CauseSignatureMismatch    = "signature_mismatch"      // the signature does not verify with the key this computer trusts
	CauseClock                = "clock"                   // the secure connection failed on dates (a certificate "expired" or "not yet valid")
	CauseUnreachable          = "unreachable"             // the repository could not be reached (network)
	CauseOther                = "other"
)

// What the clock comparison suggests about this computer's clock.
const (
	ClockBehind = "behind"
	ClockAhead  = "ahead"
)

// States of the whole check.
const (
	CheckNever   = "never"   // no check with per repository results yet
	CheckOK      = "ok"      // every enabled repository was checked
	CheckOffline = "offline" // only "could not reach", for less than OfflineLimit
	CheckFailed  = "failed"  // a repository could not be checked for another reason, or has been unreachable too long
)

// OfflineLimit is how long a repository may be unreachable before the
// person is told. A laptop without a connection for a few days is normal
// and stays quiet. After a week without reaching a repository the
// computer has missed a week of security updates, which is worth saying;
// it is also the age after which the Security and Activity app no longer
// trusts an updates list.
const OfflineLimit = 7 * 24 * time.Hour

// clockSlack: signatures and certificates are compared with the clock
// with this tolerance (signing tools and dnf allow a few minutes).
const clockSlack = 10 * time.Minute

// RepoCheck is the outcome of one repository in the last check.
type RepoCheck struct {
	ID     string `json:"id"`
	Name   string `json:"name,omitempty"`
	Basalt bool   `json:"basalt"` // one of Basalt OS's own repositories
	OK     bool   `json:"ok"`
	Cause  string `json:"cause,omitempty"`
	// Clock: "behind" or "ahead" when the dates involved suggest this
	// computer's clock is wrong.
	Clock string `json:"clock,omitempty"`
	// SignedAt: when the package list was signed; ExpiredAt: when its
	// signature expired; ValidFrom: from when it is valid (all RFC 3339,
	// when dnf said them).
	SignedAt  string `json:"signed_at,omitempty"`
	ExpiredAt string `json:"expired_at,omitempty"`
	ValidFrom string `json:"valid_from,omitempty"`
	// Detail: dnf's reason, one line.
	Detail string `json:"detail,omitempty"`
	// LastOK: the last check of this repository that worked;
	// FailingSince: the first check of the current run of failures.
	LastOK       string `json:"last_ok,omitempty"`
	FailingSince string `json:"failing_since,omitempty"`
}

// Clock is what the check knew about this computer's clock.
type Clock struct {
	Now string `json:"now"`
	// Synced: the kernel clock is kept by a time service (NTP), as
	// adjtimex reports it.
	Synced bool `json:"synced"`
	// Suspect: "behind" or "ahead" when a repository's dates say so.
	Suspect string `json:"suspect,omitempty"`
}

// CheckState is the outcome of the last check, per repository.
type CheckState struct {
	At    string `json:"at,omitempty"` // the last check (RFC 3339)
	State string `json:"state"`
	// Notice: the person should be told (a Basalt or Fedora repository
	// could not be checked for a reason other than a short outage).
	Notice bool        `json:"notice"`
	Repos  []RepoCheck `json:"repos"`
	Clock  Clock       `json:"clock"`
	// LastOK: the last check in which every repository worked.
	LastOK string `json:"last_ok,omitempty"`
	// OfflineLimitHours: OfflineLimit, for the desktop's wording.
	OfflineLimitHours int `json:"offline_limit_hours"`
}

// Failed lists the repositories that could not be checked.
func (c CheckState) Failed() []RepoCheck {
	var out []RepoCheck
	for _, r := range c.Repos {
		if !r.OK {
			out = append(out, r)
		}
	}
	return out
}

// Repo is an enabled repository (dnf repo list --json).
type Repo struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// reRepoID: the repository ids the check runs dnf with (dnf's own rules
// are wider; anything else is not checked one by one).
var reRepoID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,99}$`)

// ValidRepoID reports an id the per repository check accepts.
func ValidRepoID(id string) bool { return reRepoID.MatchString(id) }

// ParseRepoList reads `dnf repo list --json`.
func ParseRepoList(out string) ([]Repo, error) {
	i := strings.Index(out, "[")
	if i < 0 {
		return nil, fmt.Errorf("dnf repo list: no JSON in the answer")
	}
	var rs []Repo
	if err := json.Unmarshal([]byte(out[i:]), &rs); err != nil {
		return nil, fmt.Errorf("dnf repo list: %v", err)
	}
	var ok []Repo
	for _, r := range rs {
		if ValidRepoID(r.ID) {
			ok = append(ok, r)
		}
	}
	sort.Slice(ok, func(a, b int) bool { return ok[a].ID < ok[b].ID })
	return ok, nil
}

// BasaltRepo reports one of Basalt OS's own repositories (basalt,
// basalt-tools, basalt-testing, basalt-nonfree, basalt-nonfree-testing,
// their source repositories). Sources added through Basalt are named
// basalt-source-ID and are not Basalt's own.
func BasaltRepo(id string) bool {
	if strings.HasPrefix(id, "basalt-source-") {
		return false
	}
	return id == "basalt" || strings.HasPrefix(id, "basalt-")
}

// fedoraRepo reports one of Fedora's repositories.
func fedoraRepo(id string) bool {
	switch id {
	case "fedora", "updates", "updates-testing", "fedora-cisco-openh264":
		return true
	}
	return strings.HasPrefix(id, "fedora-") || strings.HasPrefix(id, "updates-")
}

var (
	reFailed    = regexp.MustCompile(`Failed to download metadata \([^)]*\) for repository "([^"]+)": (.*)`)
	reExpiredOn = regexp.MustCompile(`because: Expired on (\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ)`)
	reNotLive   = regexp.MustCompile(`because: Not live until (\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ)`)
	reCreated   = regexp.MustCompile(`Signature \S+ created at ([A-Z][a-z]{2} [A-Z][a-z]{2} [ 0-9]\d \d\d:\d\d:\d\d \d{4})`)
	reCurl      = regexp.MustCompile(`Curl error \((\d+)\)`)
)

// Failure is one repository's failure as dnf printed it.
type Failure struct {
	Cause     string
	Detail    string
	SignedAt  time.Time
	ExpiredAt time.Time
	ValidFrom time.Time
	// TLS: the date error came from a certificate (clock), which side
	// of it: "expired" or "not_yet_valid".
	TLS string
}

// ParseFailure classifies the output of one repository's
// `dnf makecache --refresh --repo=ID --setopt=ID.skip_if_unavailable=0`
// that did not exit 0. Real dnf 5.4 outputs are in testdata/dnf5.
func ParseFailure(out string) Failure {
	f := Failure{Cause: CauseOther}
	f.Detail = failureDetail(out)
	if m := reExpiredOn.FindStringSubmatch(out); m != nil {
		f.ExpiredAt, _ = time.Parse(time.RFC3339, m[1])
	}
	if m := reNotLive.FindStringSubmatch(out); m != nil {
		f.ValidFrom, _ = time.Parse(time.RFC3339, m[1])
	}
	if m := reCreated.FindStringSubmatch(out); m != nil {
		// dnf prints the creation time in UTC, in this C format.
		f.SignedAt, _ = time.Parse("Mon Jan _2 15:04:05 2006", m[1])
	}
	lower := strings.ToLower(out)
	switch {
	case !f.ExpiredAt.IsZero():
		f.Cause = CauseSignatureExpired
	case !f.ValidFrom.IsZero():
		f.Cause = CauseSignatureNotYetValid
	case strings.Contains(out, "GPG signature verification error") || strings.Contains(out, "Signing key not found") ||
		strings.Contains(lower, "bad pgp signature") || strings.Contains(lower, "signature verification failed"):
		f.Cause = CauseSignatureMismatch
	case strings.Contains(lower, "certificate has expired"):
		f.Cause, f.TLS = CauseClock, "expired"
	case strings.Contains(lower, "certificate is not yet valid"):
		f.Cause, f.TLS = CauseClock, "not_yet_valid"
	case unreachable(out):
		f.Cause = CauseUnreachable
	}
	return f
}

// unreachable: curl errors of name resolution, connection and time-outs,
// and libcurl's words for them.
func unreachable(out string) bool {
	for _, m := range reCurl.FindAllStringSubmatch(out, -1) {
		switch m[1] {
		case "5", "6", "7", "28", "35", "52", "55", "56":
			// 5/6: proxy or host name not resolved; 7: connect; 28:
			// timeout; 35: TLS handshake; 52/55/56: nothing received,
			// send or receive failed.
			return true
		}
	}
	for _, s := range []string{"Could not resolve host", "Network is unreachable", "Connection timed out", "Connection refused", "No route to host"} {
		if strings.Contains(out, s) {
			return true
		}
	}
	return false
}

// failureDetail is dnf's reason for the failure, in one line: the reason
// of the "Failed to download metadata" line when it says more than
// "Usable URL not found", else the last ">>>" line that says something.
func failureDetail(out string) string {
	lines := strings.Split(out, "\n")
	for i, l := range lines {
		m := reFailed.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		reason := strings.TrimSpace(m[2])
		// A signature reason continues on the next lines, indented.
		for _, n := range lines[i+1:] {
			if !strings.HasPrefix(n, " ") || strings.TrimSpace(n) == "" {
				break
			}
			reason += " " + strings.TrimSpace(n)
		}
		if reason != "" && reason != "Usable URL not found" {
			return clip(reason, 400)
		}
	}
	best := ""
	for _, l := range lines {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, ">>> ") && !strings.HasSuffix(l, "Usable URL not found") {
			best = strings.TrimPrefix(l, ">>> ")
		}
	}
	if best == "" {
		for i := len(lines) - 1; i >= 0; i-- {
			if l := strings.TrimSpace(lines[i]); l != "" && !strings.HasPrefix(l, "exit=") {
				best = l
				break
			}
		}
	}
	return clip(best, 400)
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// Attempt is one repository's run in a check.
type Attempt struct {
	Repo Repo
	OK   bool
	Out  string
}

// Evaluate builds the check's outcome from this check's attempts, the
// previous outcome (for when each repository last worked) and the clock.
func Evaluate(attempts []Attempt, prev CheckState, now time.Time, synced bool) CheckState {
	prevBy := map[string]RepoCheck{}
	for _, r := range prev.Repos {
		prevBy[r.ID] = r
	}
	at := now.UTC().Format(time.RFC3339)
	c := CheckState{At: at, State: CheckOK, Clock: Clock{Now: at, Synced: synced}, LastOK: prev.LastOK,
		OfflineLimitHours: int(OfflineLimit / time.Hour), Repos: []RepoCheck{}}
	for _, a := range attempts {
		p := prevBy[a.Repo.ID]
		r := RepoCheck{ID: a.Repo.ID, Name: a.Repo.Name, Basalt: BasaltRepo(a.Repo.ID), OK: a.OK, LastOK: p.LastOK}
		if a.OK {
			r.LastOK = at
		} else {
			f := ParseFailure(a.Out)
			r.Cause, r.Detail = f.Cause, f.Detail
			r.SignedAt, r.ExpiredAt, r.ValidFrom = rfc(f.SignedAt), rfc(f.ExpiredAt), rfc(f.ValidFrom)
			r.FailingSince = at
			if !p.OK && p.FailingSince != "" {
				r.FailingSince = p.FailingSince
			}
			r.Clock = clockHint(f, r, now, synced)
		}
		c.Repos = append(c.Repos, r)
	}
	// The clock: one repository's dates are enough to say it.
	for _, r := range c.Repos {
		if r.Clock != "" {
			c.Clock.Suspect = r.Clock
			break
		}
	}
	// Failed repositories first, Basalt's own first among them.
	sort.SliceStable(c.Repos, func(i, j int) bool {
		a, b := c.Repos[i], c.Repos[j]
		if a.OK != b.OK {
			return !a.OK
		}
		if a.Basalt != b.Basalt {
			return a.Basalt
		}
		return a.ID < b.ID
	})
	failed, offline := 0, true
	for _, r := range c.Repos {
		if r.OK {
			continue
		}
		failed++
		if r.Cause != CauseUnreachable || outageAge(r, now, prev) >= OfflineLimit {
			offline = false
		}
	}
	switch {
	case len(attempts) == 0:
		c.State = CheckNever
	case failed == 0:
		c.LastOK = at
	case offline:
		c.State = CheckOffline
	default:
		c.State = CheckFailed
		for _, r := range c.Repos {
			if !r.OK && (r.Basalt || fedoraRepo(r.ID)) && (r.Cause != CauseUnreachable || outageAge(r, now, prev) >= OfflineLimit) {
				c.Notice = true
			}
		}
	}
	return c
}

// outageAge is how long a repository has not been reached: since it last
// worked, else since its failures started, else since the last check
// that worked at all.
func outageAge(r RepoCheck, now time.Time, prev CheckState) time.Duration {
	for _, s := range []string{r.LastOK, r.FailingSince, prev.LastOK} {
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return now.Sub(t)
		}
	}
	return 0
}

// clockHint compares the clock with the dates of a failure:
//   - a signature that only becomes valid after now was made in this
//     computer's future: the clock is behind (signatures are not made with
//     dates ahead of their signer);
//   - a certificate "not yet valid" says the same, "expired" with a clock
//     no time service keeps says the clock is probably ahead;
//   - an expired signature with a clock no time service keeps: the clock
//     may be ahead (with a kept clock, the signature really expired);
//   - a repository that worked at a later date than now: the clock went
//     back.
func clockHint(f Failure, r RepoCheck, now time.Time, synced bool) string {
	switch {
	case !f.ValidFrom.IsZero() && f.ValidFrom.After(now.Add(clockSlack)):
		return ClockBehind
	case !f.SignedAt.IsZero() && f.SignedAt.After(now.Add(clockSlack)):
		return ClockBehind
	case f.TLS == "not_yet_valid":
		return ClockBehind
	}
	if t, err := time.Parse(time.RFC3339, r.LastOK); err == nil && t.After(now.Add(clockSlack)) {
		return ClockBehind
	}
	if !synced && (f.TLS == "expired" || !f.ExpiredAt.IsZero()) {
		return ClockAhead
	}
	return ""
}

func rfc(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// Summary is the check's outcome in one plain sentence (English; the
// desktop words it itself from the fields), for logs, the audit record
// and `basalt updates`.
func (c CheckState) Summary() string {
	f := c.Failed()
	if len(f) == 0 {
		return "every repository was checked"
	}
	var ids []string
	for _, r := range f {
		ids = append(ids, r.ID)
	}
	return fmt.Sprintf("%s could not be checked: %s", strings.Join(ids, ", "), CauseText(f[0]))
}

// CauseText says one repository's cause in plain words (English).
func CauseText(r RepoCheck) string {
	switch r.Cause {
	case CauseSignatureExpired:
		if r.Clock == ClockAhead {
			return "the signature of its package list has expired, or this computer's clock is ahead (it is not kept by a time service); check the date and time"
		}
		s := "the signature of its package list has expired, so its updates are not used until the repository is signed again"
		if r.ExpiredAt != "" {
			s += " (expired " + r.ExpiredAt + ")"
		}
		return s
	case CauseSignatureNotYetValid:
		return "the signature of its package list is dated after this computer's clock, so the clock is probably behind; check the date and time"
	case CauseClock:
		if r.Clock == ClockBehind {
			return "the secure connection failed because this computer's clock is probably behind; check the date and time"
		}
		if r.Clock == ClockAhead {
			return "the secure connection failed because this computer's clock is probably ahead; check the date and time"
		}
		return "the secure connection failed on a certificate date; check the date and time, and try again later"
	case CauseSignatureMismatch:
		return "its package list does not match the signing key this computer trusts for it; this can be a damaged download or a mirror with other content, and the list was not used"
	case CauseUnreachable:
		return "it could not be reached; check the internet connection"
	}
	if r.Detail != "" {
		return "dnf said: " + r.Detail
	}
	return "dnf did not say why"
}
