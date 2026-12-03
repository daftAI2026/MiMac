//go:build !darwin

package imecapture

func OpenPanel(*Sink, func() bool, func(string), func(uintptr) bool) (func(), func() bool) {
	return nil, nil
}
