//go:build !darwin

package imecapture

func OpenPanel(*Sink, func() bool, func(), func(uintptr) bool) func() { return nil }
