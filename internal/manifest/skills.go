package manifest

import (
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// Skills are know-how the agent may load for this session only (RFC 0023):
// folders in the open skill format, each holding a SKILL.md. Fetched by aw
// from the host before the sandbox starts, checked against their size and
// digest, and mounted read-only at /skills, so the agent can read them and
// never change what a later session will follow.
type Skills struct {
	// Token is sent as a bearer token with every fetch. It never reaches
	// the sandbox and is never recorded.
	Token string      `yaml:"token"`
	Files []SkillFile `yaml:"files"`
}

// SkillFile is one file of one skill.
type SkillFile struct {
	// Path is the file's place under /skills: the skill's name, then the
	// file's path inside it, such as brand-voice/SKILL.md.
	Path   string `yaml:"path"`
	URL    string `yaml:"url"`
	Bytes  int64  `yaml:"bytes"`
	SHA256 string `yaml:"sha256"`
}

// SkillFileName is the file every skill folder holds: its name, the one
// line saying when to use it, then its body.
const SkillFileName = "SKILL.md"

// Limits on a session's skills: know-how is text, so they are smaller than
// a session's inputs.
const (
	MaxSkillFiles      = 100
	MaxSkillBytes      = 1 << 20
	MaxSkillTotalBytes = 5 << 20
)

// skillName is the open format's rule for a skill's name.
var skillName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// skillSegment is one folder or file name inside a skill: no hidden files,
// nothing that climbs out.
var skillSegment = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*$`)

// SkillOf is the skill a file belongs to: the first segment of its path.
func SkillOf(path string) string {
	name, _, _ := strings.Cut(path, "/")
	return name
}

func (sk Skills) validate(add func(string, ...any)) {
	if len(sk.Files) > MaxSkillFiles {
		add("skills.files: at most %d files, got %d", MaxSkillFiles, len(sk.Files))
	}
	var total int64
	paths := map[string]bool{}
	hasSkillFile := map[string]bool{}
	for i, f := range sk.Files {
		segs := strings.Split(f.Path, "/")
		ok := len(segs) >= 2 && skillName.MatchString(segs[0]) && len(segs[0]) <= 64 && !paths[f.Path]
		for _, seg := range segs[1:] {
			ok = ok && skillSegment.MatchString(seg) && seg != ".." && seg != "."
		}
		if !ok {
			add("skills.files[%d].path: %q must be unique, a skill's name of a-z, 0-9 and '-', then a path inside it", i, f.Path)
		} else {
			hasSkillFile[segs[0]] = hasSkillFile[segs[0]] || (len(segs) == 2 && segs[1] == SkillFileName)
		}
		paths[f.Path] = true
		if u, err := url.Parse(f.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			add("skills.files[%d].url: %q must be an http(s) URL", i, f.URL)
		}
		if f.Bytes <= 0 || f.Bytes > MaxSkillBytes {
			add("skills.files[%d].bytes: must be between 1 and %d, got %d", i, MaxSkillBytes, f.Bytes)
		}
		if !sha256Hex.MatchString(f.SHA256) {
			add("skills.files[%d].sha256: must be 64 lowercase hex digits", i)
		}
		total += f.Bytes
	}
	// In name order, so the same manifest always gives the same message.
	for _, name := range slices.Sorted(maps.Keys(hasSkillFile)) {
		if !hasSkillFile[name] {
			add("skills: skill %q has no %s", name, SkillFileName)
		}
	}
	if total > MaxSkillTotalBytes {
		add("skills.files: at most %d bytes together, got %d", MaxSkillTotalBytes, total)
	}
}
