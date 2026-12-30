package updates

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

// DefaultPublishPath is where the outcome of the last check for updates is
// published for readers that may not read the assistant's state
// (/var/lib/basalt-assistant, root's alone): the Security and Activity
// app's status service. The directory has its own SELinux type
// (basalt_assistant_published_t) and holds nothing sensitive.
const DefaultPublishPath = "/var/lib/basalt-assistant-published/update-check.json"

// PublishedVersion is the version of the published document.
const PublishedVersion = 1

// Published is the published outcome of the last check: the fields of the
// Cache's "checked" and "check" that say whether every repository was
// checked, without anything a reader of a non-sensitive file should not
// see. The system's own repositories (Basalt's and Fedora's) keep their id
// and cause; a source the person added keeps only whether it worked and
// why not (no id, no name, no address); dnf's own words (detail) and the
// list error's text are left out.
type Published struct {
	Version int         `json:"version"`
	Checked string      `json:"checked,omitempty"`
	Check   *CheckState `json:"check,omitempty"`
}

// PublishedOf is the published form of a Cache.
func PublishedOf(c Cache) Published {
	p := Published{Version: PublishedVersion, Checked: c.Checked}
	if c.Check == nil {
		return p
	}
	k := *c.Check
	k.Repos = nil
	for _, r := range c.Check.Repos {
		if r.System() {
			r.Name, r.Detail = "", ""
		} else {
			r = RepoCheck{OK: r.OK, Cause: r.Cause, Lasting: r.Lasting}
		}
		k.Repos = append(k.Repos, r)
	}
	if k.ListError != "" {
		k.ListError = "the list of repositories could not be read"
	}
	p.Check = &k
	return p
}

// Publish writes the published form of c to path (mode 0644, through a
// temporary file of its own renamed over the old one, so a reader never
// sees half a file). The directory is shipped by the package (and
// tmpfiles); it is made here only when missing.
func Publish(path string, c Cache) error {
	if path == "" {
		return nil
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(PublishedOf(c), "", " ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".update-check-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	_, werr := tmp.Write(append(b, '\n'))
	cerr := tmp.Close()
	if werr != nil || cerr != nil {
		_ = os.Remove(name)
		return errors.Join(werr, cerr)
	}
	if err := os.Chmod(name, 0o644); err != nil {
		_ = os.Remove(name)
		return err
	}
	return os.Rename(name, path)
}
