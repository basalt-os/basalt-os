package drivers

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/action"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/explain"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/proposal"
)

// ErrLicense: the Agreement a person accepted is not the one this driver
// ships (the desktop sends the SHA-256 of the text it showed).
var ErrLicense = errors.New("the license accepted is not the NVIDIA Driver License Agreement of this driver: read it again (basalt drivers license nvidia)")

// LicenseEvidence is the record of the license hash a request carried. It
// says who sent it and makes no claim that the person accepted the
// Agreement: any administrator's program can send the hash, which is
// public. The person accepts it when approving the install, whose approval
// shows the license's hash.
func LicenseEvidence(name, sha, requester string) string {
	return "license: " + name + ", SHA-256 " + sha + "; the request said this text was shown in full (sent by " + requester +
		"); the person accepts it by approving this install"
}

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
	hash := SHA512Crypt(otp, salt)
	a := action.Action{Kind: action.MOKEnroll, Params: map[string]string{"cert": action.ModuleCAName, "hash": hash, "check": action.MOKCheck(hash)}}
	if err := a.Validate(); err != nil {
		return nil, "", err
	}
	now := time.Now().UTC()
	f := explain.New("secureboot", "enroll", action.ModuleCAName)
	p := &proposal.Proposal{ID: proposal.NewID(), Created: now, Updated: now, LastSeen: now, Seen: 1, Source: source,
		// One open enrollment at a time: a new password gets a new
		// proposal and closes the one before it (the command line does
		// that), never a new hash under the old id; basalt-secureboot also
		// replaces a request still waiting at the console.
		Kind: "secureboot", Subject: action.ModuleCAName, Key: "secureboot:mok:enroll", Status: proposal.Pending,
		Title: "enroll the Basalt kernel module CA for Secure Boot", Facts: f, Actions: []action.Action{a}, Severity: 1,
		NeedsReview: source != "cli"}
	p.Evidence = append(p.Evidence, "Secure Boot: "+sbWords(sb),
		"certificate: "+ModuleCA+" (basalt-secureboot status shows its subject and fingerprint)",
		"one-time password: shown once to the person who asked; only its SHA-512 crypt hash is kept, by the firmware, until the next start",
		"check code "+a.Params["check"]+": shown with the password and in the approval; a proposal with another code is not the one the password belongs to")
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
	switch {
	case len(st.RemoveAlso) > 0:
		p.Evidence = append(p.Evidence, "dnf also removes these installed packages, which need the driver: "+strings.Join(st.RemoveAlso, ", "))
	case st.RemoveAlsoUnknown:
		p.Evidence = append(p.Evidence, "the packages that need the driver could not be listed here: dnf removes any that do, together with the driver")
	}
	p.Evidence = append(p.Evidence, "the snapshot taken before the removal brings back everything it removed")
	if st.Snapshot != "" {
		p.Evidence = append(p.Evidence, "snapshot "+st.Snapshot+" from before the install stays; a rollback is the other way back")
	}
	return p, nil
}
