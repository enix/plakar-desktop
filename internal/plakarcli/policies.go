package plakarcli

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Policy is a retention policy of plakar, described for display.
type Policy struct {
	Name    string
	Keeps   string // e.g. "last 7 days (at most 1 per day)"; "" if no period is set
	Filters string // e.g. "since 2026-01-01, tags a b"; "" if there is none
	Unknown bool   // the content is not understood, e.g. written by a newer plakar
}

type policyPeriod struct {
	Keep int `yaml:"keep"`
	Cap  int `yaml:"cap"`
}

// periodOrder lists the periods of plakar, for display; others are added at the end.
var periodOrder = []string{
	"minute", "hour", "day", "week", "month", "year",
	"monday", "tuesday", "wednesday", "thursday", "friday", "saturday", "sunday",
}

// Policies lists the retention policies defined in plakar's policies.yml (read-only),
// sorted by name.
func Policies(configDir string) ([]Policy, error) {
	data, err := os.ReadFile(filepath.Join(configDir, "policies.yml"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var doc struct {
		Policies map[string]yaml.Node `yaml:"policies"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("parse policies.yml: %w", err)
	}
	var out []Policy
	for _, name := range slices.Sorted(maps.Keys(doc.Policies)) {
		out = append(out, describePolicy(name, doc.Policies[name]))
	}
	return out, nil
}

func describePolicy(name string, node yaml.Node) Policy {
	var content struct {
		Periods map[string]policyPeriod `yaml:"periods"`
		Filters map[string]yaml.Node    `yaml:"filters"`
	}
	if err := node.Decode(&content); err != nil {
		return Policy{Name: name, Unknown: true}
	}
	rank := func(period string) int {
		if i := slices.Index(periodOrder, period); i >= 0 {
			return i
		}
		return len(periodOrder)
	}
	periods := slices.Sorted(maps.Keys(content.Periods))
	slices.SortStableFunc(periods, func(a, b string) int { return rank(a) - rank(b) })
	var keeps, filters []string
	for _, period := range periods {
		if text := describePeriod(period, content.Periods[period]); text != "" {
			keeps = append(keeps, text)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(content.Filters)) {
		filters = append(filters, describeFilter(key, content.Filters[key]))
	}
	return Policy{Name: name, Keeps: strings.Join(keeps, ", "), Filters: strings.Join(filters, ", ")}
}

func describePeriod(unit string, p policyPeriod) string {
	if strings.HasSuffix(unit, "day") && unit != "day" { // days of the week
		unit = strings.ToUpper(unit[:1]) + unit[1:]
	}
	atMost := fmt.Sprintf("at most %d per %s", p.Cap, unit)
	last := fmt.Sprintf("last %d %ss", p.Keep, unit)
	if p.Keep == 1 {
		last = "last " + unit
	}
	switch {
	case p.Keep > 0 && p.Cap > 0:
		return last + " (" + atMost + ")"
	case p.Keep > 0:
		return last
	case p.Cap > 0:
		return atMost
	}
	return ""
}

func describeFilter(key string, node yaml.Node) string {
	value := node.Value
	if node.Kind != yaml.ScalarNode {
		var values []string
		for _, n := range node.Content {
			values = append(values, n.Value)
		}
		value = strings.Join(values, " ")
	}
	// plakar stores a fixed date, even for a policy created with e.g. since='3 months'.
	if t, err := time.Parse(time.RFC3339Nano, value); err == nil {
		value = t.Format("2006-01-02")
	}
	if value == "true" {
		return key
	}
	return key + " " + value
}
