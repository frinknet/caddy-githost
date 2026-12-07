package backend

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/go-git/go-billy/v6"
)

// IOFSAdapter wraps an io/fs.FS as a read-only billy.Filesystem. Since
// io/fs.FS is read-only, all write operations return billy.ErrReadOnly.
// This adapter is safe for read-only Git operations (clone, fetch) on
// filesystems registered via caddy.fs.*. For the default OS filesystem,
// use osfs.New(path) directly to get read-write access.
//
// No chrooting is performed; callers that need a subdirectory view should
// use billy.helper/chroot.
type IOFSAdapter struct {
	fs fs.FS
}

// NewIOFSAdapter wraps fs as a read-only billy.Filesystem.
func NewIOFSAdapter(fsys fs.FS) billy.Filesystem {
	return &ioFS{fs: fsys}
}

// ioFS adapts io/fs.FS to billy.Filesystem (read-only).
type ioFS struct {
	fs fs.FS
}

var _ billy.Filesystem = (*ioFS)(nil)

func (f *ioFS) Create(name string) (billy.File, error) {
	return nil, billy.ErrReadOnly
}

func (f *ioFS) Open(name string) (billy.File, error) {
	fi, err := f.fs.Open(name)
	if err != nil {
		return nil, err
	}
	return &ioFile{File: fi, name: name}, nil
}

func (f *ioFS) OpenFile(name string, flag int, perm os.FileMode) (billy.File, error) {
	if flag&(os.O_WRONLY|os.O_RDWR|os.O_CREATE|os.O_APPEND|os.O_TRUNC) != 0 {
		return nil, billy.ErrReadOnly
	}
	fi, err := f.fs.Open(name)
	if err != nil {
		return nil, err
	}
	return &ioFile{File: fi, name: name}, nil
}

func (f *ioFS) Mkdir(name string, perm os.FileMode) error {
	return billy.ErrReadOnly
}

func (f *ioFS) MkdirAll(path string, perm os.FileMode) error {
	return billy.ErrReadOnly
}

func (f *ioFS) Remove(name string) error {
	return billy.ErrReadOnly
}

func (f *ioFS) RemoveAll(path string) error {
	return billy.ErrReadOnly
}

func (f *ioFS) Rename(oldname, newname string) error {
	return billy.ErrReadOnly
}

func (f *ioFS) Lstat(name string) (os.FileInfo, error) {
	return fs.Stat(f.fs, name)
}

func (f *ioFS) Stat(name string) (os.FileInfo, error) {
	return fs.Stat(f.fs, name)
}

func (f *ioFS) ReadDir(path string) ([]fs.DirEntry, error) {
	return fs.ReadDir(f.fs, path)
}

func (f *ioFS) Readlink(name string) (string, error) {
	return "", billy.ErrNotSupported
}

func (f *ioFS) Symlink(oldname, newname string) error {
	return billy.ErrNotSupported
}

func (f *ioFS) Chroot(path string) (billy.Filesystem, error) {
	return &ioFS{fs: f.fs}, nil
}

func (f *ioFS) Capabilities() billy.Capability {
	return billy.ReadCapability | billy.SeekCapability
}

func (f *ioFS) TempFile(dir, prefix string) (billy.File, error) {
	return nil, billy.ErrReadOnly
}

func (f *ioFS) Join(elem ...string) string {
	return filepath.Join(elem...)
}

func (f *ioFS) Root() string {
	return ""
}

// ioFile adapts fs.File to billy.File (read-only).
type ioFile struct {
	fs.File
	name string
}

var _ billy.File = (*ioFile)(nil)

func (f *ioFile) Name() string {
	return f.name
}

func (f *ioFile) Write(p []byte) (int, error) {
	return 0, billy.ErrReadOnly
}

func (f *ioFile) WriteAt(p []byte, off int64) (int, error) {
	return 0, billy.ErrReadOnly
}

func (f *ioFile) ReadAt(p []byte, off int64) (int, error) {
	if rf, ok := f.File.(io.ReaderAt); ok {
		return rf.ReadAt(p, off)
	}
	return 0, errors.New("read at not supported")
}

func (f *ioFile) Seek(offset int64, whence int) (int64, error) {
	if rf, ok := f.File.(io.ReadSeeker); ok {
		return rf.Seek(offset, whence)
	}
	return 0, errors.New("seek not supported")
}

func (f *ioFile) Truncate(size int64) error {
	return billy.ErrReadOnly
}

func (f *ioFile) Readdir(count int) ([]os.FileInfo, error) {
	if rd, ok := f.File.(fs.ReadDirFile); ok {
		entries, err := rd.ReadDir(count)
		if err != nil {
			return nil, err
		}
		infos := make([]os.FileInfo, len(entries))
		for i, e := range entries {
			info, err := e.Info()
			if err != nil {
				return nil, err
			}
			infos[i] = info
		}
		return infos, nil
	}
	return nil, errors.New("readdir not supported")
}

func (f *ioFile) Readdirnames(n int) ([]string, error) {
	entries, err := f.Readdir(n)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Name()
	}
	return names, nil
}

func (f *ioFile) Sync() error {
	if sf, ok := f.File.(interface{ Sync() error }); ok {
		return sf.Sync()
	}
	return nil
}

func (f *ioFile) Size() int64 {
	if si, ok := f.File.(interface{ Size() int64 }); ok {
		return si.Size()
	}
	if fi, err := f.File.Stat(); err == nil {
		return fi.Size()
	}
	return 0
}

func (f *ioFile) WriteString(s string) (int, error) {
	return 0, billy.ErrReadOnly
}

var (
	_ billy.File = (*ioFile)(nil)
)
