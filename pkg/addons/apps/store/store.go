/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package store is what the apps add-on keeps outside kcp: derived
// presentation data that must not churn a Project (its thumbnail).
//
// Everything a project's people decide is a Project, a Session or the
// Studio; the working copy's ledger is Project.status.workspace; the
// conversation is the shared assistant's (pkg/addons/ai/assistant). What is
// left is here, keyed by the kcp logical cluster that is the tenant and by
// the project's name and incarnation, so a project deleted and recreated
// under the same name never sees its predecessor's rows.
//
// Two implementations pass one conformance suite (storetest): memory, for
// tests and a single replica with nothing to keep, and postgres.
package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	// ErrNotFound is a row that is not there.
	ErrNotFound = errors.New("not found")
	// ErrInvalid is a request the store refuses before touching anything.
	ErrInvalid = errors.New("invalid")
)

// Scope is one project incarnation in one workspace.
type Scope struct {
	// Cluster is the kcp logical cluster of the project's workspace.
	Cluster     string
	ProjectName string
	ProjectUID  string
}

// Validate reports a scope that does not name one project incarnation.
func (s Scope) Validate() error {
	if strings.TrimSpace(s.Cluster) == "" || strings.TrimSpace(s.ProjectName) == "" || strings.TrimSpace(s.ProjectUID) == "" {
		return fmt.Errorf("%w: the scope needs a cluster, a project name and a project UID", ErrInvalid)
	}
	return nil
}

// Thumbnail content types.
const (
	ContentTypePNG  = "image/png"
	ContentTypeJPEG = "image/jpeg"
)

// ProjectThumbnail is a screenshot of a project's preview at one source
// revision. It is outside the Project and its repository on purpose, so
// screenshot churn never changes desired state or source history.
type ProjectThumbnail struct {
	// PreviewRevision is the working copy's source revision the preview
	// showed. A thumbnail only ever replaces one of a lower revision.
	PreviewRevision uint64
	// Variant names the rendering (a viewport, say).
	Variant     string
	ContentType string
	// SHA256 is the image's digest, hex.
	SHA256     string
	Data       []byte
	CapturedAt time.Time
}

// ProjectThumbnailMetadata is a thumbnail without its image: what a project
// list shows without reading the bytes the browser fetches separately.
type ProjectThumbnailMetadata struct {
	PreviewRevision uint64
	Variant         string
	ContentType     string
	SHA256          string
	CapturedAt      time.Time
}

// Metadata is the thumbnail without its image.
func (t ProjectThumbnail) Metadata() ProjectThumbnailMetadata {
	return ProjectThumbnailMetadata{
		PreviewRevision: t.PreviewRevision, Variant: t.Variant, ContentType: t.ContentType,
		SHA256: t.SHA256, CapturedAt: t.CapturedAt,
	}
}

// MaxThumbnailBytes bounds one image.
const MaxThumbnailBytes = 4 << 20

// ValidateThumbnail reports a thumbnail the store refuses.
func ValidateThumbnail(scope Scope, thumbnail ProjectThumbnail) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	switch {
	case thumbnail.PreviewRevision == 0:
		return fmt.Errorf("%w: a thumbnail needs the preview revision it shows", ErrInvalid)
	case strings.TrimSpace(thumbnail.Variant) == "" || strings.TrimSpace(thumbnail.SHA256) == "" || len(thumbnail.Data) == 0:
		return fmt.Errorf("%w: a thumbnail needs a variant, a digest and an image", ErrInvalid)
	case len(thumbnail.Data) > MaxThumbnailBytes:
		return fmt.Errorf("%w: the image is larger than %d bytes", ErrInvalid, MaxThumbnailBytes)
	case thumbnail.ContentType != ContentTypePNG && thumbnail.ContentType != ContentTypeJPEG:
		return fmt.Errorf("%w: unsupported thumbnail content type %q", ErrInvalid, thumbnail.ContentType)
	case thumbnail.CapturedAt.IsZero():
		return fmt.Errorf("%w: a thumbnail needs its capture time", ErrInvalid)
	}
	return nil
}

// Store is the apps add-on's store.
type Store interface {
	// GetProjectThumbnailMetadata is the project's thumbnail without its
	// image, or ErrNotFound.
	GetProjectThumbnailMetadata(ctx context.Context, scope Scope) (ProjectThumbnailMetadata, error)
	// GetProjectThumbnail is the project's thumbnail, or ErrNotFound.
	GetProjectThumbnail(ctx context.Context, scope Scope) (ProjectThumbnail, error)
	// PutProjectThumbnail stores a thumbnail unless the one there shows a
	// later preview revision, so a slow capture never replaces a newer one.
	PutProjectThumbnail(ctx context.Context, scope Scope, thumbnail ProjectThumbnail) error
	// DeleteProject deletes everything kept for the project incarnation.
	// Deleting what is not there is not an error.
	DeleteProject(ctx context.Context, scope Scope) error
	// Close releases the store.
	Close() error
}
