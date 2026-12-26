// [INPUT] Host-selected private configuration directory and fixed file names.
// [OUTPUT] Bounded descriptor reads and durable same-directory replacement.
// [POS] Filesystem boundary for the vocabulary writer.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

package vocabulary

import (
	"bytes"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

const (
	activeFile   = "vocabulary.json"
	previousFile = "vocabulary.previous.json"
)

var ErrUnsafe = errors.New("unsafe vocabulary file or directory")

func owned(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Geteuid()) && (info.IsDir() || stat.Nlink == 1)
}

// Lock the directory inode, which survives replacement of either data file.
func withDirectory(dir string, write bool, work func(*os.Root, *os.File) error) error {
	if !filepath.IsAbs(dir) || dir != filepath.Clean(dir) {
		return ErrUnsafe
	}
	if write {
		if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || !owned(info) || info.Mode().Perm() != 0700 {
		return ErrUnsafe
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	f, err := root.Open(".")
	if err != nil {
		return err
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil || !os.SameFile(info, actual) {
		return ErrUnsafe
	}
	lock := syscall.LOCK_SH
	if write {
		lock = syscall.LOCK_EX
	}
	if err := syscall.Flock(int(f.Fd()), lock); err != nil {
		return err
	}
	return work(root, f)
}

func readFile(root *os.Root, name string, limit int) ([]byte, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || !owned(info) || info.Mode().Perm() != 0600 {
		return nil, ErrUnsafe
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil || !os.SameFile(info, actual) || !owned(actual) || actual.Size() > int64(limit) {
		return nil, ErrUnsafe
	}
	b, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(b) > limit || int64(len(b)) != actual.Size() {
		return nil, ErrInvalid
	}
	return b, nil
}

func replaceFile(root *os.Root, dir *os.File, name string, data []byte) error {
	tmp := ".vocabulary-" + rand.Text()
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(tmp)
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = root.Rename(tmp, name); err != nil {
		return err
	}
	if err = dir.Sync(); err != nil {
		return err
	}
	b, err := readFile(root, name, len(data))
	if err != nil {
		return err
	}
	if !bytes.Equal(b, data) {
		return ErrInvalid
	}
	return nil
}
