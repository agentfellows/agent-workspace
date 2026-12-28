package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTheFilesAreUpToDate(t *testing.T) {
	files, err := generate("../..")
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range files {
		got, err := os.ReadFile(filepath.Join("../..", name))
		if err != nil || string(got) != want {
			t.Errorf("%s does not match the Go types (%v): run make api, and look at what changed", name, err)
		}
	}
}
