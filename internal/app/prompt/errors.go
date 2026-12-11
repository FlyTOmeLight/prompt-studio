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
	cause   *promptv1.ErrorResponse
	details promptv1.CompatibilityDetails
}

func (e *detailedError) Error() string { return e.cause.Error() }

func (e *detailedError) Unwrap() error { return e.cause }

func failure(status int, code, message string) *promptv1.ErrorResponse {
	return serrors.NewError(status, code, message).(*promptv1.ErrorResponse)
}

func invalid(message string) *promptv1.ErrorResponse {
	return serrors.New(serrors.NewInvalidParameter(message))
}

func notFound(resource string) *promptv1.ErrorResponse {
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
		code := string(spec.Code)
		if code == promptv1.CodePayloadTooLarge {
			status = http.StatusRequestEntityTooLarge
		}
		api := failure(status, code, spec.Message)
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
		var api *promptv1.ErrorResponse
		if !errors.As(err, &api) {
			logger.Errorf(c, "Prompt Studio operation failed: %v", err)
			err = serrors.ErrorInternalError
		}
		serrors.AbortWithError(c, err)
	}
}

func detailedAPIError(c *core.Context, err error) promptv1.ErrorResponse {
	_ = c.Error(err)
	wire := apierr.Normalize(err, c.GetBool("server.Debug"))
	wire.RequestID = c.GetString(constants.KeyRequestID)
	wire.SetStatusCode(c.GetInt("server.AppCode"))
	return *wire
}

// artifactError maps errors at the Artifact SDK call site, where their origin is known.
func artifactError(err error) *promptv1.ErrorResponse {
	var upstream *artifactv1.ErrorResponse
	if !errors.As(err, &upstream) {
		return failure(503, promptv1.CodeArtifactStoreUnavailable, "Artifact Store unavailable")
	}
	return artifactFailure(upstream.Status, upstream.Code, upstream.Message)
}

func artifactFailure(status int, code, message string) *promptv1.ErrorResponse {
	switch status {
	case 400:
		return invalid("Artifact Store rejected the request")
	case 403:
		return failure(403, promptv1.CodeAccessDenied, "Artifact Store denied access")
	case 404, 410:
		return notFound("Artifact Store resource")
	case 409:
		switch code {
		case artifactv1.CodeIdempotentParameterMismatch, "IdempotencyKeyConflict":
			return serrors.New(serrors.WithMessage(serrors.ErrorIdempotentParameterMismatch, message))
		case promptv1.CodeResourceAlreadyExists, "AssetNameConflict", artifactv1.CodeArtifactNameConflict:
			return failure(409, promptv1.CodeResourceAlreadyExists, message)
		case artifactv1.CodeArtifactArchived:
			return failure(409, promptv1.CodeArtifactArchived, message)
		default:
			return failure(409, promptv1.CodeRevisionConflict, message)
		}
	case 413:
		return failure(413, promptv1.CodePayloadTooLarge, "Artifact payload exceeds the limit")
	case 422:
		return failure(422, promptv1.CodeUnprocessableEntity, "Artifact Store could not process the request")
	default:
		return failure(503, promptv1.CodeArtifactStoreUnavailable, "Artifact Store unavailable")
	}
}

func draftError(err error) *promptv1.ErrorResponse {
	api := artifactError(err)
	if api.Code == promptv1.CodeRevisionConflict {
		return failure(409, promptv1.CodeRevisionConflict, "Draft revision changed")
	}
	return api
}

func isMissing(err error) bool {
	var upstream *artifactv1.ErrorResponse
	return errors.As(err, &upstream) && (upstream.Status == 404 || upstream.Status == 410)
}
