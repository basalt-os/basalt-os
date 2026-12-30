//go:build !linux

package cli

// clockSynced: unknown outside Linux.
func clockSynced() bool { return false }
