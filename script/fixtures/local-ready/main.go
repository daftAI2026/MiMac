// Verify the configured offline catalog without starting a model or recording.
package main

import (
	"context"
	"fmt"
	"os"

	"mimac.local/mimac/internal/adapters/localasr"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "expected an absolute model directory")
		os.Exit(2)
	}
	catalog, err := localasr.Inspect(context.Background(), os.Args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if catalog.Plugin == nil || !catalog.Plugin.IsManaged() {
		fmt.Fprintln(os.Stderr, "expected an installed managed offline model")
		os.Exit(1)
	}
	fmt.Println(catalog.SelectedID)
}
