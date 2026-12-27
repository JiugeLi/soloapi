package capability

import (
	"encoding/json"
	"errors"
	"strings"
)

// ToolMethod is fixed by the workspace, never by the invocation payload.
func ToolMethod(value any) (string, error) {
	if value == nil {
		return "POST", nil
	}
	method, _ := value.(string)
	switch method = strings.ToUpper(strings.TrimSpace(method)); method {
	case "GET", "POST", "PUT", "PATCH", "DELETE":
		return method, nil
	}
	return "", errors.New("invalid tool HTTP method")
}

func (c Capability) ToolMethod() (string, error) {
	var meta map[string]any
	if len(c.Metadata) > 0 {
		if err := json.Unmarshal(c.Metadata, &meta); err != nil {
			return "", err
		}
	}
	return ToolMethod(meta["http_method"])
}
