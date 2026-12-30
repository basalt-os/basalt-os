package report

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/action"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/i18n"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/proposal"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/titles"
)

// Shown is a proposal as pending --json and show --json print it: the
// stored proposal, whose text stays the English reference for machines,
// and, where the reader's language translates it, the same text in that
// language for the desktop to show: title_local (the title), report_local
// (what is wrong, why and what applying will do, written from the facts),
// status_local (the status word) and checks_local (what each check of
// the result proves, in the order of result.checks) with
// checks_output_local (what each check observed, when that is a known word
// such as "enabled").
type Shown struct {
	*proposal.Proposal
	TitleLocal  string   `json:"title_local,omitempty"`
	ReportLocal string   `json:"report_local,omitempty"`
	StatusLocal string   `json:"status_local,omitempty"`
	ChecksLocal []string `json:"checks_local,omitempty"`
	// ChecksOutputLocal is result.checks[].output in the reader's
	// language, in the same order (a path or number stays as it is).
	ChecksOutputLocal []string `json:"checks_output_local,omitempty"`
}

// Localized is the view of p for a reader of tr's language.
func Localized(tr i18n.Tr, p *proposal.Proposal) Shown {
	if p.PersonOnly != nil && len(p.PersonOnly.Objects) > 0 {
		// The object identities only count repeats; the examples stay
		// (show --json is the person's view, as root).
		q := *p
		q.PersonOnly = &proposal.PersonOnly{Examples: p.PersonOnly.Examples}
		p = &q
	}
	s := Shown{Proposal: p}
	if tr.English() {
		return s
	}
	if t := titles.In(tr, p.Title); t != p.Title {
		s.TitleLocal = t
	}
	if r := Prose(tr, p); r != "" && r != Prose(i18n.Tr{}, p) {
		s.ReportLocal = r
	}
	if w := StatusWord(tr, p.Status); w != p.Status {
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

// Withheld replaces a secret in the published pending list.
const Withheld = "(withheld)"

// PendingJSON is the pending list as `basalt pending --json` prints it, in
// the reader language tr, for the file basalt-assistantd publishes for
// administrators without root (pending.json). Nothing secret may be in
// it: the one value a proposal keeps that is a secret, the SHA-512 crypt
// hash of a MOK enrollment's one-time password (mok.enroll's "hash"; a
// hash of 8 digits is easy to reverse), is replaced by Withheld wherever
// it appears (the action, a hint, any text). Proposals carry no other
// secret: licence texts are referred to by their hash, file contents are
// never stored, the confirmation code is not part of the list, and the
// report text was redacted when it was written (explain.Redact).
func PendingJSON(tr i18n.Tr, ps []*proposal.Proposal) ([]byte, error) {
	out := make([]Shown, len(ps))
	var secrets []string
	for i, p := range ps {
		// The published list carries no names of the person's files:
		// the desktop shows them from `basalt show`, as root.
		out[i] = Localized(tr, p.ForAgents())
		secrets = append(secrets, proposalSecrets(p)...)
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetIndent("", "  ")
	if err := enc.Encode(out); err != nil {
		return nil, err
	}
	s := b.String()
	for _, sec := range secrets {
		// The hash is [./$0-9A-Za-z]: JSON writes it as it is.
		s = strings.ReplaceAll(s, sec, Withheld)
	}
	return []byte(s), nil
}

func proposalSecrets(p *proposal.Proposal) []string {
	var out []string
	add := func(acts []action.Action) {
		for _, a := range acts {
			if a.Kind == action.MOKEnroll && len(a.Params["hash"]) >= 8 {
				out = append(out, a.Params["hash"])
			}
		}
	}
	add(p.Actions)
	for _, h := range p.Hints {
		add(h.Actions)
	}
	return out
}
