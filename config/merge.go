package config

import "fmt"

func defaultMerge(destination, source any) error {
	values, ok := destination.(*map[string]any)
	if !ok || values == nil {
		return fmt.Errorf("config: merge destination must be *map[string]any, got %T", destination)
	}
	next, ok := convertMap(source).(map[string]any)
	if !ok {
		return fmt.Errorf("config: merge source must be an object, got %T", source)
	}
	if *values == nil {
		*values = make(map[string]any, len(next))
	}
	mergeMap(*values, next)
	return nil
}

func mergeMap(destination, source map[string]any) {
	for key, value := range source {
		if next, ok := value.(map[string]any); ok {
			if current, ok := destination[key].(map[string]any); ok && current != nil {
				mergeMap(current, next)
				continue
			}
		}
		destination[key] = cloneValue(value)
	}
}

func cloneMap(values map[string]any) map[string]any {
	cloned := make(map[string]any, len(values))
	for key, value := range values {
		cloned[key] = cloneValue(value)
	}
	return cloned
}

func cloneValue(value any) any {
	switch value := value.(type) {
	case map[string]any:
		return cloneMap(value)
	case map[any]any:
		cloned := make(map[any]any, len(value))
		for key, item := range value {
			cloned[key] = cloneValue(item)
		}
		return cloned
	case []any:
		cloned := make([]any, len(value))
		for i, item := range value {
			cloned[i] = cloneValue(item)
		}
		return cloned
	case []byte:
		return append([]byte(nil), value...)
	default:
		return value
	}
}

func convertMap(value any) any {
	switch value := value.(type) {
	case map[string]any:
		converted := make(map[string]any, len(value))
		for key, item := range value {
			converted[key] = convertMap(item)
		}
		return converted
	case map[any]any:
		converted := make(map[string]any, len(value))
		for key, item := range value {
			converted[fmt.Sprint(key)] = convertMap(item)
		}
		return converted
	case []any:
		converted := make([]any, len(value))
		for i, item := range value {
			converted[i] = convertMap(item)
		}
		return converted
	case []byte:
		return string(value)
	default:
		return value
	}
}
