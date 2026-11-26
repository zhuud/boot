package config

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var placeholderRegexp = regexp.MustCompile(`\${(.*?)}`)

type resolver struct {
	values  map[string]any
	active  map[string]bool
	convert bool
}

func defaultResolver(values map[string]any) error {
	return resolve(values, false)
}

func resolve(values map[string]any, convert bool) error {
	resolver := &resolver{values: cloneMap(values), active: make(map[string]bool), convert: convert}
	for key, value := range values {
		next, err := resolver.value(value)
		if err != nil {
			return err
		}
		values[key] = next
	}
	return nil
}

func (r *resolver) value(value any) (any, error) {
	switch value := value.(type) {
	case string:
		return r.expand(value)
	case map[string]any:
		resolved := make(map[string]any, len(value))
		for key, item := range value {
			next, err := r.value(item)
			if err != nil {
				return nil, err
			}
			resolved[key] = next
		}
		return resolved, nil
	case []any:
		resolved := make([]any, len(value))
		for i, item := range value {
			next, err := r.value(item)
			if err != nil {
				return nil, err
			}
			resolved[i] = next
		}
		return resolved, nil
	default:
		return value, nil
	}
}

func (r *resolver) expand(text string) (any, error) {
	matches := placeholderRegexp.FindAllStringSubmatchIndex(text, -1)
	if len(matches) == 0 {
		return text, nil
	}
	var result strings.Builder
	previous := 0
	for _, match := range matches {
		replacement, err := r.reference(text[match[2]:match[3]])
		if err != nil {
			return nil, err
		}
		if r.convert && match[0] == 0 && match[1] == len(text) {
			return convertToType(replacement), nil
		}
		result.WriteString(text[previous:match[0]])
		result.WriteString(replacement)
		previous = match[1]
	}
	result.WriteString(text[previous:])
	return result.String(), nil
}

func (r *resolver) reference(expression string) (string, error) {
	key, fallback, _ := strings.Cut(strings.TrimSpace(expression), ":")
	value, ok := lookup(r.values, key)
	if !ok {
		return fallback, nil
	}
	if r.active[key] {
		return "", fmt.Errorf("config: cyclic reference %q", key)
	}
	r.active[key] = true
	defer delete(r.active, key)
	resolved, err := r.value(value)
	if err != nil {
		return "", err
	}
	text, err := scalarString(resolved)
	if err != nil {
		return "", fmt.Errorf("resolve reference %q: %w", key, err)
	}
	return text, nil
}

func convertToType(text string) any {
	if len(text) >= 2 && strings.HasPrefix(text, "\"") && strings.HasSuffix(text, "\"") {
		if value, err := strconv.Unquote(text); err == nil {
			return value
		}
	}
	if text == "true" {
		return true
	}
	if text == "false" {
		return false
	}
	if value, err := strconv.ParseInt(text, 10, 64); err == nil {
		return value
	}
	if strings.ContainsAny(text, ".eE") {
		if value, err := strconv.ParseFloat(text, 64); err == nil {
			return value
		}
	}
	return text
}
