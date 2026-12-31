// Package upstream holds the owner's upstream profiles (RFC 0010, D1): the
// model providers a service may send a session's model calls to, each
// with its address and where its credential comes from. One service can
// then run sessions against several providers, each session naming the
// one it uses, instead of one service per provider.
//
// A profile names its credential, never holds it in the file: key_env is
// the environment variable the key is read from when the profiles are
// loaded. A profile with no key_env sends no key, for a model server on
// this machine that needs none.
package upstream

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
)

// The kinds built so far: Anthropic's API, any endpoint that speaks the same
// Messages API (DeepSeek, Ollama, a local model server), and OpenAI's
// Responses API (RFC 0038). The cloud kinds of RFC 0010 D3 come later.
const (
	KindAnthropic  = "anthropic"
	KindCompatible = "compatible"
	KindOpenAI     = "openai"
)

// AnthropicURL is where an anthropic profile goes unless it says.
const AnthropicURL = "https://api.anthropic.com"

// OpenAIURL is where an openai profile goes unless it says.
const OpenAIURL = "https://api.openai.com"

// KindOf is the kind of the provider at an address given without one.
func KindOf(base string) string {
	switch strings.TrimSuffix(base, "/") {
	case AnthropicURL:
		return KindAnthropic
	case OpenAIURL:
		return KindOpenAI
	}
	return KindCompatible
}

// SetKey puts the owner's key where a provider of that kind looks for it. No
// key sets nothing.
func SetKey(h http.Header, kind, key string) {
	switch {
	case key == "":
	case kind == KindOpenAI:
		h.Set("Authorization", "Bearer "+key)
	default:
		h.Set("x-api-key", key)
	}
}

// Profile is one upstream. Key is the credential read from KeyEnv; it is
// never written anywhere.
type Profile struct {
	Name   string
	Kind   string
	URL    *url.URL
	KeyEnv string
	Key    string
	// Models are the provider's own names for models an agent asks for.
	Models Models
	// Transport makes a session's calls, for an upstream that wants more than
	// a key. Nil is the ordinary one.
	Transport func(sessionID string) http.RoundTripper
}

// For is what makes sessionID's calls, nil for the ordinary transport.
func (p Profile) For(sessionID string) http.RoundTripper {
	if p.Transport == nil {
		return nil
	}
	return p.Transport(sessionID)
}

// Ready says whether the profile has what it needs: a key, when it names
// one.
func (p Profile) Ready() bool { return p.KeyEnv == "" || p.Key != "" }

// Info is what may be shown of a profile: never its key.
type Info struct {
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Ready   bool   `json:"ready"`
	Default bool   `json:"default,omitempty"`
}

// Set is the profiles a service knows, and the one a session gets when it
// names none.
type Set struct {
	Default string
	// Fallback, when set, gives the profiles the set does not have: a fleet's
	// worker gets them from its server (RFC 0035).
	Fallback func(name string) (Profile, error)
	profiles map[string]Profile
}

// file is upstreams.toml as written.
type file struct {
	Default  string `toml:"default"`
	Upstream map[string]struct {
		Kind    string `toml:"kind"`
		BaseURL string `toml:"base_url"`
		KeyEnv  string `toml:"key_env"`
		Models  Models `toml:"models"`
	} `toml:"upstream"`
}

// Load reads the profiles in path, taking each key from getenv. A file
// that does not exist is no profiles.
func Load(path string, getenv func(string) string) (*Set, error) {
	s := &Set{profiles: map[string]Profile{}}
	if path == "" {
		return s, nil
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("upstreams: %w", err)
	}
	var f file
	meta, err := toml.Decode(string(b), &f)
	if err != nil {
		return nil, fmt.Errorf("upstreams %s: %w", path, err)
	}
	if extra := meta.Undecoded(); len(extra) > 0 {
		return nil, fmt.Errorf("upstreams %s: unknown setting %s", path, extra[0])
	}
	for name, u := range f.Upstream {
		if !validName(name) {
			return nil, fmt.Errorf("upstreams %s: %q is not a name: use letters, digits, - and _", path, name)
		}
		kind := u.Kind
		if kind == "" {
			kind = KindAnthropic
		}
		base := u.BaseURL
		switch kind {
		case KindAnthropic:
			if base == "" {
				base = AnthropicURL
			}
		case KindOpenAI:
			if base == "" {
				base = OpenAIURL
			}
		case KindCompatible:
			if base == "" {
				return nil, fmt.Errorf("upstreams %s: %s is compatible, so it needs base_url", path, name)
			}
		default:
			return nil, fmt.Errorf("upstreams %s: %s has kind %q: the kinds are %s, %s and %s", path, name, kind, KindAnthropic, KindCompatible, KindOpenAI)
		}
		parsed, err := url.Parse(base)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return nil, fmt.Errorf("upstreams %s: %s's base_url %q is not an http or https address", path, name, base)
		}
		if err := u.Models.check(); err != nil {
			return nil, fmt.Errorf("upstreams %s: %s: %w", path, name, err)
		}
		p := Profile{Name: name, Kind: kind, URL: parsed, KeyEnv: u.KeyEnv, Models: u.Models}
		if u.KeyEnv != "" {
			p.Key = getenv(u.KeyEnv)
		}
		s.profiles[name] = p
	}
	if f.Default != "" {
		if _, ok := s.profiles[f.Default]; !ok {
			return nil, fmt.Errorf("upstreams %s: the default %q is not one of its upstreams", path, f.Default)
		}
		s.Default = f.Default
	}
	return s, nil
}

// Add puts a profile in the set, as `--upstream` and AW_UPSTREAM_API_KEY
// make one; the first added becomes the default when none is set.
func (s *Set) Add(p Profile) {
	if s.profiles == nil {
		s.profiles = map[string]Profile{}
	}
	s.profiles[p.Name] = p
	if s.Default == "" {
		s.Default = p.Name
	}
}

// Len is how many profiles there are.
func (s *Set) Len() int { return len(s.profiles) }

// Get is the profile a session asked for, or the default when it named
// none. A profile without its key is refused, saying which variable to
// set.
func (s *Set) Get(name string) (Profile, error) {
	if name == "" {
		name = s.Default
	}
	p, ok := s.profiles[name]
	if !ok && s.Fallback != nil {
		return s.Fallback(name)
	}
	if !ok {
		if name == "" {
			return Profile{}, errors.New("this service has no default upstream: name one of " + strings.Join(s.names(), ", "))
		}
		return Profile{}, fmt.Errorf("no upstream named %q: this service has %s", name, strings.Join(s.names(), ", "))
	}
	if !p.Ready() {
		return Profile{}, fmt.Errorf("upstream %q has no key: %s is not set where the service runs", p.Name, p.KeyEnv)
	}
	return p, nil
}

// List is every profile as it may be shown, by name.
func (s *Set) List() []Info {
	out := make([]Info, 0, len(s.profiles))
	for _, n := range s.names() {
		p := s.profiles[n]
		out = append(out, Info{Name: n, Kind: p.Kind, Ready: p.Ready(), Default: n == s.Default})
	}
	return out
}

func (s *Set) names() []string {
	names := make([]string, 0, len(s.profiles))
	for n := range s.profiles {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

func validName(n string) bool {
	if n == "" || len(n) > 64 {
		return false
	}
	for _, r := range n {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}
