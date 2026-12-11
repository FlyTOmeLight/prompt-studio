package prompt

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"unicode/utf8"

	"github.com/FlyTOmeLight/artifact-go/sdk/go/artifactv1"
	"github.com/FlyTOmeLight/prompt-studio/pkg/promptspec"
	serrors "github.com/FlyTOmeLight/server-go/errors"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/FlyTOmeLight/prompt-studio/internal/table"
	"github.com/FlyTOmeLight/prompt-studio/sdk/go/promptv1"
)

type publicationAnnotations struct {
	RequestKey  string `json:"requestKey"`
	Fingerprint string `json:"requestFingerprint"`
}

func (r *request) versionView(v *artifactv1.VersionResponse) (promptv1.ProjectVersion, error) {
	out := promptv1.ProjectVersion{
		AssetID:     r.asset.ID.String(),
		Kind:        r.asset.Kind,
		VersionID:   v.ID,
		Number:      v.Sequence,
		VersionURI:  v.VersionURI,
		CreatedBy:   v.CreatedBy,
		PublishedAt: v.PublishedAt,
	}
	uri, err := promptspec.ParseArtifactURI(v.VersionURI)
	if err != nil || uri.TenantID != r.identity.TenantID || uri.ProjectID != r.identity.ProjectID ||
		uri.ArtifactType != artifactType(r.asset.Kind) || uri.ArtifactID != r.asset.ArtifactID ||
		uri.VersionID != v.ID || v.ID == "" || v.ArtifactID != r.asset.ArtifactID || v.Sequence < 1 ||
		v.State != artifactv1.VersionReady {
		return out, failure(
			503,
			promptv1.CodeArtifactStoreUnavailable,
			"Artifact Store returned an invalid version",
		)
	}
	if r.asset.Kind == promptv1.AssetKindPrompt {
		var payload promptspec.PromptVersionPayload
		if err := json.Unmarshal(
			v.Payload,
			&payload,
		); err == nil && payload.SchemaVersion == promptspec.PromptSchemaVersion &&
			r.asset.PromptType != nil && payload.PromptType == *r.asset.PromptType &&
			payload.TemplateSyntax == promptspec.TemplateSyntax &&
			payload.ContentDigest != "" {
			out.PromptPayload = &payload
			return out, nil
		}
	} else {
		var payload promptspec.SnippetVersionPayload
		if err := json.Unmarshal(
			v.Payload,
			&payload,
		); err == nil &&
			payload.SchemaVersion == promptspec.SnippetSchemaVersion &&
			payload.ContentDigest != "" {
			out.SnippetPayload = &payload
			return out, nil
		}
	}
	return out, failure(
		503,
		promptv1.CodeArtifactStoreUnavailable,
		"Artifact Store returned invalid version content",
	)
}

func (s *Service) versionByNumber(r *request, number int64) (*artifactv1.VersionResponse, error) {
	if number < 1 {
		return nil, invalid("versionNumber must be positive")
	}
	result, err := s.artifact.ListVersions(r.ctx, r.identity, &artifactv1.ListVersionsRequest{
		ArtifactPath: r.path(),
		PageQuery:    artifactv1.PageQuery{Limit: 1},
		Number:       strconv.FormatInt(number, 10),
	})
	if err != nil {
		return nil, artifactError(err)
	}
	if len(result.Items) == 0 {
		return nil, notFound("Version")
	}
	v := &result.Items[0]
	if v.Sequence != number || v.ArtifactID != r.asset.ArtifactID || v.State != artifactv1.VersionReady {
		return nil, failure(
			503,
			promptv1.CodeArtifactStoreUnavailable,
			"Artifact Store returned an invalid version",
		)
	}
	return v, nil
}

func (s *Service) versionByID(r *request, id string) (*artifactv1.VersionResponse, error) {
	v, err := s.artifact.GetVersion(r.ctx, r.identity, &artifactv1.GetVersionRequest{
		VersionPath: artifactv1.VersionPath{ArtifactPath: r.path(), VersionID: id},
	})
	if err != nil {
		return nil, artifactError(err)
	}
	return v, nil
}

func (s *Service) getVersion(r *request, input promptv1.VersionPath) (*promptv1.ProjectVersion, error) {
	n, err := positive(input.Number)
	if err != nil {
		return nil, err
	}
	v, err := s.versionByNumber(r, n)
	if err != nil {
		return nil, err
	}
	out, err := r.versionView(v)
	return &out, err
}

func (s *Service) listVersions(r *request, input promptv1.ListVersionsRequest) (*promptv1.ListVersionsResponse, error) {
	p := artifactPage(input.PageQuery)
	versions, err := s.artifact.ListVersions(
		r.ctx,
		r.identity,
		&artifactv1.ListVersionsRequest{ArtifactPath: r.path(), PageQuery: p},
	)
	if err != nil {
		return nil, artifactError(err)
	}
	out := promptv1.ListVersionsResponse{
		Items:      make([]promptv1.VersionSummary, 0, len(versions.Items)),
		NextCursor: versions.NextCursor,
	}
	views := make([]promptv1.ProjectVersion, 0, len(versions.Items))
	var linked []int64
	for i := range versions.Items {
		v, err := r.versionView(&versions.Items[i])
		if err != nil {
			return nil, err
		}
		var message string
		if v.PromptPayload != nil {
			message = v.PromptPayload.CommitMessage
		} else {
			message = v.SnippetPayload.CommitMessage
		}
		if v.Number <= r.asset.LatestVersion && v.PromptPayload != nil && len(v.PromptPayload.Snippets) > 0 {
			linked = append(linked, v.Number)
		}
		views = append(views, v)
		out.Items = append(out.Items, promptv1.VersionSummary{
			VersionID: v.VersionID, Number: v.Number, VersionURI: v.VersionURI,
			CommitMessage: message, CreatedBy: v.CreatedBy, PublishedAt: v.PublishedAt,
		})
	}
	// A newer version may have advanced the high-water mark while a previous
	// Publication failed to record its dependencies. Check the page in one read.
	counts := make(map[int64]int, len(linked))
	if len(linked) != 0 {
		var rows []struct {
			PromptVersion int64
			Count         int
		}
		err := s.db.WithContext(r.ctx).Model(&table.PromptDependency{}).
			Select("prompt_version, COUNT(*) AS count").
			Where("tenant_id = ? AND prompt_asset_id = ? AND prompt_version IN ?", r.identity.TenantID, r.asset.ID, linked).
			Group("prompt_version").Find(&rows).Error
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			counts[row.PromptVersion] = row.Count
		}
	}
	for _, v := range views {
		if v.Number > r.asset.LatestVersion ||
			(v.PromptPayload != nil && counts[v.Number] < len(v.PromptPayload.Snippets)) {
			if err := s.recordVersion(r, v); err != nil {
				return nil, err
			}
		}
	}
	return &out, nil
}

func (s *Service) snippetAsset(r *request, uri promptspec.ArtifactURI) (*table.PromptAsset, error) {
	var a table.PromptAsset
	err := table.ScopePromptAssets(s.db.WithContext(r.ctx), r.identity.TenantID, projectPointer(uri.ProjectID)).
		Where("kind = ? AND artifact_id = ?", promptv1.AssetKindSnippet, uri.ArtifactID).Take(&a).Error
	return &a, err
}

func (s *Service) compile(r *request, source promptv1.DraftSource, message string) (json.RawMessage, error) {
	if _, err := r.validateSource(source); err != nil {
		return nil, err
	}
	if source.SnippetSource != nil {
		version, err := promptspec.CompileSnippet(*source.SnippetSource, message)
		if err != nil {
			return nil, err
		}
		return json.Marshal(version)
	}
	sourcePrompt := *source.PromptSource
	sourcePrompt.Snippets = maps.Clone(sourcePrompt.Snippets)
	snippets := make(map[string]promptspec.SnippetVersionPayload, len(sourcePrompt.Snippets))
	tenantReadVerified := r.identity.ProjectID == ""
	for _, alias := range slices.Sorted(maps.Keys(sourcePrompt.Snippets)) {
		ref := sourcePrompt.Snippets[alias]
		uri, err := promptspec.ParseArtifactURI(ref.ArtifactURI)
		if err != nil {
			return nil, err
		}
		if uri.ProjectID == "" && !tenantReadVerified {
			allowed, err := s.canReadScope(r, "")
			if err != nil {
				return nil, err
			}
			if !allowed {
				return nil, failure(
					403,
					promptv1.CodeSnippetAccessDenied,
					"Referenced snippet cannot be read",
				)
			}
			tenantReadVerified = true
		}
		asset, err := s.snippetAsset(r, uri)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, failure(
				400,
				promptv1.CodeSnippetReferenceInvalid,
				"Snippet is not registered in the referenced scope",
			)
		}
		if err != nil {
			return nil, err
		}
		if asset.ArchivedAt != nil {
			return nil, failure(409, promptv1.CodeSnippetArchived, "Referenced snippet is archived")
		}
		snippet := *r
		snippet.asset = asset
		snippet.identity.ProjectID = uri.ProjectID
		res, err := s.artifact.Resolve(
			r.ctx,
			snippet.identity,
			&artifactv1.ResolveRequest{URI: ref.ArtifactURI},
		)
		if isMissing(err) {
			return nil, failure(
				400,
				promptv1.CodeSnippetReferenceInvalid,
				"Referenced snippet version is not ready or does not exist",
			)
		}
		if err != nil {
			api := artifactError(err)
			if api.Status == 403 {
				return nil, failure(
					403,
					promptv1.CodeSnippetAccessDenied,
					"Referenced snippet cannot be read",
				)
			}
			return nil, api
		}
		if res.Artifact.State == artifactv1.ArtifactArchived {
			return nil, failure(409, promptv1.CodeSnippetArchived, "Referenced snippet is archived")
		}
		if res.Artifact.ID != asset.ArtifactID || res.Artifact.TenantID != r.identity.TenantID ||
			!sameProject(res.Artifact.ProjectID, uri.ProjectID) ||
			res.Artifact.Type != artifactType(
				promptv1.AssetKindSnippet,
			) || res.Artifact.UserID != nil || res.Version == nil ||
			res.Version.ID != uri.VersionID {
			return nil, failure(
				400,
				promptv1.CodeSnippetReferenceInvalid,
				"Referenced snippet does not match the selected version and scope",
			)
		}
		v, err := snippet.versionView(res.Version)
		if err != nil {
			return nil, err
		}
		snippets[alias] = *v.SnippetPayload
		if ref.ContentDigest == "" {
			ref.ContentDigest = v.SnippetPayload.ContentDigest
			sourcePrompt.Snippets[alias] = ref
		}
	}
	version, err := promptspec.CompilePrompt(sourcePrompt, snippets, promptspec.CompileOptions{
		TenantID:          r.identity.TenantID,
		ProjectID:         r.identity.ProjectID,
		AllowTenantShared: true,
		CommitMessage:     message,
	})
	if err != nil {
		return nil, err
	}
	return json.Marshal(version)
}

func (s *Service) publishVersion(
	r *request,
	input promptv1.PublishVersionRequest,
) (*promptv1.PublishVersionResponse, error) {
	if utf8.RuneCountInString(input.CommitMessage) > 512 {
		return nil, invalid("commitMessage exceeds 512 characters")
	}
	if (input.DraftID == "") != (input.ExpectedDraftRevision == nil) ||
		(input.ExpectedDraftRevision != nil && (*input.ExpectedDraftRevision < 1 || input.PromptSource != nil || input.SnippetSource != nil)) {
		return nil, invalid("Provide draftID and expectedDraftRevision, or an inline source")
	}
	if input.DraftID == "" && (input.PromptSource != nil) == (input.SnippetSource != nil) {
		return nil, invalid("Provide one inline source")
	}
	if utf8.RuneCountInString(input.DraftID) > 64 {
		return nil, invalid("Invalid draftID")
	}
	fingerprint, err := digest(input)
	if err != nil {
		return nil, err
	}
	annotation := publicationAnnotations{RequestKey: r.key(), Fingerprint: fingerprint}

	v, err := s.publish(r, input, annotation)
	if err != nil {
		// A prior attempt may have committed remotely before this draft was
		// deleted or revised, or before a referenced snippet was archived.
		var api *serrors.Error
		if errors.As(err, &api) &&
			(api.Code == promptv1.CodeArtifactArchived || api.Code == promptv1.CodeSnippetArchived ||
				api.Code == promptv1.CodeRevisionConflict || api.Code == promptv1.CodeIdempotentParameterMismatch ||
				(input.DraftID != "" && api.Status == 404)) {
			prior, lookupErr := s.findPublication(r, annotation)
			if lookupErr != nil {
				return nil, lookupErr
			}
			if prior != nil {
				v, err = prior, nil
			}
		}
	}
	if err != nil {
		return nil, err
	}
	resolved, err := r.versionView(v)
	if err != nil {
		return nil, err
	}
	if err := s.recordVersion(r, resolved); err != nil {
		return nil, err
	}
	out := promptv1.PublishVersionResponse{Version: resolved}
	if input.DraftID == "" {
		return &out, nil
	}
	if !input.DeleteDraftAfterPublish {
		out.DraftRetained, out.DraftRetainedReason = true, promptv1.DraftRetainedDeleteNotRequested
		return &out, nil
	}
	err = s.artifact.DeleteDraft(r.ctx, r.identity, &artifactv1.DeleteDraftRequest{
		DraftPath: r.draftPath(input.DraftID), ExpectedRevision: input.ExpectedDraftRevision,
	})
	if err != nil && !isMissing(err) {
		out.DraftRetained, out.DraftRetainedReason = true, promptv1.DraftRetainedDeletionFailed
		if draftError(err).Code == promptv1.CodeRevisionConflict {
			out.DraftRetainedReason = promptv1.DraftRetainedRevisionConflict
		}
	}
	return &out, nil
}

func (s *Service) publish(
	r *request,
	input promptv1.PublishVersionRequest,
	annotation publicationAnnotations,
) (*artifactv1.VersionResponse, error) {
	if err := r.writable(); err != nil {
		return nil, err
	}
	source := input.DraftSource
	if input.DraftID != "" {
		draft, err := s.fetchDraft(r, input.DraftID)
		if err != nil {
			return nil, err
		}
		if draft.Revision != *input.ExpectedDraftRevision {
			return nil, failure(409, promptv1.CodeRevisionConflict, "Draft revision changed")
		}
		source, err = parseSource(r.asset.Kind, draft.Payload)
		if err != nil {
			return nil, err
		}
	}
	payload, err := s.compile(r, source, input.CommitMessage)
	if err != nil {
		return nil, err
	}
	annotations, err := json.Marshal(annotation)
	if err != nil {
		return nil, err
	}
	v, err := s.artifact.CreateVersion(r.ctx, r.identity, &artifactv1.CreateVersionRequest{
		ArtifactPath: r.path(),
		RequestKey:   annotation.RequestKey,
		Payload:      payload,
		Protected:    true,
		Annotations:  annotations,
	})
	if err != nil {
		return nil, artifactError(err)
	}
	return v, nil
}

func (s *Service) findPublication(r *request, req publicationAnnotations) (*artifactv1.VersionResponse, error) {
	// The upstream list can filter only by version number. A replay after
	// draft deletion has no version number and must recover it via annotations.
	p := artifactv1.PageQuery{Limit: 100}
	for {
		page, err := s.artifact.ListVersions(
			r.ctx,
			r.identity,
			&artifactv1.ListVersionsRequest{ArtifactPath: r.path(), PageQuery: p},
		)
		if err != nil {
			return nil, artifactError(err)
		}
		for _, v := range page.Items {
			var previous publicationAnnotations
			if json.Unmarshal(v.Annotations, &previous) == nil && previous.RequestKey == req.RequestKey {
				if previous.Fingerprint != req.Fingerprint {
					return nil, failure(
						409,
						promptv1.CodeIdempotentParameterMismatch,
						promptv1.HeaderIdempotencyKey+" was used for a different publication",
					)
				}
				return &v, nil
			}
		}
		if page.NextCursor == "" {
			return nil, nil
		}
		if page.NextCursor == p.Cursor {
			return nil, failure(503, promptv1.CodeArtifactStoreUnavailable, "Invalid version cursor")
		}
		p.Cursor = page.NextCursor
	}
}

func (s *Service) recordVersion(r *request, version promptv1.ProjectVersion) error {
	// Read immutable dependencies before starting the projection transaction.
	deps := []table.PromptDependency{}
	if version.PromptPayload != nil {
		for alias, ref := range version.PromptPayload.Snippets {
			if err := promptspec.ValidateSnippetRefURI(
				ref.ArtifactURI,
				r.identity.TenantID,
				r.identity.ProjectID,
				true,
			); err != nil {
				return err
			}
			uri, err := promptspec.ParseArtifactURI(ref.ArtifactURI)
			if err != nil {
				return err
			}
			a, err := s.snippetAsset(r, uri)
			if err != nil {
				return err
			}
			deps = append(deps, table.PromptDependency{
				TenantID:          r.identity.TenantID,
				PromptAssetID:     r.asset.ID,
				PromptVersion:     version.Number,
				SnippetAssetID:    a.ID,
				SnippetAlias:      alias,
				SnippetVersionURI: ref.ArtifactURI,
			})
		}
	}
	return s.db.WithContext(r.ctx).Transaction(func(tx *gorm.DB) error {
		if len(deps) != 0 {
			if err := tx.Clauses(clause.OnConflict{DoNothing: true}).
				CreateInBatches(deps, 100).
				Error; err != nil {
				return err
			}
		}
		scope := table.ScopePromptAssets(
			tx.Model(&table.PromptAsset{}),
			r.identity.TenantID,
			projectPointer(r.identity.ProjectID),
		)
		return scope.Where("id = ? AND latest_version < ?", r.asset.ID, version.Number).
			Update("latest_version", gorm.Expr("GREATEST(latest_version, ?)", version.Number)).Error
	})
}
