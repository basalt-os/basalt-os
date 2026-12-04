package rtc

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestReadLocal(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "date"), []byte("2026-12-04\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "time"), []byte("00:53:47\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Brasilia time, UTC-3: the clock's 00:53:47 is 03:53:47 UTC.
	loc := time.FixedZone("BRT", -3*3600)
	got, err := ReadLocal(dir, loc)
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 12, 4, 3, 53, 47, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("got %v, want %v", got.UTC(), want)
	}
	if _, err := ReadLocal(t.TempDir(), loc); err == nil {
		t.Fatal("no hardware clock: no error")
	}
}
