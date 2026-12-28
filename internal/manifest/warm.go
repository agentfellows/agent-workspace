package manifest

import (
	"reflect"
	"slices"
	"time"
)

// Warm keeps a headless session's sandbox after a turn completes, so the
// next turn starts its harness in the same sandbox (RFC 0032).
type Warm struct {
	// Quiet is how long the session stays idle with no turn. Zero means the
	// session is not warm.
	Quiet Duration `yaml:"quiet"`
	// Life is how long after its first turn the session may take one.
	// Zero means DefaultWarmLife.
	Life Duration `yaml:"life"`
}

// The bounds of a warm session's times.
const (
	MinWarmQuiet    = time.Minute
	MaxWarmQuiet    = 30 * time.Minute
	MaxWarmLife     = 24 * time.Hour
	DefaultWarmLife = time.Hour
)

// IsWarm reports whether the manifest asks for a warm session.
func (m *Manifest) IsWarm() bool { return m.Warm.Quiet.Duration > 0 }

// WarmLife is how long a warm session may take turns, its default filled in.
func (m *Manifest) WarmLife() time.Duration {
	if m.Warm.Life.Duration == 0 {
		return DefaultWarmLife
	}
	return m.Warm.Life.Duration
}

func (m *Manifest) validateWarm(add func(string, ...any)) {
	q, l := m.Warm.Quiet.Duration, m.Warm.Life.Duration
	if q == 0 && l == 0 {
		return
	}
	if q < MinWarmQuiet || q > MaxWarmQuiet {
		add("warm.quiet: must be from %s to %s, got %s", MinWarmQuiet, MaxWarmQuiet, q)
	}
	if l != 0 && (l < q || l > MaxWarmLife) {
		add("warm.life: must be from warm.quiet to %s, got %s", MaxWarmLife, l)
	}
	// A talk session has no sandbox to keep (RFC 0019).
	if slices.Contains(m.Agent.Harnesses, "talk") {
		add("warm: a talk session has no sandbox to keep")
	}
}

// TurnMismatch compares a turn's manifest with its session's and returns the
// first field in which they differ beyond what a turn may change: its name,
// duration, budget, inputs, skills and each tool service's token (RFC 0032).
// It returns "" when the turn fits the session. Everything else shaped the
// session's sandbox, so a turn cannot change it.
func TurnMismatch(session, turn *Manifest) string {
	a, b := turnShape(session), turnShape(turn)
	if len(a.Tools.Services) != len(b.Tools.Services) {
		return "tools.services"
	}
	// Each top-level field by its YAML name, in the order the struct
	// declares them, so the answer names what a caller wrote.
	va, vb := reflect.ValueOf(a), reflect.ValueOf(b)
	t := va.Type()
	for i := range t.NumField() {
		if !reflect.DeepEqual(va.Field(i).Interface(), vb.Field(i).Interface()) {
			return t.Field(i).Tag.Get("yaml")
		}
	}
	return ""
}

// turnShape is a copy of m without the fields a turn may change.
func turnShape(m *Manifest) Manifest {
	c := *m
	c.SHA256 = ""
	c.Name, c.Duration, c.Budget, c.Inputs, c.Skills = "", Duration{}, Budget{}, Inputs{}, Skills{}
	c.Tools.Services = slices.Clone(m.Tools.Services)
	for i := range c.Tools.Services {
		c.Tools.Services[i].Token = ""
	}
	return c
}
