// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package actioncatalog

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"unicode/utf8"
)

func Normalize(schema Schema, input map[string]any) (map[string]any, error) {
	if err := validateSchema(schema, true); err != nil {
		return nil, err
	}
	value, err := normalizeValue(schema, input, "input")
	if err != nil {
		return nil, err
	}
	out, ok := value.(map[string]any)
	if !ok {
		return nil, invalid("input")
	}
	return out, nil
}
func normalizeValue(schema Schema, value any, path string) (any, error) {
	if value == nil {
		return nil, invalid(path)
	}
	switch schema.Type {
	case TypeObject:
		fields, ok := value.(map[string]any)
		if !ok {
			return nil, invalid(path)
		}
		for key := range fields {
			if _, ok := schema.Properties[key]; !ok {
				return nil, invalid(path + "." + key)
			}
		}
		out := make(map[string]any, len(schema.Properties))
		keys := make([]string, 0, len(schema.Properties))
		for key := range schema.Properties {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		required := make(map[string]bool, len(schema.Required))
		for _, key := range schema.Required {
			required[key] = true
		}
		for _, key := range keys {
			raw, exists := fields[key]
			if !exists {
				child := schema.Properties[key]
				if child.HasDefault {
					raw = cloneValue(child.Default)
					exists = true
				} else if required[key] {
					return nil, invalid(path + "." + key)
				} else {
					continue
				}
			}
			normalized, err := normalizeValue(schema.Properties[key], raw, path+"."+key)
			if err != nil {
				return nil, err
			}
			out[key] = normalized
		}
		return out, nil
	case TypeString:
		s, ok := value.(string)
		if !ok || !utf8.ValidString(s) {
			return nil, invalid(path)
		}
		n := uint32(utf8.RuneCountInString(s))
		if schema.MinLength != nil && n < *schema.MinLength || schema.MaxLength != nil && n > *schema.MaxLength {
			return nil, invalid(path)
		}
		if len(schema.Enum) > 0 {
			found := false
			for _, v := range schema.Enum {
				if s == v {
					found = true
					break
				}
			}
			if !found {
				return nil, invalid(path)
			}
		}
		return s, nil
	case TypeBoolean:
		v, ok := value.(bool)
		if !ok {
			return nil, invalid(path)
		}
		return v, nil
	case TypeInteger, TypeNumber:
		n, ok := exactNumber(value)
		if !ok {
			return nil, invalid(path)
		}
		if schema.Type == TypeInteger && math.Trunc(n) != n {
			return nil, invalid(path)
		}
		if schema.Minimum != nil && n < float64(*schema.Minimum) || schema.Maximum != nil && n > float64(*schema.Maximum) {
			return nil, invalid(path)
		}
		return json.Number(fmt.Sprintf("%.17g", n)), nil
	case TypeArray:
		items, ok := value.([]any)
		if !ok {
			return nil, invalid(path)
		}
		count := uint32(len(items))
		if schema.MinItems != nil && count < *schema.MinItems || schema.MaxItems != nil && count > *schema.MaxItems {
			return nil, invalid(path)
		}
		out := make([]any, len(items))
		for i, item := range items {
			v, err := normalizeValue(*schema.Items, item, fmt.Sprintf("%s[%d]", path, i))
			if err != nil {
				return nil, err
			}
			out[i] = v
		}
		return out, nil
	default:
		return nil, invalid(path)
	}
}
func exactNumber(value any) (float64, bool) {
	const maxSafeInteger int64 = 1 << 53
	switch v := value.(type) {
	case json.Number:
		n, e := v.Float64()
		return n, e == nil && !math.IsInf(n, 0) && !math.IsNaN(n) && math.Abs(n) <= float64(maxSafeInteger)
	case int:
		iv := int64(v)
		if iv > maxSafeInteger || iv < -maxSafeInteger {
			return 0, false
		}
		return float64(iv), true
	case int8:
		return float64(v), true
	case int16:
		return float64(v), true
	case int32:
		return float64(v), true
	case int64:
		if v > maxSafeInteger || v < -maxSafeInteger {
			return 0, false
		}
		return float64(v), true
	case uint:
		if uint64(v) > uint64(maxSafeInteger) {
			return 0, false
		}
		return float64(v), true
	case uint8:
		return float64(v), true
	case uint16:
		return float64(v), true
	case uint32:
		return float64(v), true
	case uint64:
		if v > uint64(maxSafeInteger) {
			return 0, false
		}
		return float64(v), true
	case float64:
		if math.IsInf(v, 0) || math.IsNaN(v) || math.Abs(v) > float64(maxSafeInteger) {
			return 0, false
		}
		return v, true
	case float32:
		return float64(v), true
	default:
		return 0, false
	}
}
