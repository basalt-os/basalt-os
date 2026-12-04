package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/basalt-os/basalt-os/packages/basalt-assistant/internal/quick"
)

func TestBasaltAnswer(t *testing.T) {
	old := quickSources
	defer func() { quickSources = old }()
	quickSources = quick.Sources{Now: func() time.Time { return time.Date(2026, 12, 4, 18, 45, 0, 0, time.UTC) }}

	run := func(argv ...string) (string, int) {
		o, err := parse(argv)
		if err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		code := answerMain(o, &b)
		return strings.TrimSpace(b.String()), code
	}
	out, code := run("answer", "--json", "--lang", "en", "--", "What", "time", "is", "it?")
	var got struct {
		Matched bool   `json:"matched"`
		Intent  string `json:"intent"`
		Text    string `json:"text"`
		Spoken  string `json:"spoken"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil || code != 0 {
		t.Fatalf("%q %d %v", out, code, err)
	}
	if !got.Matched || got.Intent != quick.Time || got.Text != "It is 6:45 PM." || got.Spoken == "" {
		t.Fatalf("%+v", got)
	}
	out, code = run("answer", "--json", "what time is it in Tokyo")
	if code != 0 || !strings.Contains(out, `"matched":false`) {
		t.Fatalf("not matched: %q %d", out, code)
	}
	if _, code = run("answer", "who is the president"); code != 1 {
		t.Fatalf("text mode, no match: exit %d", code)
	}
	if out, code = run("answer", "--", "-what time is it"); code != 0 || out != "It is 6:45 PM." {
		t.Fatalf("a request after -- that starts with a dash: %q %d", out, code)
	}
}
