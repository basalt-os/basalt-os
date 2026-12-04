// Package rtc reads the hardware clock (RTC) through sysfs, for a hardware
// clock that holds local time (what Windows keeps). The live system takes
// the hardware clock for UTC, so its clock is off by the time zone's offset
// until something corrects it.
//
// sysfs gives the clock's stored wall time without waiting for a clock
// tick: hwclock waits for one on /dev/rtc0 and fails in some virtual
// machines and on some firmware ("select() to /dev/rtc0 to wait for clock
// tick timed out").
package rtc

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// DefaultDir is the first hardware clock's sysfs directory.
const DefaultDir = "/sys/class/rtc/rtc0"

// ReadLocal returns the instant the hardware clock in dir shows when its
// wall time (its date and time files) is local time in loc.
func ReadLocal(dir string, loc *time.Location) (time.Time, error) {
	read := func(name string) (string, error) {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(string(b)), nil
	}
	d, err := read("date")
	if err != nil {
		return time.Time{}, err
	}
	t, err := read("time")
	if err != nil {
		return time.Time{}, err
	}
	v, err := time.ParseInLocation("2006-01-02 15:04:05", d+" "+t, loc)
	if err != nil {
		return time.Time{}, fmt.Errorf("the hardware clock reads %q %q: %v", d, t, err)
	}
	return v, nil
}
