package archive

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func write(t *testing.T, dir, name, content string, mode fs.FileMode) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
}

// listing is every path under dir with its mode, and its content or target.
func listing(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == dir {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		var what string
		mode := info.Mode().String()
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			what, _ = os.Readlink(p)
			mode = "link" // its own mode means nothing, and systems differ on it
		case info.Mode().IsRegular():
			c, _ := os.ReadFile(p)
			what = string(c)
		}
		fmt.Fprintln(&b, rel, mode, what)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func temp(t *testing.T) string {
	dir := t.TempDir()
	t.Cleanup(func() { removeAll(dir) }) // first, or read-only folders fail the test's own
	return dir
}

func TestAFolderComesBackTheSame(t *testing.T) {
	from := temp(t)
	write(t, from, "plain", "text", 0o644)
	write(t, from, "bin/tool", "#!/bin/sh", 0o755)
	write(t, from, ".git/objects/ab", "object", 0o444)
	write(t, from, "closed/inside", "in a read-only folder", 0o600)
	write(t, from, "empty file", "", 0o644)
	os.Mkdir(filepath.Join(from, "empty"), 0o750)
	os.Chmod(filepath.Join(from, "closed"), 0o500)
	os.Symlink("bin/tool", filepath.Join(from, "near"))
	os.Symlink("nowhere", filepath.Join(from, "broken"))
	os.Symlink("/usr/bin/python3", filepath.Join(from, "bin/python")) // as Python's venv does
	os.Symlink("../..", filepath.Join(from, "bin/up"))

	var a bytes.Buffer
	if err := Pack(&a, from); err != nil {
		t.Fatal(err)
	}
	to := temp(t)
	if err := Unpack(&a, to, Options{}); err != nil {
		t.Fatal(err)
	}
	if got, want := listing(t, to), listing(t, from); got != want {
		t.Errorf("got\n%swant\n%s", got, want)
	}
	for _, name := range []string{"plain", ".git/objects/ab"} {
		a, _ := os.Stat(filepath.Join(from, name))
		b, err := os.Stat(filepath.Join(to, name))
		if err != nil || !a.ModTime().Equal(b.ModTime()) {
			t.Errorf("%s was changed at %v, and its copy at %v (%v)", name, a.ModTime(), b.ModTime(), err)
		}
	}
}

func TestPipesStayBehind(t *testing.T) {
	from := temp(t)
	write(t, from, "file", "text", 0o644)
	if err := syscall.Mkfifo(filepath.Join(from, "pipe"), 0o644); err != nil {
		t.Fatal(err)
	}
	var a bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- Pack(&a, from) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("packing waits on a pipe")
	}
	to := temp(t)
	if err := Unpack(&a, to, Options{}); err != nil {
		t.Fatal(err)
	}
	if got := listing(t, to); got != "file -rw-r--r-- text\n" {
		t.Errorf("got %q", got)
	}
}

// A file the agent swaps for a link, between being listed and being read,
// must not bring back what only the packer may read.
func TestPackNeverReadsOutsideItsFolder(t *testing.T) {
	outside := temp(t)
	write(t, outside, "secret", "the packer's own", 0o600)
	from := temp(t)
	os.Symlink(filepath.Join(outside, "secret"), filepath.Join(from, "swapped"))
	root, err := os.OpenRoot(from)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if f, err := root.OpenFile("swapped", os.O_RDONLY|syscall.O_NONBLOCK, 0); err == nil {
		f.Close()
		t.Fatal("a link out of the folder was followed")
	}
	var a bytes.Buffer
	if err := Pack(&a, from); err != nil {
		t.Fatal(err)
	}
	if zr, err := gzip.NewReader(&a); err != nil {
		t.Fatal(err)
	} else if b, _ := io.ReadAll(zr); bytes.Contains(b, []byte("the packer's own")) {
		t.Error("the file behind a link was packed")
	}
}

func TestFilesThatChangeWhileTheyArePacked(t *testing.T) {
	from := temp(t)
	for i := range 50 {
		write(t, from, fmt.Sprintf("d%d/f", i), strings.Repeat("x", 10_000), 0o644)
	}
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			d := filepath.Join(from, fmt.Sprintf("d%d", i%50))
			os.RemoveAll(d)
			switch i % 7 {
			case 0: // a file where a folder was
				os.WriteFile(d, nil, 0o644)
				continue
			case 1: // and a link to another folder
				os.Symlink(fmt.Sprintf("d%d", (i+1)%50), d)
				continue
			}
			os.MkdirAll(d, 0o755)
			os.WriteFile(filepath.Join(d, "f"), bytes.Repeat([]byte("y"), i%20_000), 0o644)
		}
	}()
	for range 20 {
		var a bytes.Buffer
		if err := Pack(&a, from); err != nil {
			t.Errorf("packing: %v", err)
			break
		}
		if err := Unpack(&a, temp(t), Options{}); err != nil {
			t.Errorf("unpacking: %v", err)
			break
		}
	}
	close(stop)
	<-stopped
}

// made is an archive written by hand, as a hostile sandbox would.
func made(t *testing.T, headers ...tar.Header) *bytes.Buffer {
	t.Helper()
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	tw := tar.NewWriter(zw)
	for _, h := range headers {
		if h.Mode == 0 {
			h.Mode = 0o644
		}
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			io.CopyN(tw, zeros{}, h.Size)
		}
	}
	tw.Close()
	zw.Close()
	return &b
}

func TestAHostileArchive(t *testing.T) {
	outside := temp(t)
	write(t, outside, "file", "untouched", 0o600)
	before := listing(t, outside)
	file := func(name string) tar.Header { return tar.Header{Typeflag: tar.TypeReg, Name: name, Size: 3} }
	link := func(name, to string) tar.Header {
		return tar.Header{Typeflag: tar.TypeSymlink, Name: name, Linkname: to}
	}
	for what, headers := range map[string][]tar.Header{
		"a name that climbs out":         {file("../escaped")},
		"a name that climbs out later":   {file("a/../../escaped")},
		"an absolute name":               {file(filepath.Join(outside, "escaped"))},
		"a file through a link out":      {link("out", outside), file("out/escaped")},
		"a file over a link out":         {link("out", filepath.Join(outside, "file")), file("out")},
		"a folder through a link out":    {link("out", outside), {Typeflag: tar.TypeDir, Name: "out/dir"}},
		"a mode through a link out":      {{Typeflag: tar.TypeDir, Name: "d"}, link("out", outside), {Typeflag: tar.TypeDir, Name: "out", Mode: 0o777}},
		"a file through a relative link": {link("a", ".."), link("b", "a/.."), file("b/escaped")},
		"the same name twice":            {file("a"), file("a")},
		"a hard link":                    {{Typeflag: tar.TypeLink, Name: "hard", Linkname: filepath.Join(outside, "file")}},
		"a device":                       {{Typeflag: tar.TypeChar, Name: "device", Devmajor: 1, Devminor: 3}},
		"a pipe":                         {{Typeflag: tar.TypeFifo, Name: "pipe"}},
	} {
		dir := temp(t)
		if err := Unpack(made(t, headers...), dir, Options{}); err == nil {
			t.Errorf("%s: taken:\n%s", what, listing(t, dir))
		}
	}
	if after := listing(t, outside); after != before {
		t.Errorf("outside the folder, now:\n%s", after)
	}
}

func TestTooMuch(t *testing.T) {
	// The size is what the header says: refused before anything is written.
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	tar.NewWriter(zw).WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "big", Size: maxBytes + 1, Mode: 0o644})
	zw.Close()
	if err := Unpack(&b, temp(t), Options{}); err == nil || !strings.Contains(err.Error(), "more than") {
		t.Errorf("a file over the limit: %v", err)
	}

	// Data after the end, which a small stream can make endless.
	a := made(t, tar.Header{Typeflag: tar.TypeReg, Name: "a", Size: 3})
	zw = gzip.NewWriter(a)
	io.CopyN(zw, zeros{}, 2<<20)
	zw.Close()
	if err := Unpack(a, temp(t), Options{}); err == nil {
		t.Error("an archive that goes on after its end was taken")
	}
}

func TestReadOnly(t *testing.T) {
	from := temp(t)
	write(t, from, "skill/run", "#!/bin/sh", 0o700)
	write(t, from, "skill/notes", "text", 0o600)
	os.Chmod(filepath.Join(from, "skill"), 0o700)
	var a bytes.Buffer
	if err := Pack(&a, from); err != nil {
		t.Fatal(err)
	}
	to := temp(t)
	if err := Unpack(&a, to, Options{ReadOnly: true}); err != nil {
		t.Fatal(err)
	}
	if got, want := listing(t, to), "skill dr-xr-xr-x \nskill/notes -r--r--r-- text\nskill/run -r-xr-xr-x #!/bin/sh\n"; got != want {
		t.Errorf("got\n%swant\n%s", got, want)
	}
}

func TestReplaceIsWholeOrNotAtAll(t *testing.T) {
	parent := temp(t)
	dir := filepath.Join(parent, "workspace")
	write(t, dir, "old/closed/file", "old", 0o644)
	os.Chmod(filepath.Join(dir, "old/closed"), 0o500)
	os.Chmod(dir, 0o751)
	before := listing(t, parent)

	from := temp(t)
	write(t, from, "new", strings.Repeat("new ", 1000), 0o644)
	var a bytes.Buffer
	if err := Pack(&a, from); err != nil {
		t.Fatal(err)
	}
	for _, cut := range []int{0, 10, a.Len() / 2, a.Len() - 9, a.Len() - 1} {
		if err := Replace(bytes.NewReader(a.Bytes()[:cut]), dir); err == nil {
			t.Errorf("%d of %d bytes were taken for a whole archive", cut, a.Len())
		}
		if got := listing(t, parent); got != before {
			t.Fatalf("after a cut archive:\n%s", got)
		}
	}
	if err := Replace(&a, dir); err != nil {
		t.Fatal(err)
	}
	if got, want := listing(t, dir), listing(t, from); got != want {
		t.Errorf("got\n%swant\n%s", got, want)
	}
	if info, _ := os.Stat(dir); info.Mode().Perm() != 0o751 {
		t.Errorf("the folder's own mode is now %v", info.Mode())
	}
	if left, _ := os.ReadDir(parent); len(left) != 1 {
		t.Errorf("left beside it: %v", left)
	}
}

func TestPackOfAFolderThatIsNotThere(t *testing.T) {
	if err := Pack(io.Discard, filepath.Join(t.TempDir(), "none")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("got %v", err)
	}
}

func TestFillLeavesNothingOfBefore(t *testing.T) {
	from := temp(t)
	write(t, from, "new", "new", 0o644)
	dir := filepath.Join(temp(t), "not/there/yet")
	for range 2 {
		var a bytes.Buffer
		if err := Pack(&a, from); err != nil {
			t.Fatal(err)
		}
		if err := Fill(&a, dir, Options{ReadOnly: true}); err != nil {
			t.Fatal(err)
		}
		if got := listing(t, dir); got != "new -r--r--r-- new\n" {
			t.Errorf("got %q", got)
		}
		write(t, dir, "old/file", "old", 0o444)
		os.Chmod(filepath.Join(dir, "old"), 0o555)
	}
}
