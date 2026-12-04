package action

import (
	"strings"
	"testing"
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
		argv := cmds[0].Argv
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
