package quick

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/i18n"
)

// Answer is one built-in answer.
type Answer struct {
	Intent string `json:"intent"`
	// Text is what the screen shows; Spoken is a shorter sentence for the
	// voice (no symbols or abbreviations a synthesizer reads badly).
	Text   string `json:"text"`
	Spoken string `json:"spoken"`
	// Lang is the language of the answer ("" for English).
	Lang string `json:"lang"`
}

// Sources is where the answers read from. The zero value reads this
// computer; tests point Root at a fixture tree and replace the rest.
type Sources struct {
	Root string // prefix of /sys, /proc, /etc ("" is /)
	Now  func() time.Time
	// Run runs a read-only command (nmcli) and returns its output.
	Run func(ctx context.Context, argv ...string) (string, error)
	// Statfs returns the size and the free space for a person of the file
	// system that holds path.
	Statfs func(path string) (total, avail uint64, err error)
}

func (s Sources) path(p string) string { return filepath.Join(s.Root, p) }

func (s Sources) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s Sources) run(ctx context.Context, argv ...string) (string, error) {
	if s.Run != nil {
		return s.Run(ctx, argv...)
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.Output()
	return string(out), err
}

func (s Sources) statfs(p string) (uint64, uint64, error) {
	if s.Statfs != nil {
		return s.Statfs(p)
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(p, &st); err != nil {
		return 0, 0, err
	}
	return st.Blocks * uint64(st.Bsize), st.Bavail * uint64(st.Bsize), nil
}

// Ask matches a request and answers it in tr's language. ok is false
// when the request is not one of the fixed questions.
func Ask(ctx context.Context, text string, tr i18n.Tr, src Sources) (Answer, bool) {
	intent, ok := Match(text)
	if !ok {
		return Answer{}, false
	}
	return Respond(ctx, intent, tr, src), true
}

// Respond answers one intent.
func Respond(ctx context.Context, intent string, tr i18n.Tr, src Sources) Answer {
	a := Answer{Intent: intent, Lang: tr.Lang()}
	now := src.now()
	switch intent {
	case Time:
		a.Text = fmt.Sprintf(tr.N("It is %s.", "It is %s.", now.Hour()), clock(tr, now))
		a.Spoken = a.Text
	case Date:
		a.Text = fmt.Sprintf(tr.T("Today is %s."), longDate(tr, now))
		a.Spoken = a.Text
	case Weekday:
		a.Text = fmt.Sprintf(tr.T("Today is %s."), weekday(tr, now.Weekday()))
		a.Spoken = a.Text
	case TimeZone:
		a.Text, a.Spoken = timeZone(tr, src, now)
	case Battery:
		a.Text, a.Spoken = battery(tr, src)
	case Uptime:
		a.Text, a.Spoken = uptime(tr, src)
	case DiskFree:
		a.Text, a.Spoken = diskFree(tr, src)
	case Network:
		a.Text, a.Spoken = network(ctx, tr, src)
	case Version:
		a.Text, a.Spoken = version(tr, src)
	case Hardware:
		a.Text, a.Spoken = hardware(tr, src)
	}
	return a
}

// fill replaces {name} tokens: a word order a language decides (the
// catalog translates the pattern) without positional printf verbs.
func fill(pattern string, kv ...string) string {
	return strings.NewReplacer(kv...).Replace(pattern)
}

func clock(tr i18n.Tr, t time.Time) string {
	h12 := t.Hour() % 12
	if h12 == 0 {
		h12 = 12
	}
	ampm := tr.T("AM")
	if t.Hour() >= 12 {
		ampm = tr.T("PM")
	}
	// TRANSLATORS: the clock: {h24} 0-23, {hh24} 00-23, {h12} 1-12,
	// {mm} the minutes, {ampm} AM or PM.
	return fill(tr.T("{h12}:{mm} {ampm}"), "{h24}", strconv.Itoa(t.Hour()), "{hh24}", fmt.Sprintf("%02d", t.Hour()),
		"{h12}", strconv.Itoa(h12), "{mm}", fmt.Sprintf("%02d", t.Minute()), "{ampm}", ampm)
}

func longDate(tr i18n.Tr, t time.Time) string {
	// TRANSLATORS: a date: {weekday} and {month} are translated names,
	// {day} the day of the month, {year} the year.
	return fill(tr.T("{weekday}, {month} {day}, {year}"), "{weekday}", weekday(tr, t.Weekday()),
		"{month}", month(tr, t.Month()), "{day}", strconv.Itoa(t.Day()), "{year}", strconv.Itoa(t.Year()))
}

func weekday(tr i18n.Tr, d time.Weekday) string {
	switch d {
	case time.Sunday:
		return tr.T("Sunday")
	case time.Monday:
		return tr.T("Monday")
	case time.Tuesday:
		return tr.T("Tuesday")
	case time.Wednesday:
		return tr.T("Wednesday")
	case time.Thursday:
		return tr.T("Thursday")
	case time.Friday:
		return tr.T("Friday")
	}
	return tr.T("Saturday")
}

func month(tr i18n.Tr, m time.Month) string {
	switch m {
	case time.January:
		return tr.T("January")
	case time.February:
		return tr.T("February")
	case time.March:
		return tr.T("March")
	case time.April:
		return tr.T("April")
	case time.May:
		return tr.T("May")
	case time.June:
		return tr.T("June")
	case time.July:
		return tr.T("July")
	case time.August:
		return tr.T("August")
	case time.September:
		return tr.T("September")
	case time.October:
		return tr.T("October")
	case time.November:
		return tr.T("November")
	}
	return tr.T("December")
}

// zoneName is the system's time zone: TZ, else the zoneinfo name
// /etc/localtime links to.
func zoneName(src Sources) string {
	if src.Root == "" {
		if tz := strings.TrimPrefix(os.Getenv("TZ"), ":"); tz != "" && !strings.HasPrefix(tz, "/") {
			return tz
		}
	}
	if l, err := os.Readlink(src.path("/etc/localtime")); err == nil {
		if i := strings.Index(l, "zoneinfo/"); i >= 0 {
			return l[i+len("zoneinfo/"):]
		}
	}
	return ""
}

func timeZone(tr i18n.Tr, src Sources, now time.Time) (string, string) {
	name := zoneName(src)
	_, off := now.Zone()
	sign, spokenSign := "+", tr.T("plus")
	if off < 0 {
		sign, spokenSign, off = "-", tr.T("minus"), -off
	}
	h, m := off/3600, off%3600/60
	utc := fmt.Sprintf("UTC%s%02d:%02d", sign, h, m)
	spokenOff := tr.T("UTC")
	if off != 0 {
		spokenOff = fmt.Sprintf(tr.N("UTC %s %d hour", "UTC %s %d hours", h), spokenSign, h)
		if m != 0 {
			spokenOff += " " + fmt.Sprintf(tr.N("%d minute", "%d minutes", m), m)
		}
	}
	if name == "" || name == "UTC" || name == "Etc/UTC" {
		name = "UTC"
		return fmt.Sprintf(tr.T("Your time zone is %s."), utc), fmt.Sprintf(tr.T("Your time zone is %s."), spokenOff)
	}
	place := strings.NewReplacer("/", ", ", "_", " ").Replace(name)
	return fmt.Sprintf(tr.T("Your time zone is %s (%s)."), name, utc),
		fmt.Sprintf(tr.T("Your time zone is %s, %s."), place, spokenOff)
}

// percent is a number with the percent sign and its spoken form.
func percent(tr i18n.Tr, n int) (string, string) {
	return fmt.Sprintf(tr.T("%d%%"), n), fmt.Sprintf(tr.T("%d percent"), n)
}

func readTrim(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func battery(tr i18n.Tr, src Sources) (string, string) {
	dir := src.path("/sys/class/power_supply")
	ents, _ := os.ReadDir(dir)
	var caps []int
	status, ac := "", false
	for _, e := range ents {
		d := filepath.Join(dir, e.Name())
		switch readTrim(filepath.Join(d, "type")) {
		case "Mains":
			ac = ac || readTrim(filepath.Join(d, "online")) == "1"
		case "Battery":
			// A mouse's or a headset's battery (scope Device) is not
			// the computer's.
			if readTrim(filepath.Join(d, "scope")) == "Device" {
				continue
			}
			c, err := strconv.Atoi(readTrim(filepath.Join(d, "capacity")))
			if err != nil {
				continue
			}
			caps = append(caps, c)
			switch st := readTrim(filepath.Join(d, "status")); {
			case st == "Charging":
				status = st
			case status == "" || status == "Full":
				status = st
			}
		}
	}
	if len(caps) == 0 {
		if ac {
			t := tr.T("This computer has no battery: it runs on mains power.")
			return t, t
		}
		t := tr.T("This computer has no battery.")
		return t, t
	}
	sum := 0
	for _, c := range caps {
		sum += c
	}
	n := sum / len(caps)
	p, sp := percent(tr, n)
	switch {
	case status == "Charging":
		return fmt.Sprintf(tr.T("The battery is at %s and charging."), p), fmt.Sprintf(tr.T("The battery is at %s and charging."), sp)
	case status == "Full" || (status == "Not charging" && n >= 95):
		return fmt.Sprintf(tr.T("The battery is full (%s)."), p), tr.T("The battery is full.")
	case status == "Not charging" && ac:
		return fmt.Sprintf(tr.T("The battery is at %s, plugged in but not charging."), p),
			fmt.Sprintf(tr.T("The battery is at %s, plugged in but not charging."), sp)
	case status == "Discharging" || !ac:
		return fmt.Sprintf(tr.T("The battery is at %s, running on battery."), p), fmt.Sprintf(tr.T("The battery is at %s."), sp)
	}
	return fmt.Sprintf(tr.T("The battery is at %s."), p), fmt.Sprintf(tr.T("The battery is at %s."), sp)
}

// span writes a duration as days, hours and minutes ("3 days, 4 hours
// and 12 minutes").
func span(tr i18n.Tr, d time.Duration) string {
	mins := int(d / time.Minute)
	days, hours, m := mins/(24*60), mins/60%24, mins%60
	var parts []string
	if days > 0 {
		parts = append(parts, fmt.Sprintf(tr.N("%d day", "%d days", days), days))
	}
	if hours > 0 {
		parts = append(parts, fmt.Sprintf(tr.N("%d hour", "%d hours", hours), hours))
	}
	if m > 0 && days == 0 {
		parts = append(parts, fmt.Sprintf(tr.N("%d minute", "%d minutes", m), m))
	}
	switch len(parts) {
	case 0:
		return tr.T("less than a minute")
	case 1:
		return parts[0]
	}
	return fmt.Sprintf(tr.T("%s and %s"), strings.Join(parts[:len(parts)-1], ", "), parts[len(parts)-1])
}

func uptime(tr i18n.Tr, src Sources) (string, string) {
	f := strings.Fields(readTrim(src.path("/proc/uptime")))
	if len(f) == 0 {
		t := tr.T("I could not read how long the computer has been on.")
		return t, t
	}
	sec, err := strconv.ParseFloat(f[0], 64)
	if err != nil {
		t := tr.T("I could not read how long the computer has been on.")
		return t, t
	}
	since := span(tr, time.Duration(sec*float64(time.Second)))
	t := fmt.Sprintf(tr.T("The computer was started %s ago."), since)
	return t, t
}

// size writes a byte count in GB or MB with the language's decimal mark,
// and its spoken form.
func size(tr i18n.Tr, b uint64) (string, string) {
	const gb, mb = 1e9, 1e6
	num := func(v float64) string {
		if v >= 10 {
			return strconv.FormatFloat(v, 'f', 0, 64)
		}
		s := strconv.FormatFloat(v, 'f', 1, 64)
		whole, frac, _ := strings.Cut(s, ".")
		if frac == "0" {
			return whole
		}
		// TRANSLATORS: a number with one decimal: {whole} and {fraction}.
		return fill(tr.T("{whole}.{fraction}"), "{whole}", whole, "{fraction}", frac)
	}
	if float64(b) >= gb {
		v := num(float64(b) / gb)
		return fmt.Sprintf(tr.T("%s GB"), v), fmt.Sprintf(tr.T("%s gigabytes"), v)
	}
	v := num(float64(b) / mb)
	return fmt.Sprintf(tr.T("%s MB"), v), fmt.Sprintf(tr.T("%s megabytes"), v)
}

func diskFree(tr i18n.Tr, src Sources) (string, string) {
	total, avail, err := src.statfs(src.path("/"))
	if err != nil || total == 0 {
		t := tr.T("I could not read the free space of the system disk.")
		return t, t
	}
	fa, sa := size(tr, avail)
	ft, st := size(tr, total)
	text := fmt.Sprintf(tr.T("%s free of %s on the system disk."), fa, ft)
	spoken := fmt.Sprintf(tr.T("%s free of %s."), sa, st)
	// A separate /home (its own partition) has its own free space; a
	// btrfs subvolume of the same volume reports the same numbers.
	if ht, ha, err := src.statfs(src.path("/home")); err == nil && ht > 0 && (ht != total || ha != avail) {
		fa, _ := size(tr, ha)
		ft, _ := size(tr, ht)
		text += " " + fmt.Sprintf(tr.T("Personal files (/home): %s free of %s."), fa, ft)
	}
	return text, spoken
}

// nmcliFields splits a line of nmcli -t output (fields separated by
// colons, a colon in a value escaped as \:).
func nmcliFields(line string) []string {
	var out []string
	var b strings.Builder
	esc := false
	for _, r := range line {
		switch {
		case esc:
			b.WriteRune(r)
			esc = false
		case r == '\\':
			esc = true
		case r == ':':
			out = append(out, b.String())
			b.Reset()
		default:
			b.WriteRune(r)
		}
	}
	return append(out, b.String())
}

// network reads NetworkManager's own state: no packet is sent to find
// out (the connectivity it reports is from its own last check, when that
// is on).
func network(ctx context.Context, tr i18n.Tr, src Sources) (string, string) {
	out, err := src.run(ctx, "nmcli", "-t", "-f", "STATE,CONNECTIVITY", "general")
	if err != nil {
		t := tr.T("I could not ask NetworkManager about the network.")
		return t, t
	}
	f := nmcliFields(strings.TrimSpace(out))
	state, conn := f[0], ""
	if len(f) > 1 {
		conn = f[1]
	}
	ssid := ""
	if w, err := src.run(ctx, "nmcli", "-t", "-f", "ACTIVE,SSID", "device", "wifi", "list", "--rescan", "no"); err == nil {
		sc := bufio.NewScanner(strings.NewReader(w))
		for sc.Scan() {
			if f := nmcliFields(sc.Text()); len(f) >= 2 && f[0] == "yes" && f[1] != "" {
				ssid = f[1]
				break
			}
		}
	}
	on := func(online, noWifi string) string {
		if ssid != "" {
			return fmt.Sprintf(online, ssid)
		}
		return noWifi
	}
	var t string
	switch {
	case conn == "portal":
		t = on(tr.T("You are on the Wi-Fi network %s, but it asks you to sign in on a web page before the internet works."),
			tr.T("The network asks you to sign in on a web page before the internet works."))
	case state == "connected" && conn != "none" && conn != "limited":
		t = on(tr.T("You are online, on the Wi-Fi network %s."), tr.T("You are online, on a wired or mobile connection."))
	case strings.HasPrefix(state, "connected"), conn == "limited":
		t = on(tr.T("You are on the Wi-Fi network %s, but the internet cannot be reached."),
			tr.T("You are on a network, but the internet cannot be reached."))
	case state == "asleep":
		t = tr.T("Networking is off.")
	case state == "disconnected" || state == "disconnecting":
		t = tr.T("You are offline: no network is connected.")
	case state == "connecting":
		t = tr.T("The computer is connecting to a network.")
	default:
		t = tr.T("I could not tell whether you are online.")
	}
	return t, t
}

// osRelease reads the fields of os-release.
func osRelease(src Sources) map[string]string {
	out := map[string]string{}
	f, err := os.Open(src.path("/etc/os-release"))
	if err != nil {
		if f, err = os.Open(src.path("/usr/lib/os-release")); err != nil {
			return out
		}
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), "=")
		if !ok {
			continue
		}
		out[k] = strings.Trim(v, `"'`)
	}
	return out
}

func version(tr i18n.Tr, src Sources) (string, string) {
	r := osRelease(src)
	name := r["PRETTY_NAME"]
	if name == "" {
		name = strings.TrimSpace(r["NAME"] + " " + r["VERSION"])
	}
	if name == "" {
		t := tr.T("I could not read the system's version.")
		return t, t
	}
	edition := ""
	switch r["VARIANT_ID"] {
	case "desktop":
		edition = tr.T("desktop edition")
	case "server":
		edition = tr.T("server edition")
	}
	kernel := readTrim(src.path("/proc/sys/kernel/osrelease"))
	text := name
	spoken := name
	if edition != "" {
		text = fmt.Sprintf(tr.T("%s, %s"), name, edition)
		spoken = text
	}
	if kernel != "" {
		text = fmt.Sprintf(tr.T("This is %s, Linux kernel %s."), text, kernel)
	} else {
		text = fmt.Sprintf(tr.T("This is %s."), text)
	}
	return text, fmt.Sprintf(tr.T("This is %s."), spoken)
}

func hardware(tr i18n.Tr, src Sources) (string, string) {
	model, threads := "", 0
	if f, err := os.Open(src.path("/proc/cpuinfo")); err == nil {
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			k, v, ok := strings.Cut(sc.Text(), ":")
			if !ok {
				continue
			}
			switch strings.TrimSpace(k) {
			case "processor":
				threads++
			case "model name":
				if model == "" {
					model = strings.Join(strings.Fields(v), " ")
				}
			}
		}
		f.Close()
	}
	mem := map[string]uint64{}
	if f, err := os.Open(src.path("/proc/meminfo")); err == nil {
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			f := strings.Fields(sc.Text())
			if len(f) >= 2 {
				n, err := strconv.ParseUint(f[1], 10, 64)
				if err == nil {
					mem[strings.TrimSuffix(f[0], ":")] = n * 1024
				}
			}
		}
		f.Close()
	}
	var text, spoken []string
	if model != "" {
		text = append(text, fmt.Sprintf(tr.N("Processor: %s, %d thread.", "Processor: %s, %d threads.", threads), model, threads))
		// A synthesizer reads "(R)" and "(TM)" letter by letter.
		plain := strings.Join(strings.Fields(strings.NewReplacer("(R)", "", "(r)", "", "(TM)", "", "(tm)", "").Replace(model)), " ")
		spoken = append(spoken, fmt.Sprintf(tr.N("The processor is %s, with %d thread.", "The processor is %s, with %d threads.", threads), plain, threads))
	}
	if total := mem["MemTotal"]; total > 0 {
		used := total - min(mem["MemAvailable"], total)
		fu, su := size(tr, used)
		ft, st := size(tr, total)
		text = append(text, fmt.Sprintf(tr.T("Memory: %s in use of %s."), fu, ft))
		spoken = append(spoken, fmt.Sprintf(tr.T("%s of memory in use, of %s."), su, st))
	}
	if len(text) == 0 {
		t := tr.T("I could not read the processor and memory.")
		return t, t
	}
	return strings.Join(text, " "), strings.Join(spoken, " ")
}
