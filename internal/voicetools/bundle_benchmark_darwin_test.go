package voicetools

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"howett.net/plist"
)

func BenchmarkInspectBundle(b *testing.B) {
	app := filepath.Join(b.TempDir(), "Example.app")
	if err := os.MkdirAll(filepath.Join(app, "Contents"), 0700); err != nil {
		b.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		format int
	}{{"xml", plist.XMLFormat}, {"binary", plist.BinaryFormat}} {
		b.Run(tc.name, func(b *testing.B) {
			fields := map[string]any{"CFBundleIdentifier": "dev.example.tool", "CFBundleShortVersionString": "1.2", "CFBundleVersion": "345", "CFBundleExecutable": "Example", "CFBundleName": "Example", "CFBundlePackageType": "APPL", "CFBundleURLTypes": []any{map[string]any{"CFBundleURLSchemes": []string{"example"}}}}
			data, err := plist.Marshal(fields, tc.format)
			if err != nil {
				b.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(app, "Contents", "Info.plist"), data, 0600); err != nil {
				b.Fatal(err)
			}
			want := Bundle{app, "dev.example.tool", "1.2", "345"}
			b.ReportAllocs()
			for b.Loop() {
				if got, err := InspectBundle(context.Background(), app); err != nil || got != want {
					b.Fatalf("%+v %v", got, err)
				}
			}
		})
	}
}
