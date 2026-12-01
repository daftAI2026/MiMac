//go:build !darwin

package atvv

import "context"

func ReadBatteryLevel(context.Context, string) (int, bool) { return 0, false }
