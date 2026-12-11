package middleware

import (
	"encoding/json"
	"net/http"

	"github.com/FlyTOmeLight/server-go/constants"
	servermiddleware "github.com/FlyTOmeLight/server-go/middleware"
	core "github.com/FlyTOmeLight/server-go/pkg"
)

type ErrorResponse struct {
	Code      string         `json:"code"`
	Message   string         `json:"message"`
	RequestID string         `json:"requestId"`
	Details   map[string]any `json:"details,omitempty"`
}

// AbortWithError writes the Prompt Studio business error and stops the route chain.
func AbortWithError(c *core.Context, status int, code, message string, details map[string]any) {
	requestID := c.GetString(constants.KeyRequestID)
	if requestID == "" {
		requestID = servermiddleware.GetRequestID(c)
	}
	c.AbortWithStatusJSON(
		status,
		ErrorResponse{Code: code, Message: message, RequestID: requestID, Details: details},
	)
}

// WrapTenantAuthError translates authorization failures before they are sent.
// The authorized handler receives the original writer and can stream normally.
func WrapTenantAuthError(authorize func(http.Handler) http.Handler) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			failure := &tenantAuthFailure{ResponseWriter: w}
			passed := false
			authorize(http.HandlerFunc(func(_ http.ResponseWriter, authorized *http.Request) {
				passed = true
				next.ServeHTTP(w, authorized)
			})).ServeHTTP(failure, r)
			if passed {
				return
			}
			if failure.status == 0 {
				failure.status = http.StatusServiceUnavailable
			}

			var envelope struct {
				Error ErrorResponse `json:"error"`
			}
			if err := json.Unmarshal(failure.body, &envelope); err == nil && envelope.Error.Code != "" {
				envelope.Error.RequestID, _ = r.Context().Value(constants.KeyRequestID).(string)
				w.Header().Del("Content-Length")
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(failure.status)
				_ = json.NewEncoder(w).Encode(envelope.Error)
				return
			}
			w.WriteHeader(failure.status)
			_, _ = w.Write(failure.body)
		})
	}
}

type tenantAuthFailure struct {
	http.ResponseWriter
	status int
	body   []byte
}

func (w *tenantAuthFailure) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}

func (w *tenantAuthFailure) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	w.body = append(w.body, p...)
	return len(p), nil
}
