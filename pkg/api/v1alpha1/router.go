package v1alpha1

import (
	"io"
	"slices"

	"github.com/gin-gonic/gin"
	"github.com/jmoiron/sqlx"
	"go.opentelemetry.io/otel"
	"go.uber.org/zap"

	"github.com/metal-toolbox/auditevent/ginaudit"
	"github.com/metal-toolbox/hollow-toolbox/ginauth"
	"github.com/metal-toolbox/hollow-toolbox/ginjwt"

	"github.com/metal-toolbox/governor-api/internal/eventbus"
	"github.com/metal-toolbox/governor-api/internal/metrics"
	"github.com/metal-toolbox/governor-api/pkg/configs"
)

const (
	// Version is the API version constant
	Version = "v1alpha1"
)

var tracer = otel.GetTracerProvider().Tracer("governor-api/v1alpha1")

// Router is the API router
type Router struct {
	AdminGroups    []string
	AuditLogWriter io.Writer
	AuditMW        *ginaudit.Middleware
	AuthMW         *ginauth.MultiTokenMiddleware
	DB             *sqlx.DB
	EventBus       *eventbus.Client
	Logger         *zap.Logger
	// PrimaryIdentityIssuer is the issuer of the first oidc provider with
	// identity.enabled, or "" when there is none. The deprecated external_id
	// field of a user is the user's identity at this issuer.
	PrimaryIdentityIssuer string
	// UserResolutionMetrics records how signed-in users are resolved. nil records nothing.
	UserResolutionMetrics *metrics.UserResolution

	// AuthConf holds the oidc providers. Prefer SetAuthConf, which copies the
	// slice and builds the issuer lookup up front; a Router built as a struct
	// literal may set this field directly and pays one scan per lookup.
	AuthConf configs.AuthConfigs

	// authByIssuer is AuthConf keyed by issuer, built by SetAuthConf. nil means
	// no lookup was built and authForIssuer scans AuthConf instead. For an
	// issuer with several entries it holds the first;
	// configs.AuthConfigs.Validate rejects at startup any config whose entries
	// for one issuer have different identity settings, so that entry stands for
	// all of them.
	authByIssuer map[string]configs.Auth
}

// SetAuthConf sets the oidc providers and builds their issuer lookup. It copies
// the slice, so the two agree even when the caller changes its own later.
func (r *Router) SetAuthConf(auths configs.AuthConfigs) {
	r.AuthConf = slices.Clone(auths)
	r.authByIssuer = r.AuthConf.ByIssuer()
}

// authForIssuer returns the oidc provider configured for iss. It uses the
// lookup SetAuthConf built, and falls back to scanning AuthConf when a Router
// was built as a struct literal and never had one built.
func (r *Router) authForIssuer(iss string) (configs.Auth, bool) {
	if r.authByIssuer != nil {
		ac, ok := r.authByIssuer[iss]
		return ac, ok
	}

	for _, ac := range r.AuthConf {
		if ac.Issuer == iss {
			return ac, true
		}
	}

	return configs.Auth{}, false
}

// Routes sets up protected routes and sets the scopes for said routes
func (r *Router) Routes(rg *gin.RouterGroup) {
	rg.Use(r.mwContextInjectCorrelationID)

	rg.GET(
		"/user",
		r.AuditMW.AuditWithType("GetUser"),
		r.AuthMW.AuthRequired([]string{oidcScope}),
		r.mwUserAuthRequired(AuthRoleUser),
		r.getAuthenticatedUser,
	)

	rg.PUT(
		"/user",
		r.AuditMW.AuditWithType("UpdateUser"),
		r.AuthMW.AuthRequired([]string{oidcScope}),
		r.mwUserAuthRequired(AuthRoleUser),
		r.updateAuthenticatedUser,
	)

	rg.GET(
		"/user/groups",
		r.AuditMW.AuditWithType("GetUserGroups"),
		r.AuthMW.AuthRequired([]string{oidcScope}),
		r.mwUserAuthRequired(AuthRoleUser),
		r.getAuthenticatedUserGroups,
	)

	rg.DELETE(
		"/user/groups/:id",
		r.AuditMW.AuditWithType("RemoveUserGroup"),
		r.AuthMW.AuthRequired([]string{oidcScope}),
		r.mwUserAuthRequired(AuthRoleUser),
		r.removeAuthenticatedUserGroup,
	)

	rg.GET(
		"/user/groups/requests",
		r.AuditMW.AuditWithType("GetUserGroupRequests"),
		r.AuthMW.AuthRequired([]string{oidcScope}),
		r.mwUserAuthRequired(AuthRoleUser),
		r.getAuthenticatedUserGroupRequests,
	)

	rg.GET(
		"/user/groups/approvals",
		r.AuditMW.AuditWithType("GetUserGroupApprovals"),
		r.AuthMW.AuthRequired([]string{oidcScope}),
		r.mwUserAuthRequired(AuthRoleUser),
		r.getAuthenticatedUserGroupApprovals,
	)

	rg.GET(
		"/user/notification-preferences",
		r.AuditMW.AuditWithType("GetUserNotificationPreferences"),
		r.AuthMW.AuthRequired([]string{oidcScope}),
		r.mwUserAuthRequired(AuthRoleUser),
		r.getAuthenticatedUserNotificationPreferences,
	)

	rg.PUT(
		"/user/notification-preferences",
		r.AuditMW.AuditWithType("UpdateUserNotificationPreferences"),
		r.AuthMW.AuthRequired([]string{oidcScope}),
		r.mwUserAuthRequired(AuthRoleUser),
		r.updateAuthenticatedUserNotificationPreferences,
	)

	rg.GET(
		"/users",
		r.AuditMW.AuditWithType("ListUsers"),
		r.AuthMW.AuthRequired(readScopesWithOpenID("governor:users")),
		r.listUsers,
	)

	rg.POST(
		"/users",
		r.AuditMW.AuditWithType("CreateUser"),
		r.AuthMW.AuthRequired(createScopesWithOpenID("governor:users")),
		r.mwUserAuthRequired(AuthRoleAdmin),
		r.createUser,
	)

	rg.GET(
		"/users/:id",
		r.AuditMW.AuditWithType("GetUser"),
		r.AuthMW.AuthRequired(readScopesWithOpenID("governor:users")),
		r.getUser,
	)

	rg.PUT(
		"/users/:id",
		r.AuditMW.AuditWithType("UpdateUser"),
		r.AuthMW.AuthRequired(updateScopesWithOpenID("governor:users")),
		r.mwUserAuthRequired(AuthRoleAdmin),
		r.updateUser,
	)

	rg.DELETE(
		"/users/:id",
		r.AuditMW.AuditWithType("DeleteUser"),
		r.AuthMW.AuthRequired(deleteScopesWithOpenID("governor:users")),
		r.mwUserAuthRequired(AuthRoleAdmin),
		r.deleteUser,
	)

	rg.GET(
		"/groups",
		r.AuditMW.AuditWithType("ListGroups"),
		r.AuthMW.AuthRequired(readScopesWithOpenID("governor:groups")),
		r.listGroups,
	)

	rg.POST(
		"/groups",
		r.AuditMW.AuditWithType("CreateGroup"),
		r.AuthMW.AuthRequired(createScopesWithOpenID("governor:groups")),
		r.mwUserAuthRequired(AuthRoleUser),
		r.createGroup,
	)

	rg.GET(
		"/groups/requests",
		r.AuditMW.AuditWithType("GetGroupRequestsAll"),
		r.AuthMW.AuthRequired(readScopesWithOpenID("governor:groups")),
		r.getGroupRequestsAll,
	)

	rg.GET(
		"/groups/memberships",
		r.AuditMW.AuditWithType("GetGroupMembersipsAll"),
		r.AuthMW.AuthRequired(readScopesWithOpenID("governor:groups")),
		r.getGroupMembershipsAll,
	)

	rg.GET(
		"/groups/hierarchies",
		r.AuditMW.AuditWithType("GetGroupHierarchiesAll"),
		r.AuthMW.AuthRequired(readScopesWithOpenID("governor:groups")),
		r.getGroupHierarchiesAll,
	)

	rg.GET(
		"/groups/:id",
		r.AuditMW.AuditWithType("GetGroup"),
		r.AuthMW.AuthRequired(readScopesWithOpenID("governor:groups")),
		r.getGroup,
	)

	rg.PUT(
		"/groups/:id",
		r.AuditMW.AuditWithType("UpdateGroup"),
		r.AuthMW.AuthRequired(updateScopesWithOpenID("governor:groups")),
		r.mwGroupAuthRequired(AuthRoleGroupAdmin),
		r.updateGroup,
	)

	rg.DELETE(
		"/groups/:id",
		r.AuditMW.AuditWithType("DeleteGroup"),
		r.AuthMW.AuthRequired(deleteScopesWithOpenID("governor:groups")),
		r.mwGroupAuthRequired(AuthRoleAdminOrGroupAdmin),
		r.deleteGroup,
	)

	rg.GET(
		"/groups/:id/events",
		r.AuditMW.AuditWithType("GetGroupEvents"),
		r.AuthMW.AuthRequired(readScopesWithOpenID("governor:groups")),
		r.mwGroupAuthRequired(AuthRoleGroupMember),
		r.listGroupEvents,
	)

	rg.POST(
		"/groups/:id/requests",
		r.AuditMW.AuditWithType("CreateGroupRequest"),
		r.AuthMW.AuthRequired([]string{oidcScope}),
		r.mwUserAuthRequired(AuthRoleUser),
		r.createGroupRequest,
	)

	rg.GET(
		"/groups/:id/requests",
		r.AuditMW.AuditWithType("GetGroupRequests"),
		r.AuthMW.AuthRequired(readScopesWithOpenID("governor:groups")),
		r.getGroupRequests,
	)

	rg.PUT(
		"/groups/:id/requests/:rid",
		r.AuditMW.AuditWithType("ProcessGroupRequest"),
		r.AuthMW.AuthRequired([]string{oidcScope}),
		r.mwGroupAuthRequired(AuthRoleAdminOrGroupAdminOrGroupApprover),
		r.processGroupRequest,
	)

	rg.DELETE(
		"/groups/:id/requests/:rid",
		r.AuditMW.AuditWithType("DeleteGroupRequest"),
		r.AuthMW.AuthRequired(updateScopesWithOpenID("governor:groups")),
		r.mwUserAuthRequired(AuthRoleUser),
		r.deleteGroupRequest,
	)

	rg.GET(
		"/groups/:id/users",
		r.AuditMW.AuditWithType("GetGroupMembers"),
		r.AuthMW.AuthRequired(readScopesWithOpenID("governor:groups")),
		r.listGroupMembers,
	)

	rg.PUT(
		"/groups/:id/users/:uid",
		r.AuditMW.AuditWithType("AddGroupMember"),
		r.AuthMW.AuthRequired(updateScopesWithOpenID("governor:groups")),
		r.mwGroupAuthRequired(AuthRoleGroupAdmin),
		r.addGroupMember,
	)

	rg.PATCH(
		"/groups/:id/users/:uid",
		r.AuditMW.AuditWithType("UpdateGroupMember"),
		r.AuthMW.AuthRequired(updateScopesWithOpenID("governor:groups")),
		r.mwGroupAuthRequired(AuthRoleAdminOrGroupAdmin),
		r.updateGroupMember,
	)

	rg.DELETE(
		"/groups/:id/users/:uid",
		r.AuditMW.AuditWithType("RemoveGroupMember"),
		r.AuthMW.AuthRequired(updateScopesWithOpenID("governor:groups")),
		r.mwGroupAuthRequired(AuthRoleGroupAdmin),
		r.removeGroupMember,
	)

	rg.PUT(
		"/groups/:id/applications/:oid",
		r.AuditMW.AuditWithType("AddGroupApplication"),
		r.AuthMW.AuthRequired(updateScopesWithOpenID("governor:groups")),
		r.mwGroupAuthRequired(AuthRoleGroupAdmin),
		r.addGroupApplication,
	)

	rg.DELETE(
		"/groups/:id/applications/:oid",
		r.AuditMW.AuditWithType("RemoveGroupApplication"),
		r.AuthMW.AuthRequired(updateScopesWithOpenID("governor:groups")),
		r.mwGroupAuthRequired(AuthRoleGroupAdmin),
		r.removeGroupApplication,
	)

	rg.POST(
		"/groups/:id/apprequests",
		r.AuditMW.AuditWithType("CreateGroupAppRequest"),
		r.AuthMW.AuthRequired([]string{oidcScope}),
		r.mwGroupAuthRequired(AuthRoleGroupAdmin),
		r.createGroupAppRequest,
	)

	rg.GET(
		"/groups/:id/apprequests",
		r.AuditMW.AuditWithType("GetGroupAppRequests"),
		r.AuthMW.AuthRequired(readScopesWithOpenID("governor:groups")),
		r.getGroupAppRequests,
	)

	rg.PUT(
		"/groups/:id/apprequests/:rid",
		r.AuditMW.AuditWithType("ProcessGroupAppRequest"),
		r.AuthMW.AuthRequired([]string{oidcScope}),
		r.mwUserAuthRequired(AuthRoleUser),
		r.processGroupAppRequest,
	)

	rg.DELETE(
		"/groups/:id/apprequests/:rid",
		r.AuditMW.AuditWithType("DeleteGroupAppRequest"),
		r.AuthMW.AuthRequired([]string{oidcScope}),
		r.mwUserAuthRequired(AuthRoleUser),
		r.deleteGroupAppRequest,
	)

	rg.PUT(
		"/groups/:id/organizations/:oid",
		r.AuditMW.AuditWithType("AddGroupOrganization"),
		r.AuthMW.AuthRequired(updateScopesWithOpenID("governor:groups")),
		r.mwGroupAuthRequired(AuthRoleGroupAdmin),
		r.addGroupOrganization,
	)

	rg.DELETE(
		"/groups/:id/organizations/:oid",
		r.AuditMW.AuditWithType("RemoveGroupOrganization"),
		r.AuthMW.AuthRequired(updateScopesWithOpenID("governor:groups")),
		r.mwGroupAuthRequired(AuthRoleGroupAdmin),
		r.removeGroupOrganization,
	)

	rg.GET(
		"/groups/:id/hierarchies",
		r.AuditMW.AuditWithType("GetGroupHierarchies"),
		r.AuthMW.AuthRequired(readScopesWithOpenID("governor:groups")),
		r.listMemberGroups,
	)

	rg.POST(
		"/groups/:id/hierarchies",
		r.AuditMW.AuditWithType("CreateGroupHierarchy"),
		r.AuthMW.AuthRequired(readScopesWithOpenID("governor:groups")),
		r.mwGroupAuthRequired(AuthRoleGroupAdmin),
		r.addMemberGroup,
	)

	rg.PATCH(
		"/groups/:id/hierarchies/:member_id",
		r.AuditMW.AuditWithType("UpdateGroupHierarchy"),
		r.AuthMW.AuthRequired(readScopesWithOpenID("governor:groups")),
		r.mwGroupAuthRequired(AuthRoleGroupAdmin),
		r.updateMemberGroup,
	)

	rg.DELETE(
		"/groups/:id/hierarchies/:member_id",
		r.AuditMW.AuditWithType("DeleteGroupHierarchy"),
		r.AuthMW.AuthRequired(readScopesWithOpenID("governor:groups")),
		r.mwGroupAuthRequired(AuthRoleGroupAdmin),
		r.removeMemberGroup,
	)

	rg.GET(
		"/events",
		r.AuditMW.AuditWithType("ListEvents"),
		r.AuthMW.AuthRequired(readScopesWithOpenID("governor:events")),
		r.mwUserAuthRequired(AuthRoleAdmin),
		r.listEvents,
	)

	rg.GET(
		"/organizations",
		r.AuditMW.AuditWithType("ListOrganizations"),
		r.AuthMW.AuthRequired(readScopesWithOpenID("governor:organizations")),
		r.listOrganizations,
	)

	rg.POST(
		"/organizations",
		r.AuditMW.AuditWithType("CreateOrganization"),
		r.AuthMW.AuthRequired(createScopesWithOpenID("governor:organizations")),
		r.mwUserAuthRequired(AuthRoleAdmin),
		r.createOrganization,
	)

	rg.GET(
		"/organizations/:id",
		r.AuditMW.AuditWithType("GetOrganizations"),
		r.AuthMW.AuthRequired(readScopesWithOpenID("governor:organizations")),
		r.getOrganization,
	)

	rg.DELETE(
		"/organizations/:id",
		r.AuditMW.AuditWithType("DeleteOrganization"),
		r.AuthMW.AuthRequired(deleteScopesWithOpenID("governor:organizations")),
		r.mwUserAuthRequired(AuthRoleAdmin),
		r.deleteOrganization,
	)

	rg.GET(
		"/organizations/:id/groups",
		r.AuditMW.AuditWithType("GetOrganizationGroups"),
		r.AuthMW.AuthRequired(readScopesWithOpenID("governor:organizations")),
		r.listOrganizationGroups,
	)

	rg.GET(
		"/applications",
		r.AuditMW.AuditWithType("ListApplciations"),
		r.AuthMW.AuthRequired(readScopesWithOpenID("governor:applications")),
		r.listApplications,
	)

	rg.POST(
		"/applications",
		r.AuditMW.AuditWithType("CreateApplications"),
		r.AuthMW.AuthRequired(createScopesWithOpenID("governor:applications")),
		r.mwUserAuthRequired(AuthRoleAdmin),
		r.createApplication,
	)

	rg.GET(
		"/applications/:id",
		r.AuditMW.AuditWithType("GetApplication"),
		r.AuthMW.AuthRequired(readScopesWithOpenID("governor:applications")),
		r.getApplication,
	)

	rg.PUT(
		"/applications/:id",
		r.AuditMW.AuditWithType("UpdateApplication"),
		r.AuthMW.AuthRequired(updateScopesWithOpenID("governor:applications")),
		r.mwUserAuthRequired(AuthRoleAdmin),
		r.updateApplication,
	)

	rg.DELETE(
		"/applications/:id",
		r.AuditMW.AuditWithType("DeleteApplication"),
		r.AuthMW.AuthRequired(deleteScopesWithOpenID("governor:applications")),
		r.mwUserAuthRequired(AuthRoleAdmin),
		r.deleteApplication,
	)

	rg.GET(
		"/applications/:id/groups",
		r.AuditMW.AuditWithType("GetApplicationGroups"),
		r.AuthMW.AuthRequired(readScopesWithOpenID("governor:applications")),
		r.listApplicationGroups,
	)

	rg.GET(
		"/application-types",
		r.AuditMW.AuditWithType("ListApplciationTypes"),
		r.AuthMW.AuthRequired(readScopesWithOpenID("governor:applications")),
		r.listApplicationTypes,
	)

	rg.POST(
		"/application-types",
		r.AuditMW.AuditWithType("CreateApplicationType"),
		r.AuthMW.AuthRequired(createScopesWithOpenID("governor:applications")),
		r.mwUserAuthRequired(AuthRoleAdmin),
		r.createApplicationType,
	)

	rg.GET(
		"/application-types/:id",
		r.AuditMW.AuditWithType("GetApplicationType"),
		r.AuthMW.AuthRequired(readScopesWithOpenID("governor:applications")),
		r.getApplicationType,
	)

	rg.PUT(
		"/application-types/:id",
		r.AuditMW.AuditWithType("UpdateApplicationType"),
		r.AuthMW.AuthRequired(updateScopesWithOpenID("governor:applications")),
		r.mwUserAuthRequired(AuthRoleAdmin),
		r.updateApplicationType,
	)

	rg.DELETE(
		"/application-types/:id",
		r.AuditMW.AuditWithType("DeleteApplicationType"),
		r.AuthMW.AuthRequired(deleteScopesWithOpenID("governor:applications")),
		r.mwUserAuthRequired(AuthRoleAdmin),
		r.deleteApplicationType,
	)

	rg.GET(
		"/application-types/:id/applications",
		r.AuditMW.AuditWithType("GetApplicationTypeApps"),
		r.AuthMW.AuthRequired(readScopesWithOpenID("governor:applications")),
		r.listApplicationTypeApps,
	)

	rg.GET(
		"/notification-types",
		r.AuditMW.AuditWithType("ListNotificationTypes"),
		r.AuthMW.AuthRequired(readScopesWithOpenID("governor:notifications")),
		r.listNotificationTypes,
	)

	rg.GET(
		"/notification-types/:id",
		r.AuditMW.AuditWithType("GetNotificationType"),
		r.AuthMW.AuthRequired(readScopesWithOpenID("governor:notifications")),
		r.getNotificationType,
	)

	rg.POST(
		"/notification-types",
		r.AuditMW.AuditWithType("CreateNotificationType"),
		r.AuthMW.AuthRequired(createScopesWithOpenID("governor:notifications")),
		r.mwUserAuthRequired(AuthRoleAdmin),
		r.createNotificationType,
	)

	rg.PUT(
		"/notification-types/:id",
		r.AuditMW.AuditWithType("UpdateNotificationType"),
		r.AuthMW.AuthRequired(updateScopesWithOpenID("governor:notifications")),
		r.updateNotificationType,
	)

	rg.DELETE(
		"/notification-types/:id",
		r.AuditMW.AuditWithType("DeleteNotificationType"),
		r.AuthMW.AuthRequired(deleteScopesWithOpenID("governor:notifications")),
		r.mwUserAuthRequired(AuthRoleAdmin),
		r.deleteNotificationType,
	)

	rg.GET(
		"/notification-targets",
		r.AuditMW.AuditWithType("ListNotificationTargets"),
		r.AuthMW.AuthRequired(readScopesWithOpenID("governor:notifications")),
		r.listNotificationTargets,
	)

	rg.GET(
		"/notification-targets/:id",
		r.AuditMW.AuditWithType("GetNotificationTarget"),
		r.AuthMW.AuthRequired(readScopesWithOpenID("governor:notifications")),
		r.getNotificationTarget,
	)

	rg.POST(
		"/notification-targets",
		r.AuditMW.AuditWithType("CreateNotificationTarget"),
		r.AuthMW.AuthRequired(createScopesWithOpenID("governor:notifications")),
		r.mwUserAuthRequired(AuthRoleAdmin),
		r.createNotificationTarget,
	)

	rg.PUT(
		"/notification-targets/:id",
		r.AuditMW.AuditWithType("UpdateNotificationTarget"),
		r.AuthMW.AuthRequired(updateScopesWithOpenID("governor:notifications")),
		r.updateNotificationTarget,
	)

	rg.DELETE(
		"/notification-targets/:id",
		r.AuditMW.AuditWithType("DeleteNotificationTarget"),
		r.AuthMW.AuthRequired(deleteScopesWithOpenID("governor:notifications")),
		r.mwUserAuthRequired(AuthRoleAdmin),
		r.deleteNotificationTarget,
	)

	// extensions
	rg.GET(
		"/extensions",
		r.AuditMW.AuditWithType("ListExtensions"),
		r.AuthMW.AuthRequired(readScopesWithOpenID("governor:extensions")),
		r.listExtensions,
	)

	rg.GET(
		"/extensions/:eid",
		r.AuditMW.AuditWithType("GetExtension"),
		r.AuthMW.AuthRequired(readScopesWithOpenID("governor:extensions")),
		r.getExtension,
	)

	rg.POST(
		"/extensions",
		r.AuditMW.AuditWithType("CreateExtension"),
		r.AuthMW.AuthRequired(createScopesWithOpenID("governor:extensions")),
		r.mwUserAuthRequired(AuthRoleAdmin),
		r.createExtension,
	)

	rg.PATCH(
		"/extensions/:eid",
		r.AuditMW.AuditWithType("UpdateExtension"),
		r.AuthMW.AuthRequired(updateScopesWithOpenID("governor:extensions")),
		r.mwUserAuthRequired(AuthRoleAdmin),
		r.updateExtension,
	)

	rg.DELETE(
		"/extensions/:eid",
		r.AuditMW.AuditWithType("DeleteExtension"),
		r.AuthMW.AuthRequired(deleteScopesWithOpenID("governor:extensions")),
		r.mwUserAuthRequired(AuthRoleAdmin),
		r.deleteExtension,
	)

	// extension resource definitions
	rg.GET(
		"/extensions/:eid/erds",
		r.AuditMW.AuditWithType("ListExtensionResourceDefinitions"),
		r.AuthMW.AuthRequired(readScopesWithOpenID("governor:extensions")),
		r.listExtensionResourceDefinitions,
	)

	rg.POST(
		"/extensions/:eid/erds",
		r.AuditMW.AuditWithType("CreateExtensionResourceDefinition"),
		r.AuthMW.AuthRequired(createScopesWithOpenID("governor:extensions")),
		r.mwUserAuthRequired(AuthRoleAdmin),
		r.createExtensionResourceDefinition,
	)

	rg.GET(
		"/extensions/:eid/erds/:erd-id-slug",
		r.AuditMW.AuditWithType("GetExtensionResourceDefinitionByID"),
		r.AuthMW.AuthRequired(readScopesWithOpenID("governor:extensions")),
		r.getExtensionResourceDefinition,
	)

	rg.GET(
		"/extensions/:eid/erds/:erd-id-slug/:erd-version",
		r.AuditMW.AuditWithType("GetExtensionResourceDefinitionBySlug"),
		r.AuthMW.AuthRequired(readScopesWithOpenID("governor:extensions")),
		r.getExtensionResourceDefinition,
	)

	rg.PATCH(
		"/extensions/:eid/erds/:erd-id-slug",
		r.AuditMW.AuditWithType("UpdateExtensionResourceDefinitionByID"),
		r.AuthMW.AuthRequired(updateScopesWithOpenID("governor:extensions")),
		r.mwUserAuthRequired(AuthRoleAdmin),
		r.updateExtensionResourceDefinition,
	)

	rg.PATCH(
		"/extensions/:eid/erds/:erd-id-slug/:erd-version",
		r.AuditMW.AuditWithType("UpdateExtensionResourceDefinitionBySlug"),
		r.AuthMW.AuthRequired(updateScopesWithOpenID("governor:extensions")),
		r.mwUserAuthRequired(AuthRoleAdmin),
		r.updateExtensionResourceDefinition,
	)

	rg.DELETE(
		"/extensions/:eid/erds/:erd-id-slug",
		r.AuditMW.AuditWithType("DeleteExtensionResourceDefinitionByID"),
		r.AuthMW.AuthRequired(deleteScopesWithOpenID("governor:extensions")),
		r.mwUserAuthRequired(AuthRoleAdmin),
		r.deleteExtensionResourceDefinition,
	)

	rg.DELETE(
		"/extensions/:eid/erds/:erd-id-slug/:erd-version",
		r.AuditMW.AuditWithType("DeleteExtensionResourceDefinitionBySlug"),
		r.AuthMW.AuthRequired(deleteScopesWithOpenID("governor:extensions")),
		r.mwUserAuthRequired(AuthRoleAdmin),
		r.deleteExtensionResourceDefinition,
	)

	// extension resources
	rg.POST(
		"/extension-resources",
		r.AuditMW.AuditWithType("CreateExtensionResource"),
		r.AuthMW.AuthRequired(createScopesWithOpenID("governor:extensionresources")),
		r.mwUserAuthRequired(AuthRoleUser),
		mwFindERDWithRequestBody(r.DB),
		mwExtensionResourceGroupAuth(extResourceGroupAuthOwnerRef, r.DB),
		r.mwExtensionResourcesEnabledCheck,
		r.createExtensionResource,
	)

	rg.PATCH(
		"/extension-resources/:resource-id",
		r.AuditMW.AuditWithType("UpdateExtensionResource"),
		r.AuthMW.AuthRequired(updateScopesWithOpenID("governor:extensionresources")),
		r.mwUserAuthRequired(AuthRoleUser),
		mwFindERDWithRequestBody(r.DB),
		mwExtensionResourceGroupAuth(extResourceGroupAuthDBFetch, r.DB),
		r.mwExtensionResourcesEnabledCheck,
		r.updateExtensionResource,
	)

	rg.GET(
		"/extension-resources/:ex-slug/:erd-slug-plural/:erd-version",
		r.AuditMW.AuditWithType("ListSystemExtensionResources"),
		r.AuthMW.AuthRequired(readScopesWithOpenID("governor:extensionresources")),
		r.mwUserAuthRequired(AuthRoleUser),
		r.listSystemExtensionResources,
	)

	rg.GET(
		"/extension-resources/:ex-slug/:erd-slug-plural/:erd-version/:resource-id",
		r.AuditMW.AuditWithType("GetSystemExtensionResource"),
		r.AuthMW.AuthRequired(readScopesWithOpenID("governor:extensionresources")),
		r.mwUserAuthRequired(AuthRoleUser),
		r.getSystemExtensionResource,
	)

	rg.DELETE(
		"/extension-resources/:ex-slug/:erd-slug-plural/:erd-version/:resource-id",
		r.AuditMW.AuditWithType("DeleteSystemExtensionResource"),
		r.AuthMW.AuthRequired(deleteScopesWithOpenID("governor:extensionresources")),
		r.mwUserAuthRequired(AuthRoleUser),
		mwFindERDWithURIParams(r.DB),
		mwExtensionResourceGroupAuth(extResourceGroupAuthDBFetch, r.DB),
		r.mwExtensionResourcesEnabledCheck,
		r.deleteSystemExtensionResource,
	)

	// user extension resources
	rg.POST(
		"/users/:id/extension-resources/:ex-slug/:erd-slug-plural/:erd-version",
		r.AuditMW.AuditWithType("CreateUserExtensionResource"),
		r.AuthMW.AuthRequired(createScopesWithOpenID("governor:users")),
		r.mwUserAuthRequired(AuthRoleAdmin),
		r.mwExtensionResourcesEnabledCheck,
		r.createUserExtensionResource,
	)

	rg.POST(
		"/user/extension-resources/:ex-slug/:erd-slug-plural/:erd-version",
		r.AuditMW.AuditWithType("CreateAuthenticatedUserExtensionResource"),
		r.AuthMW.AuthRequired([]string{oidcScope}),
		r.mwUserAuthRequired(AuthRoleUser),
		r.mwExtensionResourcesEnabledCheck,
		r.createUserExtensionResource,
	)

	rg.GET(
		"/users/:id/extension-resources/:ex-slug/:erd-slug-plural/:erd-version",
		r.AuditMW.AuditWithType("ListUserExtensionResources"),
		r.AuthMW.AuthRequired(readScopesWithOpenID("governor:users")),
		r.mwUserAuthRequired(AuthRoleAdmin),
		r.listUserExtensionResources,
	)

	rg.GET(
		"/user/extension-resources/:ex-slug/:erd-slug-plural/:erd-version",
		r.AuditMW.AuditWithType("ListAuthenticatedUserExtensionResources"),
		r.AuthMW.AuthRequired([]string{oidcScope}),
		r.mwUserAuthRequired(AuthRoleUser),
		r.listUserExtensionResources,
	)

	rg.GET(
		"/users/:id/extension-resources/:ex-slug/:erd-slug-plural/:erd-version/:resource-id",
		r.AuditMW.AuditWithType("GetUserExtensionResource"),
		r.AuthMW.AuthRequired(readScopesWithOpenID("governor:users")),
		r.mwUserAuthRequired(AuthRoleAdmin),
		r.getUserExtensionResource,
	)

	rg.GET(
		"/user/extension-resources/:ex-slug/:erd-slug-plural/:erd-version/:resource-id",
		r.AuditMW.AuditWithType("GetAuthenticatedUserExtensionResources"),
		r.AuthMW.AuthRequired([]string{oidcScope}),
		r.mwUserAuthRequired(AuthRoleUser),
		r.getUserExtensionResource,
	)

	rg.PATCH(
		"/users/:id/extension-resources/:ex-slug/:erd-slug-plural/:erd-version/:resource-id",
		r.AuditMW.AuditWithType("UpdateUserExtensionResource"),
		r.AuthMW.AuthRequired(updateScopesWithOpenID("governor:users")),
		r.mwUserAuthRequired(AuthRoleAdmin),
		r.mwExtensionResourcesEnabledCheck,
		r.updateUserExtensionResource,
	)

	rg.PATCH(
		"/user/extension-resources/:ex-slug/:erd-slug-plural/:erd-version/:resource-id",
		r.AuditMW.AuditWithType("UpdateAuthenticatedUserExtensionResources"),
		r.AuthMW.AuthRequired([]string{oidcScope}),
		r.mwUserAuthRequired(AuthRoleUser),
		r.mwExtensionResourcesEnabledCheck,
		r.updateUserExtensionResource,
	)

	rg.DELETE(
		"/users/:id/extension-resources/:ex-slug/:erd-slug-plural/:erd-version/:resource-id",
		r.AuditMW.AuditWithType("DeleteUserExtensionResource"),
		r.AuthMW.AuthRequired(deleteScopesWithOpenID("governor:users")),
		r.mwUserAuthRequired(AuthRoleAdmin),
		r.mwExtensionResourcesEnabledCheck,
		r.deleteUserExtensionResource,
	)

	rg.DELETE(
		"/user/extension-resources/:ex-slug/:erd-slug-plural/:erd-version/:resource-id",
		r.AuditMW.AuditWithType("DeleteAuthenticatedUserExtensionResources"),
		r.AuthMW.AuthRequired([]string{oidcScope}),
		r.mwUserAuthRequired(AuthRoleUser),
		r.mwExtensionResourcesEnabledCheck,
		r.deleteUserExtensionResource,
	)

	// retention endpoints are used to permanently delete records from the system
	// that has been soft deleted previously and passed the retention period
	rg.DELETE(
		"/retentions/users/:id",
		r.AuditMW.AuditWithType("PermanentlyDeleteUserRecord"),
		r.AuthMW.AuthRequired(deleteScopesWithOpenID("governor:users")),
		r.mwUserAuthRequired(AuthRoleAdmin),
		r.deleteUserRecord,
	)
}

func contains(list []string, item string) bool {
	for _, i := range list {
		if i == item {
			return true
		}
	}

	return false
}

// createScopesWithOpenID returns the openid scope in addition to the standard governor create scopes
func createScopesWithOpenID(sc string) []string {
	return append(ginjwt.CreateScopes(sc), oidcScope)
}

// deleteScopesWithOpenID returns the openid scope in addition to the standard governor delete scopes
func deleteScopesWithOpenID(sc string) []string {
	return append(ginjwt.DeleteScopes(sc), oidcScope)
}

// readScopesWithOpenID returns the openid scope in addition to the standard governor read scopes
func readScopesWithOpenID(sc string) []string {
	return append(ginjwt.ReadScopes(sc), oidcScope)
}

// updateScopesWithOpenID returns the openid scope in addition to the standard governor update scopes
func updateScopesWithOpenID(sc string) []string {
	return append(ginjwt.UpdateScopes(sc), oidcScope)
}
