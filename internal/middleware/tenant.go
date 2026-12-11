package middleware

import (
	"net/http"

	"github.com/FlyTOmeLight/forge-tenant-api/sdk/go/tenantv1"
	"github.com/FlyTOmeLight/server-go/constants"
	servermiddleware "github.com/FlyTOmeLight/server-go/middleware"
	core "github.com/FlyTOmeLight/server-go/pkg"
)

// TenantAuthorization verifies the tenant/project route selection through Forge.
func TenantAuthorization(config tenantv1.AuthorizationConfig) core.HandlerFunc {
	return func(c *core.Context) {
		requestConfig := config
		if requestConfig.Scope == nil {
			requestConfig.Scope = func(*http.Request) (tenantv1.Scope, error) {
				var scope tenantv1.Scope
				if tenantID, ok := c.Params.Get("tid"); ok {
					scope.TenantID = &tenantID
				}
				if projectID, ok := c.Params.Get("pid"); ok {
					scope.ProjectID = &projectID
				}
				return scope, nil
			}
		}
		if c.GetString(constants.KeyRequestID) == "" {
			servermiddleware.GetRequestID(c)
		}
		servermiddleware.HTTPAuthorization(
			WrapTenantAuthError(tenantv1.Authorization(requestConfig)),
			tenantv1.PublishAuthorizationContext,
		)(c)
	}
}
