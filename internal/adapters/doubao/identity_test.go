package doubao

import (
	"bytes"
	"context"
	"debug/macho"
	"encoding/binary"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"howett.net/plist"
	"mimac.local/mimac/internal/testutil"
	"mimac.local/mimac/internal/voicetools"
)

func thinFixture(cpu macho.Cpu, first byte) []byte {
	data := make([]byte, 56)
	for i, v := range []uint32{macho.Magic64, uint32(cpu), 0, uint32(macho.TypeExec), 1, 24, 0, 0, 0x1b, 24} {
		binary.LittleEndian.PutUint32(data[i*4:], v)
	}
	data[40] = first
	return data
}

func fatFixture(slices ...[]byte) []byte {
	data := make([]byte, 8+20*len(slices))
	binary.BigEndian.PutUint32(data, macho.MagicFat)
	binary.BigEndian.PutUint32(data[4:], uint32(len(slices)))
	for i, s := range slices {
		arch := data[8+i*20:]
		binary.BigEndian.PutUint32(arch, binary.LittleEndian.Uint32(s[4:]))
		binary.BigEndian.PutUint32(arch[8:], uint32(len(data)))
		binary.BigEndian.PutUint32(arch[12:], uint32(len(s)))
		data = append(data, s...)
	}
	return data
}

func writeIdentityFixture(t *testing.T, path, version string, wave, number any, executable []byte) voicetools.Bundle {
	t.Helper()
	fields := map[string]any{"CFBundleIdentifier": bundleIdentifier, "CFBundleShortVersionString": version, "CFBundleVersion": "1", "CFBundleExecutable": "DoubaoIme", "unrelated": "SENSITIVE"}
	if wave != nil {
		fields["Wave Build Version"] = wave
	}
	if number != nil {
		fields["Wave Build Version Number"] = number
	}
	data, err := plist.Marshal(fields, plist.BinaryFormat)
	testutil.NoError(t, err)
	writeBundleTestFile(t, filepath.Join(path, infoPath), data)
	if executable != nil {
		writeBundleTestFile(t, filepath.Join(path, executablePath), executable)
	}
	return voicetools.Bundle{Path: path, Identifier: bundleIdentifier, Version: version, Build: "1"}
}

func TestDiskIdentitySameBuildUpgrade(t *testing.T) {
	path := filepath.Join(t.TempDir(), bundleName)
	ctx := context.Background()
	read := func(version, wave string, number any, first byte) string {
		b := writeIdentityFixture(t, path, version, wave, number, fatFixture(thinFixture(macho.CpuArm64, first), thinFixture(macho.CpuAmd64, 0xcd)))
		got, err := diskIdentity(ctx, b)
		testutil.NoError(t, err)
		if strings.Contains(got, path) || strings.Contains(got, "SENSITIVE") || !strings.Contains(got, "x86_64:CD000000-0000-0000-0000-000000000000") {
			t.Fatalf("unsafe or incomplete identity: %q", got)
		}
		return got
	}
	old := read("1.1.3", "1.1.3.5", "1010305", 0x01)
	current := read("1.2.1", "1.2.1.2", "1020102", 0xab)
	if !strings.Contains(old, "1.1.3 (1) / wave=1010305 / waveVersion=1.1.3.5 / uuid=arm64:01000000") ||
		!strings.Contains(current, "1.2.1 (1) / wave=1020102 / waveVersion=1.2.1.2 / uuid=arm64:AB000000") ||
		current == read("1.2.1", "1.2.1.2", "1020102", 0x02) || current == read("1.2.1", "1.2.1.2", "1020103", 0xab) ||
		current != read("1.2.1", "1.2.1.2", uint64(1020102), 0xab) {
		t.Fatalf("old=%q current=%q", old, current)
	}
}

func TestDiskIdentityRejectsStaleBundleAndDegradesUnknownFields(t *testing.T) {
	path := t.TempDir()
	ctx := context.Background()
	b := writeIdentityFixture(t, path, "1.2.1", true, "/private/SENSITIVE", nil)
	got, err := diskIdentity(ctx, b)
	testutil.NoError(t, err)
	if !strings.HasSuffix(got, "wave=unknown / waveVersion=unknown / uuid=unknown") {
		t.Fatalf("bad optional fields: %q", got)
	}
	b.Version = "1.1.3"
	if _, err := diskIdentity(ctx, b); !errors.Is(err, voicetools.ErrStaleFile) {
		t.Fatalf("mixed releases: %v", err)
	}
}

func TestDiscoverFreezesDiskIdentityWithoutChangingAction(t *testing.T) {
	requireDarwin(t)
	locator, path := doubaoFixtureLocator(t, bundleIdentifier, "1.2.1", "1")
	writeMMKVFixture(t, doubaoMMKVPath(locator.Home), []mmkvEntry{{key: []byte("d"), value: keyedArchiveFixture(t, map[string]any{"asrShortcutKeyCode": uint64(61), "asrShortcutModifierFlags": uint64(0), "asrShortcutKeyDisplay": "rightoption"})}})
	ctx := context.Background()
	writeIdentityFixture(t, path, "1.2.1", nil, nil, thinFixture(macho.CpuArm64, 0xab))
	before := Discover(ctx, locator)
	writeIdentityFixture(t, path, "1.2.1", "1.2.1.2", "1020102", thinFixture(macho.CpuArm64, 0xcd))
	after := Discover(ctx, locator)
	if before.State != voicetools.Ready || after.State != voicetools.Ready || !strings.Contains(before.DiskIdentity, "wave=unknown / waveVersion=unknown / uuid=arm64:AB") || !strings.Contains(after.DiskIdentity, "wave=1020102 / waveVersion=1.2.1.2 / uuid=arm64:CD") || before.Version != after.Version ||
		!before.Actions[0].Candidates[0].Supported || before.Actions[0].Candidates[0] != after.Actions[0].Candidates[0] {
		t.Fatalf("identity or action changed unexpectedly: %+v %+v", before, after)
	}
}

func TestSliceUUIDRejectsMalformedCommands(t *testing.T) {
	valid := thinFixture(macho.CpuArm64, 0xaa)
	for i := range len(valid) {
		if got := sliceUUIDs(bytes.NewReader(valid[:i]), int64(i)); got != unknown {
			t.Fatalf("accepted %d bytes: %s", i, got)
		}
	}
	for _, offset := range []int{16, 20, 36} {
		data := bytes.Clone(valid)
		binary.LittleEndian.PutUint32(data[offset:], 0xffffffff)
		if got := sliceUUIDs(bytes.NewReader(data), int64(len(data))); got != unknown {
			t.Fatalf("bad length at %d: %s", offset, got)
		}
	}
}
