// Copyright 2026 The Railgrid Authors.
// Licensed under the Apache License, Version 2.0.

package actionproof

import (
	"net/http"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"
)

// MaxMentionAccounts bounds both the signed intent and the Hub directory reads.
const MaxMentionAccounts = 8

// DocumentsPageAccessRequestHeader opts an eligible action into a best-effort
// page-access proof. The Hub strips it before forwarding.
const DocumentsPageAccessRequestHeader = "X-Railgrid-Documents-Page-Access"

const (
	documentsSyncedBlockResolveVerb = "resolve-synced-blocks"
	documentsSyncedBlockEditVerb    = "edit-synced-block-source"
	documentsRestrictedNamePrefix   = "document-restricted-"
)

// MentionAccount identifies a particular incarnation of a Railgrid account.
type MentionAccount struct {
	Account string `json:"account"`
	UID     string `json:"uid"`
}

// MembershipAccount identifies one account incarnation and the membership
// generation that was live when the Hub issued the action proof.
type MembershipAccount struct {
	Account              string `json:"account"`
	UID                  string `json:"uid"`
	MembershipGeneration string `json:"membershipGeneration"`
}

// PageGrantIntent is the immutable intent carried by set-page-grant. The
// target membership generation is explicit so a later rejoin cannot make a
// stale grant apply to a new membership incarnation.
type PageGrantIntent struct {
	DocumentUID     string            `json:"documentUID"`
	Account         MembershipAccount `json:"account"`
	Operation       string            `json:"operation"`
	RequestID       string            `json:"requestID"`
	ExpectedVersion int64             `json:"expectedVersion"`
}

// DocumentsMentionAction reports whether an exact native action can redeem
// account identity for Documents mentions.
func DocumentsMentionAction(group, version, resource, verb, method string) bool {
	if group != "documents.railgrid.ai" || version != "v1alpha1" || method != http.MethodPost {
		return false
	}
	switch resource + "/" + verb {
	case "documents/comment", "comments/reply", "documentlibraries/discussion-updates", "documents/read-discussion-update":
		return true
	default:
		return false
	}
}

// DocumentsPageAccessAction identifies the native Documents actions that may
// carry a separate page-access proof. The CatalogEntry declaration is still
// checked before the Hub signs any proof.
func DocumentsPageAccessAction(group, version, resource, parentName, verb, method string) bool {
	if group != "documents.railgrid.ai" || version != "v1alpha1" || method != http.MethodPost {
		return false
	}
	if DocumentsOwnerRecoveryAction(group, version, resource, parentName, verb, method) {
		return true
	}
	if resource == "documents" {
		switch verb {
		case "set-page-grant", "page-grants":
			return true
		case documentsSyncedBlockResolveVerb, documentsSyncedBlockEditVerb:
			return parentName != ""
		}
		if !restrictedDocumentName(parentName) {
			return false
		}
		return restrictedDocumentVerb(verb)
	}
	if resource == "documentlibraries" {
		return verb == "create-restricted-page" || DocumentsOptionalPageAccessAction(group, version, resource, parentName, verb, method)
	}
	return false
}

// DocumentsOwnerRecoveryAction identifies the review and apply operations for
// recovering ownership of one reserved restricted page. These proofs carry
// only the current actor; ownership recovery cannot target another account.
func DocumentsOwnerRecoveryAction(group, version, resource, parentName, verb, method string) bool {
	if group != "documents.railgrid.ai" || version != "v1alpha1" || resource != "documents" || method != http.MethodPost ||
		!restrictedDocumentRecoveryName(parentName) {
		return false
	}
	return verb == "page-owner-recovery" || verb == "recover-page-owner"
}

// DocumentsOptionalPageAccessAction identifies actions on ordinary parents
// that can act on an authorized restricted secondary page with an opted-in proof.
// Legacy providers and service-account calls keep their existing path.
func DocumentsOptionalPageAccessAction(group, version, resource, parentName, verb, method string) bool {
	if group != "documents.railgrid.ai" || version != "v1alpha1" || method != http.MethodPost {
		return false
	}
	if resource == "documents" {
		return (verb == documentsSyncedBlockResolveVerb || verb == documentsSyncedBlockEditVerb) &&
			parentName != "" && !strings.HasPrefix(parentName, documentsRestrictedNamePrefix)
	}
	if resource != "documentlibraries" {
		return false
	}
	switch verb {
	case "list-documents", "search", "personal-documents":
		return true
	default:
		return false
	}
}

func restrictedDocumentName(name string) bool {
	return strings.HasPrefix(name, documentsRestrictedNamePrefix) || name == "document-restricted"
}

func restrictedDocumentRecoveryName(name string) bool {
	return strings.HasPrefix(name, documentsRestrictedNamePrefix) && len(name) > len(documentsRestrictedNamePrefix) && len(validation.IsDNS1123Subdomain(name)) == 0
}

func restrictedDocumentVerb(verb string) bool {
	switch verb {
	case "read", "initialize", "edit", "set-edit-lock", "history", "set-version-label",
		"read-presentation", "set-presentation", "controls", "set-icon", "discussion-follow",
		"set-discussion-follow", "read-discussion-update", "set-pin", "record-view", "presence",
		"views", "attribution", "edit-activity", "read-revision", "preview-publication",
		"manage-publication", "read-block-map", "move-block", "backlinks", "undo", "comment",
		"list-comments", "rename", "organize", "set-archived", "purge-trash", "read-proposal",
		"collaboration-open", "collaboration-append", "collaboration-resume", "collaboration-checkpoint",
		"collaboration-stream", "collaboration-awareness":
		return true
	default:
		return false
	}
}

func validDocumentsPageAccessClaims(claims Claims) bool {
	pageAction := claims.Provider == "documents" && DocumentsPageAccessAction(
		claims.Group, claims.Version, claims.Resource, claims.ParentName, claims.Verb, claims.Method,
	)
	if !pageAction {
		return claims.ProviderWorkspaceCluster == "" && claims.ParentUID == "" && claims.PageAccessActorUID == "" && claims.ActorMembershipGeneration == "" && claims.Grant == nil
	}
	if len(claims.ProviderWorkspaceCluster) > 253 || !validField(claims.ProviderWorkspaceCluster) ||
		len(claims.ParentUID) > 128 || !validField(claims.ParentUID) ||
		len(claims.PageAccessActorUID) > 128 || !validField(claims.PageAccessActorUID) ||
		len(claims.ActorMembershipGeneration) > 128 || !validField(claims.ActorMembershipGeneration) {
		return false
	}
	if claims.Verb != "set-page-grant" {
		return claims.Grant == nil
	}
	grant := claims.Grant
	if grant == nil || grant.DocumentUID != claims.ParentUID || len(grant.DocumentUID) > 128 ||
		len(grant.Account.Account) > 253 || len(validation.IsDNS1123Subdomain(grant.Account.Account)) > 0 ||
		len(grant.Account.UID) > 128 || !validField(grant.Account.UID) ||
		len(grant.Account.MembershipGeneration) > 128 || !validField(grant.Account.MembershipGeneration) ||
		len(grant.RequestID) > 128 || !validField(grant.RequestID) || grant.ExpectedVersion < 1 {
		return false
	}
	return grant.Operation == "grant" || grant.Operation == "revoke"
}

func validMentionAccounts(claims Claims) bool {
	if claims.Provider != "documents" || !DocumentsMentionAction(claims.Group, claims.Version, claims.Resource, claims.Verb, claims.Method) {
		return len(claims.MentionAccounts) == 0 && claims.MentionParentUID == "" && claims.MentionActorUID == ""
	}
	if len(claims.MentionParentUID) > 128 || !validField(claims.MentionParentUID) ||
		len(claims.MentionActorUID) > 128 || !validField(claims.MentionActorUID) {
		return false
	}
	if claims.Verb != "comment" && claims.Verb != "reply" {
		return len(claims.MentionAccounts) == 0
	}
	if len(claims.MentionAccounts) == 0 || len(claims.MentionAccounts) > MaxMentionAccounts {
		return false
	}
	previous := ""
	for _, account := range claims.MentionAccounts {
		if account.Account <= previous || len(validation.IsDNS1123Subdomain(account.Account)) > 0 ||
			len(account.UID) > 128 || !validField(account.UID) {
			return false
		}
		previous = account.Account
	}
	return true
}
