// Package secretstore isolates credential persistence from application preferences.
package secretstore

import "errors"

var (
	ErrNotFound    = errors.New("credential not found")
	ErrUnsupported = errors.New("system credential store is unavailable")
)

type Store interface {
	Get(account string) (string, error)
	Set(account, value string) error
	Delete(account string) error
}
