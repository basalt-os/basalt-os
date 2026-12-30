// Package proposal stores findings and their proposed changes in the
// assistant's state directory. A proposal is a diagnosis (report and
// evidence) plus zero or more typed actions; one without actions is a
// report for a person to read. Nothing here executes anything.
package proposal

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/action"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/decide"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/explain"
)

// Statuses.
const (
	Pending  = "pending"
	Applied  = "applied"
	Failed   = "failed"
	Ignored  = "ignored"
	Resolved = "resolved" // the problem went away without an apply
	// Expired: not seen again for the age limit; it no longer applies
	// and is never applied (internal/stale).
	Expired = "expired"
	// Scheduled: applied as far as it can be now; the rest happens at the
	// next start (an offline update), and the boot finishes the record.
	Scheduled = "scheduled"
)

// DefaultDir holds proposal files.
const DefaultDir = "/var/lib/basalt-assistant/proposals"

// Proposal is one finding with its proposed change.
type Proposal struct {
	ID      string    `json:"id"`
	Created time.Time `json:"created"`
	Updated time.Time `json:"updated"`
	Source  string    `json:"source"` // daemon, cli, mcp
	Kind    string    `json:"kind"`   // unit, selinux, disk, dnf, snapshot
	Subject string    `json:"subject"`
	Key     string    `json:"key"` // dedup key
	Title   string    `json:"title"`
	Report  string    `json:"report"`
	// Facts are the structured facts the text is written from (package
	// explain); proposals stored before they existed have none and show
	// Report instead.
	Facts    *explain.Facts  `json:"facts,omitempty"`
	Evidence []string        `json:"evidence,omitempty"`
	Actions  []action.Action `json:"actions,omitempty"`
	// Hints are changes the confined view may not propose (a file restore
	// or a rollback rests on a snapshot it cannot check): `basalt confirm`
	// checks them as root and turns them into a proposal.
	Hints       []action.Hint     `json:"hints,omitempty"`
	Decisions   []decide.Decision `json:"decisions,omitempty"`
	NeedsReview bool              `json:"needs_review"`
	Severity    float64           `json:"severity"`
	Status      string            `json:"status"`
	Seen        int               `json:"seen"`
	LastSeen    time.Time         `json:"last_seen"`
	Result      *Result           `json:"result,omitempty"`
	Extra       map[string]string `json:"extra,omitempty"`
	// PersonOnly holds details for the person only: names of the person's
	// files. They stay out of the title, the report text, the evidence and
	// the audit log, and ForAgents drops them from what agents read (the
	// MCP tools basalt_proposal and basalt_pending).
	PersonOnly *PersonOnly `json:"person_only,omitempty"`
}

// PersonOnly are the details of a report that only the person may read.
type PersonOnly struct {
	// Examples are a few names of the objects the report is about.
	Examples []string `json:"examples,omitempty"`
	// Objects identify the objects counted (device and inode, or a name),
	// so that a repeat counts each object once.
	Objects []string `json:"objects,omitempty"`
}

// ForAgents is the proposal as agents may read it: without the details
// for the person only.
func (p *Proposal) ForAgents() *Proposal {
	if p == nil || p.PersonOnly == nil {
		return p
	}
	q := *p
	q.PersonOnly = nil
	return &q
}

// Result of an apply.
type Result struct {
	Time         time.Time `json:"time"`
	OK           bool      `json:"ok"`
	Fingerprint  string    `json:"fingerprint"`
	PreSnapshot  int       `json:"pre_snapshot,omitempty"`
	PostSnapshot int       `json:"post_snapshot,omitempty"`
	Steps        []Step    `json:"steps"`
	Checks       []Step    `json:"checks"`
	AuditSeq     int64     `json:"audit_seq,omitempty"`
}

// Step is one command or check outcome.
type Step struct {
	What   string `json:"what"`
	OK     bool   `json:"ok"`
	Code   int    `json:"code,omitempty"`
	Output string `json:"output,omitempty"`
}

var reID = regexp.MustCompile(`^[a-z0-9-]{4,40}$`)

// confinedSources see the system through the confined view (the daemon and
// the MCP server run in basalt_assistant_t).
var confinedSources = map[string]bool{"daemon": true, "mcp": true}

// FromConfinedView reports a proposal made by the confined daemon or the
// MCP server.
func (p *Proposal) FromConfinedView() bool { return confinedSources[p.Source] }

// ErrNeedsRootView is the validation error of a confined proposal that
// carries a file restore or a rollback.
var ErrNeedsRootView = errors.New("a file restore or a snapshot rollback from the confined view is only a hint; " +
	"confirm the snapshot as root with `basalt confirm ID` to turn it into a proposal")

// Validate checks a proposal before it is stored or applied: every action
// passes its validator, and the confined view proposes no change that rests
// on a snapshot it could not check.
func (p *Proposal) Validate() error {
	deletes, lone, others := 0, "", 0
	for _, a := range p.Actions {
		if err := a.Validate(); err != nil {
			return fmt.Errorf("action %s: %w", a.Kind, err)
		}
		if p.FromConfinedView() && action.NeedsRootView(a.Kind) {
			return fmt.Errorf("%s from %s: %w", a.Kind, p.Source, ErrNeedsRootView)
		}
		// Every snapshot rollback, delete and update undo names its
		// snapshot by identity and expires, whatever made the proposal.
		if action.IdentityRequired(a.Kind) && (a.Params["id"] == "" || a.Params["until"] == "") {
			return fmt.Errorf("%s of snapshot %s: %w", a.Kind, a.Params["snapshot"], action.ErrNoIdentity)
		}
		if a.Kind == action.SnapshotDelete {
			deletes++
			if r := a.Params["role"]; r != "" && (lone == "" || lone == r) {
				lone = r
			} else {
				others++
			}
		}
	}
	// The undo's and the driver's snapshots and an unfinished change are
	// deleted on their own (one pair at most), never with others.
	if lone != "" && (deletes > 2 || others > 0) {
		return fmt.Errorf("snapshot.delete: a snapshot with the role %q is deleted on its own, not with others", lone)
	}
	for _, h := range p.Hints {
		for _, a := range h.Actions {
			if err := a.Validate(); err != nil {
				return fmt.Errorf("hint %s: %w", a.Kind, err)
			}
		}
	}
	return nil
}

// HoldForRoot moves a confined proposal's actions into a hint when any of
// them needs the root view (the whole plan: a restart without the restore
// it depends on is not a fix). It reports whether anything moved.
func (p *Proposal) HoldForRoot(reason string) bool {
	if !p.FromConfinedView() || !action.AnyNeedsRootView(p.Actions) {
		return false
	}
	p.Hints = append(p.Hints, action.Hint{Actions: p.Actions, Reason: reason})
	p.Actions = nil
	p.NeedsReview = true
	return true
}

// NewID returns a short random id, e.g. "p-4f2a9c".
func NewID() string {
	b := make([]byte, 3)
	_, _ = rand.Read(b)
	return "p-" + hex.EncodeToString(b)
}

// Commands lists every command of the proposal, rebuilt from its actions.
func (p *Proposal) Commands() ([]string, error) {
	var out []string
	for _, a := range p.Actions {
		cmds, err := a.Commands()
		if err != nil {
			return nil, err
		}
		for _, c := range cmds {
			out = append(out, c.String())
		}
	}
	return out, nil
}

// Fingerprint binds a confirmation to the exact commands: the first 8 hex
// digits of the SHA-256 of the proposal id and its command lines. A person
// confirming non-interactively types it (`--confirm`), so a changed
// proposal cannot be applied with an old confirmation.
func (p *Proposal) Fingerprint() (string, error) {
	cmds, err := p.Commands()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(p.ID + "\n" + strings.Join(cmds, "\n")))
	return hex.EncodeToString(sum[:])[:8], nil
}

// Store is a directory of proposal files.
type Store struct{ Dir string }

func (s Store) path(id string) (string, error) {
	if !reID.MatchString(id) {
		return "", fmt.Errorf("invalid proposal id %q", id)
	}
	return filepath.Join(s.Dir, id+".json"), nil
}

// Save writes atomically. A pending proposal must pass Validate: no code
// path can store a proposal that `basalt apply` would refuse.
func (s Store) Save(p *Proposal) error {
	fn, err := s.path(p.ID)
	if err != nil {
		return err
	}
	if p.Status == Pending {
		if err := p.Validate(); err != nil {
			return fmt.Errorf("proposal %s: %w", p.ID, err)
		}
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	p.Updated = time.Now().UTC()
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	tmp := fn + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, fn)
}

// Load reads one proposal.
func (s Store) Load(id string) (*Proposal, error) {
	fn, err := s.path(id)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(fn)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("no proposal %s", id)
		}
		return nil, err
	}
	var p Proposal
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, fmt.Errorf("proposal %s: %w", id, err)
	}
	return &p, nil
}

// List returns proposals, newest first; status "" means all.
func (s Store) List(status string) ([]*Proposal, error) {
	ents, err := os.ReadDir(s.Dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []*Proposal
	for _, e := range ents {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		p, err := s.Load(strings.TrimSuffix(e.Name(), ".json"))
		if err != nil {
			continue
		}
		if status == "" || p.Status == status {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created.After(out[j].Created) })
	return out, nil
}

// FindOpen returns the pending proposal with this dedup key, if any.
func (s Store) FindOpen(key string) *Proposal {
	ps, _ := s.List(Pending)
	for _, p := range ps {
		if p.Key == key {
			return p
		}
	}
	return nil
}
