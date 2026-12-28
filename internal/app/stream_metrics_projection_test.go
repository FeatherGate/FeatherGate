package app

import "testing"

func TestHistoricalSynthesizedStreamHidesDeliveryTPSWithoutChangingAttempts(t *testing.T) {
	item := map[string]any{"tps": 1156.069364, "tps_quality": "real", "ttft_ms": int64(78652)}
	attempts := []AttemptLog{{ParameterChanges: []string{"multimodal stream fallback: native upstream stream failed before output; " + legacySynthesizedStreamMarker}}}
	projectStoredStreamMetrics(item, attempts)
	if _, exists := item["tps"]; exists || item["tps_quality"] != "unknown" || item["delivery_mode"] != "nonstream_synthesized" {
		t.Fatalf("historical delivery speed exposed as generation TPS: %#v", item)
	}
	if item["ttft_ms"] != int64(78652) || len(attempts[0].ParameterChanges) != 1 {
		t.Fatal("projection altered historical timing or source evidence")
	}
}

func TestStreamMetricsProjectionDistinguishesNativeLegacyAndUnknown(t *testing.T) {
	for _, tc := range []struct {
		name    string
		stream  *StreamEvidence
		mode    string
		basis   string
		quality string
	}{
		{"native", &StreamEvidence{TimingVersion: 1}, "native_stream", "output_arrival", "approximate"},
		{"legacy", &StreamEvidence{}, "legacy_stream", "legacy", "approximate"},
		{"unknown", nil, "unknown", "unknown", "real"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			item := map[string]any{"tps": 40.0, "tps_quality": tc.quality}
			if tc.name == "legacy" {
				item["tps_quality"] = "real"
			}
			projectStoredStreamMetrics(item, []AttemptLog{{Diagnostics: &AttemptDiagnostics{Stream: tc.stream}}})
			if item["tps"] != 40.0 || item["delivery_mode"] != tc.mode || item["tps_basis"] != tc.basis || item["tps_quality"] != tc.quality {
				t.Fatalf("unexpected projection: %#v", item)
			}
		})
	}
}
