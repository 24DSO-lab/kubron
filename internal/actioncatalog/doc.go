// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package actioncatalog defines Kubron's trusted, immutable typed Operation and Action catalog.
//
// Definitions are supplied by application code. The package has no storage, transport, Kubernetes,
// policy, Plan, or execution dependencies. A registered definition is metadata only: this package
// deliberately exposes no execution-adapter lookup or command execution API.
package actioncatalog
