//go:build !darwin

// [INPUT] Builds without the macOS microphone bridge.
// [OUTPUT] Explicit unsupported result, no alternate capture path.
// [POS] Keeps existing non-macOS distribution targets buildable.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package sysmic

import (
	"context"
	"errors"
)

var errUnsupported = errors.New("system microphone requires macOS")

func Devices() ([]Device, error)                                { return nil, errUnsupported }
func Prepare(context.Context, string, *Fence) (*Capture, error) { return nil, errUnsupported }
