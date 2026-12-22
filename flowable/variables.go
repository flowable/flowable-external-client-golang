package flowable

import (
	"encoding/json"
	"fmt"
)

// ExtractVariablesFromBody parses the job body JSON and attempts to extract
// the "variables" element into a slice of HandlerVariable. Supports both
// object (map) and array formats. Returns an empty slice if no variables
// element is present.
func ExtractVariablesFromBody(body string) ([]HandlerVariable, error) {
	var data map[string]interface{}
	if err := json.Unmarshal([]byte(body), &data); err != nil {
		return nil, err
	}
	var result []HandlerVariable
	if varsRaw, ok := data["variables"]; ok {
		switch vars := varsRaw.(type) {
		case map[string]interface{}:
			for name, v := range vars {
				if vm, ok := v.(map[string]interface{}); ok {
					varType := ""
					if t, ok := vm["type"].(string); ok {
						varType = t
					}
					varValue := vm["value"]
					result = append(result, HandlerVariable{Name: name, Type: varType, Value: varValue})
				} else {
					result = append(result, HandlerVariable{Name: name, Type: "", Value: v})
				}
			}
		case []interface{}:
			for _, item := range vars {
				if vm, ok := item.(map[string]interface{}); ok {
					name, _ := vm["name"].(string)
					varType, _ := vm["type"].(string)
					varValue := vm["value"]
					if name == "" {
						if idstr, ok := vm["id"].(string); ok {
							name = idstr
						}
					}
					result = append(result, HandlerVariable{Name: name, Type: varType, Value: varValue})
				}
			}
		default:
			result = append(result, HandlerVariable{Name: "variables", Type: "json", Value: varsRaw})
		}
	}
	return result, nil
}

// GetVar returns the value of the variable named `name` from the provided
// slice of HandlerVariable as a string. It handles common JSON types (string,
// number, boolean, and complex types marshaled to JSON). If the variable is
// missing or cannot be represented, an empty string is returned.
func GetVar(vars []HandlerVariable, name string) string {
	for _, v := range vars {
		if v.Name != name {
			continue
		}
		switch val := v.Value.(type) {
		case string:
			return val
		case float64:
			// Print integer-looking floats without decimal when possible
			if val == float64(int64(val)) {
				return fmt.Sprintf("%.0f", val)
			}
			return fmt.Sprintf("%v", val)
		case bool:
			return fmt.Sprintf("%v", val)
		default:
			// Fallback: try to marshal complex types into JSON string
			if b, err := json.Marshal(val); err == nil {
				return string(b)
			}
			return ""
		}
	}
	return ""
}
