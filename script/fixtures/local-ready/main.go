// Verify the configured offline catalog without starting a model or recording.
package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"mimac.local/mimac/internal/adapters/localasr"
)

func main() {
	if (len(os.Args) != 2 && len(os.Args) != 3) || !filepath.IsAbs(os.Args[1]) ||
		(len(os.Args) == 3 && !filepath.IsAbs(os.Args[2])) {
		fmt.Fprintln(os.Stderr, "expected an absolute model directory and optional absolute app resources directory")
		os.Exit(2)
	}
	var resources string
	if len(os.Args) == 3 {
		resources = os.Args[2]
	}
	catalog, err := localasr.InspectWithResources(context.Background(), os.Args[1], resources)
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
