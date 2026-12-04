package drivers

import (
	"errors"
	"fmt"
	"time"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/action"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/explain"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/proposal"
)

// ErrLicense: the Agreement a person accepted is not the one this driver
// ships (the desktop sends the SHA-256 of the text it showed).
var ErrLicense = errors.New("the license accepted is not the NVIDIA Driver License Agreement of this driver: read it again (basalt drivers license nvidia)")

// CheckAccepted compares the SHA-256 of the Agreement a person accepted
// with the one the driver ships ("" when the caller did not say: the
// command line shows where to read it, and the proposal records the hash
// of the text it ships either way).
func CheckAccepted(sha string) error {
	if sha != "" && sha != LicenseSHA256() {
		return ErrLicense
	}
	return nil
}

// MOKProposal builds the mok.enroll proposal that queues the Basalt kernel
// module CA, with a new one-time password: the proposal carries only its
// hash; the password is returned to show it to the person, once.
func MOKProposal(r Report, source string) (*proposal.Proposal, string, error) {
	sb := r.SecureBoot
	switch {
	case !sb.EFI || !sb.Enabled:
		return nil, "", ErrNothing{"Secure Boot is off: the NVIDIA module loads without enrolling a key"}
	case sb.CAEnrolled:
		return nil, "", ErrNothing{"the Basalt kernel module CA is already enrolled"}
	}
	otp, err := NewOTP()
	if err != nil {
		return nil, "", err
	}
	salt, err := NewSalt()
	if err != nil {
		return nil, "", err
	}
	a := action.Action{Kind: action.MOKEnroll, Params: map[string]string{"cert": action.ModuleCAName, "hash": SHA512Crypt(otp, salt)}}
	if err := a.Validate(); err != nil {
		return nil, "", err
	}
	now := time.Now().UTC()
	f := explain.New("secureboot", "enroll", action.ModuleCAName)
	p := &proposal.Proposal{ID: proposal.NewID(), Created: now, Updated: now, LastSeen: now, Seen: 1, Source: source,
		// One open enrollment at a time: a new password replaces the
		// proposal of the one before it (basalt-secureboot also replaces a
		// request still waiting at the console).
		Kind: "secureboot", Subject: action.ModuleCAName, Key: "secureboot:mok:enroll", Status: proposal.Pending,
		Title: "enroll the Basalt kernel module CA for Secure Boot", Facts: f, Actions: []action.Action{a}, Severity: 1,
		NeedsReview: source != "cli"}
	p.Evidence = append(p.Evidence, "Secure Boot: "+sbWords(sb),
		"certificate: "+ModuleCA+" (basalt-secureboot status shows its subject and fingerprint)",
		"one-time password: shown once to the person who asked; only its SHA-512 crypt hash is kept, by the firmware, until the next start")
	return p, otp, nil
}

// RemoveProposal builds the driver.remove proposal for the installed driver.
func RemoveProposal(r Report, source string) (*proposal.Proposal, error) {
	st := r.State
	if st.Installed == "" {
		return nil, ErrNothing{"the NVIDIA driver is not installed"}
	}
	variant := "display"
	if st.Installed == "nvidia-driver-compute" {
		variant = "compute"
	}
	a := action.Action{Kind: action.DriverRemove, Params: map[string]string{"driver": "nvidia", "variant": variant}}
	if err := a.Validate(); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	f := explain.New("driver", "remove", "nvidia")
	f.Set("version", st.Version).Set("variant", variant)
	p := &proposal.Proposal{ID: proposal.NewID(), Created: now, Updated: now, LastSeen: now, Seen: 1, Source: source,
		Kind: "driver", Subject: "nvidia", Key: "driver:nvidia:remove", Status: proposal.Pending,
		Title: fmt.Sprintf("remove the NVIDIA driver %s", st.Version), Facts: f, Actions: []action.Action{a}, Severity: 1,
		NeedsReview: source != "cli"}
	p.Evidence = append(p.Evidence, fmt.Sprintf("installed: %s %s, state %s", st.Installed, st.Version, st.Mode))
	if st.Snapshot != "" {
		p.Evidence = append(p.Evidence, "snapshot "+st.Snapshot+" from before the install stays; a rollback is the other way back")
	}
	return p, nil
}
