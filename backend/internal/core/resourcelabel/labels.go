// Package resourcelabel defines the transport-neutral labels shared by addon-
// composed resources. Labels are grouping metadata and must never grant access.
package resourcelabel

import (
	"fmt"
	"regexp"
	"strings"
)

const (
	AddonKey          = "ccplant.io/addon"
	AddonInstanceKey  = "ccplant.io/addon-instance"
	AddonComponentKey = "ccplant.io/addon-component"
	maxLabels         = 32
)

var keyPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,126}[A-Za-z0-9]$|^[A-Za-z0-9]$`)

func Validate(labels map[string]string) error {
	if len(labels) > maxLabels {
		return fmt.Errorf("labels may contain at most %d entries", maxLabels)
	}
	for key, value := range labels {
		if !keyPattern.MatchString(key) {
			return fmt.Errorf("invalid label key %q", key)
		}
		if len(value) > 256 || strings.ContainsAny(value, "\x00\r\n") {
			return fmt.Errorf("invalid value for label %q", key)
		}
	}
	return nil
}

func Copy(labels map[string]string) map[string]string {
	if len(labels) == 0 {
		return nil
	}
	result := make(map[string]string, len(labels))
	for key, value := range labels {
		result[key] = value
	}
	return result
}

func Matches(labels, selector map[string]string) bool {
	for key, value := range selector {
		if labels[key] != value {
			return false
		}
	}
	return true
}

// ParseSelector accepts repeatable label=key=value query parameters.
func ParseSelector(values []string) (map[string]string, error) {
	if len(values) == 0 {
		return nil, nil
	}
	selector := make(map[string]string, len(values))
	for _, item := range values {
		key, value, ok := strings.Cut(item, "=")
		if !ok || key == "" {
			return nil, fmt.Errorf("label must use key=value")
		}
		if previous, exists := selector[key]; exists && previous != value {
			return nil, fmt.Errorf("label %q has conflicting values", key)
		}
		selector[key] = value
	}
	if err := Validate(selector); err != nil {
		return nil, err
	}
	return selector, nil
}
