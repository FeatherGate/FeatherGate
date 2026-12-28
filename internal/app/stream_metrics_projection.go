package app

import "strings"

// Historical synthesized SSE measured delivery of an already complete answer,
// not generation. Correct the read projection without rewriting stored records.
const legacySynthesizedStreamMarker = "retried with stream=false and synthesized downstream SSE"

func streamDeliveryMode(attempts []AttemptLog) string {
	mode := "unknown"
	for _, attempt := range attempts {
		for _, change := range attempt.ParameterChanges {
			if strings.Contains(change, legacySynthesizedStreamMarker) {
				return "nonstream_synthesized"
			}
		}
		if attempt.Diagnostics == nil || attempt.Diagnostics.Stream == nil {
			continue
		}
		if attempt.Diagnostics.Stream.DeliveryMode == "nonstream_synthesized" {
			return "nonstream_synthesized"
		}
		if attempt.Diagnostics.Stream.DeliveryMode == "native_stream" || attempt.Diagnostics.Stream.TimingVersion == 1 {
			mode = "native_stream"
		} else if mode == "unknown" {
			mode = "legacy_stream"
		}
	}
	return mode
}

func projectStoredStreamMetrics(item map[string]any, attempts []AttemptLog) {
	mode := streamDeliveryMode(attempts)
	item["delivery_mode"] = mode
	item["tps_basis"] = "unknown"
	if mode == "nonstream_synthesized" {
		item["tps_quality"] = "unknown"
		delete(item, "tps")
		return
	}
	if mode == "native_stream" {
		item["tps_basis"] = "output_arrival"
	} else if mode == "legacy_stream" {
		item["tps_basis"] = "legacy"
		if _, exists := item["tps"]; exists && item["tps_quality"] == "real" {
			item["tps_quality"] = "approximate"
		}
	}
}
