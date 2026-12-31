package audit

import (
	"os"
	"strings"
	"testing"
)

func TestChainAppendVerifyTamper(t *testing.T) {
	p := t.TempDir() + "/audit.jsonl"
	l := New(p, "test")
	l.Journal = false
	for i, typ := range []string{"decision", "proposal", "apply"} {
		r, err := l.Append(typ, "record", map[string]int{"i": i})
		if err != nil {
			t.Fatal(err)
		}
		if r.Seq != int64(i+1) || len(r.Hash) != 64 {
			t.Fatalf("record %+v", r)
		}
	}
	if n, err := Verify(p); err != nil || n != 3 {
		t.Fatalf("verify: %d %v", n, err)
	}
	rs, _ := Tail(p, 2)
	if len(rs) != 2 || rs[1].Type != "apply" || rs[1].Prev != rs[0].Hash {
		t.Fatalf("tail %+v", rs)
	}
	b, _ := os.ReadFile(p)
	// Edit a record: the hash no longer matches.
	edited := strings.Replace(string(b), `"type":"proposal"`, `"type":"ignore"`, 1)
	_ = os.WriteFile(p, []byte(edited), 0o600)
	if _, err := Verify(p); err == nil || !strings.Contains(err.Error(), "seq 2") {
		t.Fatalf("edit not detected: %v", err)
	}
	// Remove a record: the sequence breaks.
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	_ = os.WriteFile(p, []byte(lines[0]+"\n"+lines[2]+"\n"), 0o600)
	if _, err := Verify(p); err == nil {
		t.Fatal("removal not detected")
	}
}

// An existing log is opened without O_CREAT: with it, the kernel checks
// the right to create a file in the log's directory whenever the name is
// not in the dentry cache, which the daemon's SELinux domain does not
// need for appending and which showed up as a denial.
func TestAppendOpensExistingWithoutCreate(t *testing.T) {
	p := t.TempDir() + "/audit.jsonl"
	l := New(p, "test")
	l.Journal = false
	var warns []string
	l.Warn = func(m string) { warns = append(warns, m) }
	var flags []int
	openFile = func(name string, flag int, perm os.FileMode) (*os.File, error) {
		flags = append(flags, flag)
		return os.OpenFile(name, flag, perm)
	}
	defer func() { openFile = os.OpenFile }()

	if _, err := l.Append("decision", "first", nil); err != nil {
		t.Fatal(err)
	}
	// Missing file: one plain open (not found), then one exclusive create.
	if len(flags) != 2 || flags[0]&os.O_CREATE != 0 || flags[1]&(os.O_CREATE|os.O_EXCL) != os.O_CREATE|os.O_EXCL {
		t.Fatalf("flags for a missing file: %v", flags)
	}
	if len(warns) != 1 || !strings.Contains(warns[0], "was missing and was created again") {
		t.Fatalf("warnings for a missing file: %q", warns)
	}
	flags, warns = nil, nil
	for range 3 {
		if _, err := l.Append("decision", "again", nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range flags {
		if f&os.O_CREATE != 0 {
			t.Fatalf("an existing log was opened with O_CREAT: %v", flags)
		}
	}
	if len(flags) != 3 || len(warns) != 0 {
		t.Fatalf("flags %v warnings %q", flags, warns)
	}
	if n, err := Verify(p); err != nil || n != 4 {
		t.Fatalf("verify: %d %v", n, err)
	}
}

// A record that cannot be written is said loudly, with its text: the
// callers of Append go on without it, so it must not vanish silently.
func TestAppendFailureIsReported(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores the directory's mode")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o700)
	l := New(dir+"/audit.jsonl", "test")
	l.Journal = false
	var warns []string
	l.Warn = func(m string) { warns = append(warns, m) }
	if _, err := l.Append("finding", "p-123: a finding", nil); err == nil {
		t.Fatal("append into a read-only directory succeeded")
	}
	if len(warns) != 1 || !strings.Contains(warns[0], "could not be written") || !strings.Contains(warns[0], "p-123: a finding") {
		t.Fatalf("warnings: %q", warns)
	}
}

// The confined programs never create the log (NoCreate): a missing log is
// a lost record, said loudly with its text and how to create the log.
func TestNoCreateReportsMissingLog(t *testing.T) {
	p := t.TempDir() + "/audit.jsonl"
	l := New(p, "test")
	l.Journal, l.NoCreate = false, true
	var warns []string
	l.Warn = func(m string) { warns = append(warns, m) }
	if _, err := l.Append("finding", "p-456: kept in the journal", nil); err == nil {
		t.Fatal("append created the log with NoCreate")
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("the log exists: %v", err)
	}
	if len(warns) != 1 || !strings.Contains(warns[0], "p-456: kept in the journal") || !strings.Contains(warns[0], "basalt audit init") {
		t.Fatalf("warnings: %q", warns)
	}
}

// Prepare creates a missing log once and leaves an existing one as it is.
// The append-only attribute needs CAP_LINUX_IMMUTABLE and a file system
// that has it: an error setting it is allowed here.
func TestPrepare(t *testing.T) {
	p := t.TempDir() + "/audit.jsonl"
	if created, _ := Prepare(p); !created {
		t.Fatal("a missing log was not created")
	}
	if st, err := os.Stat(p); err != nil || st.Mode().Perm() != 0o600 || st.Size() != 0 {
		t.Fatalf("created file: %v %v", st, err)
	}
	l := New(p, "test")
	l.Journal = false
	if _, err := l.Append("decision", "kept", nil); err != nil {
		t.Fatal(err)
	}
	if created, _ := Prepare(p); created {
		t.Fatal("an existing log was created again")
	}
	if n, err := Verify(p); err != nil || n != 1 {
		t.Fatalf("verify: %d %v", n, err)
	}
}
