package doubao

import (
	"context"
	"debug/macho"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"howett.net/plist"
	"mimac.local/mimac/internal/voicetools"
)

const (
	infoPath       = "Contents/Info.plist"
	executablePath = "Contents/MacOS/DoubaoIme"
	unknown        = "unknown"
)

var versionField = regexp.MustCompile(`^[0-9][0-9A-Za-z.+_-]{0,63}$`)

func diagnosticVersion(value string) string {
	if versionField.MatchString(value) {
		return value
	}
	return unknown
}

// Inspect the verified bundle on the discovery worker only. Disk provenance
// is independent of the running process and never authorizes a shortcut.
func diskIdentity(ctx context.Context, b voicetools.Bundle) (string, error) {
	root, err := os.OpenRoot(b.Path)
	if err != nil {
		return "", voicetools.ErrFileRead
	}
	defer root.Close()
	plistBefore, err := root.Stat(infoPath)
	if err != nil {
		return "", voicetools.ErrFileRead
	}
	exeBefore, _ := root.Stat(executablePath)
	wave, number, err := readWave(root, plistBefore, b)
	if err != nil {
		return "", err
	}
	uuids := unknown
	if exeBefore != nil && exeBefore.Mode().IsRegular() {
		f, err := root.OpenFile(executablePath, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
		if err == nil {
			uuids = sliceUUIDs(f, exeBefore.Size())
			f.Close()
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	plistAfter, _ := os.Stat(filepath.Join(b.Path, infoPath))
	exeAfter, _ := os.Stat(filepath.Join(b.Path, executablePath))
	if plistAfter == nil || !voicetools.SameFileVersion(plistBefore, plistAfter) ||
		(exeBefore == nil) != (exeAfter == nil) || exeBefore != nil && !voicetools.SameFileVersion(exeBefore, exeAfter) {
		return "", voicetools.ErrStaleFile
	}
	return fmt.Sprintf("%s %s (%s) / wave=%s / waveVersion=%s / uuid=%s", bundleIdentifier, diagnosticVersion(b.Version), diagnosticVersion(b.Build), number, wave, uuids), nil
}

// Optional fields have independent availability. A change to the primary
// bundle identity between lookup and this read invalidates the whole result.
func readWave(root *os.Root, info os.FileInfo, b voicetools.Bundle) (string, string, error) {
	const limit = 4 << 20
	if !info.Mode().IsRegular() || info.Size() > limit {
		return unknown, unknown, nil
	}
	f, err := root.OpenFile(infoPath, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return unknown, unknown, voicetools.ErrFileRead
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) != info.Size() {
		return unknown, unknown, voicetools.ErrStaleFile
	}
	var fields struct {
		ID      string `plist:"CFBundleIdentifier"`
		Version string `plist:"CFBundleShortVersionString"`
		Build   any    `plist:"CFBundleVersion"`
		Wave    any    `plist:"Wave Build Version"`
		Number  any    `plist:"Wave Build Version Number"`
	}
	if _, err := plist.Unmarshal(data, &fields); err != nil {
		return unknown, unknown, nil
	}
	if strings.TrimSpace(fields.ID) != b.Identifier || strings.TrimSpace(fields.Version) != b.Version || strings.TrimSpace(fmt.Sprint(fields.Build)) != b.Build {
		return unknown, unknown, voicetools.ErrStaleFile
	}
	wave, _ := fields.Wave.(string)
	number := unknown
	switch v := fields.Number.(type) {
	case string, uint64, int64:
		if n := fmt.Sprint(v); len(n) > 0 && len(n) <= 20 && strings.Trim(n, "0123456789") == "" {
			number = n
		}
	}
	return diagnosticVersion(wave), number, nil
}

// Only read the universal header and 64-bit load commands. A full Mach-O
// decoder can also load symbol tables, relocations and other unrelated data.
func sliceUUIDs(r io.ReaderAt, size int64) string {
	var header [8]byte
	if _, err := r.ReadAt(header[:], 0); err != nil {
		return unknown
	}
	be := binary.BigEndian
	stride := 20
	switch be.Uint32(header[:]) {
	case macho.MagicFat:
	case 0xcafebabf: // FAT_MAGIC_64
		stride = 32
	default:
		return sliceUUID(r, size, 0)
	}
	count := be.Uint32(header[4:])
	if count == 0 || count > 32 {
		return unknown
	}
	var ids []string
	for i := range count {
		var arch [32]byte
		if _, err := r.ReadAt(arch[:stride], 8+int64(i)*int64(stride)); err != nil {
			return unknown
		}
		cpu := macho.Cpu(be.Uint32(arch[:]))
		offset, length := uint64(be.Uint32(arch[8:])), uint64(be.Uint32(arch[12:]))
		if stride == 32 {
			offset, length = be.Uint64(arch[8:]), be.Uint64(arch[16:])
		}
		if offset > uint64(size) || length > uint64(size)-offset {
			return unknown
		}
		ids = append(ids, sliceUUID(io.NewSectionReader(r, int64(offset), int64(length)), int64(length), cpu))
	}
	return strings.Join(ids, ",")
}

func sliceUUID(r io.ReaderAt, size int64, want macho.Cpu) string {
	var h [32]byte
	le := binary.LittleEndian
	if _, err := r.ReadAt(h[:], 0); err != nil || le.Uint32(h[:]) != macho.Magic64 || le.Uint32(h[12:]) != uint32(macho.TypeExec) {
		return unknown
	}
	cpu := macho.Cpu(le.Uint32(h[4:]))
	if want != 0 && want != cpu {
		return unknown
	}
	var name string
	switch cpu {
	case macho.CpuArm64:
		name = "arm64"
	case macho.CpuAmd64:
		name = "x86_64"
	default:
		return unknown
	}
	count, n := le.Uint32(h[16:]), le.Uint32(h[20:])
	if n > 1<<20 || int64(n) > size-32 || count > n/8 {
		return unknown
	}
	commands := make([]byte, n)
	if _, err := r.ReadAt(commands, 32); err != nil {
		return unknown
	}
	id := unknown
	for range count {
		if len(commands) < 8 {
			return unknown
		}
		cmd, length := le.Uint32(commands), le.Uint32(commands[4:])
		if length < 8 || length%8 != 0 || length > uint32(len(commands)) {
			return unknown
		}
		if cmd == 0x1b { // LC_UUID
			if length != 24 || id != unknown {
				return unknown
			}
			u := commands[8:24]
			id = fmt.Sprintf("%X-%X-%X-%X-%X", u[:4], u[4:6], u[6:8], u[8:10], u[10:])
		}
		commands = commands[length:]
	}
	if len(commands) != 0 {
		return unknown
	}
	return name + ":" + id
}
