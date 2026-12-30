package cli

import "syscall"

// clockSynced reports a clock kept by a time service, as the kernel says
// it (adjtimex read only, the way systemd's timedated decides
// NTPSynchronized): not TIME_ERROR and a maximum error under 16 s.
// Setting the clock by hand marks it unsynchronized until the service
// takes it over again.
func clockSynced() bool {
	var t syscall.Timex
	state, err := syscall.Adjtimex(&t)
	if err != nil {
		return false
	}
	const timeError = 5
	return state != timeError && t.Maxerror < 16000000
}
