package diag

import (
	"context"
	"strings"
	"testing"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/runner"
)

// A unit name that starts with "-" (the root mount, "-.mount") must reach
// systemctl after "--": without it systemctl reads the name as options
// ("invalid option -- '.'") and the diagnosis of every service that
// depends on the root mount stops there.
func TestUnitNamesWithLeadingDashAreNotOptions(t *testing.T) {
	te := newEnv(t)
	te.fake.Prefixes["journalctl --no-pager -o json -u"] = runner.Result{}
	// systemctl as getopt sees it: a "-.mount" before "--" is an option.
	te.fake.Prefixes["systemctl show -p Id,ActiveState,Result,LoadState -.mount"] = runner.Result{
		Code: 1, Err: errInvalidOption}
	te.fake.Prefixes["systemctl show -p Id,ActiveState,Result,LoadState"] = runner.Result{
		Code: 1, Err: errInvalidOption}
	te.fake.Prefixes["systemctl show -p Id,ActiveState,Result,LoadState -- -.mount"] = runner.Result{
		Out: "Id=-.mount\nActiveState=active\nResult=success\nLoadState=loaded\n\nId=system.slice\nActiveState=active\nResult=success\nLoadState=loaded\n"}
	te.fake.Prefixes["systemctl show --timestamp=unix -p"] = runner.Result{Code: 1, Err: errInvalidOption}
	show := "Id=x.service\nLoadState=loaded\nActiveState=failed\nSubState=failed\nResult=exit-code\n" +
		"ExecMainStatus=1\nRequires=-.mount system.slice\nWants=\n"
	te.fake.Answers["systemctl show --timestamp=unix -p "+showProps+" -- x.service"] = runner.Result{Out: show}
	te.fake.Answers["systemctl show --timestamp=unix -p "+showProps+" -- -.mount"] = runner.Result{
		Out: "Id=-.mount\nLoadState=loaded\nActiveState=active\nSubState=mounted\nResult=success\n"}

	rep, err := WhyUnit(context.Background(), te.Env, "x")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range rep.Errors {
		if strings.Contains(e, "dependencies") {
			t.Fatalf("dependencies not read: %v", rep.Errors)
		}
	}
	asked := strings.Join(te.fake.Asked, "\n")
	if !strings.Contains(asked, "systemctl show -p Id,ActiveState,Result,LoadState -- -.mount system.slice") {
		t.Fatalf("dependency names not after --:\n%s", asked)
	}

	// The root mount itself can be diagnosed.
	u, err := NormalizeUnit("-.mount")
	if err != nil || u != "-.mount" {
		t.Fatalf("NormalizeUnit(-.mount) = %q, %v", u, err)
	}
	if _, err := WhyUnit(context.Background(), te.Env, "-.mount"); err != nil {
		t.Fatalf("WhyUnit(-.mount): %v", err)
	}
}

var errInvalidOption = runnerErr("/usr/sbin/systemctl: invalid option -- '.'")

type runnerErr string

func (e runnerErr) Error() string { return string(e) }
