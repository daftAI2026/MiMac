//go:build !darwin

package symbols

import (
	"errors"
	"image"
)

// Image is available only on macOS, where AppKit provides SF Symbols.
func Image(_ string, _ bool, _ float64) (image.Image, error) {
	return nil, errors.New("symbols: AppKit SF Symbols are available only on macOS")
}

// Images is available only on macOS, where AppKit provides SF Symbols.
func Images(_ []string, _ bool, _, _ float64) ([]image.Image, error) {
	return nil, errors.New("symbols: AppKit SF Symbols are available only on macOS")
}

func ImagesAtNativeSize(names []string, dark bool, glyphSize, _ float64, weight float64) ([]image.Image, error) {
	return Images(names, dark, glyphSize, weight)
}

func ImagesInColor(names []string, dark bool, pointSize, weight float64, foreground [4]uint8) ([]image.Image, error) {
	return Images(names, dark, pointSize, weight)
}
