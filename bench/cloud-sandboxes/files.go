package main

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
)

// Limits on what is unpacked. An archive from a sandbox is hostile.
const (
	maxFiles = 200_000
	maxBytes = 4 << 30
)

// pack writes dir's contents as a compressed archive. Files may change while
// they are read, since a checkpoint is taken of a running session: each is cut
// or filled to the size it had when its turn came.
func pack(w io.Writer, dir string) error {
	zw, _ := gzip.NewWriterLevel(w, gzip.BestSpeed)
	tw := tar.NewWriter(zw)
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil // removed since its folder was read
		}
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		info, err := d.Info()
		if err != nil || rel == "." {
			return ignoreMissing(err)
		}
		link := ""
		if info.Mode()&fs.ModeSymlink != 0 {
			if link, err = os.Readlink(p); err != nil {
				return ignoreMissing(err)
			}
		} else if !info.Mode().IsRegular() && !info.IsDir() {
			return nil // sockets, pipes and devices stay behind
		}
		var f *os.File
		if info.Mode().IsRegular() {
			if f, err = os.Open(p); err != nil {
				return ignoreMissing(err)
			}
			defer f.Close()
		}
		h, err := tar.FileInfoHeader(info, link)
		if err != nil {
			return err
		}
		h.Name, h.Uname, h.Gname = filepath.ToSlash(rel), "", ""
		if err := tw.WriteHeader(h); err != nil || f == nil {
			return err
		}
		n, err := io.Copy(tw, io.LimitReader(f, h.Size))
		if err != nil {
			return err
		}
		_, err = io.CopyN(tw, zeros{}, h.Size-n)
		return err
	})
	return errors.Join(err, tw.Close(), zw.Close())
}

func ignoreMissing(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

type zeros struct{}

func (zeros) Read(b []byte) (int, error) { clear(b); return len(b), nil }

// unpack writes an archive into dir, which must exist, and gives what it
// writes to uid when that is not negative. It refuses names and links that
// lead out of dir, anything but files, folders and links, and too much of
// either. os.Root holds that even against a link made earlier in the archive.
func unpack(r io.Reader, dir string, uid int) error {
	zr, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	tr := tar.NewReader(zr)
	var files int
	var bytes int64
	modes := map[string]fs.FileMode{} // of folders, set last: one may be read-only
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		files, bytes = files+1, bytes+h.Size
		if files > maxFiles || bytes > maxBytes {
			return errors.New("the archive is too large")
		}
		name := path.Clean(h.Name)
		if !filepath.IsLocal(name) {
			return fmt.Errorf("the archive names %q, outside its folder", h.Name)
		}
		mode := fs.FileMode(h.Mode) & 0o777
		switch h.Typeflag {
		case tar.TypeDir:
			err = root.MkdirAll(name, 0o755)
			modes[name] = mode
		case tar.TypeSymlink:
			if path.IsAbs(h.Linkname) || !filepath.IsLocal(path.Join(path.Dir(name), h.Linkname)) {
				return fmt.Errorf("the archive links %q to %q, outside its folder", h.Name, h.Linkname)
			}
			err = root.Symlink(h.Linkname, name)
		case tar.TypeReg:
			var f *os.File
			if f, err = root.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600); err == nil {
				_, err = io.Copy(f, tr)
				err = errors.Join(err, f.Chmod(mode), f.Close())
			}
		default:
			return fmt.Errorf("the archive holds %q, which is not a file, a folder or a link", h.Name)
		}
		if err == nil && uid >= 0 {
			err = root.Lchown(name, uid, uid)
		}
		if err != nil {
			return err
		}
	}
	for name, mode := range modes {
		if err := root.Chmod(name, mode); err != nil {
			return err
		}
	}
	return nil
}
