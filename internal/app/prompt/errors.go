package prompt

import (
	"errors"
	"net/http"

	"github.com/FlyTOmeLight/artifact-go/sdk/go/artifactv1"
	"github.com/FlyTOmeLight/prompt-studio/pkg/promptspec"
	"github.com/FlyTOmeLight/server-go/apierr"
	"github.com/FlyTOmeLight/server-go/constants"
	serrors "github.com/FlyTOmeLight/server-go/errors"
	"github.com/FlyTOmeLight/server-go/logger"
	servermiddleware "github.com/FlyTOmeLight/server-go/middleware"
	core "github.com/FlyTOmeLight/server-go/pkg"
	"gorm.io/gorm"

	"github.com/FlyTOmeLight/prompt-studio/sdk/go/promptv1"
)

type detailedError struct {
	cause   *apierr.Error
	details promptv1.CompatibilityDetails
}

func (e *detailedError) Error() string { return e.cause.Error() }

func (e *detailedError) Unwrap() error { return e.cause }

func failure(status int, code, message string) *apierr.Error {
	return serrors.NewError(status, code, message).(*apierr.Error)
}

func invalid(message string) *apierr.Error {
	return serrors.New(serrors.NewInvalidParameter(message))
}

func notFound(resource string) *apierr.Error {
	return serrors.New(serrors.WithMessage(serrors.ErrorResourceNotFound, resource+" not found"))
}

func abortError(c *core.Context, err error) {
	// The normal host middleware provides this value. Embedded routes can
	// also be registered on an engine without the host.
	if c.GetString(constants.KeyRequestID) == "" {
		servermiddleware.GetRequestID(c)
	}
	var detailed *detailedError
	var spec *promptspec.Error
	switch {
	case errors.As(err, &detailed):
		wire := detailedAPIError(c, detailed.cause)
		c.AbortWithStatusJSON(
			wire.Status,
			promptv1.CompatibilityErrorResponse{Error: wire, Details: detailed.details},
		)
	case errors.As(err, &spec):
		status := http.StatusBadRequest
		if spec.Code == promptspec.PayloadTooLarge {
			status = http.StatusRequestEntityTooLarge
		}
		api := failure(status, string(spec.Code), spec.Message)
		if spec.Path == "" {
			serrors.AbortWithError(c, api)
			return
		}
		wire := detailedAPIError(c, api)
		c.AbortWithStatusJSON(wire.Status, promptv1.ValidationErrorResponse{
			Error: wire, Details: &promptv1.ValidationDetails{Field: spec.Path},
		})
	case errors.Is(err, gorm.ErrRecordNotFound):
		serrors.AbortWithError(c, serrors.ErrorResourceNotFound)
	default:
		var api *apierr.Error
		if !errors.As(err, &api) {
			logger.Errorf(c, "Prompt Studio operation failed: %v", err)
			err = serrors.ErrorInternalError
		}
		serrors.AbortWithError(c, err)
	}
}

func detailedAPIError(c *core.Context, err error) apierr.Error {
	_ = c.Error(err)
	wire := apierr.Normalize(err, c.GetBool("server.Debug"))
	wire.RequestID = c.GetString(constants.KeyRequestID)
	wire.SetStatusCode(c.GetInt("server.AppCode"))
	return *wire
}

// artifactError maps errors at the Artifact SDK call site, where their origin is known.
func artifactError(err error) *serrors.Error {
	var upstream *artifactv1.ErrorResponse
	if !errors.As(err, &upstream) {
		return failure(503, "ArtifactStoreUnavailable", "Artifact Store unavailable")
	}
	return artifactFailure(upstream.Status, upstream.Code, upstream.Message)
}

func artifactFailure(status int, code, message string) *serrors.Error {
	switch status {
	case 400:
		return invalid("Artifact Store rejected the request")
	case 403:
		return failure(403, "ACCESS_DENIED", "Artifact Store denied access")
	case 404, 410:
		return notFound("Artifact Store resource")
	case 409:
		switch code {
		case "IdempotentParameterMismatch", "IdempotencyKeyConflict":
			return serrors.New(serrors.WithMessage(serrors.ErrorIdempotentParameterMismatch, message))
		case "ResourceAlreadyExists", "AssetNameConflict", artifactv1.CodeArtifactNameConflict:
			return failure(409, "ResourceAlreadyExists", message)
		case artifactv1.CodeArtifactArchived:
			return failure(409, "ArtifactArchived", message)
		default:
			return failure(409, "RevisionConflict", message)
		}
	case 413:
		return failure(413, "PayloadTooLarge", "Artifact payload exceeds the limit")
	case 422:
		return failure(422, "UnprocessableEntity", "Artifact Store could not process the request")
	default:
		return failure(503, "ArtifactStoreUnavailable", "Artifact Store unavailable")
	}
}

func draftError(err error) *serrors.Error {
	api := artifactError(err)
	if api.Code == artifactv1.CodeRevisionConflict {
		return failure(409, "RevisionConflict", "Draft revision changed")
	}
	return api
}

func isMissing(err error) bool {
	var upstream *artifactv1.ErrorResponse
	return errors.As(err, &upstream) && (upstream.Status == 404 || upstream.Status == 410)
}
