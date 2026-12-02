// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package actioncatalog

import (
	"encoding/json"
	"fmt"
	"math/big"
	"sort"
	"strconv"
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
		if schema.Type == TypeInteger && !n.IsInt() {
			return nil, invalid(path)
		}
		if schema.Minimum != nil && n.Cmp(big.NewRat(*schema.Minimum, 1)) < 0 ||
			schema.Maximum != nil && n.Cmp(big.NewRat(*schema.Maximum, 1)) > 0 {
			return nil, invalid(path)
		}
		canonical, ok := canonicalDecimal(n)
		if !ok {
			return nil, invalid(path)
		}
		return json.Number(canonical), nil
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
func exactNumber(value any) (*big.Rat, bool) {
	const maxSafeInteger int64 = 1 << 53
	var raw string
	switch v := value.(type) {
	case json.Number:
		raw = v.String()
	case int:
		raw = strconv.FormatInt(int64(v), 10)
	case int8:
		raw = strconv.FormatInt(int64(v), 10)
	case int16:
		raw = strconv.FormatInt(int64(v), 10)
	case int32:
		raw = strconv.FormatInt(int64(v), 10)
	case int64:
		raw = strconv.FormatInt(v, 10)
	case uint:
		raw = strconv.FormatUint(uint64(v), 10)
	case uint8:
		raw = strconv.FormatUint(uint64(v), 10)
	case uint16:
		raw = strconv.FormatUint(uint64(v), 10)
	case uint32:
		raw = strconv.FormatUint(uint64(v), 10)
	case uint64:
		raw = strconv.FormatUint(v, 10)
	case float64:
		raw = strconv.FormatFloat(v, 'g', -1, 64)
	case float32:
		raw = strconv.FormatFloat(float64(v), 'g', -1, 32)
	default:
		return nil, false
	}
	n, ok := new(big.Rat).SetString(raw)
	if !ok {
		return nil, false
	}
	limit := big.NewRat(maxSafeInteger, 1)
	abs := new(big.Rat).Abs(n)
	return n, abs.Cmp(limit) <= 0
}

// canonicalDecimal returns the exact finite decimal representation of a rational parsed from JSON.
func canonicalDecimal(value *big.Rat) (string, bool) {
	numerator := new(big.Int).Set(value.Num())
	denominator := new(big.Int).Set(value.Denom())
	two, five := big.NewInt(2), big.NewInt(5)
	one := big.NewInt(1)
	countTwo, countFive := 0, 0
	remainder := new(big.Int)
	for {
		q := new(big.Int)
		q.QuoRem(denominator, two, remainder)
		if remainder.Sign() != 0 {
			break
		}
		denominator = q
		countTwo++
	}
	for {
		q := new(big.Int)
		q.QuoRem(denominator, five, remainder)
		if remainder.Sign() != 0 {
			break
		}
		denominator = q
		countFive++
	}
	if denominator.Cmp(one) != 0 {
		return "", false
	}
	scale := countTwo
	if countFive > scale {
		scale = countFive
	}
	if scale > countTwo {
		numerator.Mul(numerator, new(big.Int).Exp(two, big.NewInt(int64(scale-countTwo)), nil))
	}
	if scale > countFive {
		numerator.Mul(numerator, new(big.Int).Exp(five, big.NewInt(int64(scale-countFive)), nil))
	}
	negative := numerator.Sign() < 0
	digits := new(big.Int).Abs(numerator).String()
	if scale == 0 {
		if negative {
			return "-" + digits, true
		}
		return digits, true
	}
	for len(digits) <= scale {
		digits = "0" + digits
	}
	point := len(digits) - scale
	whole, fraction := digits[:point], digits[point:]
	for len(fraction) > 0 && fraction[len(fraction)-1] == '0' {
		fraction = fraction[:len(fraction)-1]
	}
	result := whole
	if fraction != "" {
		result += "." + fraction
	}
	if negative {
		result = "-" + result
	}
	return result, true
}
