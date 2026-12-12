package matrix

import "sort"

// PowerLevels is the mutable mapping of users to room power levels.
type PowerLevels struct {
	Users map[string]int
}

// NewPowerLevels builds an empty mapping.
func NewPowerLevels() *PowerLevels { return &PowerLevels{Users: map[string]int{}} }

// Grant raises the level of a user to at least level.
func (p *PowerLevels) Grant(userID string, level int) {
	if current, ok := p.Users[userID]; ok && current >= level {
		return
	}
	p.Users[userID] = level
}

// Content renders the m.room.power_levels content. Only deterministic state is written so
// that repeated synchronisation produces the same event content.
func (p *PowerLevels) Content() map[string]any {
	users := make(map[string]any, len(p.Users))
	for userID, level := range p.Users {
		users[userID] = level
	}
	return map[string]any{
		"users":          users,
		"users_default":  0,
		"events_default": 0,
		"state_default":  50,
		"ban":            50,
		"kick":           50,
		"redact":         50,
		"invite":         0,
		"notifications":  map[string]any{"room": 50},
		"events": map[string]any{
			"m.room.power_levels": 100,
			"m.room.encryption":   100,
			"m.room.tombstone":    100,
		},
	}
}

// Subjects returns the user identifiers in lexical order, which makes logs and tests stable.
func (p *PowerLevels) Subjects() []string {
	out := make([]string, 0, len(p.Users))
	for userID := range p.Users {
		out = append(out, userID)
	}
	sort.Strings(out)
	return out
}
