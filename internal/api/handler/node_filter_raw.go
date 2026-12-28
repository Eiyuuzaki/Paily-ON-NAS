package handler

import "encoding/json"

// parseNodeRaw keeps malformed legacy configs consistent with cache rebuild:
// no parsed config is safer than partially decoded expression inputs.
func parseNodeRaw(raw string) map[string]any {
	if raw == "" {
		return nil
	}
	var config map[string]any
	if err := json.Unmarshal([]byte(raw), &config); err != nil {
		return nil
	}
	return config
}
