package apply

import (
	"context"
	"strings"
	"testing"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/action"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/runner"
)

func TestChangesPackages(t *testing.T) {
	for _, c := range []struct {
		argv []string
		want bool
	}{
		{[]string{"dnf", "-y", "upgrade", "kernel"}, true},
		{[]string{"dnf", "-y", "install", "--skip-unavailable", "x"}, true},
		{[]string{"dnf", "offline", "reboot"}, true},
		{[]string{"rpm", "-Uvh", "x.rpm"}, true},
		{[]string{"kernel-install", "add", "7.0"}, true},
		{[]string{"dnf", "config-manager", "setopt", "x.enabled=1"}, false},
		{[]string{"dnf", "clean", "packages"}, false},
		{[]string{"rpm", "-q", "kernel"}, false},
		{[]string{"basalt-rollback", "--yes", "4"}, false},
	} {
		if got := ChangesPackages([]runner.Command{{Argv: c.argv}}); got != c.want {
			t.Errorf("%v: %v", c.argv, got)
		}
	}
	// Settings' update and the driver install change packages.
	for _, a := range []action.Action{
		{Kind: action.UpdateInstall, Params: map[string]string{"mode": "live", "count": "1", "scope": "all", "packages": "tzdata-2026c-1.fc44.noarch", "digest": action.UpdateDigest("tzdata-2026c-1.fc44.noarch")}},
	} {
		cmds, err := a.Commands()
		if err != nil {
			t.Fatal(err)
		}
		if !ChangesPackages(cmds) {
			t.Errorf("%s does not change packages", a.Kind)
		}
	}
}

type subvolFake struct{ def, run string }

func (f subvolFake) Read(_ context.Context, argv ...string) runner.Result {
	switch strings.Join(argv, " ") {
	case "btrfs subvolume get-default /":
		return runner.Result{Out: "ID " + f.def + " gen 1 top level 5 path root/.snapshots/12/snapshot\n"}
	case "btrfs inspect-internal rootid /":
		return runner.Result{Out: f.run + "\n"}
	}
	return runner.Result{Code: 1}
}

func TestRollbackWaiting(t *testing.T) {
	if why := RollbackWaiting(context.Background(), subvolFake{"256", "256"}); why != "" && !strings.Contains(why, "boot menu") {
		t.Errorf("no rollback pending: %q", why)
	}
	if why := RollbackWaiting(context.Background(), subvolFake{"260", "256"}); !strings.Contains(why, "rollback waits") {
		t.Errorf("pending: %q", why)
	}
}
