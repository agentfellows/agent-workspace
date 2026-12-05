package sandbox

import (
	"strings"
	"testing"
)

func TestSandboxRunsAsTheWorkspacesOwner(t *testing.T) {
	for _, c := range []struct {
		goos string
		uid  int
		want string
	}{
		{"linux", 1001, "--user 1001:1001"},
		{"linux", imageUser, ""}, // the image's own user already matches
		{"linux", 0, ""},         // root is never passed on
		{"darwin", 501, ""},      // Docker Desktop maps the owner itself
	} {
		got := strings.Join(asHostUser(c.goos, c.uid, c.uid), " ")
		if !strings.HasPrefix(got, c.want) || (c.want == "") != (got == "") {
			t.Errorf("%s uid %d: %q, want %q", c.goos, c.uid, got, c.want)
		}
	}
}
