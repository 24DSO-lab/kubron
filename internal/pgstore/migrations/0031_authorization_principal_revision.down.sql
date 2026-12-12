-- Copyright 2026 The Kubron Authors
-- SPDX-License-Identifier: Apache-2.0

ALTER TABLE authorization_grants DROP CONSTRAINT authorization_grants_document_consistency;
ALTER TABLE authorization_delegations DROP CONSTRAINT authorization_delegations_document_consistency;

ALTER TABLE authorization_grants
    ADD CONSTRAINT authorization_grants_document_consistency CHECK (
        document->>'Revision' IS NOT DISTINCT FROM revision::text AND document->>'State' IS NOT DISTINCT FROM state AND
        document->>'ID' IS NOT DISTINCT FROM grant_id AND document #>> '{Principal,Kind}' IS NOT DISTINCT FROM principal_kind AND
        document #>> '{Principal,ID}' IS NOT DISTINCT FROM principal_id AND document #>> '{Principal,OrgID}' IS NOT DISTINCT FROM org_id AND
        document #>> '{Principal,TeamID}' IS NOT DISTINCT FROM team_id
    );
ALTER TABLE authorization_delegations
    ADD CONSTRAINT authorization_delegations_document_consistency CHECK (
        document->>'Revision' IS NOT DISTINCT FROM revision::text AND document->>'State' IS NOT DISTINCT FROM state AND
        document->>'ID' IS NOT DISTINCT FROM delegation_id AND document->>'OrgID' IS NOT DISTINCT FROM org_id AND
        document->>'OwnerTeamID' IS NOT DISTINCT FROM owner_team_id AND
        document #>> '{ServicePrincipal,Kind}' IS NOT DISTINCT FROM service_principal_kind AND
        document #>> '{ServicePrincipal,ID}' IS NOT DISTINCT FROM service_principal_id AND
        document #>> '{ServicePrincipal,OrgID}' IS NOT DISTINCT FROM org_id AND
        document #>> '{ServicePrincipal,TeamID}' IS NOT DISTINCT FROM ''
    );

ALTER TABLE authorization_grants DROP COLUMN principal_revision;
ALTER TABLE authorization_delegations DROP COLUMN principal_revision;
UPDATE authorization_grants SET document = document - 'PrincipalRevision';
UPDATE authorization_delegations SET document = document - 'PrincipalRevision';
