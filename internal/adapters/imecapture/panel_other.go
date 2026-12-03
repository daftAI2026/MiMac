//go:build !darwin

package imecapture

func OpenPanel(*Sink, func() bool, func(string), func(uintptr) bool) func() { return nil }
