// Package archive carries a folder between aw's machine and a sandbox that
// shares no disk with it, as a compressed tar (RFC 0033).
//
// An archive that comes from a sandbox is hostile: the agent decides what is
// in the folder it was made from. The folder itself may change while it is
// read, since a checkpoint is taken of a running session.
package archive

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
	"syscall"
	"time"
)

// Limits on what Unpack takes.
const (
	maxFiles = 200_000
	maxBytes = 4 << 30
)

// Pack writes dir's contents to w. Files, folders and links are packed, and a
// link as itself, never as what it leads to. Sockets, pipes and devices stay
// behind.
func Pack(w io.Writer, dir string) error {
	// Root keeps a file that was swapped for a link since it was listed from
	// being read outside dir. Whoever packs may read more than the agent may.
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	zw, _ := gzip.NewWriterLevel(w, gzip.BestSpeed)
	tw := tar.NewWriter(zw)
	err = fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || name == "." {
			return ignoreGone(err)
		}
		packed, err := packOne(tw, root, name)
		if err = ignoreGone(err); err == nil && d.IsDir() && !packed.IsDir() {
			// The folder is gone, or something else by now. A new one may be
			// in its place already, whose files would come without it.
			return fs.SkipDir
		}
		return err
	})
	if err != nil {
		return err // and no end to the archive, so that it is not taken for a whole one
	}
	return errors.Join(tw.Close(), zw.Close())
}

// ignoreGone drops the error of a file that was removed since its folder was
// read, or whose folder has become something else.
func ignoreGone(err error) error {
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return nil
	}
	return err
}

// packOne packs one name and returns what kind it was, 0 with an error.
func packOne(tw *tar.Writer, root *os.Root, name string) (fs.FileMode, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return 0, err
	}
	var link string
	var f *os.File
	switch {
	case info.IsDir():
	case info.Mode()&fs.ModeSymlink != 0:
		link, err = root.Readlink(name)
		if errors.Is(err, syscall.EINVAL) {
			return 0, nil // no longer a link
		}
		if err != nil {
			return 0, err
		}
	case info.Mode().IsRegular():
		// Not blocking, in case it is a pipe by now.
		if f, err = root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0); err != nil {
			return 0, err
		}
		defer f.Close()
		if info, err = f.Stat(); err != nil {
			return 0, err
		}
		if !info.Mode().IsRegular() {
			return 0, nil
		}
	default:
		return 0, nil
	}
	h, err := tar.FileInfoHeader(info, link)
	if err != nil {
		return 0, err
	}
	// Who owns it is the other side's business.
	h.Name, h.Uid, h.Gid, h.Uname, h.Gname = name, 0, 0, "", ""
	// The form that keeps when it was changed to the nanosecond.
	h.Format, h.AccessTime, h.ChangeTime = tar.FormatPAX, time.Time{}, time.Time{}
	if err := tw.WriteHeader(h); err != nil || f == nil {
		return info.Mode(), err
	}
	// The header has promised a size: a file that grew or shrank since is cut
	// or filled to it, and the next checkpoint has it right.
	n, err := io.Copy(tw, io.LimitReader(f, h.Size))
	if err == nil {
		_, err = io.CopyN(tw, zeros{}, h.Size-n)
	}
	return info.Mode(), err
}

type zeros struct{}

func (zeros) Read(b []byte) (int, error) { clear(b); return len(b), nil }

// Options say what Unpack makes of the files.
type Options struct {
	// Owner is the user and group the files are given to, when it is above 0.
	// Only root may give files away.
	Owner int
	// ReadOnly lets everyone read the files and nobody but root change them.
	ReadOnly bool
}

// Unpack writes an archive into dir, which must exist and be empty.
//
// It refuses names outside dir, anything but files, folders and links, and
// too much of either. A link may lead anywhere, as Python's venv makes one to
// /usr/bin/python3, but nothing is ever written or changed through one that
// leads out of dir. Whoever reads the files afterwards must not follow it
// either.
func Unpack(r io.Reader, dir string, o Options) error {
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
		if files > maxFiles || bytes > maxBytes || bytes < 0 {
			return fmt.Errorf("the archive holds more than %d files or %d bytes", maxFiles, int64(maxBytes))
		}
		name := path.Clean(h.Name)
		if !filepath.IsLocal(name) {
			return fmt.Errorf("the archive names %q, outside its folder", h.Name)
		}
		// Only what everyone understands: no setuid. And its owner may always
		// read it, or it could not be packed again.
		mode := fs.FileMode(h.Mode)&0o777 | 0o400
		if h.Typeflag == tar.TypeDir {
			mode |= 0o500
		}
		if o.ReadOnly {
			mode = mode&0o111 | 0o444
			if h.Typeflag == tar.TypeDir || mode&0o111 != 0 {
				mode |= 0o111
			}
		}
		switch h.Typeflag {
		case tar.TypeDir:
			err = root.MkdirAll(name, 0o700)
			modes[name] = mode
		case tar.TypeSymlink:
			err = root.Symlink(h.Linkname, name)
		case tar.TypeReg:
			if err = writeFile(root, name, tr, mode); err == nil {
				// Kept, since make and Git go by it.
				err = root.Chtimes(name, h.ModTime, h.ModTime)
			}
		default:
			return fmt.Errorf("the archive holds %q, which is not a file, a folder or a link", h.Name)
		}
		if err == nil && o.Owner > 0 {
			err = root.Lchown(name, o.Owner, o.Owner)
		}
		if err != nil {
			return err
		}
	}
	// The end of the tar is not the end of the stream, whose checksum comes
	// after it. What is left is padding, and little.
	if n, err := io.Copy(io.Discard, io.LimitReader(zr, 1<<20)); err != nil {
		return err
	} else if n == 1<<20 {
		return errors.New("the archive goes on after its end")
	}
	for name, mode := range modes {
		if err := root.Chmod(name, mode); err != nil {
			return err
		}
	}
	return nil
}

func writeFile(root *os.Root, name string, r io.Reader, mode fs.FileMode) error {
	f, err := root.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	return errors.Join(err, f.Chmod(mode), f.Close())
}

// Replace puts an archive's contents in dir's place, whole or not at all: an
// archive that is refused or cut short leaves dir as it was.
//
// A crash between its two renames leaves dir missing and its old contents
// beside it, in a folder named after it and ending in ".before".
func Replace(r io.Reader, dir string) error {
	info, err := os.Stat(dir)
	if err != nil {
		return err
	}
	next, err := os.MkdirTemp(filepath.Dir(dir), filepath.Base(dir)+".next-")
	if err != nil {
		return err
	}
	defer removeAll(next)
	if err := Unpack(r, next, Options{}); err != nil {
		return err
	}
	if err := os.Chmod(next, info.Mode().Perm()); err != nil {
		return err
	}
	before := dir + ".before"
	if err := removeAll(before); err != nil {
		return err
	}
	if err := os.Rename(dir, before); err != nil {
		return err
	}
	if err := os.Rename(next, dir); err != nil {
		return errors.Join(err, os.Rename(before, dir))
	}
	return removeAll(before)
}

// removeAll is os.RemoveAll for a folder with read-only folders in it, which
// only root could empty.
func removeAll(dir string) error {
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(p, 0o700)
		}
		return nil
	})
	return os.RemoveAll(dir)
}

// Fill makes dir hold an archive's contents and nothing else, inside a
// sandbox. It keeps the folder itself, which may be a mount or part of the
// image, where a rename would fail.
func Fill(r io.Reader, dir string, o Options) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	old, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range old {
		if err := removeAll(filepath.Join(dir, e.Name())); err != nil {
			return err
		}
	}
	if o.Owner > 0 {
		if err := os.Chown(dir, o.Owner, o.Owner); err != nil {
			return err
		}
	}
	return Unpack(r, dir, o)
}
