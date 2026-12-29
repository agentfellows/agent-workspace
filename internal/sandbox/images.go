package sandbox

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/agentfellows/agent-workspace/images"
)

// DefaultRegistry is where the images of each release are published.
const DefaultRegistry = "ghcr.io/agentfellows/agent-workspace"

const localPrefix = "agent-workspace/"

// published are the images of a release that are used as they are.
var published = []string{"edge", "opencode", "pi", "kodelet", "goose"}

// Images finds the images named agent-workspace/<name>, the project's own
// (RFC 0024). A released aw uses those published with its version, and gets
// one the first time it is needed. A build from source uses the ones
// `make image` made. Any other image is left to the container tool.
type Images struct {
	// Release is aw's version, such as "0.2.0", or "" for a build from source.
	Release string
	// Registry is used in place of DefaultRegistry, such as a company's copy.
	Registry string
	// Log is told when an image is fetched, which can take minutes.
	Log io.Writer
}

// getting lets one session fetch what several wait for.
var getting sync.Mutex

// get returns the name to run image by, once cli has it.
func (i Images) get(ctx context.Context, cli tool, image string) (string, error) {
	short, ours := strings.CutPrefix(strings.TrimSuffix(image, ":latest"), localPrefix)
	if !ours || i.Release == "" {
		return image, nil
	}
	if short == "claude-code" {
		// Finished on this machine, from a published base.
		name := localPrefix + short + ":" + i.Release
		if has(ctx, cli, name) {
			return name, nil
		}
		base := i.publishedAs("claude-code-base")
		if err := i.pull(ctx, cli, base); err != nil {
			return "", err
		}
		return name, i.build(ctx, cli, name, images.ClaudeCode(base))
	}
	if !slices.Contains(published, short) {
		return image, nil
	}
	name := i.publishedAs(short)
	return name, i.pull(ctx, cli, name)
}

func (i Images) publishedAs(short string) string {
	registry := i.Registry
	if registry == "" {
		registry = DefaultRegistry
	}
	return registry + "/" + short + ":" + i.Release
}

func has(ctx context.Context, cli tool, name string) bool {
	_, err := cli.run(ctx, nil, "image", "inspect", name)
	return err == nil
}

// pull gets a published image, unless cli has it.
func (i Images) pull(ctx context.Context, cli tool, name string) error {
	if has(ctx, cli, name) {
		return nil
	}
	i.logf("getting the image %s, once for this version of aw", name)
	if _, err := cli.run(ctx, nil, "image", "pull", name); err != nil {
		return fmt.Errorf("getting the image %s: %w", name, err)
	}
	return nil
}

func (i Images) build(ctx context.Context, cli tool, name, dockerfile string) error {
	i.logf("installing Claude Code from npm into the image %s, once for this version of aw", name)
	dir, err := os.MkdirTemp("", "aw-image-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	file := filepath.Join(dir, "Dockerfile")
	if err := os.WriteFile(file, []byte(dockerfile), 0o600); err != nil {
		return err
	}
	if _, err := cli.run(ctx, nil, "build", "-t", name, "-f", file, dir); err != nil {
		return fmt.Errorf("making the image %s: %w", name, err)
	}
	return nil
}

func (i Images) logf(format string, args ...any) {
	if i.Log != nil {
		fmt.Fprintf(i.Log, "aw: "+format+"\n", args...)
	}
}

// both returns the names of the sandbox's image and the edge's.
func (i Images) both(ctx context.Context, cli tool, sandbox, edge string) (string, string, error) {
	if i.Release != "" {
		getting.Lock()
		defer getting.Unlock()
	}
	sandbox, err := i.get(ctx, cli, sandbox)
	if err != nil {
		return "", "", err
	}
	edge, err = i.get(ctx, cli, edge)
	return sandbox, edge, err
}
