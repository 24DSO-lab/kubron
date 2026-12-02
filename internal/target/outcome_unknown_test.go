// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package target_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/target"
)

// unknownBackend имитирует аудируемый backend: мутация применена в памяти, но её outcome не подтверждён.
type unknownBackend struct {
	target.Backend
	err error
}

func (b unknownBackend) CreateGroup(ctx context.Context, g target.Group) (target.Group, error) {
	if _, err := b.Backend.CreateGroup(ctx, g); err != nil {
		return target.Group{}, err
	}
	return target.Group{}, b.err
}

func (b unknownBackend) UpdateGroup(ctx context.Context, r target.UpdateGroupRequest) (target.Group, error) {
	if _, err := b.Backend.UpdateGroup(ctx, r); err != nil {
		return target.Group{}, err
	}
	return target.Group{}, b.err
}

func (b unknownBackend) DeactivateGroup(ctx context.Context, r target.DeactivateGroupRequest) (target.Group, error) {
	if _, err := b.Backend.DeactivateGroup(ctx, r); err != nil {
		return target.Group{}, err
	}
	return target.Group{}, b.err
}

func TestUnknownOutcomeSurvivesTheServiceBoundaryForEveryMutation(t *testing.T) {
	cause := fmt.Errorf("%w: %w", audit.ErrOutcomeUnknown, errors.New("secret tenant detail"))
	for name, bErr := range map[string]error{
		"outcome lost":                cause,
		"outcome lost after conflict": errors.Join(cause, errors.New("org-b detail")),
	} {
		for _, op := range []string{"create", "update", "deactivate"} {
			t.Run(name+"/"+op, func(t *testing.T) {
				e := newEnv(t, nil)
				g := e.group(orgA, target.SelectorDefinition{Members: []target.ObjectRef{member("c1", "a")}})
				e.svc = rebuild(t, e, unknownBackend{Backend: e.backend, err: bErr})
				ctx := context.Background()
				var err error
				switch op {
				case "create":
					_, err = e.svc.CreateGroup(ctx, user, target.CreateGroupInput{Owner: orgA, Content: g.GroupContent})
				case "update":
					_, err = e.svc.UpdateGroup(ctx, user, g.ID, g.Revision, g.GroupContent)
				case "deactivate":
					_, err = e.svc.DeactivateGroup(ctx, user, g.ID, g.Revision)
				}
				if !errors.Is(err, audit.ErrOutcomeUnknown) {
					t.Fatalf("err = %v, want audit.ErrOutcomeUnknown", err)
				}
				if errors.Is(err, target.ErrUnavailable) || errors.Is(err, target.ErrStaleRevision) {
					t.Fatalf("an unknown outcome must not look like unavailable/conflict: %v", err)
				}
				if containsAny(err.Error(), "secret tenant detail", "org-b detail") {
					t.Fatalf("a foreign error text leaked: %q", err.Error())
				}
			})
		}
	}
}

func TestAnOrdinaryBackendFailureStaysUnavailable(t *testing.T) {
	e := newEnv(t, nil)
	e.svc = rebuild(t, e, unknownBackend{Backend: e.backend, err: errors.New("disk on fire")})
	_, err := e.svc.CreateGroup(context.Background(), user, target.CreateGroupInput{Owner: orgA, Content: target.GroupContent{Name: "g", Selector: target.SelectorDefinition{Members: []target.ObjectRef{member("c1", "a")}}}})
	if !errors.Is(err, target.ErrUnavailable) || errors.Is(err, audit.ErrOutcomeUnknown) {
		t.Fatalf("err = %v, want plain unavailable", err)
	}
}

func rebuild(t *testing.T, e *env, b target.Backend) *target.Service {
	t.Helper()
	svc, err := target.NewService(target.Deps{
		Backend: b, Access: e.access, Owners: e.owners, Reader: e.reader,
		Clock: target.ClockFunc(func() time.Time { return t0 }), IDs: target.RandomIDs{},
	})
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

func containsAny(s string, subs ...string) bool {
	for _, x := range subs {
		if strings.Contains(s, x) {
			return true
		}
	}
	return false
}
