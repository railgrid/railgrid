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

// Package release serves a Project's releases and their promotion to
// production: which commits are built, whether the current one may be
// promoted, and the promotion itself.
//
// Production is not a mode of the Project. It is a second environment beside
// the development sandbox: an artifact environment whose binding is an
// Instance of the same Template, "<project>-prod", run with railgridMode
// production and each component's image input set to the digest its build
// published for the reviewed commit. A promotion is the Project write; the
// Project reconciler converges the Instance, and hands it the pull
// credential the promotion minted.
package release

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/addonrequests"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/buildrun"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/codecommit"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/embedmanifest"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/pullcredential"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/templateinfo"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
	codev1alpha1 "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
)

const (
	productionEnvironment = "production"
	productionBindingName = "prod"
	// maxReleases is the most releases listed: the code add-on mirrors at most
	// 100 versions of a package, and an older commit's images fall out of it.
	maxReleases = 100
	// instanceNameMaxBase bounds the project's part of an Instance name, which
	// the Template's child resources suffix further.
	instanceNameMaxBase = 30
)

// validationError is a request that cannot be served as it is (400).
type validationError struct{ msg string }

func (e *validationError) Error() string { return e.msg }

// Options configures the release verbs.
type Options struct {
	// Callers acts as the person who promotes, in the project's workspace:
	// the promotion of an add-on project asks for its production add-on as
	// them (addon.go). Nil refuses to promote an add-on project.
	Callers addonrequests.Callers
	// Files reads railgrid-embed.json from the project's working copy when
	// promoting the current commit.
	Files *workspace.FileStore
	// History optionally provides git-backed path-scoped commit history.
	History workspace.HistoryReader
	// ReadManifest optionally overrides reading railgrid-embed.json during
	// promote (used by tests).
	ReadManifest func(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project, commitSHA string, commitSelected bool) ([]byte, bool, error)
}

type server struct{ opts Options }

// Table is the release verbs on projects.
func Table(opts Options) verbs.Table {
	s := &server{opts: opts}
	return verbs.Table{verbs.ProjectsResource: {
		"promote":   verbs.Post(s.promote),
		"promotion": verbs.Get(s.promotion),
		"releases":  verbs.Get(s.releases),
	}}
}

// releaseError is what a release failure is answered with.
func releaseError(err error) *verbs.Error {
	var invalid *validationError
	if errors.As(err, &invalid) {
		return verbs.BadRequest("%s", invalid.msg)
	}
	return verbs.AsError(err)
}

// productionInstanceName is "<project>-prod", the project's part shortened
// with a hash when it is long.
func productionInstanceName(p *appsv1alpha1.Project) string {
	if p == nil || strings.TrimSpace(p.Name) == "" {
		return ""
	}
	base := strings.TrimSpace(p.Name)
	if len(base) > instanceNameMaxBase {
		sum := sha256.Sum256([]byte(base))
		base = strings.TrimRight(base[:instanceNameMaxBase-9], "-") + "-" + hex.EncodeToString(sum[:4])
	}
	return base + "-prod"
}

// productionBinding is the project's production binding, or nil when it was
// never promoted.
func productionBinding(p *appsv1alpha1.Project) *appsv1alpha1.ProjectProviderBindingSpec {
	if p == nil {
		return nil
	}
	for i := range p.Spec.Environments {
		env := &p.Spec.Environments[i]
		if strings.TrimSpace(env.Name) != productionEnvironment {
			continue
		}
		for j := range env.Bindings {
			if strings.TrimSpace(env.Bindings[j].Name) == productionBindingName && env.Bindings[j].Kind != appsv1alpha1.ProjectBindingKindProviderReference {
				return &env.Bindings[j]
			}
		}
	}
	return nil
}

// upsertProductionBinding replaces the production binding (a re-promotion
// redeploys) and leaves every other environment as it is.
func upsertProductionBinding(p *appsv1alpha1.Project, binding appsv1alpha1.ProjectProviderBindingSpec) {
	for i := range p.Spec.Environments {
		env := &p.Spec.Environments[i]
		if strings.TrimSpace(env.Name) != productionEnvironment {
			continue
		}
		kept := env.Bindings[:0]
		for _, b := range env.Bindings {
			if strings.TrimSpace(b.Name) == productionBindingName && b.Kind != appsv1alpha1.ProjectBindingKindProviderReference {
				continue
			}
			kept = append(kept, b)
		}
		env.Bindings = append(kept, binding)
		return
	}
	p.Spec.Environments = append(p.Spec.Environments, appsv1alpha1.ProjectEnvironmentSpec{
		Name:      productionEnvironment,
		Mode:      appsv1alpha1.ProjectEnvironmentModeArtifact,
		Promotion: appsv1alpha1.ProjectPromotionManual,
		Bindings:  []appsv1alpha1.ProjectProviderBindingSpec{binding},
	})
}

// productionAccess is the access the production binding carries: the
// publishing policy when one is set; else what it had, public for an old
// binding that had none (the runtime served those publicly), private for a
// first deployment.
func productionAccess(p *appsv1alpha1.Project) string {
	if access, ok := bindings.PublishingAccess(p); ok {
		return access
	}
	if binding := productionBinding(p); binding != nil {
		if access, _ := bindingValues(binding)[bindings.AccessField].(string); access == bindings.AccessPublic || access == bindings.AccessPrivate {
			return access
		}
		return bindings.AccessPublic
	}
	return bindings.AccessPrivate
}

func supportsAccess(info templateinfo.Info) bool {
	properties, _ := info.ProductionSchema["properties"].(map[string]any)
	_, ok := properties[bindings.AccessField]
	return ok
}

// productionBindingFor is the production binding of a promotion: an Instance
// of the Template named "<project>-prod" with the caller's production inputs,
// each image input set to its built image, and what the platform owns over
// all of it.
func productionBindingFor(p *appsv1alpha1.Project, info templateinfo.Info, images map[string]string, values map[string]any, rolloutRevision string) (appsv1alpha1.ProjectProviderBindingSpec, error) {
	name := productionInstanceName(p)
	if name == "" {
		return appsv1alpha1.ProjectProviderBindingSpec{}, fmt.Errorf("project has no name")
	}
	merged := inputValues(info, images, values)
	if err := keepImmutableInputs(p, info, merged); err != nil {
		return appsv1alpha1.ProjectProviderBindingSpec{}, err
	}
	if supportsAccess(info) {
		merged[bindings.AccessField] = productionAccess(p)
	}
	for input, image := range images {
		merged[input] = image
	}
	merged["name"] = name
	merged["railgridMode"] = "production"
	merged[redeployRevisionField] = rolloutRevision
	if info.Addon {
		dropAddonKubeconfig(merged)
	}
	if err := validateValue(info.ProductionSchema, merged, "production settings"); err != nil {
		return appsv1alpha1.ProjectProviderBindingSpec{}, &validationError{err.Error()}
	}
	raw, err := json.Marshal(merged)
	if err != nil {
		return appsv1alpha1.ProjectProviderBindingSpec{}, err
	}
	return appsv1alpha1.ProjectProviderBindingSpec{
		Name:     productionBindingName,
		Provider: bindings.DevelopmentProvider,
		Kind:     appsv1alpha1.ProjectBindingKindProviderResource,
		ResourceRef: &appsv1alpha1.ProjectProviderResourceReference{
			Name: name, APIVersion: templateinfo.InstanceAPIVersion, Kind: templateinfo.InstanceKind, Resource: templateinfo.InstanceResource,
		},
		Values: runtime.RawExtension{Raw: raw},
	}, nil
}

// PromoteRequest is the promotion form: the production inputs, and
// optionally a release to promote (its commit and the releaseID releases
// gave it). AcknowledgeRollback is the person's acceptance of what promoting
// an add-on's older release does (addonRollbackNote): without it, that
// promotion is refused.
type PromoteRequest struct {
	Values              map[string]any `json:"values,omitempty"`
	CommitSHA           *string        `json:"commitSHA,omitempty"`
	ReleaseID           *string        `json:"releaseID,omitempty"`
	AcknowledgeRollback bool           `json:"acknowledgeRollback,omitempty"`
}

// PromoteResponse is the rollout the promotion started.
type PromoteResponse struct {
	Environment     string           `json:"environment"`
	Instance        string           `json:"instance"`
	RolloutRevision string           `json:"rolloutRevision"`
	CommitSHA       string           `json:"commitSHA,omitempty"`
	ReleaseID       string           `json:"releaseID,omitempty"`
	Components      []BuildComponent `json:"components,omitempty"`
	// Addon is the production add-on of an add-on project, as the
	// promotion left it; the reconciler takes it from there.
	Addon *AddonPromotion `json:"addon,omitempty"`
}

func (s *server) promote(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	var req PromoteRequest
	if verr := verbs.DecodeInput(w, r, 0, &req); verr != nil {
		verbs.WriteError(w, r, call, verr)
		return
	}
	p, err := call.Project(r.Context())
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	resp, err := s.promoteProject(r.Context(), call, p, req)
	if err != nil {
		verbs.WriteError(w, r, call, releaseError(err))
		return
	}
	verbs.WriteResult(w, r, call, resp)
}

// promoteProject writes the production binding of the release the request
// names, or of the current commit, once every component of it is built.
//
// The Project is written under the version read: two promotions at once
// cannot both land.
func (s *server) promoteProject(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project, req PromoteRequest) (PromoteResponse, error) {
	c := call.Workspace.Client
	commitSelected, releaseIDGiven := req.CommitSHA != nil, req.ReleaseID != nil
	if commitSelected && !releaseIDGiven {
		return PromoteResponse{}, &validationError{"releaseID is required when selecting a commit; refresh release history and retry"}
	}
	if releaseIDGiven && !commitSelected {
		return PromoteResponse{}, &validationError{"releaseID requires commitSHA"}
	}
	if p.Spec.Template == nil || strings.TrimSpace(p.Spec.Template.Name) == "" {
		return PromoteResponse{}, &validationError{"project has no template to promote; select a template and build first"}
	}
	info, err := templateinfo.Read(ctx, c, p.Spec.Template.Name)
	if err != nil {
		return PromoteResponse{}, err
	}
	// An add-on's promoter is checked first, before anything is read or
	// written for the release: one who may not ask for an add-on here may
	// not run one with the authority of the person who did.
	var callers dynamic.Interface
	if info.Addon {
		if callers, err = s.mayPromoteAddon(ctx, call); err != nil {
			return PromoteResponse{}, err
		}
	}
	// The images were built from git: promoting over uncommitted changes in
	// this project's closure (on either Project or shared SourceWorkspace
	// status) would run production on code nobody is looking at any more.
	// Sibling monorepo projects' uncommitted edits outside this closure do not block.
	if !commitSelected {
		closure := projectClosureOf(p)
		dirtySet := map[string]struct{}{}
		if p.Status.Workspace != nil {
			for _, up := range p.Status.Workspace.UncommittedPaths {
				if workspace.MatchesClosure(up, closure) {
					dirtySet[up] = struct{}{}
				}
			}
		}
		if _, sw, ok := sourceWorkspaceScope(ctx, c, call.Cluster, p); ok && sw != nil {
			for _, up := range sw.Status.UncommittedPaths {
				if workspace.MatchesClosure(up, closure) {
					dirtySet[up] = struct{}{}
				}
			}
		}
		if dirty := len(dirtySet); dirty > 0 {
			return PromoteResponse{}, &validationError{fmt.Sprintf(
				"the workspace has %d uncommitted file(s); commit them (or wait for the automatic sync) and rebuild before promoting", dirty)}
		}
	}

	var check BuildCheck
	if commitSelected {
		selected := strings.ToLower(strings.TrimSpace(*req.CommitSHA))
		if err := commitForSHAWithHistory(ctx, c, call.Cluster, s.opts.History, p, selected); err != nil {
			return PromoteResponse{}, err
		}
		check, err = checkBuildAtCommit(ctx, c, p, selected)
	} else {
		check, err = CheckBuildWithHistory(ctx, c, call.Cluster, s.opts.History, p)
	}
	if err != nil {
		return PromoteResponse{}, err
	}
	if check.Status != "built" {
		return PromoteResponse{}, &validationError{"project is not ready to promote: " + check.Note}
	}
	images := make(map[string]string, len(check.Components))
	for _, comp := range check.Components {
		if comp.ImageInput != "" && comp.Image != "" {
			images[comp.ImageInput] = comp.Image
		}
	}
	if len(images) == 0 {
		return PromoteResponse{}, &validationError{"no built component images recorded for this project"}
	}
	releaseID := ReleaseIDForProject(repositoryRef(p), p.Name, projectPathOf(p), check.CommitSHA, check.Components)
	if releaseIDGiven && (releaseID == "" || strings.TrimSpace(*req.ReleaseID) != releaseID) {
		return PromoteResponse{}, &validationError{"release evidence is stale or does not match the current immutable package digests; refresh release history and retry"}
	}

	if info.Addon && commitSelected && !req.AcknowledgeRollback {
		rollback, err := isRollback(ctx, c, call.Cluster, s.opts.History, p, check.CommitSHA)
		if err != nil {
			return PromoteResponse{}, err
		}
		if rollback {
			return PromoteResponse{}, &validationError{addonRollbackNote + " Promote it again with acknowledgeRollback to go ahead."}
		}
	}

	rolloutRevision := uuid.NewString()
	binding, err := productionBindingFor(p, info, images, promotionValues(p, req.Values), rolloutRevision)
	if err != nil {
		return PromoteResponse{}, err
	}
	embedSpec, err := s.resolveEmbedSpec(ctx, call, p, check.CommitSHA, commitSelected)
	if err != nil {
		return PromoteResponse{}, err
	}
	// The production add-on, asked for as the caller and recorded on the
	// project, before the binding that waits for it is written.
	if info.Addon {
		if err := ensureProductionAddon(ctx, call, callers, p); err != nil {
			return PromoteResponse{}, err
		}
	}
	// The images are in the Connection's registry, private by default: a
	// release production cannot pull is not promoted. The credential is
	// minted here, where kcp authorized the caller's promote; the reconciler
	// only renews it, from the Secret's own record. A mint whose Project
	// update below fails is pruned by the reconciler: no binding names it.
	pullSecret, err := ensurePullSecret(ctx, call, p)
	if err != nil {
		return PromoteResponse{}, fmt.Errorf("could not set up the registry pull credential for this project's images from connection %q, so production could not pull them; check that the connection is healthy, then promote again: %w",
			strings.TrimSpace(p.Spec.Repository.ConnectionRef), err)
	}
	if pullSecret != "" {
		binding.ImagePullSecretRef = &appsv1alpha1.LocalSecretReference{Name: pullSecret}
	}
	next := p.DeepCopy()
	next.Spec.Embed = embedSpec
	upsertProductionBinding(next, binding)
	if err := c.Update(ctx, next); err != nil {
		return PromoteResponse{}, err
	}
	resp := PromoteResponse{
		Environment:     productionEnvironment,
		Instance:        productionInstanceName(p),
		RolloutRevision: rolloutRevision,
		CommitSHA:       check.CommitSHA,
		ReleaseID:       releaseID,
		Components:      check.Components,
	}
	if info.Addon {
		resp.Addon = addonPromotionView(next, info)
		resp.Addon.MayPromote = true
	}
	return resp, nil
}

// ensurePullSecret mints a pull credential for the project's Connection
// through the code add-on and records it in the add-on's own Secret, named
// for the production Instance, which the Project reconciler hands to
// infrastructure and renews. "" when the project has no Connection: its
// images are public. A Secret of that name this Project incarnation does not
// own is never written.
func ensurePullSecret(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project) (string, error) {
	if p.Spec.Repository == nil || strings.TrimSpace(p.Spec.Repository.ConnectionRef) == "" {
		return "", nil
	}
	c := call.Workspace.Client
	connectionRef := strings.TrimSpace(p.Spec.Repository.ConnectionRef)
	connection := &unstructured.Unstructured{}
	connection.SetAPIVersion(codev1alpha1.SchemeGroupVersion.String())
	connection.SetKind("Connection")
	if err := c.Get(ctx, client.ObjectKey{Name: connectionRef}, connection); err != nil {
		return "", fmt.Errorf("reading connection %q: %w", connectionRef, err)
	}
	name := pullcredential.SourceSecretName(productionInstanceName(p))
	existing := &unstructured.Unstructured{}
	existing.SetAPIVersion("v1")
	existing.SetKind("Secret")
	err := c.Get(ctx, client.ObjectKey{Namespace: pullcredential.Namespace, Name: name}, existing)
	switch {
	case apierrors.IsNotFound(err):
		existing = nil
	case err != nil:
		return "", fmt.Errorf("reading the pull credential Secret: %w", err)
	case !pullcredential.OwnedBy(existing, p.UID):
		return "", fmt.Errorf("secret %s/%s exists and is not this project's pull credential", pullcredential.Namespace, name)
	}
	token, err := pullcredential.Mint(ctx, call.Workspace.Config, connectionRef, string(connection.GetUID()))
	if err != nil {
		return "", err
	}
	desired, err := pullcredential.SourceSecret(pullcredential.Source{
		Name: name, Connection: connectionRef, ConnectionUID: string(connection.GetUID()), Owner: bindings.OwnerRef(p),
	}, token)
	if err != nil {
		return "", err
	}
	if existing == nil {
		if err := c.Create(ctx, desired); err != nil {
			return "", fmt.Errorf("storing the pull credential: %w", err)
		}
		return name, nil
	}
	desired.SetResourceVersion(existing.GetResourceVersion())
	if err := c.Update(ctx, desired); err != nil {
		return "", fmt.Errorf("storing the pull credential: %w", err)
	}
	return name, nil
}

// PromotionResponse is whether the project may be promoted, what with, and
// what production runs now.
type PromotionResponse struct {
	Template                  string                                     `json:"template,omitempty"`
	Instance                  string                                     `json:"instance,omitempty"`
	ProductionSchema          map[string]any                             `json:"productionSchema,omitempty"`
	ImmutableProductionInputs []string                                   `json:"immutableProductionInputs,omitempty"`
	ProductionValues          map[string]any                             `json:"productionValues,omitempty"`
	RequestedRolloutRevision  string                                     `json:"requestedRolloutRevision,omitempty"`
	ObservedRolloutRevision   string                                     `json:"observedRolloutRevision,omitempty"`
	Promotable                bool                                       `json:"promotable"`
	Build                     BuildCheck                                 `json:"build"`
	Production                *appsv1alpha1.ProjectProviderBindingStatus `json:"production,omitempty"`
	// Addon is set for a project of an add-on Template: its production
	// add-on and where its promotion is.
	Addon *AddonPromotion `json:"addon,omitempty"`
}

func (s *server) promotion(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	ctx := r.Context()
	c := call.Workspace.Client
	p, err := call.Project(ctx)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	check, err := CheckBuildWithHistory(ctx, c, call.Cluster, s.opts.History, p)
	if err != nil {
		verbs.WriteError(w, r, call, releaseError(err))
		return
	}
	template := ""
	if p.Spec.Template != nil {
		template = strings.TrimSpace(p.Spec.Template.Name)
	}
	resp := PromotionResponse{Template: template, Instance: productionInstanceName(p), Promotable: check.Status == "built", Build: check}
	if template != "" {
		info, err := templateinfo.Read(ctx, c, template)
		if err != nil {
			verbs.WriteError(w, r, call, releaseError(err))
			return
		}
		resp.ProductionSchema = info.ProductionSchema
		resp.ImmutableProductionInputs = immutableInputPaths(info)
		if info.Addon {
			resp.Addon = addonPromotionView(p, info)
			if _, err := s.mayPromoteAddon(ctx, call); err != nil {
				resp.Addon.Refusal = verbs.AsError(err).Message
			} else {
				resp.Addon.MayPromote = true
			}
		}
	}
	// The CI run explains missing images and never overrides them. The
	// reconciler asks for it and mirrors it; this only reads.
	resp.Build.Run, resp.Build.RunError = observedRun(p, check.CommitSHA)
	if prod := productionBinding(p); prod != nil {
		resp.ProductionValues = bindingValues(prod)
		resp.RequestedRolloutRevision, _ = resp.ProductionValues[redeployRevisionField].(string)
		resp.RequestedRolloutRevision = strings.TrimSpace(resp.RequestedRolloutRevision)
		status, instance, err := readProduction(ctx, c, p, *prod)
		if err != nil && !apierrors.IsNotFound(err) {
			verbs.WriteError(w, r, call, verbs.AsError(fmt.Errorf("reading production rollout status: %w", err)))
			return
		}
		resp.ObservedRolloutRevision = observedRolloutRevision(instance)
		if resp.ObservedRolloutRevision != "" {
			// The rollout's own phase: the generic one can fold a graph's
			// Ready=False into Failed while it still converges.
			if phase, _, _ := unstructured.NestedString(instance.Object, "status", "observedRolloutPhase"); phase == "Ready" || phase == "Failed" {
				status.Phase = phase
			}
		}
		resp.Production = &status
	}
	verbs.WriteResult(w, r, call, resp)
}

// Production is the status of the project's production environment, read
// off its Instance, or nil when it was never promoted.
func Production(ctx context.Context, reader client.Reader, p *appsv1alpha1.Project) (*appsv1alpha1.ProjectProviderBindingStatus, error) {
	prod := productionBinding(p)
	if prod == nil {
		return nil, nil
	}
	status, _, err := readProduction(ctx, reader, p, *prod)
	if err != nil && !apierrors.IsNotFound(err) {
		return nil, err
	}
	return &status, nil
}

// readProduction is the production binding's status and its Instance.
func readProduction(ctx context.Context, reader client.Reader, p *appsv1alpha1.Project, binding appsv1alpha1.ProjectProviderBindingSpec) (appsv1alpha1.ProjectProviderBindingStatus, *unstructured.Unstructured, error) {
	desired, _, err := bindings.Desired(p, binding)
	if err != nil {
		return bindings.InvalidStatus(binding, err), nil, nil
	}
	instance := &unstructured.Unstructured{}
	instance.SetGroupVersionKind(desired.GroupVersionKind())
	if err := reader.Get(ctx, client.ObjectKey{Name: desired.GetName()}, instance); err != nil {
		return bindings.StatusOf(binding, nil), nil, err
	}
	return bindings.StatusOf(binding, instance), instance, nil
}

// observedRolloutRevision is the rollout the Instance has reconciled, or ""
// while it has not.
func observedRolloutRevision(instance *unstructured.Unstructured) string {
	if instance == nil {
		return ""
	}
	if generation := instance.GetGeneration(); generation > 0 {
		observed, found, err := unstructured.NestedInt64(instance.Object, "status", "observedGeneration")
		if err != nil || (found && observed != generation) || (!found && instance.GetKind() == templateinfo.InstanceKind) {
			return ""
		}
	}
	revision, _, _ := unstructured.NestedString(instance.Object, "spec", "values", redeployRevisionField)
	if observed, found, err := unstructured.NestedString(instance.Object, "status", "observedRolloutRevision"); err != nil || (found && observed != revision) {
		return ""
	}
	return strings.TrimSpace(revision)
}

// Release is one commit as a release: its images, whether it can be
// deployed, and whether production runs it.
type Release struct {
	Name        string     `json:"name,omitempty"`
	Phase       string     `json:"phase,omitempty"`
	Branch      string     `json:"branch,omitempty"`
	CommitSHA   string     `json:"commitSHA,omitempty"`
	CommitURL   string     `json:"commitURL,omitempty"`
	Message     string     `json:"message,omitempty"`
	CreatedAt   *time.Time `json:"createdAt,omitempty"`
	CompletedAt *time.Time `json:"completedAt,omitempty"`
	ReleaseID   string     `json:"releaseID,omitempty"`
	Deployable  bool       `json:"deployable"`
	Live        bool       `json:"live"`
	// OlderThanLive is a release listed after the one production runs:
	// promoting it rolls production back.
	OlderThanLive bool             `json:"olderThanLive,omitempty"`
	Missing       []string         `json:"missing"`
	Components    []BuildComponent `json:"components"`
}

// ReleasesResponse is the project's releases, newest first.
type ReleasesResponse struct {
	Items []Release `json:"items"`
}

func (s *server) releases(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	p, err := call.Project(r.Context())
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	resp, err := projectReleasesWithHistory(r.Context(), call.Workspace.Client, call.Cluster, s.opts.History, p)
	if err != nil {
		verbs.WriteError(w, r, call, releaseError(err))
		return
	}
	verbs.WriteResult(w, r, call, resp)
}

// projectReleases is read from the project's RepositoryCommits and the
// Package mirror; nothing a caller sent takes part.
func projectReleases(ctx context.Context, reader client.Reader, p *appsv1alpha1.Project) (ReleasesResponse, error) {
	return projectReleasesWithHistory(ctx, reader, "", nil, p)
}

func projectReleasesWithHistory(ctx context.Context, reader client.Reader, cluster string, history workspace.HistoryReader, p *appsv1alpha1.Project) (ReleasesResponse, error) {
	resp := ReleasesResponse{Items: []Release{}}
	repository := repositoryRef(p)
	if repository == "" {
		return resp, nil
	}
	closure := projectClosureOf(p)
	branch := projectBranch(p)

	var releases []Release
	usedHistory := false
	if history != nil {
		if swScope, sw, ok := sourceWorkspaceScope(ctx, reader, cluster, p); ok {
			if ref := publishedHistoryRef(sw); ref != "" {
				gitCommits, err := history.Log(ctx, swScope, workspace.LogOptions{
					Ref:          ref,
					ClosurePaths: closurePatterns(closure),
					Limit:        maxReleases,
				})
				if err == nil && len(gitCommits) > 0 {
					usedHistory = true
					if branch == "" && sw != nil {
						branch = strings.TrimSpace(sw.Spec.Branch)
					}
					for _, gc := range gitCommits {
						sha := strings.ToLower(strings.TrimSpace(gc.SHA))
						if !isFullCommitSHA(sha) {
							continue
						}
						rel := Release{
							Name:      gc.ShortSHA,
							Phase:     "Succeeded",
							Branch:    branch,
							CommitSHA: sha,
							Message:   strings.TrimSpace(gc.Subject),
						}
						if !gc.AuthoredAt.IsZero() {
							created := gc.AuthoredAt.UTC()
							rel.CreatedAt = &created
							completed := created
							rel.CompletedAt = &completed
						}
						releases = append(releases, rel)
					}
				}
			}
		}
	}

	var components []buildComponent
	if p.Spec.Template != nil && strings.TrimSpace(p.Spec.Template.Name) != "" {
		info, err := templateinfo.Read(ctx, reader, p.Spec.Template.Name)
		if err != nil {
			return ReleasesResponse{}, err
		}
		components = buildComponents(info)
	}
	if !usedHistory {
		all, err := buildrun.ListCommitsForClosure(ctx, reader, repository, branch, closure)
		if err != nil {
			return ReleasesResponse{}, err
		}
		// A release is a completed commit with a full object ID; nothing else is
		// offered.
		commits := all[:0]
		for i := range all {
			if buildrun.CommitPhase(&all[i]) == "Succeeded" && isFullCommitSHA(buildrun.CommitSHA(&all[i])) {
				commits = append(commits, all[i])
			}
		}
		if len(commits) > maxReleases {
			commits = commits[:maxReleases]
		}
		releases = make([]Release, 0, len(commits))
		for i := range commits {
			releases = append(releases, releaseOf(&commits[i], components))
		}
	} else {
		if len(releases) > maxReleases {
			releases = releases[:maxReleases]
		}
		for i := range releases {
			releases[i].Components, releases[i].Missing = releaseComponents(components, nil)
		}
	}

	var packages []unstructured.Unstructured
	if len(components) > 0 {
		var err error
		if packages, err = listPackages(ctx, reader, repository); err != nil {
			return ReleasesResponse{}, err
		}
	}
	for i := range releases {
		release := releases[i]
		if len(components) > 0 {
			strict := isSubpathProject(p) || (p != nil && p.Spec.Repository != nil && strings.TrimSpace(p.Spec.Repository.PackagePrefix) != "")
			images := imagesFromPackagesWithPrefix(packages, repository, packagePrefixFor(p), strict, components, release.CommitSHA)
			release.Components, release.Missing = releaseComponents(components, images)
			release.Deployable = len(release.Missing) == 0
			if release.Deployable {
				release.ReleaseID = ReleaseIDForProject(repository, p.Name, projectPathOf(p), release.CommitSHA, release.Components)
			}
			release.Live = release.Deployable && runsInProduction(p, release.Components)
		}
		resp.Items = append(resp.Items, release)
	}
	live := false
	for i := range resp.Items {
		resp.Items[i].OlderThanLive = live && resp.Items[i].Deployable
		live = live || resp.Items[i].Live
	}
	return resp, nil
}

func safeCommitURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return ""
	}
	return raw
}

func releaseOf(commit *unstructured.Unstructured, components []buildComponent) Release {
	release := Release{Name: commit.GetName(), Phase: buildrun.CommitPhase(commit), CommitSHA: strings.ToLower(strings.TrimSpace(buildrun.CommitSHA(commit)))}
	release.Branch, _, _ = unstructured.NestedString(commit.Object, "status", "branch")
	release.CommitURL, _, _ = unstructured.NestedString(commit.Object, "status", "commitURL")
	release.Message, _, _ = unstructured.NestedString(commit.Object, "spec", "message")
	release.Branch, release.CommitURL, release.Message = strings.TrimSpace(release.Branch), safeCommitURL(release.CommitURL), strings.TrimSpace(release.Message)
	if created := commit.GetCreationTimestamp().Time; !created.IsZero() {
		created = created.UTC()
		release.CreatedAt = &created
	}
	if completed, _, _ := unstructured.NestedString(commit.Object, "status", "completedAt"); completed != "" {
		if t, err := time.Parse(time.RFC3339, completed); err == nil {
			release.CompletedAt = &t
		}
	}
	release.Components, release.Missing = releaseComponents(components, nil)
	return release
}

// runsInProduction reports whether the production binding runs exactly these
// images.
func runsInProduction(p *appsv1alpha1.Project, components []BuildComponent) bool {
	values := bindingValues(productionBinding(p))
	if values == nil || len(components) == 0 {
		return false
	}
	for _, comp := range components {
		current, ok := values[comp.ImageInput].(string)
		if !comp.Built || strings.TrimSpace(comp.ImageInput) == "" || !ok || strings.TrimSpace(current) != strings.TrimSpace(comp.Image) {
			return false
		}
	}
	return true
}

type releaseEvidence struct {
	RepositoryRef string                     `json:"repositoryRef"`
	Project       string                     `json:"project,omitempty"`
	Path          string                     `json:"path,omitempty"`
	CommitSHA     string                     `json:"commitSHA"`
	Components    []releaseEvidenceComponent `json:"components"`
}

type releaseEvidenceComponent struct {
	Name       string `json:"name"`
	ImageInput string `json:"imageInput"`
	Image      string `json:"image"`
	Digest     string `json:"digest"`
}

// ReleaseID is the content identity of a complete root-project release:
// repository, commit and every component's image and digest.
func ReleaseID(repository, commit string, components []BuildComponent) string {
	return ReleaseIDForProject(repository, "", ".", commit, components)
}

// ReleaseIDForProject is the content identity of a complete release, including
// project and path identity when projectPath is a subdirectory ("." omits them
// for backward compatibility with existing root-project release IDs).
func ReleaseIDForProject(repository, projectName, projectPath, commit string, components []BuildComponent) string {
	repository, commit = strings.TrimSpace(repository), strings.ToLower(strings.TrimSpace(commit))
	if repository == "" || !isFullCommitSHA(commit) || len(components) == 0 {
		return ""
	}
	evidence := make([]releaseEvidenceComponent, 0, len(components))
	for _, comp := range components {
		if !comp.Built || strings.TrimSpace(comp.Name) == "" || strings.TrimSpace(comp.ImageInput) == "" || strings.TrimSpace(comp.Image) == "" || strings.TrimSpace(comp.Digest) == "" {
			return ""
		}
		evidence = append(evidence, releaseEvidenceComponent{
			Name: strings.TrimSpace(comp.Name), ImageInput: strings.TrimSpace(comp.ImageInput),
			Image: strings.TrimSpace(comp.Image), Digest: strings.TrimSpace(comp.Digest),
		})
	}
	sort.Slice(evidence, func(i, j int) bool {
		if evidence[i].Name != evidence[j].Name {
			return evidence[i].Name < evidence[j].Name
		}
		if evidence[i].ImageInput != evidence[j].ImageInput {
			return evidence[i].ImageInput < evidence[j].ImageInput
		}
		return evidence[i].Image < evidence[j].Image
	})
	normPath, err := workspace.NormalizeRepoPath(projectPath)
	if err != nil || normPath == "" {
		normPath = "."
	}
	ev := releaseEvidence{RepositoryRef: repository, CommitSHA: commit, Components: evidence}
	if normPath != "." {
		ev.Project = strings.TrimSpace(projectName)
		ev.Path = normPath
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// commitForSHAWithHistory verifies sha is a successful commit for p's closure,
// preferring git-backed HistoryReader when available and falling back to
// RepositoryCommit CRs only when git history is unavailable or unborn.
func commitForSHAWithHistory(ctx context.Context, reader client.Reader, cluster string, history workspace.HistoryReader, p *appsv1alpha1.Project, sha string) error {
	repository := repositoryRef(p)
	sha = strings.ToLower(strings.TrimSpace(sha))
	switch {
	case repository == "":
		return &validationError{"project has no Code repository"}
	case sha == "":
		return &validationError{"commitSHA is required"}
	case !isFullCommitSHA(sha):
		return &validationError{"commitSHA must be a full 40- or 64-character hexadecimal Git object ID"}
	}
	closure := projectClosureOf(p)
	if history != nil {
		if swScope, sw, ok := sourceWorkspaceScope(ctx, reader, cluster, p); ok {
			if ref := publishedHistoryRef(sw); ref != "" {
				gitCommits, err := history.Log(ctx, swScope, workspace.LogOptions{
					Ref:          ref,
					ClosurePaths: closurePatterns(closure),
					Limit:        200,
				})
				if err == nil && len(gitCommits) > 0 {
					for _, gc := range gitCommits {
						if strings.EqualFold(strings.TrimSpace(gc.SHA), sha) {
							return nil
						}
					}
					if len(gitCommits) < 200 {
						// Check if sha exists in the local object DB; if absent (shallow --depth=50),
						// fall through to RepositoryCommit verification.
						if _, listErr := history.ListTreeAtCommit(ctx, swScope, sha, "."); listErr == nil {
							return &validationError{fmt.Sprintf("commit %q is not a successful commit for this project's repository", sha)}
						}
					}
				}
			}
		}
	}
	_, err := commitForSHA(ctx, reader, repository, projectBranch(p), closure, sha)
	return err
}

// commitForSHA is the project's Succeeded RepositoryCommit of sha touching
// closure on branch, searched over the whole history.
func commitForSHA(ctx context.Context, reader client.Reader, repository, branch string, closure workspace.ClosureSpec, sha string) (*unstructured.Unstructured, error) {
	switch {
	case strings.TrimSpace(repository) == "":
		return nil, &validationError{"project has no Code repository"}
	case sha == "":
		return nil, &validationError{"commitSHA is required"}
	case !isFullCommitSHA(sha):
		return nil, &validationError{"commitSHA must be a full 40- or 64-character hexadecimal Git object ID"}
	}
	commits, err := buildrun.ListCommitsForClosure(ctx, reader, repository, branch, closure)
	if err != nil {
		return nil, err
	}
	for i := range commits {
		if buildrun.CommitPhase(&commits[i]) == "Succeeded" && strings.EqualFold(buildrun.CommitSHA(&commits[i]), sha) {
			return &commits[i], nil
		}
	}
	return nil, &validationError{fmt.Sprintf("commit %q is not a successful commit for this project's repository", sha)}
}

func isFullCommitSHA(value string) bool {
	value = strings.TrimSpace(value)
	if len(value) != 40 && len(value) != 64 {
		return false
	}
	for _, char := range value {
		switch {
		case char >= '0' && char <= '9', char >= 'a' && char <= 'f', char >= 'A' && char <= 'F':
		default:
			return false
		}
	}
	return true
}

type manifestReadResult struct {
	raw              []byte
	found            bool
	preserveExisting bool
}

func (s *server) resolveEmbedSpec(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project, commitSHA string, commitSelected bool) (*appsv1alpha1.ProjectEmbedSpec, error) {
	res, err := s.readEmbedManifest(ctx, call, p, commitSHA, commitSelected)
	if err != nil {
		return nil, err
	}
	if res.preserveExisting {
		return p.Spec.Embed.DeepCopy(), nil
	}
	if !res.found {
		return nil, nil
	}
	manifest, digest, err := embedmanifest.Parse(res.raw)
	if err != nil {
		return nil, &validationError{fmt.Sprintf("invalid %s: %v", embedmanifest.FileName, err)}
	}
	spec, err := embedmanifest.ToProjectEmbedSpec(manifest, digest)
	if err != nil {
		return nil, fmt.Errorf("convert %s: %w", embedmanifest.FileName, err)
	}
	return spec, nil
}

// embedManifestPath returns "<path>/railgrid-embed.json" for subpath
// Projects, or "railgrid-embed.json" for root Projects.
func embedManifestPath(p *appsv1alpha1.Project) string {
	sub := projectPathOf(p)
	if sub == "." {
		return embedmanifest.FileName
	}
	return path.Join(sub, embedmanifest.FileName)
}

func (s *server) readEmbedManifest(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project, commitSHA string, commitSelected bool) (manifestReadResult, error) {
	manifestPath := embedManifestPath(p)
	if s.opts.ReadManifest != nil {
		raw, found, err := s.opts.ReadManifest(ctx, call, p, commitSHA, commitSelected)
		return manifestReadResult{raw: raw, found: found}, err
	}
	if repositoryRef(p) != "" && strings.TrimSpace(commitSHA) != "" && call.Workspace.Config != nil {
		return checkoutManifest(ctx, call, p, commitSHA)
	}
	if s.opts.Files != nil {
		scope := bindings.ResolveProjectScope(ctx, call.Workspace.Client, call.Cluster, p)
		raw, err := s.opts.Files.ReadFileBytes(ctx, scope, manifestPath, embedmanifest.MaxBytes+1)
		switch {
		case err == nil:
			return manifestReadResult{raw: raw, found: true}, nil
		case errors.Is(err, os.ErrNotExist), errors.Is(err, workspace.ErrSourceTreeUnavailable):
			return manifestReadResult{}, nil
		default:
			var tooLarge *workspace.FileTooLargeError
			if errors.As(err, &tooLarge) {
				return manifestReadResult{}, &validationError{fmt.Sprintf("invalid %s: manifest exceeds %d bytes", embedmanifest.FileName, embedmanifest.MaxBytes)}
			}
			return manifestReadResult{}, fmt.Errorf("reading %s from workspace: %w", manifestPath, err)
		}
	}
	return manifestReadResult{}, nil
}

func checkoutManifest(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project, commitSHA string) (manifestReadResult, error) {
	repoRef := repositoryRef(p)
	if repoRef == "" || call.Workspace.Config == nil || strings.TrimSpace(commitSHA) == "" {
		return manifestReadResult{}, nil
	}
	manifestPath := embedManifestPath(p)
	logger := klog.FromContext(ctx).WithValues("cluster", call.Cluster, "project", p.Name, "repository", repoRef, "commit", commitSHA, "path", manifestPath)
	repo := &unstructured.Unstructured{}
	repo.SetGroupVersionKind(codev1alpha1.SchemeGroupVersion.WithKind("Repository"))
	if err := call.Workspace.Client.Get(ctx, client.ObjectKey{Name: repoRef}, repo); err != nil {
		if apierrors.IsNotFound(err) {
			return manifestReadResult{}, nil
		}
		logger.Error(err, "failed to read Code repository while checking embed manifest; preserving existing Spec.Embed")
		return manifestReadResult{preserveExisting: true}, nil
	}
	repoUID := strings.TrimSpace(string(repo.GetUID()))
	if repoUID == "" {
		return manifestReadResult{}, nil
	}
	out, err := call.CheckoutRepository(ctx, codecommit.CheckoutRequest{
		Cluster:       call.Cluster,
		RepositoryRef: repoRef,
		RepositoryUID: repoUID,
		Ref:           commitSHA,
		Paths:         []string{manifestPath},
	})
	if err != nil {
		logger.Error(err, "failed to checkout embed manifest; preserving existing Spec.Embed")
		return manifestReadResult{preserveExisting: true}, nil
	}
	for _, f := range out.Files {
		if f.Path != manifestPath {
			continue
		}
		data, err := codecommit.DecodeContent(f.Content, f.Encoding)
		if err != nil {
			return manifestReadResult{}, &validationError{fmt.Sprintf("invalid %s: %v", embedmanifest.FileName, err)}
		}
		if len(data) > embedmanifest.MaxBytes {
			return manifestReadResult{}, &validationError{fmt.Sprintf("invalid %s: manifest exceeds %d bytes", embedmanifest.FileName, embedmanifest.MaxBytes)}
		}
		return manifestReadResult{raw: data, found: true}, nil
	}
	for _, entry := range out.Skipped {
		if strings.HasPrefix(entry, manifestPath+" ") {
			if strings.Contains(entry, "(file too large)") {
				return manifestReadResult{}, &validationError{fmt.Sprintf("invalid %s: manifest exceeds %d bytes", embedmanifest.FileName, embedmanifest.MaxBytes)}
			}
			if strings.Contains(entry, "(binary)") {
				return manifestReadResult{}, &validationError{fmt.Sprintf("invalid %s: manifest must be UTF-8 JSON", embedmanifest.FileName)}
			}
			logger.Info("embed manifest skipped during checkout; preserving existing Spec.Embed", "skipped", entry)
			return manifestReadResult{preserveExisting: true}, nil
		}
		if strings.HasPrefix(entry, "(tree truncated") {
			logger.Info("checkout tree was truncated before finding embed manifest; preserving existing Spec.Embed", "skipped", entry)
			return manifestReadResult{preserveExisting: true}, nil
		}
	}
	return manifestReadResult{}, nil
}
