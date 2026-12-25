// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package parentfence

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/store/atomicfile"
)

const FileName = "orchestration-parents.json"
const prefix = "parent-child-"

// IsChild reserves the coordinator's idempotency namespace, including malformed keys.
func IsChild(key run.IdempotencyKey) bool { return strings.HasPrefix(string(key), prefix) }

type Lease struct {
	Owner     string    `json:"owner"`
	ExpiresAt time.Time `json:"expires_at"`
	Fencing   uint64    `json:"fencing"`
	Revision  uint64    `json:"revision"`
}

type leaseKey struct{}

func WithLease(ctx context.Context, lease Lease) context.Context {
	return context.WithValue(ctx, leaseKey{}, lease)
}

// Check verifies the immutable slot binding and the current parent cancellation fence.
// Callers serialize this check with parent writes through the same file or SQL lock.
func Check(raw []byte, owner run.OwnerScope, key run.IdempotencyKey) error {
	return check(raw, owner, key, false)
}

func CheckCreation(ctx context.Context, raw []byte, owner run.OwnerScope, key run.IdempotencyKey, now time.Time) error {
	if ctx == nil {
		return run.ErrRunNotDispatchable
	}
	lease, ok := ctx.Value(leaseKey{}).(Lease)
	if !ok || lease.Owner == "" || lease.Fencing == 0 || lease.Revision == 0 || !now.Before(lease.ExpiresAt) {
		return run.ErrRunNotDispatchable
	}
	var p struct {
		Lease Lease `json:"coordinator_lease"`
	}
	if json.Unmarshal(raw, &p) != nil || p.Lease.Owner != lease.Owner || p.Lease.Fencing != lease.Fencing ||
		p.Lease.Revision != lease.Revision || !p.Lease.ExpiresAt.Equal(lease.ExpiresAt) || !now.Before(p.Lease.ExpiresAt) {
		return run.ErrRunNotDispatchable
	}
	return check(raw, owner, key, true)
}

func check(raw []byte, owner run.OwnerScope, key run.IdempotencyKey, creating bool) error {
	var p struct {
		ID             string          `json:"id"`
		Owner          run.OwnerScope  `json:"owner"`
		ManifestDigest string          `json:"manifest_digest"`
		State          string          `json:"state"`
		Cancellation   json.RawMessage `json:"cancellation"`
		Manifest       struct {
			Version       uint32 `json:"version"`
			FailurePolicy string `json:"failure_policy"`
			Slots         []struct {
				ID        string         `json:"id"`
				Owner     run.OwnerScope `json:"owner"`
				Wave      uint32         `json:"wave"`
				DependsOn []string       `json:"depends_on"`
			} `json:"slots"`
		} `json:"manifest"`
		Links []struct {
			SlotID string `json:"slot_id"`
			State  string `json:"state"`
		} `json:"child_links"`
		Intents []struct {
			SlotID    string `json:"slot_id"`
			Key       string `json:"key"`
			Abandoned bool   `json:"abandoned"`
		} `json:"child_intents"`
	}
	if !IsChild(key) || json.Unmarshal(raw, &p) != nil || p.Owner.Validate() != nil ||
		len(p.ManifestDigest) != 64 || p.ID == "" || (len(p.Cancellation) > 0 && string(p.Cancellation) != "null") {
		return run.ErrRunNotDispatchable
	}
	if creating && p.Manifest.Version != 2 {
		return run.ErrRunNotDispatchable
	}
	switch p.State {
	case "pending", "ready", "running", "blocked", "unknown":
	default:
		return run.ErrRunNotDispatchable
	}
	count := 0
	for _, i := range p.Intents {
		if i.Key != string(key) {
			continue
		}
		if i.Abandoned {
			return run.ErrRunNotDispatchable
		}
		for _, s := range p.Manifest.Slots {
			if s.ID != i.SlotID || !s.Owner.Equal(owner) || owner.Validate() != nil || owner.OrganizationID != p.Owner.OrganizationID {
				continue
			}
			b, err := json.Marshal([]any{p.Owner, p.ID, p.ManifestDigest, s.ID})
			if err != nil {
				return run.ErrRunNotDispatchable
			}
			h := sha256.Sum256(b)
			if string(key) == prefix+hex.EncodeToString(h[:]) {
				if creating {
					states := map[string]string{}
					if p.Manifest.FailurePolicy != "stop_scheduling" && p.Manifest.FailurePolicy != "continue_independent" {
						return run.ErrRunNotDispatchable
					}
					for _, link := range p.Links {
						states[link.SlotID] = link.State
						if link.State == "unknown" || (p.Manifest.FailurePolicy == "stop_scheduling" &&
							(link.State == "failed" || link.State == "blocked" || link.State == "partially_succeeded" || link.State == "cancelled")) {
							return run.ErrRunNotDispatchable
						}
					}
					slots := append(p.Manifest.Slots[:0:0], p.Manifest.Slots...)
					sort.Slice(slots, func(i, j int) bool { return slots[i].Wave < slots[j].Wave })
					for _, candidate := range slots {
						if _, exists := states[candidate.ID]; exists {
							continue
						}
						for _, dep := range candidate.DependsOn {
							switch states[dep] {
							case "failed", "blocked", "cancelled", "partially_succeeded":
								states[candidate.ID] = "blocked"
							}
						}
					}
					for _, dep := range s.DependsOn {
						if states[dep] != "succeeded" {
							return run.ErrRunNotDispatchable
						}
					}
					for _, earlier := range p.Manifest.Slots {
						if earlier.Wave >= s.Wave {
							continue
						}
						if states[earlier.ID] == "blocked" {
							for _, link := range p.Links {
								if link.SlotID == earlier.ID {
									return run.ErrRunNotDispatchable
								}
							}
						}
						switch states[earlier.ID] {
						case "succeeded", "failed", "blocked", "cancelled", "partially_succeeded":
						default:
							return run.ErrRunNotDispatchable
						}
					}
				}
				count++
			}
		}
	}
	if count != 1 {
		return run.ErrRunNotDispatchable
	}
	return nil
}

// CheckFile must run inside the shared revision coordinator's exclusive section.
func CheckFile(root string, owner run.OwnerScope, key run.IdempotencyKey) error {
	return checkFile(context.Background(), root, owner, key, false, time.Time{})
}

func CheckFileCreation(ctx context.Context, root string, owner run.OwnerScope, key run.IdempotencyKey, now time.Time) error {
	return checkFile(ctx, root, owner, key, true, now)
}

func checkFile(ctx context.Context, root string, owner run.OwnerScope, key run.IdempotencyKey, creating bool, now time.Time) error {
	if !IsChild(key) {
		return nil
	}
	raw, err := (atomicfile.OS{}).ReadFile(filepath.Join(root, FileName), 16<<20)
	if err != nil {
		return run.ErrRunNotDispatchable
	}
	var doc struct {
		Version int               `json:"version"`
		Parents []json.RawMessage `json:"parents"`
	}
	if json.Unmarshal(raw, &doc) != nil || doc.Version != 1 {
		return run.ErrRunNotDispatchable
	}
	matches := 0
	for _, p := range doc.Parents {
		var index struct {
			Intents []struct {
				Key string `json:"key"`
			} `json:"child_intents"`
		}
		if json.Unmarshal(p, &index) != nil {
			return run.ErrRunNotDispatchable
		}
		for _, i := range index.Intents {
			if i.Key == string(key) {
				var err error
				if creating {
					err = CheckCreation(ctx, p, owner, key, now)
				} else {
					err = Check(p, owner, key)
				}
				if err != nil {
					return run.ErrRunNotDispatchable
				}
				matches++
			}
		}
	}
	if matches != 1 {
		return run.ErrRunNotDispatchable
	}
	return nil
}
