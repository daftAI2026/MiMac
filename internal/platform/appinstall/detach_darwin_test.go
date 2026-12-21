package appinstall

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Run the actual cleanup loop with a virtual clock and a private inventory.
// No command from the script can reach a real device.
func TestDetachBusy(t *testing.T) {
	const mock = `
  var now = 0, detached = false, calls = 0;
  Date.now = function() { return now; };
  function delay(seconds) { now += seconds * 1000; }
  var app = {doShellScript: function(command) {
    if (command === "LC_ALL=C /usr/bin/hdiutil info -plist") {
      var inventory = %q;
      if (detached) return inventory.replace("disk999s1", "disk998s1");
      if (calls && %t) return inventory.replace("/test.dmg","/changed.dmg");
      return inventory;
    }
    if (command !== "LC_ALL=C /usr/bin/hdiutil detach /dev/disk999s1") throw new Error("unexpected command");
    calls++;
    if (now < %d) throw new Error(%q);
    detached = true;
  }};`
	const inventory = `<plist version="1.0"><dict><key>images</key><array><dict>
	<key>image-path</key><string>/test.dmg</string><key>writeable</key><false/>
	<key>system-entities</key><array><dict><key>dev-entry</key><string>/dev/disk999s1</string>
	<key>mount-point</key><string>/test</string></dict></array></dict></array></dict></plist>`
	for _, tc := range []struct {
		name, message     string
		busyMS            int
		changed           bool
		attempts, elapsed int
		final             string
	}{
		{"first", "", 0, false, 1, 0, "detached"},
		{"short", "hdiutil: couldn't unmount disk999s1 (16)", 2000, false, 9, 2000, "detached"},
		{"timeout", "Resource busy", 20000, false, 60, 15000, "mounted"},
		{"changed", "resource busy", 2000, true, 1, 250, "changed"},
		{"permission", "couldn't unmount disk999s1: Permission denied (16)", 2000, false, 1, 0, "mounted"},
		{"other", "error (16)", 2000, false, 1, 0, "mounted"},
		{"number", "couldn't unmount disk16 (5)", 2000, false, 1, 0, "mounted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := strings.Replace(detachScript, "var app = Application.currentApplication();", fmt.Sprintf(mock, inventory, tc.changed, tc.busyMS, tc.message), 1)
			script = strings.Replace(script, "$.NSRunningApplication.runningApplicationWithProcessIdentifier(pid)", "null", 1)
			if !strings.Contains(script, "var app = {doShellScript:") || strings.Contains(script, "Application.currentApplication()") {
				t.Fatal("missing mock")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			path := filepath.Join(t.TempDir(), "receipt.status")
			output, err := exec.CommandContext(ctx, "/usr/bin/osascript", "-l", "JavaScript", "-e", script, "1", dailyBundleID, "/test/MiMac.app", "/test.dmg", "/dev/disk999", "/dev/disk999s1", "/test", path).CombinedOutput()
			success := tc.final == "detached"
			if (err == nil) != success || success && strings.TrimSpace(string(output)) != fmt.Sprintf("ejected after %d attempt(s)", tc.attempts) {
				t.Fatalf("receipt: %v %s", err, output)
			}
			data, readErr := os.ReadFile(path)
			if readErr != nil || string(data) != fmt.Sprintf("attempts=%d elapsed_ms=%d final=%s", tc.attempts, tc.elapsed, tc.final) {
				t.Fatalf("status %q: %v, log %s", data, readErr, output)
			}
		})
	}
}
