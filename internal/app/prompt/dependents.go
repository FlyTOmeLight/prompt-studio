package prompt

import (
	"github.com/google/uuid"

	"github.com/FlyTOmeLight/prompt-studio/internal/table"
)

type dependentEntry struct {
	ProjectID         string    `json:"projectID"`
	PromptAssetID     uuid.UUID `json:"promptAssetID"`
	PromptName        string    `json:"promptName"`
	PromptVersion     int64     `json:"promptVersion"`
	Aliases           []string  `json:"aliases" gorm:"-"`
	SnippetAlias      string    `json:"snippetAlias"`
	SnippetVersionURI string    `json:"snippetVersionURI"`
	ArtifactID        string    `json:"-"`
}

func (s *Controller) dependents(r *request) (any, error) {
	if r.asset.Kind != kindSnippet {
		return nil, invalid("Only snippet assets have dependents")
	}
	var rows []dependentEntry
	err := table.DependenciesBySnippet(s.db.WithContext(r.ctx), r.identity.TenantID, r.asset.ID).
		Select("a.project_id, a.name AS prompt_name, a.artifact_id, prompt_dependencies.prompt_asset_id, prompt_dependencies.prompt_version, prompt_dependencies.snippet_alias, prompt_dependencies.snippet_version_uri").
		Joins("JOIN prompt_assets a ON a.id = prompt_dependencies.prompt_asset_id AND a.tenant_id = prompt_dependencies.tenant_id").
		Where("a.project_id = ? AND a.kind = ?", r.identity.ProjectID, kindPrompt).
		Order("a.id ASC, prompt_dependencies.prompt_version DESC, prompt_dependencies.snippet_alias").
		Find(&rows).Error
	if err != nil {
		return nil, err
	}
	out := struct {
		ActiveItems     []dependentEntry `json:"activeItems"`
		HistoricalItems []dependentEntry `json:"historicalItems"`
	}{ActiveItems: []dependentEntry{}, HistoricalItems: []dependentEntry{}}
	assetIDs := make([]uuid.UUID, 0)
	for i, row := range rows {
		if i == 0 || rows[i-1].PromptAssetID != row.PromptAssetID {
			assetIDs = append(assetIDs, row.PromptAssetID)
		}
	}
	audits, err := s.latestSuccessfulReleases(r, assetIDs)
	if err != nil {
		return nil, err
	}
	var aliases map[int64][]string
	for i, row := range rows {
		if i == 0 || rows[i-1].PromptAssetID != row.PromptAssetID {
			aliases = make(map[int64][]string, len(environments))
			if local := audits[row.PromptAssetID]; len(local) > 0 {
				for _, name := range environments {
					if release, ok := local[name]; ok {
						aliases[release.ToVersion] = append(aliases[release.ToVersion], name)
					}
				}
			} else {
				prompt := *r
				prompt.asset = &table.PromptAsset{ArtifactID: row.ArtifactID}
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
		row.Aliases = aliases[row.PromptVersion]
		if len(row.Aliases) > 0 {
			out.ActiveItems = append(out.ActiveItems, row)
		} else {
			row.Aliases = []string{}
			out.HistoricalItems = append(out.HistoricalItems, row)
		}
	}
	return out, nil
}
