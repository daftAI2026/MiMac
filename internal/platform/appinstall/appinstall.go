// Package appinstall moves the packaged daily app from a read-only disk image
// into an Applications directory during its first launch from that image.
package appinstall

import "errors"

var (
	ErrMultipleCopies = errors.New("appinstall: more than one installed copy exists")
	ErrCopy           = errors.New("appinstall: copy app to staging")
	ErrLaunchStart    = errors.New("appinstall: start launch request")
	ErrBundleConflict = errors.New("appinstall: conflicting application identity or signature")
	ErrInstallAccess  = errors.New("appinstall: no writable Applications location is available")
)

// Disposition tells the host whether normal startup may continue.
type Disposition uint8

const (
	// Continue means the current launch is already installed or is not eligible
	// for installation from a disk image.
	Continue Disposition = iota
	// Relaunch means the installed copy has started and the disk-image process
	// should exit normally.
	Relaunch
	// NeedsUserToQuit means the existing installed app declined or did not
	// complete a normal termination request. The host should ask the user to
	// quit it and retry; the installed bundle has not been changed.
	NeedsUserToQuit
	// LaunchUnconfirmed means the launch request may still take effect.
	LaunchUnconfirmed
	// RunningAfterError means the verified target was observed after a launch error.
	RunningAfterError
	// RestoreFailed requires manual inspection of the old installation.
	RestoreFailed
)

// Result identifies the transaction paths, including any retained backup.
type Result struct {
	Disposition Disposition
	SourcePath  string
	TargetPath  string
	BackupPath  string // Only set for an observed, retained backup directory.
}
