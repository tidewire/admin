package main

import (
	"sort"
	"sync"
	"time"
)

// Pending remembers settings that changed after kamailio started and need an
// action (restart, reload) before kamailio uses them. A restart of kamailio
// resolves every entry (it also loads the registrations again), a reload of
// the registrations resolves the reload entries.
type Pending struct {
	mu      sync.Mutex
	changed map[string]time.Time // setting key -> time of the change
}

// PendingAction is one action with the settings that need it
type PendingAction struct {
	Action string    `json:"action"`
	Keys   []string  `json:"keys"`
	Since  time.Time `json:"since"` // oldest change
}

func newPending() *Pending { return &Pending{changed: map[string]time.Time{}} }

func (p *Pending) mark(key string, at time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if old, ok := p.changed[key]; !ok || at.After(old) {
		p.changed[key] = at
	}
}

// done resolves the entries of an action that changed before the action ran
func (p *Pending) done(action string, at time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for key, t := range p.changed {
		if settingApply(key) == action && !t.After(at) {
			delete(p.changed, key)
		}
	}
}

// started resolves all entries that changed before kamailio started
func (p *Pending) started(kamStart time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for key, t := range p.changed {
		if t.Before(kamStart) {
			delete(p.changed, key)
		}
	}
}

// list returns the open actions, restart first
func (p *Pending) list() []PendingAction {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := []PendingAction{}
	for _, action := range []string{applyRestart, applyReload} {
		a := PendingAction{Action: action, Keys: []string{}}
		for key, t := range p.changed {
			if settingApply(key) != action {
				continue
			}
			a.Keys = append(a.Keys, key)
			if a.Since.IsZero() || t.Before(a.Since) {
				a.Since = t
			}
		}
		if len(a.Keys) > 0 {
			sort.Strings(a.Keys)
			out = append(out, a)
		}
	}
	return out
}
