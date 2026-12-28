package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode"
)

const maxProviderModelOwnerLength = 64

func normalizeProviderModelOwner(protocol, owner string) (string, error) {
	owner = strings.TrimSpace(owner)
	if len(owner) > maxProviderModelOwnerLength || strings.ContainsFunc(owner, unicode.IsControl) {
		return "", fmt.Errorf("model_owner must be at most %d characters and contain no control characters", maxProviderModelOwnerLength)
	}
	if owner != "" && strings.ToLower(strings.TrimSpace(protocol)) != ProtocolOpenAI {
		return "", errors.New("model_owner is supported only for the openai protocol")
	}
	return owner, nil
}

func modelOwnerFilterError(message string) error {
	return &APIError{Status: http.StatusBadGateway, Type: "upstream_error", Code: "model_owner_filter", Message: message}
}

// metadataModelOwner accepts only a declared, nonempty, exact owner string.
// Missing owners remain distinct from invalid values so detail refresh can
// inherit a confirmed owner from the previously stored model metadata.
func metadataModelOwner(raw json.RawMessage) (owner string, present bool, err error) {
	var object map[string]json.RawMessage
	if json.Unmarshal(raw, &object) != nil || object == nil {
		return "", false, errors.New("metadata is not a JSON object")
	}
	value, present := object["owned_by"]
	if !present {
		return "", false, nil
	}
	if json.Unmarshal(value, &owner) != nil || owner == "" || strings.TrimSpace(owner) != owner || strings.ContainsFunc(owner, unicode.IsControl) {
		return "", true, errors.New("owned_by must be a nonempty exact string")
	}
	// A JSON object may repeat a key. Do not let the decoder's last-value rule
	// hide contradictory source declarations within one raw catalog item.
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if _, err = decoder.Token(); err != nil {
		return "", true, err
	}
	for decoder.More() {
		key, tokenErr := decoder.Token()
		if tokenErr != nil {
			return "", true, tokenErr
		}
		var declared json.RawMessage
		if err = decoder.Decode(&declared); err != nil {
			return "", true, err
		}
		if key == "owned_by" {
			var declaredOwner string
			if json.Unmarshal(declared, &declaredOwner) != nil || declaredOwner != owner {
				return "", true, errors.New("conflicting owned_by declarations")
			}
		}
	}
	return owner, true, nil
}

// Validate the complete usable catalog before selecting the requested owner.
// Otherwise an ambiguous item could be mistaken for an authoritative absence.
func filterProviderDiscoveryModels(provider Provider, models []DiscoveredModel) ([]DiscoveredModel, error) {
	if provider.ModelOwner == "" {
		return models, nil
	}
	if _, err := normalizeProviderModelOwner(provider.Protocol, provider.ModelOwner); err != nil {
		return nil, modelOwnerFilterError("model source filter is invalid: " + err.Error())
	}
	owners := make(map[string]string, len(models))
	filtered := make([]DiscoveredModel, 0, len(models))
	for _, model := range models {
		id := strings.TrimSpace(model.ID)
		if id == "" {
			continue
		}
		owner, present, err := metadataModelOwner(model.Metadata)
		if err != nil || !present {
			return nil, modelOwnerFilterError("model source filter requires valid owned_by on every catalog model")
		}
		if previous, duplicate := owners[id]; duplicate && previous != owner {
			return nil, modelOwnerFilterError("model source filter found conflicting owners for a duplicate model id")
		}
		owners[id] = owner
		if owner == provider.ModelOwner {
			filtered = append(filtered, model)
		}
	}
	if len(owners) == 0 {
		return nil, modelOwnerFilterError("model source filter requires a nonempty catalog with declared owners")
	}
	return filtered, nil
}

func validateProviderModelDetailOwner(provider Provider, existing, detail json.RawMessage) error {
	if provider.ModelOwner == "" {
		return nil
	}
	owner, present, err := metadataModelOwner(detail)
	if err != nil {
		return modelOwnerFilterError("model detail has invalid owned_by for the configured model source filter")
	}
	if !present {
		owner, present, err = metadataModelOwner(existing)
	}
	if err != nil || !present {
		return modelOwnerFilterError("model detail requires a confirmed owned_by for the configured model source filter")
	}
	if owner != provider.ModelOwner {
		return modelOwnerFilterError("model detail owned_by does not match the configured model source filter")
	}
	return nil
}
