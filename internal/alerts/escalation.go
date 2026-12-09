package alerts

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/montessantiago6810-design/coldtrace/internal/auth"
)

// LevelRoles lists who is notified at each escalation level. Level 0 is
// the alert opening; each later level adds the people above.
//
//	0  dispatcher                          (alert opened)
//	1  + site_manager                      (nobody acknowledged in time)
//	2  + quality_reviewer                  (still nobody)
var LevelRoles = [][]auth.Role{
	{auth.RoleDispatcher},
	{auth.RoleDispatcher, auth.RoleSiteManager},
	{auth.RoleDispatcher, auth.RoleSiteManager, auth.RoleQualityReviewer},
}

// MaxLevel is the highest escalation level.
var MaxLevel = len(LevelRoles) - 1

// RolesFor returns the roles notified at level (clamped to the known
// levels).
func RolesFor(level int) []auth.Role {
	level = max(0, min(level, MaxLevel))
	return slices.Clone(LevelRoles[level])
}

// Escalation bounds of a single step.
const (
	MinEscalationAfter = time.Minute
	MaxEscalationAfter = 7 * 24 * time.Hour
)

// EscalationPolicy says when an alert nobody acknowledged moves up a
// level. After[i] is the time since the alert opened at which it reaches
// level i+1. An empty policy never escalates.
type EscalationPolicy struct {
	After []time.Duration
}

// DefaultEscalation returns the default steps: site managers after 15
// minutes, quality reviewers after an hour.
func DefaultEscalation() EscalationPolicy {
	return EscalationPolicy{After: []time.Duration{15 * time.Minute, time.Hour}}
}

// Validate checks the policy: at most MaxLevel steps, whole minutes,
// strictly increasing, each within the bounds.
func (p EscalationPolicy) Validate() error {
	if len(p.After) > MaxLevel {
		return fmt.Errorf("alerts: at most %d escalation steps", MaxLevel)
	}
	var errs []error
	for i, d := range p.After {
		switch {
		case d < MinEscalationAfter || d > MaxEscalationAfter:
			errs = append(errs, fmt.Errorf("alerts: escalation step %d must be between %s and %s, got %s", i+1, MinEscalationAfter, MaxEscalationAfter, d))
		case d%time.Minute != 0:
			errs = append(errs, fmt.Errorf("alerts: escalation step %d must be whole minutes, got %s", i+1, d))
		case i > 0 && d <= p.After[i-1]:
			errs = append(errs, errors.New("alerts: escalation steps must be strictly increasing"))
		}
	}
	return errors.Join(errs...)
}

// DueLevel is the level an alert opened at openedAt should be at by now
// if nobody acknowledged it.
func (p EscalationPolicy) DueLevel(openedAt, now time.Time) int {
	level := 0
	for i, d := range p.After {
		if now.Before(openedAt.Add(d)) {
			break
		}
		level = i + 1
	}
	return level
}

// NextAt is when an alert at level escalates next, or nil when it is at
// the policy's last level.
func (p EscalationPolicy) NextAt(openedAt time.Time, level int) *time.Time {
	if level < 0 || level >= len(p.After) {
		return nil
	}
	t := openedAt.Add(p.After[level])
	return &t
}

// Seconds returns the steps in seconds (for SQL).
func (p EscalationPolicy) Seconds() []float64 {
	out := make([]float64, len(p.After))
	for i, d := range p.After {
		out[i] = d.Seconds()
	}
	return out
}
