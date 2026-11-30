//go:build !darwin

package runningapp

// WatchDeparture is unavailable outside macOS. The returned stop function
// always reports false.
func WatchDeparture(int32) func() bool {
	return func() bool { return false }
}
