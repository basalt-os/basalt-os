package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/i18n"
	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/quick"
)

// answerJSON is what `basalt answer --json` prints. Matched false means
// the request is not one of the fixed questions: the caller keeps its own
// path for it (and the exit code is 0 either way with --json).
type answerJSON struct {
	Matched bool `json:"matched"`
	quick.Answer
}

// quickSources is where the answers read (tests replace it).
var quickSources = quick.Sources{}

// answerMain runs `basalt answer [--lang LANG] [--json] REQUEST`: one of
// the everyday questions (internal/quick), answered from this computer
// without a model, the network or root. It reads only.
func answerMain(o opts, out io.Writer) int {
	text := strings.TrimSpace(strings.Join(o.args[1:], " "))
	tr := i18n.Local()
	if l := o.kv["--lang"]; l != "" {
		tr = i18n.ForLang(l)
	}
	a, ok := quick.Ask(context.Background(), text, tr, quickSources)
	if o.json {
		b, _ := json.Marshal(answerJSON{Matched: ok, Answer: a})
		fmt.Fprintln(out, string(b))
		return 0
	}
	if text == "" {
		fmt.Fprintln(out, `usage: basalt answer [--lang LANG] [--json] "what time is it?"`)
		return 2
	}
	if !ok {
		fmt.Fprintln(out, tr.T("That is not one of the questions answered here: the time, the date, the day of the week, the time zone, the battery, how long the computer has been on, free disk space, the network, the system's version, the processor and memory."))
		return 1
	}
	fmt.Fprintln(out, a.Text)
	return 0
}
