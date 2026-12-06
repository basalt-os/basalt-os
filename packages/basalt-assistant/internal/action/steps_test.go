package action

import "testing"

// Steps are named by what each command is, not by its position: the guard
// before a rollback is "guard", never the rollback's own step.
func TestStepKeyByWhatNotPosition(t *testing.T) {
	a := Action{Kind: SnapshotRollback, Params: map[string]string{"snapshot": "12",
		"id": "12@20261201100000@0f1e2d3c-4b5a-6978-8796-a5b4c3d2e1f0", "until": "1800000000", "kernel": "6.19.10-300.fc44.x86_64"}}
	cmds, err := a.Commands()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"guard", "rollback"}
	if len(cmds) != len(want) {
		t.Fatalf("commands %v", cmds)
	}
	for i, c := range cmds {
		if got := StepKey(a, c.Description); got != want[i] {
			t.Errorf("step %d (%s): %q, want %q", i, c.String(), got, want[i])
		}
	}
	d := Action{Kind: SnapshotDelete, Params: map[string]string{"snapshot": "7", "role": "driver",
		"id": "7@20261201100000@0f1e2d3c-4b5a-6978-8796-a5b4c3d2e1f0", "until": "1800000000"}}
	cmds, _ = d.Commands()
	for i, w := range []string{"guard", "delete", "forget"} {
		if got := StepKey(d, cmds[i].Description); got != w {
			t.Errorf("delete step %d: %q, want %q", i, got, w)
		}
	}
}
