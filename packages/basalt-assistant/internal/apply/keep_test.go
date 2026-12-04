package apply

import (
	"fmt"
	"testing"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/action"
)

// The undo's snapshot leaves snapper's number cleanup, the previous one
// goes back to it.
func TestKeepCommands(t *testing.T) {
	list := "number,userdata\n0,\n7,\"basalt=apply,proposal=p-aaaaaa,basalt-keep=undo\"\n9,basalt=dnf\n12,\"basalt-keep=driver\"\n"
	got := fmt.Sprint(KeepCommands(list, "undo", 15))
	want := "[[snapper -c root modify --cleanup-algorithm number --userdata basalt-keep= 7] [snapper -c root modify --cleanup-algorithm  --userdata basalt-keep=undo 15]]"
	if got != want {
		t.Errorf("\n got %s\nwant %s", got, want)
	}
	if r := KeepRoleOf([]action.Action{{Kind: action.UpdateInstall}}); r != "undo" {
		t.Errorf("update: %q", r)
	}
	if r := KeepRoleOf([]action.Action{{Kind: action.SnapshotCreate}}); r != "" {
		t.Errorf("create: %q", r)
	}
}
