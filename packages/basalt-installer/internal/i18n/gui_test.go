package i18n

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The graphical installer marks its texts with qsTr; the account page's
// SSH choices are among them.
func TestGUISSHChoicesAreMarked(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(pkgRoot, "gui", "Installer.qml"))
	if err != nil {
		t.Fatal(err)
	}
	qml := string(b)
	for _, s := range []string{
		"Start the SSH server",
		"Lets other computers log in over the network. Off by default on the desktop",
		"Allow password logins over SSH",
		"Not recommended: Basalt OS accepts public keys only",
	} {
		if !strings.Contains(qml, `qsTr("`+s+`")`) {
			t.Errorf("gui/Installer.qml: %q is not marked with qsTr", s)
		}
	}
}
