package session

import (
	"context"
	"os"
	"path/filepath"
	"slices"

	"github.com/agentfellows/agent-workspace/internal/manifest"
)

// SkillsDir is where a session's skills are kept on the host (RFC 0023).
func SkillsDir(home, id string) string { return filepath.Join(Dir(home, id), "skills") }

// SkillsFetched is the payload of skills.fetched: each skill's name and
// files, with their sizes and digests, never what they say.
type SkillsFetched struct {
	Skills []string       `json:"skills"`
	Files  []InputFetched `json:"files"`
}

// fetchSkills fetches each of the manifest's skill files into dir, each
// checked against its size and digest, then leaves every file and folder
// read-only, for a sandbox that has no read-only mount to give.
func fetchSkills(ctx context.Context, sk manifest.Skills, dir string) (SkillsFetched, error) {
	out := SkillsFetched{Files: make([]InputFetched, 0, len(sk.Files))}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return out, err
	}
	for _, f := range sk.Files {
		path := filepath.Join(dir, filepath.FromSlash(f.Path))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return out, err
		}
		if err := fetchFile(ctx, sk.Token, f.Path, f.URL, f.Bytes, f.SHA256, path); err != nil {
			return out, err
		}
		out.Files = append(out.Files, InputFetched{Name: f.Path, Bytes: f.Bytes, SHA256: f.SHA256})
		if name := manifest.SkillOf(f.Path); !slices.Contains(out.Skills, name) {
			out.Skills = append(out.Skills, name)
		}
	}
	slices.Sort(out.Skills)
	return out, readOnlyTree(dir)
}

// readOnlyTree makes every folder under dir, dir included, read-only. A
// read-only folder can still be walked into, so the order does not matter.
func readOnlyTree(dir string) error {
	return filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}
		return os.Chmod(path, 0o555)
	})
}

// removeReadOnlyTree removes a folder of the session's (inputs, skills or
// the commands settings), each folder inside made writable first so what
// is inside can be removed.
func removeReadOnlyTree(dir string) error {
	if _, err := os.Stat(dir); err != nil {
		return nil
	}
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(path, 0o700)
		}
		return nil
	})
	return os.RemoveAll(dir)
}
