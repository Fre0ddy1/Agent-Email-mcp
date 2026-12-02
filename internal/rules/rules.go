package rules

import (
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/Fre0ddy1/Agent-Email-mcp/internal/events"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/store"
	"gopkg.in/yaml.v3"
)

// Match defines matching conditions for a rule. All non-empty fields are ANDed together.
type Match struct {
	Accounts      []string `json:"accounts,omitempty" yaml:"accounts,omitempty"`
	From          []string `json:"from,omitempty" yaml:"from,omitempty"`                 // glob patterns, e.g. "*@invoice.*"
	FromRegex     string   `json:"from_regex,omitempty" yaml:"from_regex,omitempty"`     // regex matched against from address+name
	SubjectAny    []string `json:"subject_any,omitempty" yaml:"subject_any,omitempty"`   // substring OR list
	Keywords      []string `json:"keywords,omitempty" yaml:"keywords,omitempty"`         // substring OR list across subject+snippet
	Folder        string   `json:"folder,omitempty" yaml:"folder,omitempty"`             // case-insensitive folder match
	HasAttachment *bool    `json:"has_attachment,omitempty" yaml:"has_attachment,omitempty"`
	EventTypes    []string `json:"event_types,omitempty" yaml:"event_types,omitempty"`   // default: mail.received
}

// Actions defines what happens when a rule matches.
type Actions struct {
	Route []string `json:"route,omitempty" yaml:"route,omitempty"` // webhook target IDs
	Drop  bool     `json:"drop,omitempty" yaml:"drop,omitempty"`   // suppress delivery
	Tag   []string `json:"tag,omitempty" yaml:"tag,omitempty"`     // attach tags to event
	Stop  bool     `json:"stop,omitempty" yaml:"stop,omitempty"`   // stop evaluating further rules
}

// Rule is a compiled routing/filtering rule.
type Rule struct {
	ID       string  `json:"id" yaml:"id,omitempty"`
	Name     string  `json:"name" yaml:"name"`
	Priority int     `json:"priority" yaml:"priority,omitempty"`
	Enabled  bool    `json:"enabled" yaml:"enabled"`
	Match    Match   `json:"match" yaml:"match"`
	Actions  Actions `json:"actions" yaml:"actions"`

	fromRe *regexp.Regexp
}

// Result is the aggregate outcome of evaluating a rule set against an event.
type Result struct {
	Targets      []string `json:"targets"`
	Tags         []string `json:"tags"`
	MatchedRules []string `json:"matched_rules"`
	Dropped      bool     `json:"dropped"`
}

// Compile validates and compiles regexes in rules, returning an ordered slice.
func Compile(list []Rule) ([]Rule, error) {
	out := make([]Rule, len(list))
	copy(out, list)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Priority != out[j].Priority {
			return out[i].Priority < out[j].Priority
		}
		return out[i].ID < out[j].ID
	})
	for i := range out {
		if out[i].Match.FromRegex != "" {
			re, err := regexp.Compile("(?i)" + out[i].Match.FromRegex)
			if err != nil {
				return nil, fmt.Errorf("rule %q invalid from_regex: %w", out[i].Name, err)
			}
			out[i].fromRe = re
		}
	}
	return out, nil
}

// FromStoreRecords parses persisted store.RuleRecord rows into compiled Rules.
func FromStoreRecords(recs []store.RuleRecord) ([]Rule, error) {
	list := make([]Rule, 0, len(recs))
	for _, r := range recs {
		var m Match
		var a Actions
		if r.MatchJSON != "" {
			if err := json.Unmarshal([]byte(r.MatchJSON), &m); err != nil {
				return nil, fmt.Errorf("rule %q match json: %w", r.ID, err)
			}
		}
		if r.ActionsJSON != "" {
			if err := json.Unmarshal([]byte(r.ActionsJSON), &a); err != nil {
				return nil, fmt.Errorf("rule %q actions json: %w", r.ID, err)
			}
		}
		list = append(list, Rule{
			ID:       r.ID,
			Name:     r.Name,
			Priority: r.Priority,
			Enabled:  r.Enabled,
			Match:    m,
			Actions:  a,
		})
	}
	return Compile(list)
}

// ToStoreRecords converts Rules to store.RuleRecord rows.
func ToStoreRecords(list []Rule) ([]store.RuleRecord, error) {
	out := make([]store.RuleRecord, 0, len(list))
	for i, r := range list {
		if r.ID == "" {
			r.ID = fmt.Sprintf("rule_%d", i+1)
		}
		if r.Priority == 0 {
			r.Priority = (i + 1) * 10
		}
		mb, err := json.Marshal(r.Match)
		if err != nil {
			return nil, err
		}
		ab, err := json.Marshal(r.Actions)
		if err != nil {
			return nil, err
		}
		out = append(out, store.RuleRecord{
			ID:          r.ID,
			Name:        r.Name,
			Priority:    r.Priority,
			Enabled:     r.Enabled,
			MatchJSON:   string(mb),
			ActionsJSON: string(ab),
		})
	}
	return out, nil
}

// ParseYAML parses a YAML list of rules (defaults enabled=true when omitted).
func ParseYAML(src string) ([]Rule, error) {
	type yamlRule struct {
		ID       string  `yaml:"id"`
		Name     string  `yaml:"name"`
		Priority int     `yaml:"priority"`
		Enabled  *bool   `yaml:"enabled"`
		Match    Match   `yaml:"match"`
		Actions  Actions `yaml:"actions"`
	}
	var raw []yamlRule
	if err := yaml.Unmarshal([]byte(src), &raw); err != nil {
		return nil, fmt.Errorf("rules yaml: %w", err)
	}
	out := make([]Rule, 0, len(raw))
	for i, yr := range raw {
		enabled := true
		if yr.Enabled != nil {
			enabled = *yr.Enabled
		}
		id := strings.TrimSpace(yr.ID)
		if id == "" {
			id = fmt.Sprintf("rule_%d", i+1)
		}
		prio := yr.Priority
		if prio == 0 {
			prio = (i + 1) * 10
		}
		out = append(out, Rule{
			ID:       id,
			Name:     yr.Name,
			Priority: prio,
			Enabled:  enabled,
			Match:    yr.Match,
			Actions:  yr.Actions,
		})
	}
	return Compile(out)
}

// MarshalYAML serializes rules to human-readable YAML.
func MarshalYAML(list []Rule) (string, error) {
	b, err := yaml.Marshal(list)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// Evaluate runs ordered rules against an event.
func Evaluate(compiled []Rule, ev events.Event) Result {
	var res Result
	targetSet := map[string]struct{}{}
	tagSet := map[string]struct{}{}

	for _, r := range compiled {
		if !r.Enabled {
			continue
		}
		if !matches(r, ev) {
			continue
		}
		res.MatchedRules = append(res.MatchedRules, r.Name)
		for _, tag := range r.Actions.Tag {
			if _, ok := tagSet[tag]; !ok {
				tagSet[tag] = struct{}{}
				res.Tags = append(res.Tags, tag)
			}
		}
		if r.Actions.Drop {
			res.Dropped = true
			res.Targets = nil
			targetSet = map[string]struct{}{}
			if r.Actions.Stop {
				break
			}
			continue
		}
		for _, t := range r.Actions.Route {
			if _, ok := targetSet[t]; !ok {
				targetSet[t] = struct{}{}
				res.Targets = append(res.Targets, t)
			}
		}
		if r.Actions.Stop {
			break
		}
	}
	return res
}

func matches(r Rule, ev events.Event) bool {
	m := r.Match

	// Event type check (default: mail.received only)
	if len(m.EventTypes) > 0 {
		ok := false
		for _, et := range m.EventTypes {
			if strings.EqualFold(et, ev.Type) || et == "*" {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	} else if ev.Type != events.TypeMailReceived {
		return false
	}

	// Accounts filter
	if len(m.Accounts) > 0 {
		ok := false
		for _, a := range m.Accounts {
			if a == "*" || strings.EqualFold(a, ev.Account.ID) || strings.EqualFold(a, ev.Account.Email) {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}

	if ev.Message == nil {
		// If message-specific criteria are specified on a non-message event, it doesn't match.
		if len(m.From) > 0 || m.FromRegex != "" || len(m.SubjectAny) > 0 || len(m.Keywords) > 0 || m.Folder != "" || m.HasAttachment != nil {
			return false
		}
		return true
	}

	msg := ev.Message
	if m.Folder != "" && !strings.EqualFold(m.Folder, msg.Folder) {
		return false
	}
	if m.HasAttachment != nil && msg.HasAttachments != *m.HasAttachment {
		return false
	}

	fromAddr := strings.ToLower(strings.TrimSpace(msg.From.Address))
	fromFull := strings.ToLower(strings.TrimSpace(msg.From.Name + " " + msg.From.Address))

	if len(m.From) > 0 {
		ok := false
		for _, pat := range m.From {
			p := strings.ToLower(strings.TrimSpace(pat))
			if globMatch(p, fromAddr) || globMatch(p, fromFull) {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}

	if r.fromRe != nil && !r.fromRe.MatchString(fromFull) {
		return false
	}

	if len(m.SubjectAny) > 0 {
		subjLower := strings.ToLower(msg.Subject)
		ok := false
		for _, kw := range m.SubjectAny {
			if kw != "" && strings.Contains(subjLower, strings.ToLower(kw)) {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}

	if len(m.Keywords) > 0 {
		hay := strings.ToLower(msg.Subject + "\n" + msg.Snippet)
		ok := false
		for _, kw := range m.Keywords {
			if kw != "" && strings.Contains(hay, strings.ToLower(kw)) {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}

	return true
}

func globMatch(pattern, s string) bool {
	if pattern == "*" {
		return true
	}
	ok, err := path.Match(pattern, s)
	if err == nil && ok {
		return true
	}
	// Fallback simple wildcard matching (handles strings with '/')
	return wildcardMatch(pattern, s)
}

func wildcardMatch(pattern, text string) bool {
	p, t := 0, 0
	starIdx, matchIdx := -1, 0
	for t < len(text) {
		if p < len(pattern) && (pattern[p] == '?' || pattern[p] == text[t]) {
			p++
			t++
		} else if p < len(pattern) && pattern[p] == '*' {
			starIdx = p
			matchIdx = t
			p++
		} else if starIdx != -1 {
			p = starIdx + 1
			matchIdx++
			t = matchIdx
		} else {
			return false
		}
	}
	for p < len(pattern) && pattern[p] == '*' {
		p++
	}
	return p == len(pattern)
}
