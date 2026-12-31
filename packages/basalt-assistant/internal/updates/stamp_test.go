package updates

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The first check after an installation (basalt-updates-first-check.timer)
// runs while the stamp is missing: only a check whose repositories
// answered writes it, never one that could not reach them.
func TestCheckedStampOnlyAfterAnAnswer(t *testing.T) {
	for state, want := range map[string]bool{
		CheckOK: true, CheckFailed: true,
		CheckOffline: false, CheckIncomplete: false, CheckRunning: false, CheckNever: false, "": false,
	} {
		if got := Answered(CheckState{State: state}); got != want {
			t.Errorf("Answered(%q) = %v, want %v", state, got, want)
		}
	}
	dir := t.TempDir()
	s := Sys{CachePath: filepath.Join(dir, "state", "updates.json")}
	if s.StampPath() != filepath.Join(dir, "state", CheckedStamp) {
		t.Fatalf("stamp path %s", s.StampPath())
	}
	if _, err := os.Stat(s.StampPath()); err == nil {
		t.Fatal("stamp before any check")
	}
	if err := MarkChecked(s); err != nil {
		t.Fatal(err)
	}
	if err := MarkChecked(s); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(s.StampPath()); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("stamp %v %v", st, err)
	}
}

// The timer's condition names the stamp the check writes.
func TestFirstCheckTimerNamesTheStamp(t *testing.T) {
	b, err := os.ReadFile("../../dist/basalt-updates-first-check.timer")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{
		"ConditionPathExists=!/var/lib/basalt-assistant/" + CheckedStamp + "\n",
		"Unit=basalt-updates-check.service\n",
		"OnBootSec=",
		"WantedBy=timers.target\n",
	} {
		if !contains(s, want) {
			t.Errorf("basalt-updates-first-check.timer lacks %q", want)
		}
	}
	for _, never := range []string{"OnUnitActiveSec", "OnUnitInactiveSec", "OnCalendar", "Persistent"} {
		if contains(s, never) {
			t.Errorf("basalt-updates-first-check.timer has %s: it must fire once per start at most", never)
		}
	}
}

func contains(s, sub string) bool { return len(sub) > 0 && strings.Contains(s, sub) }
