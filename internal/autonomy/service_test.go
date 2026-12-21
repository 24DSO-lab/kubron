// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package autonomy

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/24DSO-lab/kubron/internal/audit"
)

type denyAll struct{ calls int }

func (d *denyAll) AuthorizeAdmin(context.Context, Actor, OwnerScope, AdminAction) error {
	d.calls++
	return errors.New("secret reason from another tenant")
}

type allowAll struct{}

func (allowAll) AuthorizeAdmin(context.Context, Actor, OwnerScope, AdminAction) error { return nil }

// spyRepos падает при любом обращении: проверяет, что сервис не дошёл до репозитория.
type spyRepos struct {
	Repos
	calls int
	err   error
}

func (s *spyRepos) GetPolicy(context.Context, OwnerScope, string) (Policy, error) {
	s.calls++
	return Policy{}, s.err
}

func (s *spyRepos) CreatePolicy(context.Context, Policy) error {
	s.calls++
	return s.err
}

var (
	svcOwner = OwnerScope{Kind: OwnerOrganization, OrganizationID: "org-1"}
	svcActor = Actor{Kind: ActorUser, ID: "u1"}
	svcScope = ScopeRef{Kind: ScopeOrganization, OrganizationID: "org-1"}
)

func TestNewServiceRequiresItsDependencies(t *testing.T) {
	if _, err := NewService(Deps{Access: allowAll{}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("no repos = %v", err)
	}
	if _, err := NewService(Deps{Repos: &spyRepos{}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("no access = %v", err)
	}
}

func TestADeniedAccessNeverReachesTheRepositoryAndHidesItsReason(t *testing.T) {
	acc, repo := &denyAll{}, &spyRepos{}
	s, err := NewService(Deps{Repos: repo, Access: acc})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.UpdatePolicy(context.Background(), svcActor, svcOwner, "pol-1", 1, PolicyInput{Scope: svcScope})
	if !errors.Is(err, ErrForbidden) || strings.Contains(err.Error(), "secret") {
		t.Fatalf("err = %v, want a bare forbidden", err)
	}
	if repo.calls != 0 || acc.calls != 1 {
		t.Fatalf("repo calls=%d access calls=%d: authorization must run first and alone", repo.calls, acc.calls)
	}
}

func TestInvalidActorsAndOwnersAreRefusedBeforeAccess(t *testing.T) {
	acc := &denyAll{}
	s, _ := NewService(Deps{Repos: &spyRepos{}, Access: acc})
	for name, c := range map[string]struct {
		a Actor
		o OwnerScope
	}{
		"service actor": {Actor{Kind: "service", ID: "u1"}, svcOwner},
		"empty actor":   {Actor{}, svcOwner},
		"bad actor id":  {Actor{Kind: ActorUser, ID: "bad id"}, svcOwner},
		"zero owner":    {svcActor, OwnerScope{}},
	} {
		if _, err := s.CreatePolicy(context.Background(), c.a, c.o, PolicyInput{Scope: svcScope}); !errors.Is(err, ErrForbidden) {
			t.Errorf("%s = %v, want forbidden", name, err)
		}
	}
	if acc.calls != 0 {
		t.Fatal("a malformed actor or owner must be refused before the access check")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.CreatePolicy(canceled, svcActor, svcOwner, PolicyInput{Scope: svcScope}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("canceled = %v, want unavailable", err)
	}
}

func TestForeignRepositoryErrorsAreNormalizedAndAnUnknownOutcomeSurvives(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		repoErr error
		want    error
		not     error
	}{
		"foreign text":    {errors.New("tenant org-b row 42"), ErrUnavailable, audit.ErrOutcomeUnknown},
		"domain detail":   {fmt.Errorf("%w: field x", ErrInvalid), ErrInvalid, ErrUnavailable},
		"conflict":        {ErrConflict, ErrConflict, ErrUnavailable},
		"unknown outcome": {errors.Join(fmt.Errorf("%w: %w", audit.ErrOutcomeUnknown, errors.New("db down")), ErrConflict), audit.ErrOutcomeUnknown, ErrConflict},
	} {
		repo := &spyRepos{err: c.repoErr}
		s, _ := NewService(Deps{Repos: repo, Access: allowAll{}})
		_, err := s.CreatePolicy(ctx, svcActor, svcOwner, PolicyInput{Scope: svcScope, Constraints: Constraints{ModeCeiling: Observe}})
		if !errors.Is(err, c.want) || errors.Is(err, c.not) || strings.Contains(err.Error(), "org-b") || strings.Contains(err.Error(), "db down") {
			t.Errorf("%s: err = %v, want %v and not %v", name, err, c.want, c.not)
		}
	}
}

func TestACreateReturnsNothingWhenThePersistFails(t *testing.T) {
	s, _ := NewService(Deps{Repos: &spyRepos{err: ErrUnavailable}, Access: allowAll{}})
	p, err := s.CreatePolicy(context.Background(), svcActor, svcOwner, PolicyInput{Scope: svcScope, Constraints: Constraints{ModeCeiling: Observe}})
	if !errors.Is(err, ErrUnavailable) || p.ID != "" {
		t.Fatalf("%+v, %v", p, err)
	}
}
