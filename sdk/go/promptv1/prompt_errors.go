package promptv1

import (
	spec "github.com/FlyTOmeLight/prompt-studio/pkg/promptspec"
	"github.com/FlyTOmeLight/server-go/apierr"
)

// ErrorResponse retains the HTTP status and standard framework error metadata.
type ErrorResponse = apierr.Error

// Stable error codes returned by Prompt Studio and its specification validator.
const (
	CodeInvalidParameter            = "InvalidParameter"                   // CodeInvalidParameter signals invalid input.
	CodeInvalidPromptSyntax         = string(spec.InvalidPromptSyntax)     // Invalid syntax.
	CodeInvalidVariablesSchema      = string(spec.InvalidVariablesSchema)  // Invalid schema.
	CodeInvalidPromptVariables      = string(spec.InvalidPromptVariables)  // Invalid inputs.
	CodeSnippetReferenceInvalid     = string(spec.SnippetReferenceInvalid) // Invalid reference.
	CodeSecretDetected              = string(spec.SecretDetected)          // Detected credential.
	CodeFeatureNotEnabled           = "FeatureNotEnabled"                  // CodeFeatureNotEnabled signals disabled feature.
	CodeForbiddenManageRequired     = "ForbiddenManageRequired"            // CodeForbiddenManageRequired requires manage access.
	CodeSnippetAccessDenied         = "SnippetAccessDenied"                // CodeSnippetAccessDenied denies snippet access.
	CodeResourceNotFound            = "ResourceNotFound"                   // CodeResourceNotFound signals missing resource.
	CodeResourceAlreadyExists       = "ResourceAlreadyExists"              // CodeResourceAlreadyExists signals duplicate.
	CodeRevisionConflict            = "RevisionConflict"                   // CodeRevisionConflict signals changed revision.
	CodeIdempotentParameterMismatch = "IdempotentParameterMismatch"        // CodeIdempotentParameterMismatch signals conflicting replay.
	CodeSchemaIncompatible          = "SchemaIncompatible"                 // CodeSchemaIncompatible signals breaking change.
	CodeReleaseOperationPending     = "ReleaseOperationPending"            // CodeReleaseOperationPending signals pending change.
	CodeSnippetArchived             = "SnippetArchived"                    // CodeSnippetArchived signals retired snippet.
	CodeArtifactArchived            = "ArtifactArchived"                   // CodeArtifactArchived signals retired artifact.
	CodePayloadTooLarge             = string(spec.PayloadTooLarge)         // Size limit exceeded.
	CodeUnprocessableEntity         = "UnprocessableEntity"                // CodeUnprocessableEntity signals invalid entity.
	CodeInternalError               = "InternalError"                      // CodeInternalError signals internal failure.
	CodeArtifactStoreUnavailable    = "ArtifactStoreUnavailable"           // CodeArtifactStoreUnavailable signals peer outage.
	CodeReleaseOutcomeUnknown       = "ReleaseOutcomeUnknown"              // CodeReleaseOutcomeUnknown signals uncertain write.
	CodeAccessDenied                = "ACCESS_DENIED"                      // CodeAccessDenied signals access denial.
	CodeIdentityUnavailable         = "IDENTITY_UNAVAILABLE"               // CodeIdentityUnavailable signals identity lookup failure.
)
