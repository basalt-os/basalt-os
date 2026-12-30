package report

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/explain"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/proposal"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/selinux"
)

// ContainerKind is the kind of a report about denials of a container on
// files, folders or devices of the host (selinux.ContainerGroup).
const ContainerKind = "selinux-container"

// ContainerCause is the cause of its facts (kind "selinux").
const ContainerCause = "container"

// RuntimeKind is the kind of the one note about harmless container
// runtime noise (selinux.GroupRuntime): never a proposal.
const RuntimeKind = "selinux-runtime"

// BasaltKind is the kind of a report about a denial of one of Basalt's own
// domains (selinux.GroupBasalt): a defect of Basalt to report.
const BasaltKind = "selinux-basalt"

// Causes of their facts (kind "selinux").
const (
	RuntimeCause = "runtime"
	BasaltCause  = "basalt"
)

// GroupKind is the proposal kind of a group of denials.
func GroupKind(g selinux.ContainerGroup) string {
	switch g.Kind {
	case selinux.GroupRuntime:
		return RuntimeKind
	case selinux.GroupBasalt:
		return BasaltKind
	}
	return ContainerKind
}

// Types of the person's files and of temporary files, for the advice on
// the relabel options.
var (
	homeTypes = map[string]bool{"user_home_t": true, "user_home_dir_t": true, "admin_home_t": true,
		"home_root_t": true, "xdg_data_t": true, "xdg_config_t": true, "xdg_cache_t": true}
	tmpTypes = map[string]bool{"user_tmp_t": true, "tmp_t": true, "tmpfs_t": true}
)

// ContainerFacts are the facts of a container report. They name no file
// of the person: only counts, programs, permissions and types.
func ContainerFacts(g selinux.ContainerGroup) *explain.Facts {
	cause := ContainerCause
	switch g.Kind {
	case selinux.GroupRuntime:
		cause = RuntimeCause
	case selinux.GroupBasalt:
		cause = BasaltCause
	}
	f := explain.New("selinux", cause, g.Domain)
	f.Set("domain", g.Domain).SetInt("count", g.Count).SetInt("objects", objectCount(g))
	f.Set("shape", g.Shape).Set("domains", strings.Join(g.Sources, ", "))
	f.Set("comms", strings.Join(g.Comms, ", ")).Set("perm", strings.Join(g.Perms, " "))
	f.Set("classes", strings.Join(g.Classes, " ")).Set("target_types", strings.Join(g.Targets, ", "))
	f.Set("run", g.Run)
	if !g.First.IsZero() {
		f.Set("first", g.First.UTC().Format(time.RFC3339)).Set("last", g.Last.UTC().Format(time.RFC3339))
	}
	files := false
	for _, c := range g.Classes {
		files = files || (c != "chr_file" && c != "blk_file")
	}
	if g.Devices {
		f.Set("devices", "yes")
	}
	if files {
		f.Set("files", "yes")
	}
	for _, t := range g.Targets {
		switch {
		case homeTypes[t]:
			f.Set("home", "yes")
		case tmpTypes[t]:
			f.Set("tmp", "yes")
		case t == "unlabeled_t" || t == "file_t":
			f.Set("unlabeled", "yes")
		}
	}
	if g.Permissive {
		f.Set("permissive", "yes")
	}
	f.Review = g.Kind != selinux.GroupRuntime
	return f
}

// objectCount is the number of files, folders and devices involved (at
// least one).
func objectCount(g selinux.ContainerGroup) int {
	return max(len(g.Objects), 1)
}

// ContainerTitle is the report's title: no file names.
func ContainerTitle(g selinux.ContainerGroup) string {
	switch g.Kind {
	case selinux.GroupRuntime:
		if g.Shape == selinux.ShapeStdioPipe {
			return "A container could not change the owner of its output pipes; nothing is broken"
		}
		return "Container networking looked into a FUSE folder and was stopped; nothing is broken"
	case selinux.GroupBasalt:
		return fmt.Sprintf("A Basalt component (%s) was blocked by SELinux: a problem in Basalt", g.Domain)
	}
	n := objectCount(g)
	if n == 1 {
		return fmt.Sprintf("A container (%s) could not use a folder or device of this computer", g.Domain)
	}
	return fmt.Sprintf("A container (%s) could not use %d files, folders or devices of this computer", g.Domain, n)
}

// FromContainer is the one report for a group of container denials. It
// proposes nothing: never a label rule, a boolean or a policy change. The
// names of the person's files are kept in PersonOnly (shown to the person
// by `basalt show`, never to agents). Runtime noise and denials of
// Basalt's own domains are reported the same way, with their own kind.
func FromContainer(source string, g selinux.ContainerGroup) *proposal.Proposal {
	p := base(source, GroupKind(g), g.Domain, g.Key())
	p.Facts = ContainerFacts(g)
	p.Title = ContainerTitle(g)
	switch g.Kind {
	case selinux.GroupRuntime:
		p.Report = "SELinux stopped a harmless step of a container runtime; the containers work and nothing needs to be done."
	case selinux.GroupBasalt:
		p.Report = "A Basalt component was blocked by SELinux. This is a problem in Basalt, not something you did. " +
			"Report it to the Basalt project with the output of basalt show for this report; no change is proposed."
	default:
		p.Report = "A container was given a folder or device of this computer without permission to use it, and SELinux kept it out; the files stay protected. " +
			"Start the container with the volume's relabel option (:z or :Z), or with --security-opt label=disable, if it should use them; otherwise nothing needs to be done."
	}
	p.Evidence = append(p.Evidence,
		"domain: "+orDash(strings.Join(sourcesOf(g), ", ")),
		"denials: "+strconv.Itoa(g.Count),
		"objects: "+strconv.Itoa(objectCount(g)),
		"programs: "+orDash(strings.Join(g.Comms, ", ")),
		"classes: "+orDash(strings.Join(g.Classes, ", ")),
		"permissions: "+orDash(strings.Join(g.Perms, ", ")),
		"target types: "+orDash(strings.Join(g.Targets, ", ")))
	switch {
	case g.Kind != selinux.GroupContainerHost:
	case g.Run != "":
		p.Evidence = append(p.Evidence, "container run (MCS level): "+g.Run)
	default:
		p.Evidence = append(p.Evidence, fmt.Sprintf("container run not known: denials of %s within %s", g.Domain, selinux.ContainerWindow))
	}
	if !g.First.IsZero() {
		p.Evidence = append(p.Evidence, "first: "+g.First.UTC().Format("2006-01-02 15:04:05 UTC"), "last: "+g.Last.UTC().Format("2006-01-02 15:04:05 UTC"))
	}
	if g.Kind == selinux.GroupBasalt && g.Raw != "" {
		p.Evidence = append(p.Evidence, "raw: "+g.Raw)
	}
	p.Extra = map[string]string{"domain": g.Domain, "run": g.Run}
	if g.Kind != selinux.GroupContainerHost {
		p.Extra["kind"], p.Extra["shape"] = g.Kind, g.Shape
		if g.Raw != "" {
			p.Extra["raw"] = g.Raw
		}
	}
	if len(g.Examples) > 0 || len(g.Objects) > 0 {
		p.PersonOnly = &proposal.PersonOnly{Examples: g.Examples, Objects: g.Objects}
	}
	p.Seen = g.Count
	switch {
	case g.Kind == selinux.GroupRuntime:
		p.Severity = 1
	case g.Kind == selinux.GroupBasalt:
		p.Severity = 3
	case g.Permissive:
		p.Severity = 1
	default:
		p.Severity = 2
	}
	return finish(p)
}

// sourcesOf are the source domains of a group (its domain when the list
// was not kept).
func sourcesOf(g selinux.ContainerGroup) []string {
	if len(g.Sources) > 0 {
		return g.Sources
	}
	if g.Domain != "" {
		return []string{g.Domain}
	}
	return nil
}

// ContainerGroupOf reads the group back from a stored report, so that a
// repeat can be folded into it.
func ContainerGroupOf(p *proposal.Proposal) selinux.ContainerGroup {
	g := selinux.ContainerGroup{Domain: p.Subject}
	if p.Extra != nil {
		g.Run = p.Extra["run"]
		g.Kind, g.Shape, g.Raw = p.Extra["kind"], p.Extra["shape"], p.Extra["raw"]
	}
	f := p.Facts
	if f == nil {
		return g
	}
	g.Count, _ = strconv.Atoi(f.V("count"))
	split := func(s, sep string) []string {
		if s == "" {
			return nil
		}
		return strings.Split(s, sep)
	}
	g.Sources = split(f.V("domains"), ", ")
	g.Comms = split(f.V("comms"), ", ")
	g.Perms = split(f.V("perm"), " ")
	g.Classes = split(f.V("classes"), " ")
	g.Targets = split(f.V("target_types"), ", ")
	g.Devices = f.V("devices") == "yes"
	g.Permissive = f.V("permissive") == "yes"
	g.First, _ = time.Parse(time.RFC3339, f.V("first"))
	g.Last, _ = time.Parse(time.RFC3339, f.V("last"))
	if p.PersonOnly != nil {
		g.Examples = append([]string(nil), p.PersonOnly.Examples...)
		g.Objects = append([]string(nil), p.PersonOnly.Objects...)
	}
	return g
}

// FoldContainer adds a repeat of the same container run (or window) to
// the stored report: the counts and the facts change, the report's
// identity (id, creation, status) stays.
func FoldContainer(p *proposal.Proposal, g selinux.ContainerGroup) {
	old := ContainerGroupOf(p)
	old.Merge(g)
	n := FromContainer(p.Source, old)
	p.Facts, p.Title, p.Report, p.Evidence, p.PersonOnly, p.Severity = n.Facts, n.Title, n.Report, n.Evidence, n.PersonOnly, n.Severity
	p.Seen = old.Count
	p.LastSeen = time.Now().UTC()
}
