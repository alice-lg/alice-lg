package snapshots

import (
	"bufio"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path"
	"path/filepath"
)

// A fileSet writes files with temporary names, and moves all of
// them into place when everything was successful.
type fileSet struct {
	root string
	dir  string // Relative to the root

	files []*File
	tmp   []string // Temporary file paths
	names []string // Final file names
}

func newFileSet(root, dir string) *fileSet {
	return &fileSet{root: root, dir: dir}
}

// write creates a file, and fills in path, size and checksum
func (s *fileSet) write(
	name string,
	file *File,
	encode func(io.Writer) error,
) error {
	dir := filepath.Join(s.root, s.dir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, tmpPrefix+"*")
	if err != nil {
		return err
	}
	defer f.Close()
	s.tmp = append(s.tmp, f.Name())
	s.names = append(s.names, name)

	sum := sha256.New()
	buf := bufio.NewWriterSize(io.MultiWriter(f, sum), 1<<16)
	if err := encode(buf); err != nil {
		return err
	}
	if err := buf.Flush(); err != nil {
		return err
	}

	stat, err := f.Stat()
	if err != nil {
		return err
	}
	file.Path = path.Join(filepath.ToSlash(s.dir), name)
	file.Bytes = stat.Size()
	file.SHA256 = hex.EncodeToString(sum.Sum(nil))
	s.files = append(s.files, file)

	// The files are public, and might be served by another process
	if err := f.Chmod(0o644); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	return f.Close()
}

// writeGzip creates a compressed file
func (s *fileSet) writeGzip(
	name string,
	file *File,
	encode func(io.Writer) error,
) error {
	return s.write(name, file, func(w io.Writer) error {
		gz := gzip.NewWriter(w)
		if err := encode(gz); err != nil {
			return err
		}
		return gz.Close()
	})
}

// commit moves all files into place
func (s *fileSet) commit() error {
	dir := filepath.Join(s.root, s.dir)
	for len(s.tmp) > 0 {
		if err := os.Rename(
			s.tmp[0], filepath.Join(dir, s.names[0])); err != nil {
			return err
		}
		s.tmp = s.tmp[1:]
		s.names = s.names[1:]
	}

	// Make sure the new names are persisted
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// discard removes all files not yet moved into place
func (s *fileSet) discard() {
	for _, tmp := range s.tmp {
		_ = os.Remove(tmp)
	}
	s.tmp = nil
}
