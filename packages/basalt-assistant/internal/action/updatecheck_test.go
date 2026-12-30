package action

import (
	"strings"
	"testing"
)

// The per repository check bounds how long dnf waits on a silent server,
// and the fallback sets skip_if_unavailable=0 on every repository (a
// repository file's own setting wins over the global option: real dnf 5.4
// exited 0 with two failing repositories under --setopt=skip_if_unavailable=0).
func TestUpdateCheckCommandsAreBounded(t *testing.T) {
	a := Action{Kind: UpdateCheck, Params: map[string]string{"repo": "basalt"}}
	if err := a.Validate(); err != nil {
		t.Fatal(err)
	}
	cmds, err := a.Commands()
	if err != nil {
		t.Fatal(err)
	}
	argv := strings.Join(cmds[0].Argv, " ")
	for _, want := range []string{"--repo=basalt", "--setopt=basalt.skip_if_unavailable=0", "--setopt=timeout=20", "--setopt=retries=2"} {
		if !strings.Contains(argv, want) {
			t.Errorf("%q missing in %q", want, argv)
		}
	}
	all := strings.Join(UpdateCheckAllArgv([]string{"zz-other", "--bad"}), " ")
	if !strings.Contains(all, "--setopt=*.skip_if_unavailable=0") || !strings.Contains(all, "--disablerepo=zz-other") || strings.Contains(all, "--bad") {
		t.Errorf("fallback argv: %q", all)
	}
	if err := (Action{Kind: UpdateCheck, Params: map[string]string{"repo": "--setopt=x"}}).Validate(); err == nil {
		t.Error("an option as repository id was accepted")
	}
}
