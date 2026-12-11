package promptv1

import (
	"github.com/FlyTOmeLight/prompt-studio/pkg/promptspec"
	"github.com/FlyTOmeLight/server-go/apierr"
)

// ErrorResponse retains the HTTP status and standard framework error metadata.
type ErrorResponse = apierr.Error

const (
	// CodeInvalidParameter indicates invalid request parameters.
	CodeInvalidParameter = "InvalidParameter"

	// CodeInvalidPromptSyntax indicates invalid prompt template syntax.
	CodeInvalidPromptSyntax = string(promptspec.InvalidPromptSyntax)

	// CodeInvalidVariablesSchema indicates an invalid prompt variables schema.
	CodeInvalidVariablesSchema = string(promptspec.InvalidVariablesSchema)

	// CodeInvalidPromptVariables indicates that input variables failed validation.
	CodeInvalidPromptVariables = string(promptspec.InvalidPromptVariables)

	// CodeSnippetReferenceInvalid indicates an invalid snippet reference.
	CodeSnippetReferenceInvalid = string(promptspec.SnippetReferenceInvalid)

	// CodeSecretDetected indicates that the submitted source contains a secret.
	CodeSecretDetected = string(promptspec.SecretDetected)

	// CodeFeatureNotEnabled indicates that the requested capability is unavailable.
	CodeFeatureNotEnabled = "FeatureNotEnabled"

	// CodeForbiddenManageRequired indicates that the operation requires scope manage permission.
	CodeForbiddenManageRequired = "ForbiddenManageRequired"

	// CodeSnippetAccessDenied indicates that the caller cannot read a referenced snippet.
	CodeSnippetAccessDenied = "SnippetAccessDenied"

	// CodeResourceNotFound indicates that a resource is missing from the selected scope.
	CodeResourceNotFound = "ResourceNotFound"

	// CodeResourceAlreadyExists indicates that a resource with the same identity already exists.
	CodeResourceAlreadyExists = "ResourceAlreadyExists"

	// CodeRevisionConflict indicates that the operation conflicts with the current revision or state.
	CodeRevisionConflict = "RevisionConflict"

	// CodeIdempotentParameterMismatch indicates that a key was reused for a different request.
	CodeIdempotentParameterMismatch = "IdempotentParameterMismatch"

	// CodeSchemaIncompatible indicates that a release would break the active prompt contract.
	CodeSchemaIncompatible = "SchemaIncompatible"

	// CodeReleaseOperationPending indicates that an in-flight operation blocks the request.
	CodeReleaseOperationPending = "ReleaseOperationPending"

	// CodeSnippetArchived indicates that a new reference targets an archived snippet.
	CodeSnippetArchived = "SnippetArchived"

	// CodeArtifactArchived indicates that an archived asset cannot be modified.
	CodeArtifactArchived = "ArtifactArchived"

	// CodePayloadTooLarge indicates that the payload exceeds its size limit.
	CodePayloadTooLarge = string(promptspec.PayloadTooLarge)

	// CodeUnprocessableEntity indicates that Artifact Store could not process the request.
	CodeUnprocessableEntity = "UnprocessableEntity"

	// CodeInternalError indicates an unexpected Prompt Studio failure.
	CodeInternalError = "InternalError"

	// CodeArtifactStoreUnavailable indicates an unavailable or invalid Artifact Store response.
	CodeArtifactStoreUnavailable = "ArtifactStoreUnavailable"

	// CodeReleaseOutcomeUnknown indicates that the release outcome could not be confirmed.
	CodeReleaseOutcomeUnknown = "ReleaseOutcomeUnknown"

	// CodeAccessDenied indicates that access to the requested operation was denied.
	CodeAccessDenied = "ACCESS_DENIED"

	// CodeIdentityUnavailable indicates that a scope or its permissions could not be verified.
	CodeIdentityUnavailable = "IDENTITY_UNAVAILABLE"
)
