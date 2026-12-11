package promptspec

import (
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

type ArtifactURI struct {
	TenantID     string
	ProjectID    string // Empty for a tenant-scoped URI.
	ArtifactType string
	ArtifactID   string
	VersionID    string
	Alias        string
}

var (
	tenantIDPattern     = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	artifactNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)
)

// ParseArtifactURI parses the version and alias forms accepted by Prompt Studio.
func ParseArtifactURI(raw string) (ArtifactURI, error) {
	invalid := specError(InvalidParameter, "artifactURI", "expected an artifact version or alias URI")
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "artifact" || u.User != nil || u.Opaque != "" ||
		!tenantIDPattern.MatchString(u.Host) || strings.ContainsAny(raw, "?#") {
		return ArtifactURI{}, invalid
	}
	path, ok := strings.CutPrefix(u.EscapedPath(), "/")
	if !ok {
		return ArtifactURI{}, invalid
	}
	parts := strings.Split(path, "/")
	if len(parts) != 5 && len(parts) != 7 {
		return ArtifactURI{}, invalid
	}
	for i, part := range parts {
		part, err := url.PathUnescape(part)
		if err != nil || !validURISegment(part) {
			return ArtifactURI{}, invalid
		}
		parts[i] = part
	}

	out := ArtifactURI{TenantID: u.Host}
	if len(parts) == 7 {
		if parts[0] != "projects" || utf8.RuneCountInString(parts[1]) > 64 {
			return ArtifactURI{}, invalid
		}
		out.ProjectID = parts[1]
		parts = parts[2:]
	}
	if parts[0] != "artifacts" || !artifactNamePattern.MatchString(parts[1]) || len(parts[2]) > 36 {
		return ArtifactURI{}, invalid
	}
	out.ArtifactType, out.ArtifactID = parts[1], parts[2]
	switch parts[3] {
	case "versions":
		if len(parts[4]) > 36 {
			return ArtifactURI{}, invalid
		}
		out.VersionID = parts[4]
	case "aliases":
		if !artifactNamePattern.MatchString(parts[4]) {
			return ArtifactURI{}, invalid
		}
		out.Alias = parts[4]
	default:
		return ArtifactURI{}, invalid
	}
	return out, nil
}

func validURISegment(part string) bool {
	return part != "" && part != "." && part != ".." && utf8.ValidString(part) &&
		strings.TrimSpace(part) == part && !strings.ContainsAny(part, "/\\") &&
		strings.IndexFunc(part, unicode.IsControl) < 0
}

func ValidateAgentPromptURI(raw string) error {
	u, err := ParseArtifactURI(raw)
	if err != nil {
		return err
	}
	if u.ProjectID == "" || u.ArtifactType != "prompt" {
		return specError(InvalidParameter, "artifactURI", "expected a project-scoped prompt")
	}
	if u.VersionID != "" {
		return nil
	}
	switch u.Alias {
	case "staging", "preview", "production":
		return nil
	default:
		return specError(
			InvalidParameter,
			"artifactURI",
			"prompt aliases must be staging, preview or production",
		)
	}
}

func ValidateSnippetRefURI(raw, tenantID, projectID string, allowTenantShared bool) error {
	u, err := ParseArtifactURI(raw)
	if err != nil || u.ArtifactType != "prompt-snippet" || u.VersionID == "" {
		return specError(
			SnippetReferenceInvalid,
			"artifactURI",
			"expected an immutable prompt-snippet version URI",
		)
	}
	if u.TenantID != tenantID || (u.ProjectID == "" && !allowTenantShared) ||
		(u.ProjectID != "" && u.ProjectID != projectID) {
		return specError(SnippetReferenceInvalid, "artifactURI", "snippet is outside the allowed scope")
	}
	return nil
}
