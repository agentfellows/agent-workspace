package session

import (
	"errors"
	"io/fs"
	"path/filepath"
	"time"
)

// How many files a turn changed is counted for telemetry only (RFC 0007):
// numbers, never names. The workspace is looked at before the agent starts
// and after it has stopped, and what differs in size or time is a change.

// FilesChanged is the type of what is told about a turn's files.
const FilesChanged = "files.changed"

// FileCounts is the payload of FilesChanged.
type FileCounts struct {
	Added   int `json:"added"`
	Changed int `json:"changed"`
	Removed int `json:"removed"`
}

// maxCounted is how many files a workspace may have to be counted, so that
// looking takes well under a second.
const maxCounted = 50_000

type fileState struct {
	size  int64
	mtime time.Time
	kind  fs.FileMode
}

type files map[string]fileState

// filesNow looks at the workspace. It is nil, for no count, when nobody wants
// one, or the workspace is too large or cannot be read.
func (s *running) filesNow() files {
	if s.tell == nil || s.p.harness == TalkHarness {
		return nil
	}
	return filesIn(s.ws, maxCounted)
}

func (s *running) tellFilesChanged(before files) {
	if before == nil {
		return
	}
	if after := s.filesNow(); after != nil {
		s.tell(FilesChanged, compareFiles(before, after))
	}
}

// filesIn finds the files and links in dir, never following a link. Git's own
// files are left out: one commit writes dozens.
func filesIn(dir string, max int) files {
	found := files{}
	errMany := errors.New("too many files")
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Name() == ".git" && p != dir {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if len(found) >= max {
			return errMany
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		st := fileState{size: info.Size(), mtime: info.ModTime(), kind: info.Mode().Type()}
		if st.kind&fs.ModeSymlink != 0 {
			st.mtime = time.Time{} // a copied link has a new one
		}
		found[p] = st
		return nil
	})
	if err != nil {
		return nil
	}
	return found
}

func compareFiles(before, after files) FileCounts {
	var c FileCounts
	for p, a := range after {
		b, was := before[p]
		switch {
		case !was:
			c.Added++
		case a.size != b.size || a.kind != b.kind || !a.mtime.Equal(b.mtime):
			c.Changed++
		}
	}
	for p := range before {
		if _, is := after[p]; !is {
			c.Removed++
		}
	}
	return c
}
