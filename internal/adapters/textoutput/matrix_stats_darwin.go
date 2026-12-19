//go:build !mimac_direct_matrix

package textoutput

func matrixAXEvent(int, int) {}

func matrixCaptureFault(*nativeAPI) {}

func matrixPasteFault(*nativeAPI) {}
