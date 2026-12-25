// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package goal

import (
	"bytes"
	"encoding/json"
	"strings"
)

// uniqueProfileFields rejects duplicate JSON members before decoding into maps
// or structs, where encoding/json would otherwise silently overwrite them.
func uniqueProfileFields(d *json.Decoder) bool {
	token, err := d.Token()
	if err != nil {
		return false
	}
	if delim, ok := token.(json.Delim); ok {
		if delim != '{' {
			return false
		}
		seen := make(map[string]bool)
		for d.More() {
			key, err := d.Token()
			name, ok := key.(string)
			if err != nil || !ok {
				return false
			}
			name = strings.ToLower(name)
			if seen[name] || !uniqueProfileFields(d) {
				return false
			}
			seen[name] = true
		}
		end, err := d.Token()
		return err == nil && end == json.Delim('}')
	}
	return true
}

// UnmarshalJSON preserves the profile's closed schema and rejects duplicate
// measurements, including duplicate fields inside a measurement.
func (p *CapacityProfile) UnmarshalJSON(data []byte) error {
	scan := json.NewDecoder(bytes.NewReader(data))
	scan.UseNumber()
	if !uniqueProfileFields(scan) {
		return dependency("capacity_profile_invalid")
	}
	type profile CapacityProfile
	var decoded profile
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&decoded); err != nil {
		return dependency("capacity_profile_invalid")
	}
	*p = CapacityProfile(decoded)
	return nil
}
