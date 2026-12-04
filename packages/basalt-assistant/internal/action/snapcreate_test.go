package action

import (
	"strings"
	"testing"
	"time"
)

func TestSnapshotCreate(t *testing.T) {
	ok := []string{"before trying things", "Antes de mudar a configuração", "v2.1 (test): ok!", "x"}
	for _, d := range ok {
		a := Action{Kind: SnapshotCreate, Params: map[string]string{"description": d}}
		cmds, err := a.Commands()
		if err != nil {
			t.Errorf("%q refused: %v", d, err)
			continue
		}
		// The guard first (the limit of snapshots taken by hand, checked
		// when it is applied), then snapper.
		if g := cmds[0].Argv; len(cmds) != 2 || strings.Join(g[:3], " ") != "basalt snapshots guard" || !strings.Contains(strings.Join(g, " "), "--manual-below 10") {
			t.Errorf("guard %q", g)
		}
		argv := cmds[len(cmds)-1].Argv
		// The description is one argument, last, after -d: never parsed
		// as an option or through a shell.
		if argv[0] != "snapper" || argv[len(argv)-2] != "-d" || argv[len(argv)-1] != d {
			t.Errorf("argv %q", argv)
		}
		if !strings.Contains(strings.Join(argv, " "), "--userdata basalt=manual") {
			t.Errorf("not marked as taken by hand: %q", argv)
		}
	}
	bad := []string{"", " lead", "trail ", "-d evil", "--help", "a\nb", "semi;colon`", "$(id)", "tab\there", "quote\"", "back\\slash",
		strings.Repeat("a", 81), "\xff\xfe"}
	for _, d := range bad {
		if err := (Action{Kind: SnapshotCreate, Params: map[string]string{"description": d}}).Validate(); err == nil {
			t.Errorf("%q accepted", d)
		}
	}
}

// The check of snapshot.create finds this request's snapshot, not an older
// one with the same description.
func TestNewManualSnapshot(t *testing.T) {
	since := time.Date(2026, 12, 4, 10, 0, 0, 0, time.Local)
	csv := "number,date,userdata,description\n3,2026-12-01 09:00:00,basalt=manual,before\n4,2026-12-04 10:00:02,basalt=manual,other\n"
	if _, ok := NewManualSnapshot(csv, "before", since); ok {
		t.Error("an older snapshot with the same description counted")
	}
	csv += "5,2026-12-04 10:00:03,basalt=manual,before\n"
	if n, ok := NewManualSnapshot(csv, "before", since); !ok || n != 5 {
		t.Errorf("%d %v", n, ok)
	}
}

// A rollback or delete the page stored starts with the guard, and its
// parameters are checked.
func TestSnapshotGuardStep(t *testing.T) {
	id := "4@20261204082240@0f1e2d3c-4b5a-6978-8796-a5b4c3d2e1f0"
	cmds, err := Action{Kind: SnapshotDelete, Params: map[string]string{"snapshot": "4", "id": id, "until": "1999999999", "role": "driver"}}.Commands()
	if err != nil || len(cmds) != 3 || cmds[0].Argv[0] != "basalt" || cmds[2].Argv[0] != "basalt-nvidia" {
		t.Fatalf("%v %v", cmds, err)
	}
	for _, p := range []map[string]string{
		{"snapshot": "5", "id": id}, {"snapshot": "4", "id": "4@x"}, {"snapshot": "4", "until": "soon"},
		{"snapshot": "4", "kernel": "../../x"}, {"snapshot": "4", "relabel": "maybe"},
	} {
		if err := (Action{Kind: SnapshotRollback, Params: p}).Validate(); err == nil {
			t.Errorf("%v accepted", p)
		}
	}
	if err := (Action{Kind: SnapshotDelete, Params: map[string]string{"snapshot": "4", "role": "everything"}}).Validate(); err == nil {
		t.Error("an unknown role accepted")
	}
}
