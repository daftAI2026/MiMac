// Package testutil provides assertions shared by MiMac tests.
package testutil

import (
	"strings"
	"testing"
)

// NoError stops at the caller, preserving any operation labels in the failure.
func NoError(t testing.TB, err error, operation ...string) {
	if err == nil {
		return
	}
	t.Helper()
	if len(operation) > 0 {
		t.Fatalf("%s: %v", strings.Join(operation, ": "), err)
	}
	t.Fatal(err)
}
