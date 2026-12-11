package prompt

import (
	"maps"

	"github.com/google/uuid"

	"github.com/FlyTOmeLight/prompt-studio/internal/table"
	"github.com/FlyTOmeLight/prompt-studio/sdk/go/promptv1"
)

func (s *Service) dependents(r *request) (*promptv1.DependentsResponse, error) {
	if r.asset.Kind != promptv1.AssetKindSnippet {
		return nil, invalid("Only snippet assets have dependents")
	}
	var rows []struct {
		PromptAssetID     uuid.UUID
		ProjectID         string
		PromptName        string
		PromptVersion     int64
		SnippetAlias      string
		SnippetVersionURI string
		ArtifactID        string
	}
	query := table.DependenciesBySnippet(s.db.WithContext(r.ctx), r.identity.TenantID, r.asset.ID).
		Select("COALESCE(a.project_id, '') AS project_id, a.name AS prompt_name, a.artifact_id, prompt_dependencies.prompt_asset_id, prompt_dependencies.prompt_version, prompt_dependencies.snippet_alias, prompt_dependencies.snippet_version_uri").
		Joins("JOIN prompt_assets a ON a.id = prompt_dependencies.prompt_asset_id AND a.tenant_id = prompt_dependencies.tenant_id").
		Where("a.kind = ?", promptv1.AssetKindPrompt)
	if r.identity.ProjectID != "" {
		query = query.Where("a.project_id = ?", r.identity.ProjectID)
	}
	if err := query.Order("a.id ASC, prompt_dependencies.prompt_version DESC, prompt_dependencies.snippet_alias").
		Find(&rows).Error; err != nil {
		return nil, err
	}
	out := &promptv1.DependentsResponse{
		ActiveItems:     []promptv1.Dependent{},
		HistoricalItems: []promptv1.Dependent{},
	}
	allowed := map[string]bool{"": true}
	allowed[r.identity.ProjectID] = true
	visible := rows[:0]
	assetIDs := make(map[string][]uuid.UUID)
	for _, row := range rows {
		if _, checked := allowed[row.ProjectID]; !checked {
			canRead, err := s.canReadScope(r, row.ProjectID)
			if err != nil {
				return nil, err
			}
			allowed[row.ProjectID] = canRead
		}
		if !allowed[row.ProjectID] {
			continue
		}
		if n := len(visible); n == 0 || visible[n-1].PromptAssetID != row.PromptAssetID {
			assetIDs[row.ProjectID] = append(assetIDs[row.ProjectID], row.PromptAssetID)
		}
		visible = append(visible, row)
	}
	audits := make(map[uuid.UUID]map[promptv1.ReleaseAlias]successfulRelease)
	for projectID, ids := range assetIDs {
		host := *r
		host.identity.ProjectID = projectID
		releases, err := s.latestSuccessfulReleases(&host, ids)
		if err != nil {
			return nil, err
		}
		maps.Copy(audits, releases)
	}
	var aliases map[int64][]promptv1.ReleaseAlias
	environments := promptv1.ReleaseAliases()
	for i, row := range visible {
		if i == 0 || visible[i-1].PromptAssetID != row.PromptAssetID {
			aliases = make(map[int64][]promptv1.ReleaseAlias, len(environments))
			if local := audits[row.PromptAssetID]; len(local) > 0 {
				for _, name := range environments {
					if release, ok := local[name]; ok {
						aliases[release.ToVersion] = append(aliases[release.ToVersion], name)
					}
				}
			} else {
				prompt := *r
				prompt.asset = &table.PromptAsset{ArtifactID: row.ArtifactID}
				prompt.identity.ProjectID = row.ProjectID
				items, err := s.aliasEntries(&prompt)
				if err != nil {
					return nil, err
				}
				for _, alias := range items {
					if alias.VersionNumber != nil {
						number := *alias.VersionNumber
						aliases[number] = append(aliases[number], alias.Alias)
					}
				}
			}
		}
		item := promptv1.Dependent{
			ProjectID:         row.ProjectID,
			PromptAssetID:     row.PromptAssetID,
			PromptName:        row.PromptName,
			PromptVersion:     row.PromptVersion,
			SnippetAlias:      row.SnippetAlias,
			SnippetVersionURI: row.SnippetVersionURI,
			Aliases:           aliases[row.PromptVersion],
		}
		if len(item.Aliases) > 0 {
			out.ActiveItems = append(out.ActiveItems, item)
		} else {
			item.Aliases = []promptv1.ReleaseAlias{}
			out.HistoricalItems = append(out.HistoricalItems, item)
		}
	}
	return out, nil
}
