package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
)

// What a sandbox sends back is hostile: nothing may land outside its folder.
func TestUnpackRefusesWhatLeadsOut(t *testing.T) {
	for name, entries := range map[string][]tar.Header{
		"a name that climbs out": {{Name: "../out", Typeflag: tar.TypeReg}},
		"a name from the root":   {{Name: "/out", Typeflag: tar.TypeReg}},
		"a link that climbs out": {{Name: "l", Linkname: "../out", Typeflag: tar.TypeSymlink}},
		"a link from the root":   {{Name: "l", Linkname: "/etc/passwd", Typeflag: tar.TypeSymlink}},
		"a hard link":            {{Name: "l", Linkname: "x", Typeflag: tar.TypeLink}},
		"a device":               {{Name: "d", Typeflag: tar.TypeChar}},
		"writing through a link": {{Name: "l", Linkname: "x", Typeflag: tar.TypeSymlink}, {Name: "l", Typeflag: tar.TypeReg}},
	} {
		var b bytes.Buffer
		zw := gzip.NewWriter(&b)
		tw := tar.NewWriter(zw)
		for _, h := range entries {
			h.Mode = 0o644
			if err := tw.WriteHeader(&h); err != nil {
				t.Fatal(err)
			}
		}
		tw.Close()
		zw.Close()
		parent := t.TempDir()
		dir := filepath.Join(parent, "workspace")
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := unpack(&b, dir, -1); err == nil {
			t.Errorf("%s was taken", name)
		}
		if _, err := os.Lstat(filepath.Join(parent, "out")); err == nil {
			t.Errorf("%s landed outside", name)
		}
	}
}
