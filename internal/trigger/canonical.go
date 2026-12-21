// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package trigger

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"time"
	"unicode/utf8"
)

func canonicalFields(e Envelope) [][]byte {
	return [][]byte{
		[]byte(e.ProtocolVersion), []byte(e.KeyID), []byte(e.SourceID), []byte(e.OrganizationID),
		[]byte(e.TriggerID), []byte(e.EventType), []byte(e.EventVersion),
		[]byte(e.ObservedAt.UTC().Format(time.RFC3339Nano)),
		[]byte(e.TargetReference.Reference), []byte(e.CorrelationID),
	}
}

// appendField uses a fixed-width length prefix, avoiding ambiguous concatenation.
func appendField(dst *bytes.Buffer, field []byte) {
	var size [4]byte
	binary.BigEndian.PutUint32(size[:], uint32(len(field)))
	dst.Write(size[:])
	dst.Write(field)
}

func canonicalDigest(e Envelope) string {
	var b bytes.Buffer
	b.WriteString("kubron/trigger/payload/v1\x00")
	for _, field := range canonicalFields(e) {
		appendField(&b, field)
	}
	sum := sha256.Sum256(b.Bytes())
	return "sha256:" + hex.EncodeToString(sum[:])
}

func signingBytes(e Envelope) []byte {
	var b bytes.Buffer
	b.WriteString("kubron/trigger/signature/v1\x00")
	for _, field := range canonicalFields(e) {
		appendField(&b, field)
	}
	appendField(&b, []byte(e.PayloadDigest))
	return b.Bytes()
}

func decodeEnvelope(raw []byte) (Envelope, error) {
	var out Envelope
	if len(raw) == 0 || !utf8.Valid(raw) || !json.Valid(raw) {
		return out, ErrInvalid
	}
	check := json.NewDecoder(bytes.NewReader(raw))
	check.UseNumber()
	if _, err := scanJSONDepth(check, 0); err != nil {
		return out, err
	}
	if _, err := check.Token(); !errors.Is(err, io.EOF) {
		return out, ErrInvalid
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err != nil {
		return Envelope{}, ErrInvalid
	}
	if err := validateEnvelopeFieldNames(raw); err != nil {
		return Envelope{}, ErrInvalid
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return Envelope{}, ErrInvalid
	}
	if out.ObservedAt.IsZero() {
		return Envelope{}, ErrInvalid
	}
	return out, nil
}

// scanJSON recursively rejects duplicate object keys before typed decoding. encoding/json's
// DisallowUnknownFields alone does not reject duplicate keys.
func scanJSONDepth(dec *json.Decoder, depth int) (any, error) {
	if depth > 16 {
		return nil, ErrInvalid
	}
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return tok, nil
	}
	switch delim {
	case '{':
		obj := make(map[string]struct{})
		for dec.More() {
			keyToken, err := dec.Token()
			if err != nil {
				return nil, err
			}
			key, ok := keyToken.(string)
			if !ok {
				return nil, ErrInvalid
			}
			if _, exists := obj[key]; exists {
				return nil, fmt.Errorf("%w: duplicate field", ErrInvalid)
			}
			obj[key] = struct{}{}
			if _, err := scanJSONDepth(dec, depth+1); err != nil {
				return nil, err
			}
		}
		end, err := dec.Token()
		if err != nil || end != json.Delim('}') {
			return nil, ErrInvalid
		}
		return obj, nil
	case '[':
		for dec.More() {
			if _, err := scanJSONDepth(dec, depth+1); err != nil {
				return nil, err
			}
		}
		end, err := dec.Token()
		if err != nil || end != json.Delim(']') {
			return nil, ErrInvalid
		}
		return nil, nil
	default:
		return nil, ErrInvalid
	}
}

func validateEnvelopeFieldNames(raw []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return ErrInvalid
	}
	allowed := map[string]bool{
		"protocolVersion": true, "keyId": true, "sourceId": true, "organizationId": true,
		"triggerId": true, "eventType": true, "eventVersion": true, "observedAt": true,
		"targetReference": true, "correlationId": true, "payloadDigest": true, "signature": true,
	}
	for key := range fields {
		if !allowed[key] {
			return ErrInvalid
		}
	}
	var target map[string]json.RawMessage
	if rawTarget, ok := fields["targetReference"]; ok {
		if err := json.Unmarshal(rawTarget, &target); err != nil {
			return ErrInvalid
		}
		for key := range target {
			if key != "reference" {
				return ErrInvalid
			}
		}
	}
	return nil
}


// ReceiptDigest returns the versioned digest of the immutable accepted receipt
// provenance. Mutable processing state (lease, fencing epoch, state and handoff)
// is deliberately excluded so a reclaimed receipt still identifies the same event.
func ReceiptDigest(r Receipt) (string, error) {
	if err := r.ValidateSnapshot(); err != nil {
		return "", err
	}
	fields := [][]byte{
		[]byte(r.OrganizationID), []byte(r.SourceID), []byte(r.TriggerID),
		[]byte(r.PayloadDigest), []byte(r.SourceType), []byte(r.KeyID),
		[]byte(strconv.FormatUint(r.SourceRevision, 10)), []byte(r.MappingDigest),
		[]byte(r.SourcePrincipal.Kind), []byte(r.SourcePrincipal.ID),
		[]byte(r.SourcePrincipal.OrgID), []byte(r.SourcePrincipal.TeamID),
		[]byte(r.SourceMutationID), []byte(r.SourceAuditID), []byte(r.SourcePrincipalAuditID),
		[]byte(r.EventType), []byte(r.EventVersion),
		[]byte(r.ObservedAt.UTC().Format(time.RFC3339Nano)),
		[]byte(r.TargetReference.Reference), []byte(r.CorrelationID),
	}
	var b bytes.Buffer
	b.WriteString("kubron/trigger/receipt/v1\x00")
	for _, field := range fields {
		appendField(&b, field)
	}
	sum := sha256.Sum256(b.Bytes())
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}
