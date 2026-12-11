// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package planidentity provides the shared Plan-bound Execution Identity infrastructure.
package planidentity

import (
	"context"
	"errors"
	"fmt"

	authv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// ErrNoReviewerClientProvider is returned when no client provider is set.
var ErrNoReviewerClientProvider = errors.New("plan identity: no reviewer client provider")

// ErrInvalidGVR is returned when the GVR string is invalid.
var ErrInvalidGVR = errors.New("plan identity: invalid GVR")

// ErrSSARFailed is returned when the SelfSubjectAccessReview fails.
var ErrSSARFailed = errors.New("plan identity: SSAR failed")

// RBACReviewer is the shared Kubernetes RBAC reviewer that performs
// SelfSubjectAccessReviews for the exact Plan-bound Execution Identity.
// It uses the same PlanBoundK8sClientGetter as the Scale adapter — no
// separate code paths.
type RBACReviewer struct {
	clientProvider PlanBoundK8sClientGetter
}

// NewRBACReviewer creates a new RBACReviewer with the given client provider.
func NewRBACReviewer(clientProvider PlanBoundK8sClientGetter) *RBACReviewer {
	return &RBACReviewer{clientProvider: clientProvider}
}

// CanCreate checks if the identity can create the given resource.
func (r *RBACReviewer) CanCreate(ctx context.Context, identity ExecutionIdentity, gvr string, namespace string) (bool, error) {
	return r.ssar(ctx, identity, "create", gvr, namespace, "")
}

// CanUpdate checks if the identity can update the given resource.
func (r *RBACReviewer) CanUpdate(ctx context.Context, identity ExecutionIdentity, gvr string, namespace string, name string) (bool, error) {
	return r.ssar(ctx, identity, "update", gvr, namespace, name)
}

// CanDelete checks if the identity can delete the given resource.
func (r *RBACReviewer) CanDelete(ctx context.Context, identity ExecutionIdentity, gvr string, namespace string, name string) (bool, error) {
	return r.ssar(ctx, identity, "delete", gvr, namespace, name)
}

// CanGet checks if the identity can get the given resource.
func (r *RBACReviewer) CanGet(ctx context.Context, identity ExecutionIdentity, gvr string, namespace string, name string) (bool, error) {
	return r.ssar(ctx, identity, "get", gvr, namespace, name)
}

// CanList checks if the identity can list the given resource.
func (r *RBACReviewer) CanList(ctx context.Context, identity ExecutionIdentity, gvr string, namespace string) (bool, error) {
	return r.ssar(ctx, identity, "list", gvr, namespace, "")
}

func (r *RBACReviewer) ssar(ctx context.Context, identity ExecutionIdentity, verb, gvr, namespace, name string) (bool, error) {
	if r.clientProvider == nil {
		return false, ErrNoReviewerClientProvider
	}

	conn, err := r.clientProvider.ClientForPlanIdentity(ctx, identity)
	if err != nil {
		return false, fmt.Errorf("plan identity: get client for SSAR: %w", err)
	}

	gr, vr, resource := parseGVR(gvr)
	if resource == "" {
		return false, ErrInvalidGVR
	}

	// Get the kubernetes client from the connection
	type k8sClientGetter interface {
		kubernetes.Interface
	}
	if kcg, ok := conn.(k8sClientGetter); ok {
		return r.doSSAR(ctx, kcg, verb, gr, vr, resource, namespace, name)
	}

	// Try to get authorization client
	type authClientGetter interface {
		AuthorizationV1() authorizationV1Interface
	}
	if acg, ok := conn.(authClientGetter); ok {
		return r.doSSARWithAuth(ctx, acg.AuthorizationV1(), verb, gr, vr, resource, namespace, name)
	}

	return false, errors.New("plan identity: client does not support SSAR")
}

type authorizationV1Interface interface {
	SelfSubjectAccessReviews() selfSubjectAccessReviewInterface
}

type selfSubjectAccessReviewInterface interface {
	Create(ctx context.Context, review *authv1.SelfSubjectAccessReview, opts metav1.CreateOptions) (*authv1.SelfSubjectAccessReview, error)
}

func (r *RBACReviewer) doSSAR(ctx context.Context, k8sClient kubernetes.Interface, verb, group, version, resource, namespace, name string) (bool, error) {
	review := &authv1.SelfSubjectAccessReview{
		Spec: authv1.SelfSubjectAccessReviewSpec{
			ResourceAttributes: &authv1.ResourceAttributes{
				Verb:      verb,
				Group:     group,
				Version:   version,
				Resource:  resource,
				Namespace: namespace,
				Name:      name,
			},
		},
	}

	res, err := k8sClient.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, review, metav1.CreateOptions{})
	if err != nil {
		return false, fmt.Errorf("%w: %v", ErrSSARFailed, err)
	}

	return res.Status.Allowed, nil
}

func (r *RBACReviewer) doSSARWithAuth(ctx context.Context, authClient authorizationV1Interface, verb, group, version, resource, namespace, name string) (bool, error) {
	review := &authv1.SelfSubjectAccessReview{
		Spec: authv1.SelfSubjectAccessReviewSpec{
			ResourceAttributes: &authv1.ResourceAttributes{
				Verb:      verb,
				Group:     group,
				Version:   version,
				Resource:  resource,
				Namespace: namespace,
				Name:      name,
			},
		},
	}

	res, err := authClient.SelfSubjectAccessReviews().Create(ctx, review, metav1.CreateOptions{})
	if err != nil {
		return false, fmt.Errorf("%w: %v", ErrSSARFailed, err)
	}

	return res.Status.Allowed, nil
}

// parseGVR parses a GVR string in the format "group/version/resource" or "resource".
func parseGVR(gvr string) (group, version, resource string) {
	if gvr == "" {
		return "", "", ""
	}
	parts := splitGVR(gvr)
	if len(parts) == 3 {
		return parts[0], parts[1], parts[2]
	} else if len(parts) == 1 {
		return "", "v1", parts[0]
	}
	return "", "", ""
}

func splitGVR(gvr string) []string {
	result := []string{}
	current := ""
	for _, c := range gvr {
		if c == '/' {
			if current != "" {
				result = append(result, current)
				current = ""
			}
		} else {
			current += string(c)
		}
	}
	if current != "" {
		result = append(result, current)
	}
	return result
}

// Ensure RBACReviewer implements PlanBoundKubernetesRBACReviewer.
var _ PlanBoundKubernetesRBACReviewer = (*RBACReviewer)(nil)