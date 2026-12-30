package selinux

import (
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
)

// containerDomains are the process types of unprivileged containers: the
// members of the attribute container_domain in container-selinux (2.251,
// Fedora 44: `seinfo -a container_domain -x`). A privileged container
// (spc_t, --privileged or label=disable) is not confined and never shows
// up here.
var containerDomains = map[string]bool{
	"container_t": true, "container_init_t": true, "container_kvm_t": true, "container_userns_t": true,
	"container_logreader_t": true, "container_logwriter_t": true, "container_engine_t": true,
	"container_device_t": true, "container_device_plugin_t": true, "container_device_plugin_init_t": true,
}

// ContainerDomain reports a process type of an unprivileged container.
func ContainerDomain(t string) bool { return containerDomains[t] }

// containerObjectType reports a file type the container policy gives to
// containers themselves (container_file_t, container_ro_file_t, the
// runtime's own files): a denial on one of those is not "a folder of this
// computer that was handed to a container".
func containerObjectType(t string) bool { return strings.HasPrefix(t, "container_") }

// ContainerHost reports a denial of an unprivileged container on a file,
// directory or device of the host (the person's files, a temporary
// directory, an unlabeled disk, a device node): the classic bind mount
// without the relabel option. The policy is right to stop it; the fix is
// in how the container is started, never a label rule or a boolean.
func (a AVC) ContainerHost() bool {
	return ContainerDomain(a.SType()) && a.IsFile() && !containerObjectType(a.TType())
}

// Level is the MLS/MCS level of the source context ("s0:c312,c521").
func (a AVC) Level() string {
	parts := strings.SplitN(a.SContext, ":", 4)
	if len(parts) == 4 {
		return parts[3]
	}
	return ""
}

// ContainerRun identifies one container run: podman and the other engines
// give every container its own pair of MCS categories, so the level of the
// source context names the run. "" when the level has no categories (a
// container started with a fixed level), and the run cannot be known.
func (a AVC) ContainerRun() string {
	l := a.Level()
	if strings.Contains(l, ":c") {
		return l
	}
	return ""
}

// deviceClass reports a device node.
func deviceClass(c string) bool { return c == "chr_file" || c == "blk_file" }

// ContainerExamples is how many example names a container report keeps.
const ContainerExamples = 5

// ContainerWindow is how far apart denials of the same container domain
// may be to belong to one report when the run is not known.
const ContainerWindow = 30 * time.Minute

// ContainerGroup is every denial of one container run (or, when the run
// cannot be known, of one domain within ContainerWindow) on objects of
// the host.
type ContainerGroup struct {
	Domain string    `json:"domain"`
	Run    string    `json:"run,omitempty"` // the MCS level; "" when unknown
	Count  int       `json:"count"`         // denials
	First  time.Time `json:"first"`
	Last   time.Time `json:"last"`
	// Comms, Classes, Perms and Targets: programs, object classes,
	// permissions and target types, sorted, without repeats.
	Comms   []string `json:"comms,omitempty"`
	Classes []string `json:"classes,omitempty"`
	Perms   []string `json:"perms,omitempty"`
	Targets []string `json:"targets,omitempty"`
	Devices bool     `json:"devices,omitempty"` // a device node was among them
	// Objects are the identities of the denied objects (device and
	// inode, or the name): their number is how many files, folders and
	// devices were involved. Names of the person's files: never shown to
	// agents (see proposal.PersonOnly).
	Objects []string `json:"objects,omitempty"`
	// Examples are a few object names, for the person only.
	Examples []string `json:"examples,omitempty"`
	// Permissive: every denial was in permissive mode (nothing was
	// actually stopped).
	Permissive bool `json:"permissive,omitempty"`
}

// Key is the report's dedup key: the domain and the run, or the domain
// and the start of the window when the run is not known.
func (c ContainerGroup) Key() string {
	if c.Run != "" {
		return "avc-container:" + c.Domain + ":" + c.Run
	}
	return "avc-container:" + c.Domain + ":window:" + c.First.UTC().Format("20060102T150405")
}

// objectID names one denied object: its inode on its device when the
// record has them, else its path or name.
func objectID(a AVC) string {
	if a.Ino != 0 {
		return a.Dev + ":" + strconv.FormatUint(a.Ino, 10)
	}
	if a.Path != "" {
		return a.Path
	}
	return a.Name
}

// exampleName is the name a person recognizes: the last component (an
// AVC path of a container is the path inside the container, which does
// not exist on the host).
func exampleName(a AVC) string {
	n := a.Name
	if a.Path != "" {
		n = path.Base(a.Path)
	}
	if n == "" || n == "/" || n == "." {
		return ""
	}
	return n
}

func addSorted(xs []string, x string) []string {
	if x == "" {
		return xs
	}
	i := sort.SearchStrings(xs, x)
	if i < len(xs) && xs[i] == x {
		return xs
	}
	xs = append(xs, "")
	copy(xs[i+1:], xs[i:])
	xs[i] = x
	return xs
}

// MaxContainerObjects bounds the identities a group keeps (a container
// that hits a million files stays one small report; the count of
// denials stays exact).
const MaxContainerObjects = 4096

// add folds one denial into the group.
func (c *ContainerGroup) add(a AVC) {
	if c.Count == 0 {
		c.First, c.Last, c.Permissive = a.Time, a.Time, a.Permissive
	}
	c.Count++
	if a.Time.Before(c.First) {
		c.First = a.Time
	}
	if a.Time.After(c.Last) {
		c.Last = a.Time
	}
	c.Permissive = c.Permissive && a.Permissive
	c.Comms = addSorted(c.Comms, a.Comm)
	c.Classes = addSorted(c.Classes, a.Class)
	for _, p := range a.Perms {
		c.Perms = addSorted(c.Perms, p)
	}
	c.Targets = addSorted(c.Targets, a.TType())
	c.Devices = c.Devices || deviceClass(a.Class)
	id := objectID(a)
	n := len(c.Objects)
	if len(c.Objects) < MaxContainerObjects {
		c.Objects = addSorted(c.Objects, id)
	}
	if len(c.Objects) > n && len(c.Examples) < ContainerExamples {
		if e := exampleName(a); e != "" {
			c.Examples = append(c.Examples, e)
		}
	}
}

// Merge folds another group of the same report into c (a repeat of the
// same run found later).
func (c *ContainerGroup) Merge(o ContainerGroup) {
	if c.Count == 0 {
		*c = o
		return
	}
	if o.Count == 0 {
		return
	}
	c.Count += o.Count
	if o.First.Before(c.First) {
		c.First = o.First
	}
	if o.Last.After(c.Last) {
		c.Last = o.Last
	}
	c.Permissive = c.Permissive && o.Permissive
	for _, x := range o.Comms {
		c.Comms = addSorted(c.Comms, x)
	}
	for _, x := range o.Classes {
		c.Classes = addSorted(c.Classes, x)
	}
	for _, x := range o.Perms {
		c.Perms = addSorted(c.Perms, x)
	}
	for _, x := range o.Targets {
		c.Targets = addSorted(c.Targets, x)
	}
	c.Devices = c.Devices || o.Devices
	for _, x := range o.Objects {
		if len(c.Objects) >= MaxContainerObjects {
			break
		}
		c.Objects = addSorted(c.Objects, x)
	}
	for _, e := range o.Examples {
		if len(c.Examples) >= ContainerExamples {
			break
		}
		dup := false
		for _, x := range c.Examples {
			dup = dup || x == e
		}
		if !dup {
			c.Examples = append(c.Examples, e)
		}
	}
}

// SplitContainer takes the denials of unprivileged containers on objects
// of the host out of avcs and groups them: one group per container run,
// or per domain within window when the run is not known. The other
// denials come back in their order.
func SplitContainer(avcs []AVC, window time.Duration) (groups []ContainerGroup, rest []AVC) {
	var mine []AVC
	for _, a := range avcs {
		if a.ContainerHost() {
			mine = append(mine, a)
		} else {
			rest = append(rest, a)
		}
	}
	if len(mine) == 0 {
		return nil, rest
	}
	sort.SliceStable(mine, func(i, j int) bool { return mine[i].Time.Before(mine[j].Time) })
	byRun := map[string]int{}
	lastWindow := map[string]int{} // domain -> the group of its open window
	for _, a := range mine {
		dom, run := a.SType(), a.ContainerRun()
		if run != "" {
			k := dom + "\x00" + run
			i, ok := byRun[k]
			if !ok {
				i = len(groups)
				byRun[k] = i
				groups = append(groups, ContainerGroup{Domain: dom, Run: run})
			}
			groups[i].add(a)
			continue
		}
		i, ok := lastWindow[dom]
		if !ok || a.Time.Sub(groups[i].Last) > window {
			i = len(groups)
			lastWindow[dom] = i
			groups = append(groups, ContainerGroup{Domain: dom})
		}
		groups[i].add(a)
	}
	return groups, rest
}
