//go:build !darwin

package secretstore

func New(string) (Store, error) { return nil, ErrUnsupported }
