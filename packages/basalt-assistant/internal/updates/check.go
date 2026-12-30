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
	CauseTimeout              = "timeout"                 // its run did not finish in time (a server that does not answer), or the check ran out of time first
	CauseTransport            = "transport"               // an answer that is not the repository: an HTTP error, a network sign-in page, another certificate
	CauseConfig               = "config"                  // the repository definitions could not be read
	CauseOther                = "other"
)

// What the clock comparison suggests about this computer's clock.
const (
	ClockBehind = "behind"
	ClockAhead  = "ahead"
)

// States of the whole check.
const (
	CheckNever      = "never"      // no check with per repository results yet
	CheckOK         = "ok"         // every enabled repository was checked
	CheckOffline    = "offline"    // some could not be checked for a passing reason (network, a server, a sign-in page) that has not lasted yet
	CheckFailed     = "failed"     // a repository could not be checked for a lasting reason (see Notice for who is told)
	CheckRunning    = "running"    // a check started and has not written its outcome yet
	CheckIncomplete = "incomplete" // a check started and did not finish (stopped, or out of time): nothing is known as checked
)

// How long a passing cause may last before it is said, measured from the
// first failed check of the current run of failures (never from the last
// check that worked: a computer switched off for a week has not been
// failing for a week), and only with at least MinFailures failed checks
// in that time.
//   - OfflineLimit: no connection (unreachable, a server that does not
//     answer). A laptop without a connection for a few days is normal; a
//     week without reaching a repository is a week of missed security
//     updates, and the age after which the Security and Activity app no
//     longer trusts an updates list either.
//   - TransportLimit: a connection, but answers that are not the
//     repository (an HTTP error, a network sign-in page, a certificate for
//     another name, an unreadable list). Sign-in pages and mirrors being
//     updated last minutes or hours; two days of daily checks is not that.
//
// Signature causes (expired, not valid yet, a list that does not match the
// trusted key or a key this computer does not know) are said at once.
const (
	OfflineLimit   = 7 * 24 * time.Hour
	TransportLimit = 48 * time.Hour
	MinFailures    = 2
)

// RunningStale: a "running" check older than this did not finish (the
// unit's own limit is 15 minutes).
const RunningStale = 20 * time.Minute

// clockSlack: signatures and certificates are compared with the clock
// with this tolerance (signing tools and dnf allow a few minutes).
const clockSlack = 10 * time.Minute

// RepoCheck is the outcome of one repository in the last check.
type RepoCheck struct {
	ID     string `json:"id"`
	Name   string `json:"name,omitempty"`
	Basalt bool   `json:"basalt"` // one of Basalt OS's own repositories
	Fedora bool   `json:"fedora"` // one of Fedora's repositories
	OK     bool   `json:"ok"`
	Cause  string `json:"cause,omitempty"`
	// Clock: "behind" or "ahead" when the dates involved suggest this
	// computer's clock is wrong.
	Clock string `json:"clock,omitempty"`
	// ClockUnsynced: an expired signature while no time service keeps the
	// clock, and the dates do not say the clock is ahead: the signature
	// most likely expired; a wrong clock is only the second possibility.
	ClockUnsynced bool `json:"clock_unsynced,omitempty"`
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
	// FailCount: failed checks in the current run of failures.
	FailCount int `json:"fail_count,omitempty"`
	// Lasting: the cause is said now (a signature cause, or a passing
	// cause that lasted its limit); otherwise it is waited out quietly.
	Lasting bool `json:"lasting,omitempty"`
}

// System reports one of the system's own repositories (Basalt's or
// Fedora's): only those fail the check's unit, notify, or are named in
// what agents can read. A source the person added shows on the page only.
func (r RepoCheck) System() bool { return r.Basalt || r.Fedora || r.ID == AllRepos }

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
	// OfflineLimitHours, TransportLimitHours: the limits, for the
	// desktop's wording.
	OfflineLimitHours   int `json:"offline_limit_hours"`
	TransportLimitHours int `json:"transport_limit_hours"`
	// Skipped: enabled repositories whose ids the check does not run dnf
	// with (they were not checked).
	Skipped int `json:"skipped,omitempty"`
	// ListError: the list of enabled repositories could not be read; the
	// check ran over all of them at once and names only those dnf named.
	ListError string `json:"list_error,omitempty"`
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

// ParseRepoList reads `dnf repo list --json`: the repositories the check
// runs dnf with, and how many it leaves out because their ids could read
// as options or globs (counted, so that the outcome never reads as if
// every repository was checked).
func ParseRepoList(out string) ([]Repo, int, error) {
	i := strings.Index(out, "[")
	if i < 0 {
		return nil, 0, fmt.Errorf("dnf repo list: no JSON in the answer")
	}
	var rs []Repo
	if err := json.Unmarshal([]byte(out[i:]), &rs); err != nil {
		return nil, 0, fmt.Errorf("dnf repo list: %v", err)
	}
	var ok []Repo
	skipped := 0
	for _, r := range rs {
		if ValidRepoID(r.ID) {
			ok = append(ok, r)
		} else {
			skipped++
		}
	}
	sort.Slice(ok, func(a, b int) bool { return ok[a].ID < ok[b].ID })
	return ok, skipped, nil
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
	case strings.Contains(out, "Error during parsing OpenPGP packets"):
		// The signature file is not a signature at all: a network sign-in
		// page answers it with a page, as it answers the list. Passing;
		// the list is not used meanwhile, and a garbled signature that
		// lasts is told after TransportLimit.
		f.Cause = CauseTransport
	case strings.Contains(out, "GPG signature verification error") || strings.Contains(out, "Signing key not found") ||
		strings.Contains(lower, "bad pgp signature") || strings.Contains(lower, "signature verification failed"):
		f.Cause = CauseSignatureMismatch
	case strings.Contains(lower, "certificate has expired"):
		f.Cause, f.TLS = CauseClock, "expired"
	case strings.Contains(lower, "certificate is not yet valid"):
		f.Cause, f.TLS = CauseClock, "not_yet_valid"
	case unreachable(out):
		f.Cause = CauseUnreachable
	case transport(out):
		f.Cause = CauseTransport
	case strings.Contains(out, "Error in configuration file") || strings.Contains(out, "Error in file"):
		f.Cause = CauseConfig
	}
	return f
}

// reHTTPStatus: dnf's "Status code: 503 for URL".
var reHTTPStatus = regexp.MustCompile(`Status code: (\d{3}) for`)

// transport: an answer that is not the repository's: an HTTP error status
// (a server error, a mirror being updated, a sign-in page answering 403 or
// 404), a page instead of the package list (a network sign-in page over
// http), or a secure connection whose certificate is for another name or
// not trusted (a sign-in page over https). Passing, so said only when it
// lasts (TransportLimit).
func transport(out string) bool {
	if reHTTPStatus.MatchString(out) {
		return true
	}
	lower := strings.ToLower(out)
	for _, s := range []string{"bad repomd file", "parsing unsuccessful", "element <repomd> was not found",
		"curl error (60)", "curl error (51)", "curl error (58)", "curl error (77)", "curl error (83)",
		"subject name", "self-signed certificate", "unable to get local issuer certificate", "certificate verify failed"} {
		if strings.Contains(lower, s) {
			return true
		}
	}
	return false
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
			// dnf's banner and its progress lines say nothing.
			raw := lines[i]
			l := strings.TrimSpace(raw)
			if l == "" || strings.HasPrefix(l, "exit=") || strings.HasPrefix(raw, " ") || l == "Updating and loading repositories:" ||
				l == "Repositories loaded." {
				continue
			}
			best = l
			break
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
	// TimedOut: its run was stopped at its deadline, or never started
	// because the check ran out of time or was stopped.
	TimedOut bool
}

// Evaluate builds the check's outcome from this check's attempts, the
// previous outcome (for when each repository last worked and since when
// it fails) and the clock.
func Evaluate(attempts []Attempt, prev CheckState, now time.Time, synced bool) CheckState {
	prevBy := map[string]RepoCheck{}
	for _, r := range prev.Repos {
		prevBy[r.ID] = r
	}
	at := now.UTC().Format(time.RFC3339)
	c := CheckState{At: at, State: CheckOK, Clock: Clock{Now: at, Synced: synced}, LastOK: prev.LastOK,
		OfflineLimitHours: int(OfflineLimit / time.Hour), TransportLimitHours: int(TransportLimit / time.Hour), Repos: []RepoCheck{}}
	fails := make([]Failure, len(attempts))
	// A certificate that looks expired on another repository of this same
	// check is evidence that the clock is ahead.
	tlsExpired := false
	for i, a := range attempts {
		if a.OK {
			continue
		}
		if a.TimedOut {
			fails[i] = Failure{Cause: CauseTimeout, Detail: "the repository did not answer in time"}
			if d := failureDetail(a.Out); d != "" {
				fails[i].Detail += ": " + d
			}
		} else {
			fails[i] = ParseFailure(a.Out)
		}
		fails[i].Detail = ScrubURLs(fails[i].Detail)
		tlsExpired = tlsExpired || fails[i].TLS == "expired"
	}
	for i, a := range attempts {
		p := prevBy[a.Repo.ID]
		r := RepoCheck{ID: a.Repo.ID, Name: a.Repo.Name, Basalt: BasaltRepo(a.Repo.ID), Fedora: fedoraRepo(a.Repo.ID), OK: a.OK, LastOK: p.LastOK}
		if a.OK {
			r.LastOK = at
		} else {
			f := fails[i]
			r.Cause, r.Detail = f.Cause, f.Detail
			r.SignedAt, r.ExpiredAt, r.ValidFrom = rfc(f.SignedAt), rfc(f.ExpiredAt), rfc(f.ValidFrom)
			r.FailingSince, r.FailCount = at, 1
			if !p.OK && p.FailingSince != "" {
				r.FailingSince, r.FailCount = p.FailingSince, p.FailCount+1
			}
			r.Clock = clockHint(f, r, now, synced, tlsExpired)
			r.ClockUnsynced = r.Cause == CauseSignatureExpired && r.Clock == "" && !synced
			r.Lasting = lasting(r, now)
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
	// Failed repositories first, the system's own first among them,
	// Basalt's first of all.
	sort.SliceStable(c.Repos, func(i, j int) bool {
		a, b := c.Repos[i], c.Repos[j]
		if a.OK != b.OK {
			return !a.OK
		}
		if a.Basalt != b.Basalt {
			return a.Basalt
		}
		if a.System() != b.System() {
			return a.System()
		}
		return a.ID < b.ID
	})
	failed, lastingAny := 0, false
	for _, r := range c.Repos {
		if r.OK {
			continue
		}
		failed++
		// Unreadable repository definitions are no passing network
		// trouble: shown at once; told (Notice) only once it lasted.
		if r.Lasting || r.Cause == CauseConfig {
			lastingAny = true
		}
		if r.Lasting && r.System() {
			c.Notice = true
		}
	}
	switch {
	case len(attempts) == 0:
		c.State = CheckNever
	case failed == 0:
		c.LastOK = at
	case lastingAny:
		c.State = CheckFailed
	default:
		c.State = CheckOffline
	}
	return c
}

// SignatureCause reports a cause about the package list's signature:
// said at once, never waited out.
func SignatureCause(cause string) bool {
	switch cause {
	case CauseSignatureExpired, CauseSignatureNotYetValid, CauseSignatureMismatch:
		return true
	}
	return false
}

// lasting: a signature cause, or a passing cause that has lasted its limit
// since the first failed check of this run, over at least MinFailures
// failed checks.
func lasting(r RepoCheck, now time.Time) bool {
	if SignatureCause(r.Cause) {
		return true
	}
	limit := TransportLimit
	if r.Cause == CauseUnreachable || r.Cause == CauseTimeout {
		limit = OfflineLimit
	}
	since, err := time.Parse(time.RFC3339, r.FailingSince)
	if err != nil {
		return false
	}
	return r.FailCount >= MinFailures && now.Sub(since) >= limit
}

// OutageDays: whole days since the first failed check of the current run
// of failures.
func OutageDays(r RepoCheck, now time.Time) int {
	since, err := time.Parse(time.RFC3339, r.FailingSince)
	if err != nil {
		return 0
	}
	return int(now.Sub(since) / (24 * time.Hour))
}

// clockHint compares the clock with the dates of a failure:
//   - a signature that only becomes valid after now was made in this
//     computer's future: the clock is behind (signatures are not made with
//     dates ahead of their signer);
//   - a certificate "not yet valid" says the same;
//   - a repository that worked at a later date than now: the clock went
//     back;
//   - "ahead" needs a clock no time service keeps AND dates that support
//     it: a certificate that looks expired (on this repository or another
//     one of the same check), or a signature overdue by more than its own
//     whole lifetime (signed S, expired E, now later than E + (E - S):
//     signatures are renewed well within their lifetime). Otherwise an
//     expired signature is an expired signature.
func clockHint(f Failure, r RepoCheck, now time.Time, synced, tlsExpired bool) string {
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
	if synced {
		return ""
	}
	if f.TLS == "expired" {
		return ClockAhead
	}
	if !f.ExpiredAt.IsZero() {
		if tlsExpired {
			return ClockAhead
		}
		if !f.SignedAt.IsZero() && f.ExpiredAt.After(f.SignedAt) && now.Sub(f.ExpiredAt) > f.ExpiredAt.Sub(f.SignedAt) {
			return ClockAhead
		}
	}
	return ""
}

// reURLSecret: the user and password of an address (scheme://user:pw@)
// and its query string, which private repositories use for tokens.
var (
	reURLUser  = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)[^/\s@"']*@`)
	reURLQuery = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://[^\s"'?]*)\?[^\s"']*`)
)

// ScrubURLs removes the user, password and query string of every address
// in s: a repository's address can carry a token.
func ScrubURLs(s string) string {
	s = reURLUser.ReplaceAllString(s, "${1}")
	return reURLQuery.ReplaceAllString(s, "${1}")
}

func rfc(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// Summary is the check's outcome in one plain sentence (English; the
// desktop words it itself from the fields), for logs and `basalt updates`.
// Sources the person added are counted, not named, so that the summary
// can go to the audit log, which agents may read.
func (c CheckState) Summary() string {
	switch c.State {
	case CheckRunning:
		return "a check is running"
	case CheckIncomplete:
		return "the check did not finish, so nothing was checked"
	}
	f := c.Failed()
	if len(f) == 0 {
		s := "every repository was checked"
		if c.Skipped > 0 {
			s += fmt.Sprintf(" except %d with an id the check does not accept", c.Skipped)
		}
		return s
	}
	var ids []string
	others := 0
	for _, r := range f {
		if r.System() {
			ids = append(ids, r.ID)
		} else {
			others++
		}
	}
	if others > 0 {
		ids = append(ids, fmt.Sprintf("%d software sources added on this computer", others))
	}
	first := f[0]
	if !first.System() {
		return fmt.Sprintf("%s could not be checked", strings.Join(ids, ", "))
	}
	return fmt.Sprintf("%s could not be checked: %s", strings.Join(ids, ", "), CauseText(first))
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
		if r.ClockUnsynced {
			s += "; if this computer's date is wrong, correct it first"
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
	case CauseTimeout:
		return "it did not answer in time; check the internet connection"
	case CauseTransport:
		return "it did not answer with its package list (a server error, a network sign-in page, or a mirror being updated); try again later"
	case CauseConfig:
		return "the repository definitions could not be read"
	}
	if r.Detail != "" {
		return "dnf said: " + r.Detail
	}
	return "dnf did not say why"
}
