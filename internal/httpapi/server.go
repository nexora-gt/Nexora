package httpapi

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"nexora.dev/nexora/internal/auth"
	"nexora.dev/nexora/internal/commitstatus"
	"nexora.dev/nexora/internal/config"
	"nexora.dev/nexora/internal/federation"
	"nexora.dev/nexora/internal/git"
	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/issue"
	"nexora.dev/nexora/internal/notification"
	"nexora.dev/nexora/internal/permission"
	"nexora.dev/nexora/internal/pullrequest"
	"nexora.dev/nexora/internal/relay"
	"nexora.dev/nexora/internal/release"
	"nexora.dev/nexora/internal/repository"
	"nexora.dev/nexora/internal/storage"
	"nexora.dev/nexora/internal/webhook"
)

const Version = "0.1.0"

const maxGitBodyBytes = 128 << 20

type Server struct {
	cfg                config.Config
	db                 *storage.DB
	keyring            *identity.Keyring
	actors             *identity.Store
	auth               *auth.Service
	repos              *repository.Service
	issues             *issue.Service
	prs                *pullrequest.Service
	notifications      *notification.Service
	releases           *release.Service
	statuses           *commitstatus.Service
	webhooks           *webhook.Service
	fed                *federation.Service
	smart              *git.SmartHTTP
	instanceKey        identity.InstanceKey
	instancePrivateKey ed25519.PrivateKey
	webFS              fs.FS
	mux                *http.ServeMux
	logger             *slog.Logger
	apiLimiter         requestLimiter
	authLimiter        requestLimiter
	fedLimiter         requestLimiter
	relayMu            sync.Mutex
	relayClient        *relay.Client
	relayCancel        context.CancelFunc
	relayState         relayRuntimeState
	trustedProxies     []*net.IPNet
	instanceMu         sync.RWMutex
	instanceName       string
	registrationOn     bool
}

func New(cfg config.Config, db *storage.DB, masterKey []byte, webFS fs.FS, logger *slog.Logger) (*Server, error) {
	return NewWithKeyring(cfg, db, identity.NewKeyring(masterKey), webFS, logger)
}

func NewWithKeyring(cfg config.Config, db *storage.DB, keyring *identity.Keyring, webFS fs.FS, logger *slog.Logger) (*Server, error) {
	if err := cfg.EnsureDataDirs(); err != nil {
		return nil, err
	}
	if logger == nil {
		logger = slog.Default()
	}
	smart, err := git.NewSmartHTTP(filepath.Join(cfg.DataDir, "repos"))
	if err != nil {
		return nil, fmt.Errorf("initialize git smart http: %w", err)
	}
	actors := identity.NewStore(db)
	instanceKey, sealedPrivateKey, err := actors.EnsureInstanceKey(context.Background(), db.Pool, cfg.ExternalOrigin(), keyring)
	if err != nil {
		return nil, fmt.Errorf("ensure instance key: %w", err)
	}
	if !strings.HasPrefix(instanceKey.KeyID, cfg.ExternalOrigin()+"/") {
		return nil, fmt.Errorf("instance key %s belongs to a different origin than external_url %s; restore the original external_url or reset the instance database", instanceKey.KeyID, cfg.ExternalOrigin())
	}
	instancePrivateKey, err := keyring.DecryptPrivateKey(sealedPrivateKey)
	if err != nil {
		return nil, fmt.Errorf("decrypt instance key: %w", err)
	}
	cfg, relayState, err := loadRelayRuntimeState(context.Background(), db, keyring, cfg)
	if err != nil {
		return nil, fmt.Errorf("load relay settings: %w", err)
	}
	repos := repository.NewService(db, cfg, actors)
	issues := issue.NewService(db, cfg, repos, actors)
	prs := pullrequest.NewService(db, cfg, repos, actors)
	notifications := notification.NewService(db, cfg, actors, logger)
	webhooks := webhook.NewService(db, cfg, logger)
	webhooks.SetKeyring(keyring)
	notifier := &combinedNotifier{notifications: notifications, webhooks: webhooks}
	issues.SetNotifier(notifier)
	prs.SetNotifier(notifier)
	releases := release.NewService(db, cfg, repos, actors)
	releases.SetNotifier(notifier)
	statuses := commitstatus.NewService(db, cfg, repos, actors)
	fed := federation.NewService(cfg, db, keyring, instanceKey, instancePrivateKey, actors, repos, issues, prs, logger)
	s := &Server{
		cfg:                cfg,
		db:                 db,
		keyring:            keyring,
		actors:             actors,
		auth:               auth.NewService(db, cfg, keyring, actors),
		repos:              repos,
		issues:             issues,
		prs:                prs,
		notifications:      notifications,
		releases:           releases,
		statuses:           statuses,
		webhooks:           webhooks,
		fed:                fed,
		smart:              smart,
		instanceKey:        instanceKey,
		instancePrivateKey: instancePrivateKey,
		webFS:              webFS,
		mux:                http.NewServeMux(),
		logger:             logger,
		apiLimiter:         newRequestLimiter(cfg.RateLimitBackend, db.Pool, cfg.APIRateLimitPerMinute),
		authLimiter:        newRequestLimiter(cfg.RateLimitBackend, db.Pool, cfg.AuthRateLimitPerMinute),
		fedLimiter:         newRequestLimiter(cfg.RateLimitBackend, db.Pool, cfg.FederationRateLimitPerMinute),
		trustedProxies:     parseTrustedProxies(cfg.TrustedProxies),
		instanceName:       cfg.InstanceName,
		registrationOn:     cfg.RegistrationEnabled,
	}
	if err := s.loadInstanceSettings(context.Background()); err != nil {
		return nil, fmt.Errorf("load instance settings: %w", err)
	}
	s.registerRoutes()
	fed.Start(context.Background())
	webhooks.Start(context.Background())
	s.applyRelayRuntime(cfg, relayState)
	return s, nil
}

// Close stops background federation and relay workers.
func (s *Server) Close() {
	s.relayMu.Lock()
	cancel := s.relayCancel
	s.relayCancel = nil
	s.relayMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if s.webhooks != nil {
		s.webhooks.Close()
	}
	if s.fed != nil {
		s.fed.Close()
	}
}

func (s *Server) registerRoutes() {
	s.mux.HandleFunc("GET /healthz", s.handleHealthz)
	s.mux.HandleFunc("GET /metrics", s.handleMetrics)
	s.mux.HandleFunc("GET /api/v1/openapi.json", s.handleOpenAPI)
	s.mux.HandleFunc("GET /.well-known/nexora", s.handleDiscovery)
	s.mux.HandleFunc("GET /.well-known/webfinger", s.handleWebFinger)
	s.mux.HandleFunc("GET /.well-known/nodeinfo", s.handleNodeInfo)
	s.mux.HandleFunc("GET /nodeinfo/2.1", s.handleNodeInfo21)

	// Federation
	s.mux.HandleFunc("POST /federation/v1/inbox", s.handleFederationInbox)
	s.mux.HandleFunc("GET /federation/v1/git/bundles", s.handleBundleDownload)
	s.mux.HandleFunc("POST /api/v1/federation/activities", s.handleCreateActivity)
	s.mux.HandleFunc("GET /api/v1/federation/events", s.handleListFederationEvents)
	s.mux.HandleFunc("GET /api/v1/federation/resolve", s.handleResolveRemote)
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/grants", s.handleListGrants)
	s.mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/grants", s.handleCreateGrant)
	s.mux.HandleFunc("DELETE /api/v1/repos/{owner}/{repo}/grants", s.handleRevokeGrant)
	s.mux.HandleFunc("POST /api/v1/admin/federation/cleanup", s.handleFederationCleanup)
	s.mux.HandleFunc("POST /api/v1/admin/keys/instance/rotate", s.handleRotateInstanceKey)
	s.mux.HandleFunc("POST /api/v1/admin/keys/master/rotate", s.handleRotateMasterKey)
	s.mux.HandleFunc("GET /api/v1/admin/relay", s.handleAdminRelayStatus)
	s.mux.HandleFunc("POST /api/v1/admin/relay/register", s.handleAdminRegisterRelay)
	s.mux.HandleFunc("PUT /api/v1/admin/relay", s.handleAdminConfigureRelay)
	s.mux.HandleFunc("DELETE /api/v1/admin/relay", s.handleAdminDisconnectRelay)
	s.mux.HandleFunc("POST /api/v1/admin/relay/rotate-token", s.handleAdminRotateRelayToken)
	s.mux.HandleFunc("POST /api/v1/user/keys/rotate", s.handleRotateActorKey)
	s.mux.HandleFunc("GET /api/v1/admin/instance-allowlist", s.handleListInstanceAllowlist)
	s.mux.HandleFunc("POST /api/v1/admin/instance-allowlist", s.handleCreateInstanceAllowlist)
	s.mux.HandleFunc("DELETE /api/v1/admin/instance-allowlist/{domain}", s.handleDeleteInstanceAllowlist)
	s.mux.HandleFunc("GET /api/v1/admin/instance-blocks", s.handleListInstanceBlocks)
	s.mux.HandleFunc("POST /api/v1/admin/instance-blocks", s.handleCreateInstanceBlock)
	s.mux.HandleFunc("DELETE /api/v1/admin/instance-blocks/{domain}", s.handleDeleteInstanceBlock)
	s.mux.HandleFunc("GET /api/v1/admin/users", s.handleAdminUsers)
	s.mux.HandleFunc("PATCH /api/v1/admin/users/{username}", s.handleAdminUpdateUser)
	s.mux.HandleFunc("GET /api/v1/admin/audit", s.handleAdminAudit)
	s.mux.HandleFunc("GET /api/v1/admin/deliveries", s.handleAdminDeliveries)
	s.mux.HandleFunc("POST /api/v1/admin/deliveries/{id}/retry", s.handleAdminRetryDelivery)
	s.mux.HandleFunc("GET /api/v1/admin/stats", s.handleAdminStats)
	s.mux.HandleFunc("GET /api/v1/admin/settings", s.handleGetInstanceSettings)
	s.mux.HandleFunc("PATCH /api/v1/admin/settings", s.handleUpdateInstanceSettings)

	// Auth and account
	s.mux.HandleFunc("POST /api/v1/auth/register", s.handleRegister)
	s.mux.HandleFunc("POST /api/v1/auth/login", s.handleLogin)
	s.mux.HandleFunc("POST /api/v1/auth/logout", s.handleLogout)
	s.mux.HandleFunc("POST /api/v1/auth/password-reset/request", s.handleRequestPasswordReset)
	s.mux.HandleFunc("POST /api/v1/auth/password-reset/confirm", s.handleConfirmPasswordReset)
	s.mux.HandleFunc("POST /api/v1/auth/passkey/options", s.handlePasskeyLoginOptions)
	s.mux.HandleFunc("POST /api/v1/auth/passkey/login", s.handlePasskeyLogin)
	s.mux.HandleFunc("GET /api/v1/user/totp", s.handleTOTPStatus)
	s.mux.HandleFunc("POST /api/v1/user/totp/setup", s.handleTOTPSetup)
	s.mux.HandleFunc("POST /api/v1/user/totp/enable", s.handleTOTPEnable)
	s.mux.HandleFunc("POST /api/v1/user/totp/disable", s.handleTOTPDisable)
	s.mux.HandleFunc("GET /api/v1/auth/me", s.handleMe)
	s.mux.HandleFunc("GET /api/v1/instance", s.handleInstance)
	s.mux.HandleFunc("GET /api/v1/users/{username}", s.handleUserProfile)
	s.mux.HandleFunc("PATCH /api/v1/user", s.handleUpdateProfile)
	s.mux.HandleFunc("PATCH /api/v1/user/password", s.handleChangePassword)
	s.mux.HandleFunc("DELETE /api/v1/user", s.handleDeleteAccount)
	s.mux.HandleFunc("PUT /api/v1/user/email", s.handleSetEmail)
	s.mux.HandleFunc("POST /api/v1/user/email/verification/request", s.handleRequestEmailVerification)
	s.mux.HandleFunc("POST /api/v1/auth/email/verify", s.handleVerifyEmail)
	s.mux.HandleFunc("GET /api/v1/user/sessions", s.handleListSessions)
	s.mux.HandleFunc("DELETE /api/v1/user/sessions/{id}", s.handleRevokeSession)
	s.mux.HandleFunc("POST /api/v1/user/sessions/revoke-others", s.handleRevokeOtherSessions)
	s.mux.HandleFunc("GET /api/v1/tokens", s.handleListTokens)
	s.mux.HandleFunc("POST /api/v1/tokens", s.handleCreateToken)
	s.mux.HandleFunc("DELETE /api/v1/tokens/{id}", s.handleRevokeToken)
	s.mux.HandleFunc("GET /api/v1/user/ssh-keys", s.handleListSSHKeys)
	s.mux.HandleFunc("POST /api/v1/user/ssh-keys", s.handleCreateSSHKey)
	s.mux.HandleFunc("DELETE /api/v1/user/ssh-keys/{id}", s.handleDeleteSSHKey)
	s.mux.HandleFunc("GET /api/v1/user/passkeys", s.handleListPasskeys)
	s.mux.HandleFunc("POST /api/v1/user/passkeys/options", s.handlePasskeyRegistrationOptions)
	s.mux.HandleFunc("POST /api/v1/user/passkeys", s.handlePasskeyRegister)
	s.mux.HandleFunc("DELETE /api/v1/user/passkeys/{id}", s.handleDeletePasskey)
	s.mux.HandleFunc("GET /api/v1/dashboard/repositories", s.handleDashboardRepos)
	s.mux.HandleFunc("GET /api/v1/explore/repositories", s.handleExploreRepos)
	s.mux.HandleFunc("GET /api/v1/search", s.handleGlobalSearch)
	s.mux.HandleFunc("GET /api/v1/search/code", s.handleGlobalCodeSearch)
	s.mux.HandleFunc("GET /api/v1/snippets", s.handleListSnippets)
	s.mux.HandleFunc("POST /api/v1/snippets", s.handleCreateSnippet)
	s.mux.HandleFunc("GET /api/v1/snippets/{id}", s.handleGetSnippet)
	s.mux.HandleFunc("PATCH /api/v1/snippets/{id}", s.handleUpdateSnippet)
	s.mux.HandleFunc("DELETE /api/v1/snippets/{id}", s.handleDeleteSnippet)
	s.mux.HandleFunc("GET /api/v1/snippets/{id}/comments", s.handleListSnippetComments)
	s.mux.HandleFunc("POST /api/v1/snippets/{id}/comments", s.handleCreateSnippetComment)
	s.mux.HandleFunc("PATCH /api/v1/snippets/{id}/comments/{commentId}", s.handleUpdateSnippetComment)
	s.mux.HandleFunc("DELETE /api/v1/snippets/{id}/comments/{commentId}", s.handleDeleteSnippetComment)
	s.mux.HandleFunc("GET /api/v1/snippets/{id}/revisions", s.handleListSnippetRevisions)
	s.mux.HandleFunc("POST /api/v1/snippets/{id}/fork", s.handleForkSnippet)
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/wiki", s.handleListWiki)
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/wiki/{slug}", s.handleGetWiki)
	s.mux.HandleFunc("PUT /api/v1/repos/{owner}/{repo}/wiki/{slug}", s.handlePutWiki)
	s.mux.HandleFunc("DELETE /api/v1/repos/{owner}/{repo}/wiki/{slug}", s.handleDeleteWiki)
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/wiki/{slug}/revisions", s.handleListWikiRevisions)
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/wiki/{slug}/revisions/{revisionId}/diff", s.handleWikiRevisionDiff)
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/wiki-revisions/{revisionId}", s.handleGetWikiRevision)
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/wiki-search", s.handleSearchWiki)
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/lfs-locks", s.handleListLFSLocksAPI)
	s.mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/lfs-locks", s.handleCreateLFSLockAPI)
	s.mux.HandleFunc("DELETE /api/v1/repos/{owner}/{repo}/lfs-locks/{id}", s.handleUnlockLFSLockAPI)
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/deploy-keys", s.handleListDeployKeys)
	s.mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/deploy-keys", s.handleCreateDeployKey)
	s.mux.HandleFunc("DELETE /api/v1/repos/{owner}/{repo}/deploy-keys/{id}", s.handleDeleteDeployKey)

	// Notifications
	s.mux.HandleFunc("GET /api/v1/notifications/preferences", s.handleGetNotificationPreferences)
	s.mux.HandleFunc("PUT /api/v1/notifications/preferences", s.handleSetNotificationPreferences)
	s.mux.HandleFunc("GET /api/v1/notifications", s.handleListNotifications)
	s.mux.HandleFunc("GET /api/v1/notifications/unread-count", s.handleUnreadNotificationCount)
	s.mux.HandleFunc("POST /api/v1/notifications/read-all", s.handleMarkAllNotificationsRead)
	s.mux.HandleFunc("POST /api/v1/notifications/{id}/read", s.handleMarkNotificationRead)
	s.mux.HandleFunc("DELETE /api/v1/notifications/{id}", s.handleDeleteNotification)

	// Organizations
	s.mux.HandleFunc("POST /api/v1/orgs", s.handleCreateOrg)
	s.mux.HandleFunc("GET /api/v1/orgs/{slug}", s.handleGetOrg)
	s.mux.HandleFunc("PATCH /api/v1/orgs/{slug}", s.handleUpdateOrg)
	s.mux.HandleFunc("DELETE /api/v1/orgs/{slug}", s.handleDeleteOrg)
	s.mux.HandleFunc("GET /api/v1/orgs/{slug}/members", s.handleListOrgMembers)
	s.mux.HandleFunc("POST /api/v1/orgs/{slug}/members", s.handleAddOrgMember)
	s.mux.HandleFunc("DELETE /api/v1/orgs/{slug}/members/{username}", s.handleRemoveOrgMember)
	s.mux.HandleFunc("GET /api/v1/user/orgs", s.handleListMyOrgs)

	// Repositories
	s.mux.HandleFunc("POST /api/v1/repositories", s.handleCreateRepo)
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}", s.handleGetRepo)
	s.mux.HandleFunc("PATCH /api/v1/repos/{owner}/{repo}", s.handleUpdateRepo)
	s.mux.HandleFunc("DELETE /api/v1/repos/{owner}/{repo}", s.handleDeleteRepo)
	s.mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/forks", s.handleForkRepo)
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/members", s.handleListMembers)
	s.mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/members", s.handleAddMember)
	s.mux.HandleFunc("DELETE /api/v1/repos/{owner}/{repo}/members/{username}", s.handleRemoveMember)
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/branch-protections", s.handleListBranchProtections)
	s.mux.HandleFunc("PUT /api/v1/repos/{owner}/{repo}/branch-protections", s.handleSetBranchProtection)
	s.mux.HandleFunc("DELETE /api/v1/repos/{owner}/{repo}/branch-protections", s.handleDeleteBranchProtection)
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/tag-protections", s.handleListTagProtections)
	s.mux.HandleFunc("PUT /api/v1/repos/{owner}/{repo}/tag-protections", s.handleSetTagProtection)
	s.mux.HandleFunc("DELETE /api/v1/repos/{owner}/{repo}/tag-protections", s.handleDeleteTagProtection)
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/subscription", s.handleGetSubscription)
	s.mux.HandleFunc("PUT /api/v1/repos/{owner}/{repo}/subscription", s.handleWatchRepository)
	s.mux.HandleFunc("DELETE /api/v1/repos/{owner}/{repo}/subscription", s.handleUnwatchRepository)
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/star", s.handleGetStar)
	s.mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/star", s.handleStarRepo)
	s.mux.HandleFunc("DELETE /api/v1/repos/{owner}/{repo}/star", s.handleUnstarRepo)
	s.mux.HandleFunc("GET /api/v1/user/starred", s.handleStarredRepos)

	// Git read API
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/branches", s.handleBranches)
	s.mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/branches", s.handleCreateBranch)
	s.mux.HandleFunc("DELETE /api/v1/repos/{owner}/{repo}/branches", s.handleDeleteBranch)
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/tags", s.handleTags)
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/tree", s.handleTree)
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/blob", s.handleBlob)
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/raw", s.handleRaw)
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/commits", s.handleCommits)
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/commits/{sha}", s.handleCommitDetail)
	s.mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/commits/{sha}/statuses", s.handleSetCommitStatus)
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/commits/{sha}/status", s.handleGetCombinedStatus)
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/search/code", s.handleCodeSearch)
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/blob/blame", s.handleBlame)
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/file-history", s.handleFileHistory)
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/compare", s.handleCompare)
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/archive", s.handleArchiveDownload)
	s.mux.HandleFunc("GET /sitemap.xml", s.handleSitemap)
	s.mux.HandleFunc("GET /robots.txt", s.handleRobots)

	// Issues
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/issues", s.handleListIssues)
	s.mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/issues", s.handleCreateIssue)
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/issues/{number}", s.handleGetIssue)
	s.mux.HandleFunc("PATCH /api/v1/repos/{owner}/{repo}/issues/{number}", s.handleUpdateIssue)
	s.mux.HandleFunc("DELETE /api/v1/repos/{owner}/{repo}/issues/{number}", s.handleDeleteIssue)
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/issues/{number}/comments", s.handleListIssueComments)
	s.mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/issues/{number}/comments", s.handleAddComment)
	s.mux.HandleFunc("PATCH /api/v1/repos/{owner}/{repo}/issues/{number}/comments/{id}", s.handleUpdateIssueComment)
	s.mux.HandleFunc("DELETE /api/v1/repos/{owner}/{repo}/issues/{number}/comments/{id}", s.handleDeleteIssueComment)
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/labels", s.handleListLabels)
	s.mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/labels", s.handleCreateLabel)
	s.mux.HandleFunc("PATCH /api/v1/repos/{owner}/{repo}/labels/{id}", s.handleUpdateLabel)
	s.mux.HandleFunc("DELETE /api/v1/repos/{owner}/{repo}/labels/{id}", s.handleDeleteLabel)
	s.mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/issues/{number}/labels", s.handleAddLabel)
	s.mux.HandleFunc("DELETE /api/v1/repos/{owner}/{repo}/issues/{number}/labels/{labelId}", s.handleRemoveLabel)
	s.mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/issues/{number}/assignees", s.handleAddAssignee)
	s.mux.HandleFunc("DELETE /api/v1/repos/{owner}/{repo}/issues/{number}/assignees/{username}", s.handleRemoveAssignee)
	s.mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/issues/{number}/milestone", s.handleSetIssueMilestone)
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/issue-templates", s.handleListTemplates)
	s.mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/issue-templates", s.handleCreateTemplate)
	s.mux.HandleFunc("PATCH /api/v1/repos/{owner}/{repo}/issue-templates/{id}", s.handleUpdateTemplate)
	s.mux.HandleFunc("DELETE /api/v1/repos/{owner}/{repo}/issue-templates/{id}", s.handleDeleteTemplate)
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/milestones", s.handleListMilestones)
	s.mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/milestones", s.handleCreateMilestone)
	s.mux.HandleFunc("PATCH /api/v1/repos/{owner}/{repo}/milestones/{number}", s.handleUpdateMilestone)
	s.mux.HandleFunc("DELETE /api/v1/repos/{owner}/{repo}/milestones/{number}", s.handleDeleteMilestone)
	s.mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/milestones/{number}/state", s.handleMilestoneState)

	// Releases
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/releases", s.handleListReleases)
	s.mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/releases", s.handleCreateRelease)
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/releases/{id}", s.handleGetRelease)
	s.mux.HandleFunc("PATCH /api/v1/repos/{owner}/{repo}/releases/{id}", s.handleUpdateRelease)
	s.mux.HandleFunc("DELETE /api/v1/repos/{owner}/{repo}/releases/{id}", s.handleDeleteRelease)
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/releases/{id}/assets", s.handleListReleaseAssets)
	s.mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/releases/{id}/assets", s.handleUploadReleaseAsset)
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/releases/{id}/assets/{assetId}", s.handleDownloadReleaseAsset)
	s.mux.HandleFunc("DELETE /api/v1/repos/{owner}/{repo}/releases/{id}/assets/{assetId}", s.handleDeleteReleaseAsset)

	// Webhooks
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/webhooks", s.handleListWebhooks)
	s.mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/webhooks", s.handleCreateWebhook)
	s.mux.HandleFunc("PATCH /api/v1/repos/{owner}/{repo}/webhooks/{id}", s.handleUpdateWebhook)
	s.mux.HandleFunc("DELETE /api/v1/repos/{owner}/{repo}/webhooks/{id}", s.handleDeleteWebhook)
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/webhooks/{id}/deliveries", s.handleListWebhookDeliveries)
	s.mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/webhooks/{id}/deliveries/{deliveryId}/retry", s.handleRetryWebhookDelivery)
	s.mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/webhooks/{id}/ping", s.handlePingWebhook)

	// Pull requests
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/pulls", s.handleListPulls)
	s.mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/pulls", s.handleCreatePull)
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/pulls/{number}", s.handleGetPull)
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/pulls/{number}/reviews", s.handleListReviews)
	s.mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/pulls/{number}/reviews", s.handleCreateReview)
	s.mux.HandleFunc("PATCH /api/v1/repos/{owner}/{repo}/pulls/{number}", s.handleUpdatePull)
	s.mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/pulls/{number}/close", s.handleClosePull)
	s.mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/pulls/{number}/reopen", s.handleReopenPull)
	s.mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/pulls/{number}/merge", s.handleMergePull)
	s.mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/pulls/{number}/reviews/{reviewId}/dismiss", s.handleDismissReview)
	s.mux.HandleFunc("PATCH /api/v1/repos/{owner}/{repo}/pulls/{number}/metadata", s.handleSetPullExtras)
	s.mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/pulls/{number}/labels", s.handleAddPullLabel)
	s.mux.HandleFunc("DELETE /api/v1/repos/{owner}/{repo}/pulls/{number}/labels/{labelId}", s.handleRemovePullLabel)
	s.mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/pulls/{number}/assignees", s.handleAddPullAssignee)
	s.mux.HandleFunc("DELETE /api/v1/repos/{owner}/{repo}/pulls/{number}/assignees/{username}", s.handleRemovePullAssignee)
	s.mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/pulls/{number}/ready", s.handleMarkPullReady)
	s.mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/pulls/{number}/auto-merge", s.handleSetAutoMerge)
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/merge-queue", s.handleListMergeQueue)
	s.mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/pulls/{number}/merge-queue", s.handleAddMergeQueue)
	s.mux.HandleFunc("DELETE /api/v1/repos/{owner}/{repo}/pulls/{number}/merge-queue", s.handleRemoveMergeQueue)
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/pulls/{number}/comments", s.handleListPRComments)
	s.mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/pulls/{number}/comments", s.handleCreatePRComment)
	s.mux.HandleFunc("PATCH /api/v1/repos/{owner}/{repo}/pulls/{number}/comments/{id}", s.handleUpdatePRComment)
	s.mux.HandleFunc("DELETE /api/v1/repos/{owner}/{repo}/pulls/{number}/comments/{id}", s.handleDeletePRComment)
	s.mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/pulls/{number}/diff", s.handlePullDiff)

	// JSON fallbacks for unknown API/federation paths.
	s.mux.HandleFunc("/api/", s.handleAPINotFound)
	s.mux.HandleFunc("/federation/", s.handleAPINotFound)
	s.mux.HandleFunc("/.well-known/", s.handleAPINotFound)
	s.mux.HandleFunc("/ap/", s.handleAPINotFound)
	s.mux.HandleFunc("/nodeinfo/", s.handleAPINotFound)
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	r = withClientIP(r, resolveClientIP(r, s.trustedProxies))
	s.setSecurityHeaders(w, r)
	p := r.URL.Path
	if strings.HasPrefix(p, "/api/") || strings.HasPrefix(p, "/federation/") ||
		strings.HasPrefix(p, "/.well-known/") || strings.HasPrefix(p, "/ap/") || p == "/healthz" || strings.HasPrefix(p, "/nodeinfo/") {
		// Never let edge caches (including Cloudflare) store dynamic API,
		// federation, discovery, or health responses.
		w.Header().Set("Cache-Control", "no-store")
	}
	if !s.allowRate(w, r) {
		return
	}

	if strings.HasPrefix(p, "/api/") || strings.HasPrefix(p, "/federation/") ||
		strings.HasPrefix(p, "/.well-known/") || strings.HasPrefix(p, "/ap/") || p == "/healthz" || strings.HasPrefix(p, "/nodeinfo/") {
		s.mux.ServeHTTP(w, r)
		return
	}

	if owner, repoName, suffix, ok := parseGitPath(p); ok {
		s.handleGit(w, r, owner, repoName, suffix)
		return
	}

	if acceptsNP(r) {
		if username, ok := parseActorPath(p); ok {
			s.handleActorNP(w, r, username)
			return
		}
		if owner, repoName, ok := parseRepositoryPath(p); ok {
			s.handleRepositoryNP(w, r, owner, repoName)
			return
		}
	}

	s.serveWeb(w, r)
}

func (s *Server) allowRate(w http.ResponseWriter, r *http.Request) bool {
	if _, relayed := relay.RelayedFrom(r.Context()); relayed {
		return true
	}
	p := r.URL.Path
	var limiter requestLimiter
	scope := ""
	switch {
	case strings.HasPrefix(p, "/federation/"):
		limiter = s.fedLimiter
		scope = "fed"
	case p == "/api/v1/auth/login" || p == "/api/v1/auth/register":
		limiter = s.authLimiter
		scope = "auth"
	case strings.HasPrefix(p, "/api/"):
		limiter = s.apiLimiter
		scope = "api"
	default:
		return true
	}
	key := scope + ":" + clientIP(r)
	if limiter.Allow(r.Context(), key) {
		return true
	}
	retry := limiter.RetryAfter(r.Context(), key)
	seconds := int((retry + time.Second - 1) / time.Second)
	if seconds < 1 {
		seconds = 1
	}
	w.Header().Set("Retry-After", fmt.Sprintf("%d", seconds))
	writeError(w, http.StatusTooManyRequests, "rate_limited", "too many requests; try again later")
	return false
}

func (s *Server) setSecurityHeaders(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
	h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
	h.Set("Content-Security-Policy", "default-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'; img-src 'self' data: https:; style-src 'self' 'unsafe-inline'; script-src 'self'; connect-src 'self'; font-src 'self' data:")
	if s.cfg.IsHTTPS() {
		h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
	}
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.db.Ping(ctx); err != nil {
		s.logger.Error("health check failed", "error", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"status":   "unavailable",
			"service":  "nexora",
			"version":  Version,
			"database": "error",
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "ok",
		"service":  "nexora",
		"version":  Version,
		"database": "ok",
	})
}

type discoveryResponse struct {
	Protocol string `json:"protocol"`
	Software string `json:"software"`
	Version  string `json:"version"`
	Instance struct {
		Origin    string `json:"origin"`
		Name      string `json:"name"`
		KeyID     string `json:"keyId"`
		PublicKey struct {
			Algorithm string `json:"algorithm"`
			PublicKey string `json:"publicKey"`
		} `json:"publicKey"`
	} `json:"instance"`
	Endpoints struct {
		Inbox           string `json:"inbox"`
		Events          string `json:"events"`
		GitCapabilities string `json:"gitCapabilities"`
	} `json:"endpoints"`
	Limits struct {
		MaxBodyBytes           int64 `json:"maxBodyBytes"`
		PrivateCacheTTLSeconds int64 `json:"privateCacheTtlSeconds"`
	} `json:"limits"`
}

func (s *Server) handleDiscovery(w http.ResponseWriter, r *http.Request) {
	var doc discoveryResponse
	doc.Protocol = "np/1"
	doc.Software = "nexora"
	doc.Version = Version
	origin := s.cfg.ExternalOrigin()
	doc.Instance.Origin = origin
	doc.Instance.Name = s.effectiveInstanceName()
	currentKey := s.fed.InstanceKey()
	doc.Instance.KeyID = currentKey.KeyID
	doc.Instance.PublicKey.Algorithm = identity.KeyAlgorithmEd25519
	doc.Instance.PublicKey.PublicKey = identity.EncodePublicKey(currentKey.PublicKey)
	doc.Endpoints.Inbox = origin + "/federation/v1/inbox"
	doc.Endpoints.Events = origin + "/federation/v1/events/{id}"
	doc.Endpoints.GitCapabilities = origin + "/federation/v1/git/bundles"
	doc.Limits.MaxBodyBytes = s.cfg.MaxBodyBytes
	doc.Limits.PrivateCacheTTLSeconds = int64(s.cfg.PrivateCacheTTL().Seconds())
	writeJSON(w, http.StatusOK, doc)
}

func (s *Server) handleWebFinger(w http.ResponseWriter, r *http.Request) {
	resource := strings.TrimSpace(r.URL.Query().Get("resource"))
	if !strings.HasPrefix(resource, "acct:") {
		writeError(w, http.StatusBadRequest, "invalid_resource", "resource must be an acct: URI")
		return
	}
	account := strings.TrimPrefix(resource, "acct:")
	at := strings.LastIndex(account, "@")
	if at <= 0 || at == len(account)-1 {
		writeError(w, http.StatusBadRequest, "invalid_resource", "resource must be username@domain")
		return
	}
	username := strings.ToLower(account[:at])
	domain := strings.ToLower(account[at+1:])
	if domain != strings.ToLower(s.cfg.Domain()) {
		writeError(w, http.StatusNotFound, "not_found", "actor not found")
		return
	}
	actor, err := s.actors.GetActorByUsername(r.Context(), s.db.Pool, s.cfg.Domain(), username)
	if err != nil || actor.Kind != "local" {
		writeError(w, http.StatusNotFound, "not_found", "actor not found")
		return
	}
	w.Header().Set("Content-Type", "application/jrd+json")
	writeJSON(w, http.StatusOK, map[string]any{
		"subject": "acct:" + actor.Username + "@" + s.cfg.Domain(),
		"links": []map[string]string{
			{"rel": "self", "type": "application/nexora+json", "href": actor.URI},
		},
	})
}

func (s *Server) handleNodeInfo(w http.ResponseWriter, r *http.Request) {
	origin := s.cfg.ExternalOrigin()
	writeJSON(w, http.StatusOK, map[string]any{
		"links": []map[string]string{
			{"rel": "http://nodeinfo.diaspora.software/ns/schema/2.1", "href": origin + "/nodeinfo/2.1"},
		},
	})
}

func (s *Server) handleNodeInfo21(w http.ResponseWriter, r *http.Request) {
	var users int
	_ = s.db.Pool.QueryRow(r.Context(), `SELECT count(*) FROM actors WHERE kind = 'local' AND deleted_at IS NULL`).Scan(&users)
	writeJSON(w, http.StatusOK, map[string]any{
		"version":           "2.1",
		"software":          map[string]string{"name": "nexora", "version": Version},
		"protocols":         []string{"nexora"},
		"services":          map[string][]string{"inbound": {}, "outbound": {}},
		"openRegistrations": s.effectiveRegistrationEnabled(),
		"usage": map[string]any{
			"users": map[string]int{"total": users},
		},
		"metadata": map[string]any{"protocol": "np/1"},
	})
}

func acceptsNP(r *http.Request) bool {
	return strings.Contains(strings.ToLower(r.Header.Get("Accept")), "application/nexora+json")
}

var gitPathPattern = regexp.MustCompile(`^/([^/]+)/([^/]+)\.git(/.*)?$`)

func parseGitPath(p string) (owner, repoName, suffix string, ok bool) {
	matches := gitPathPattern.FindStringSubmatch(p)
	if len(matches) == 0 {
		return "", "", "", false
	}
	owner, err1 := url.PathUnescape(matches[1])
	repoName, err2 := url.PathUnescape(matches[2])
	if err1 != nil || err2 != nil {
		return "", "", "", false
	}
	suffix = matches[3]
	if suffix == "" {
		suffix = "/"
	}
	return owner, repoName, suffix, true
}

var actorPathPattern = regexp.MustCompile(`^/users/([^/]+)/?$`)
var repoPathPattern = regexp.MustCompile(`^/([^/]+)/([^/]+)/?$`)

var reservedFirstSegments = map[string]struct{}{
	"admin": {}, "api": {}, "assets": {}, "explore": {}, "federation": {},
	"login": {}, "logout": {}, "nodeinfo": {}, "register": {}, "settings": {},
	"static": {}, "users": {}, "well-known": {},
}

func parseActorPath(p string) (string, bool) {
	matches := actorPathPattern.FindStringSubmatch(p)
	if len(matches) != 2 {
		return "", false
	}
	username, err := url.PathUnescape(matches[1])
	if err != nil {
		return "", false
	}
	return username, true
}

func parseRepositoryPath(p string) (string, string, bool) {
	matches := repoPathPattern.FindStringSubmatch(p)
	if len(matches) != 3 {
		return "", "", false
	}
	if _, reserved := reservedFirstSegments[matches[1]]; reserved {
		return "", "", false
	}
	owner, err1 := url.PathUnescape(matches[1])
	repoName, err2 := url.PathUnescape(matches[2])
	if err1 != nil || err2 != nil {
		return "", "", false
	}
	return owner, repoName, true
}

func (s *Server) handleActorNP(w http.ResponseWriter, r *http.Request, username string) {
	actor, err := s.actors.GetActorByUsername(r.Context(), s.db.Pool, s.cfg.Domain(), strings.ToLower(username))
	if err != nil || actor.Kind != "local" || actor.DeletedAt != nil {
		writeError(w, http.StatusNotFound, "not_found", "actor not found")
		return
	}
	keys, err := s.actors.ListPublicKeys(r.Context(), s.db.Pool, actor.ID)
	if err != nil {
		s.writeInternalError(w, "list actor keys", err)
		return
	}
	publicKeys := make([]map[string]any, 0, len(keys))
	for _, k := range keys {
		if k.RevokedAt != nil {
			continue
		}
		publicKeys = append(publicKeys, map[string]any{
			"id":        k.KeyID,
			"algorithm": k.Algorithm,
			"publicKey": identity.EncodePublicKey(k.PublicKey),
			"createdAt": k.CreatedAt.UTC().Format(time.RFC3339),
		})
	}
	w.Header().Set("Content-Type", "application/nexora+json")
	writeJSON(w, http.StatusOK, map[string]any{
		"id":          actor.URI,
		"type":        "Actor",
		"kind":        "user",
		"username":    actor.Username,
		"domain":      actor.InstanceDomain,
		"displayName": actor.DisplayName,
		"bio":         actor.Bio,
		"avatarUrl":   actor.AvatarURL,
		"instance":    s.cfg.ExternalOrigin(),
		"createdAt":   actor.CreatedAt.UTC().Format(time.RFC3339),
		"publicKeys":  publicKeys,
	})
}

func (s *Server) handleRepositoryNP(w http.ResponseWriter, r *http.Request, owner, repoName string) {
	repo, err := s.repos.GetByOwnerName(r.Context(), s.db.Pool, owner, repoName)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "repository not found")
		return
	}
	// Private repositories require signed federation authentication in Phase 2;
	// until then they are never exposed through the NP document endpoint.
	if repo.Visibility != "public" {
		writeError(w, http.StatusNotFound, "not_found", "repository not found")
		return
	}
	doc := map[string]any{
		"id":                        repo.URI,
		"type":                      "Repository",
		"owner":                     repo.Owner.URI,
		"name":                      repo.Name,
		"description":               repo.Description,
		"visibility":                repo.Visibility,
		"defaultBranch":             repo.DefaultBranch,
		"cloneUrl":                  repo.CloneURL,
		"acceptRemoteContributions": repo.AcceptRemoteContributions,
		"createdAt":                 repo.CreatedAt.UTC().Format(time.RFC3339),
		"updatedAt":                 repo.UpdatedAt.UTC().Format(time.RFC3339),
	}
	if repo.ForkedFromURI != "" {
		doc["forkedFrom"] = repo.ForkedFromURI
	} else {
		doc["forkedFrom"] = nil
	}
	w.Header().Set("Content-Type", "application/nexora+json")
	writeJSON(w, http.StatusOK, doc)
}

func (s *Server) serveWeb(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	if s.webFS == nil {
		serveUnbuiltPage(w)
		return
	}
	clean := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if clean == "." {
		clean = ""
	}
	if clean != "" && !strings.Contains(clean, "..") {
		if info, err := fs.Stat(s.webFS, clean); err == nil && !info.IsDir() {
			s.serveWebFile(w, r, clean)
			return
		}
	}
	if strings.HasPrefix(clean, "assets/") {
		writeError(w, http.StatusNotFound, "not_found", "asset not found")
		return
	}
	if data, err := fs.ReadFile(s.webFS, "index.html"); err == nil {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(data)
		}
		return
	}
	serveUnbuiltPage(w)
}

func (s *Server) serveWebFile(w http.ResponseWriter, r *http.Request, name string) {
	data, err := fs.ReadFile(s.webFS, name)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "file not found")
		return
	}
	contentType := mime.TypeByExtension(filepath.Ext(name))
	switch strings.ToLower(filepath.Ext(name)) {
	case ".js", ".mjs":
		contentType = "text/javascript; charset=utf-8"
	case ".css":
		contentType = "text/css; charset=utf-8"
	case ".svg":
		contentType = "image/svg+xml"
	case ".json":
		contentType = "application/json"
	}
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	w.Header().Set("Content-Type", contentType)
	if strings.HasPrefix(name, "assets/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	}
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}

func serveUnbuiltPage(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Nexora</title></head><body><main><h1>Nexora</h1><p>The web UI has not been built yet. Run <code>npm --prefix web run build</code> and restart the server.</p></main></body></html>`)
}

func (s *Server) handleAPINotFound(w http.ResponseWriter, r *http.Request) {
	writeError(w, http.StatusNotFound, "not_found", "endpoint not found")
}

// ---- shared helpers ----

type authState struct {
	Actor    *identity.Actor
	Session  *auth.Session
	ViaToken bool
}

func (s *Server) authenticate(r *http.Request) (authState, error) {
	authHeader := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(strings.ToLower(authHeader), "bearer ") {
		raw := strings.TrimSpace(authHeader[len("Bearer "):])
		actor, err := s.auth.AuthenticateAPIToken(r.Context(), raw)
		if err != nil {
			return authState{}, err
		}
		return authState{Actor: &actor, ViaToken: true}, nil
	}
	cookie, err := r.Cookie(s.cfg.SessionCookieName)
	if err == nil && cookie.Value != "" {
		actor, session, err := s.auth.AuthenticateSession(r.Context(), cookie.Value)
		if err != nil {
			return authState{}, err
		}
		return authState{Actor: &actor, Session: &session}, nil
	}
	return authState{}, nil
}

func (s *Server) optionalActor(r *http.Request) (*identity.Actor, *auth.Session, error) {
	state, err := s.authenticate(r)
	if err != nil {
		return nil, nil, err
	}
	return state.Actor, state.Session, nil
}

func (s *Server) requireAuth(w http.ResponseWriter, r *http.Request) (authState, bool) {
	state, err := s.authenticate(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		return authState{}, false
	}
	if state.Actor == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		return authState{}, false
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead && !state.ViaToken {
		if state.Session == nil || r.Header.Get("X-CSRF-Token") == "" || r.Header.Get("X-CSRF-Token") != state.Session.CSRFToken {
			writeError(w, http.StatusForbidden, "csrf_failed", "invalid CSRF token")
			return authState{}, false
		}
	}
	return state, true
}

func (s *Server) requireAdmin(w http.ResponseWriter, r *http.Request) (authState, bool) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return authState{}, false
	}
	if state.Actor == nil || !state.Actor.IsAdmin || !state.Actor.IsLocal() {
		writeError(w, http.StatusForbidden, "forbidden", "instance administrator permission required")
		return authState{}, false
	}
	return state, true
}

func (s *Server) optionalActorForAPI(w http.ResponseWriter, r *http.Request) (authState, bool) {
	state, err := s.authenticate(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "invalid credentials")
		return authState{}, false
	}
	return state, true
}

func (s *Server) writeInternalError(w http.ResponseWriter, operation string, err error) {
	s.logger.Error("request failed", "operation", operation, "error", err)
	writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]string{"code": code, "message": message},
	})
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any, maxBytes int64) error {
	if maxBytes <= 0 {
		maxBytes = 1 << 20
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	decoder := json.NewDecoder(r.Body)
	if err := decoder.Decode(dst); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return errors.New("request body must contain a single JSON object")
	}
	return nil
}

func userAgent(r *http.Request) string {
	return r.UserAgent()
}

func (s *Server) setSessionCookie(w http.ResponseWriter, raw string, expires time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name:     s.cfg.SessionCookieName,
		Value:    raw,
		Path:     "/",
		HttpOnly: true,
		Secure:   s.cfg.IsHTTPS(),
		SameSite: http.SameSiteLaxMode,
		Expires:  expires,
		MaxAge:   int(time.Until(expires).Seconds()),
	})
}

func (s *Server) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     s.cfg.SessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   s.cfg.IsHTTPS(),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
		Expires:  time.Unix(0, 0),
	})
}

func actorDTO(a identity.Actor) map[string]any {
	return map[string]any{
		"id":          a.ID,
		"uri":         a.URI,
		"username":    a.Username,
		"kind":        a.Kind,
		"domain":      a.InstanceDomain,
		"display":     a.Display(),
		"displayName": a.DisplayName,
		"bio":         a.Bio,
		"avatarUrl":   a.AvatarURL,
		"isAdmin":     a.IsAdmin,
		"local":       a.IsLocal(),
		"createdAt":   a.CreatedAt,
		"updatedAt":   a.UpdatedAt,
	}
}

func (s *Server) mapError(w http.ResponseWriter, operation string, err error) {
	switch {
	case errors.Is(err, storage.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "resource not found")
	case errors.Is(err, permission.ErrForbidden):
		writeError(w, http.StatusForbidden, "forbidden", "you do not have permission to perform this action")
	case errors.Is(err, storage.ErrConflict):
		writeError(w, http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, pullrequest.ErrConfirmationRequired):
		writeError(w, http.StatusConflict, "confirmation_required", "publishing commits from a private repository requires explicit confirmation")
	case errors.Is(err, pullrequest.ErrApprovalRequired):
		writeError(w, http.StatusConflict, "approval_required", "branch protection requires more approving reviews on the current head commit")
	case errors.Is(err, pullrequest.ErrRequiredChecks):
		writeError(w, http.StatusConflict, "required_checks_pending", err.Error())
	case errors.Is(err, pullrequest.ErrRequiredReviewer):
		writeError(w, http.StatusConflict, "required_reviewer_missing", err.Error())
	case errors.Is(err, pullrequest.ErrCodeOwnerReview):
		writeError(w, http.StatusConflict, "code_owner_review_required", err.Error())
	case errors.Is(err, pullrequest.ErrDraftPR):
		writeError(w, http.StatusConflict, "draft_pr", "draft pull request cannot be merged")
	case errors.Is(err, pullrequest.ErrNotMergeable):
		writeError(w, http.StatusConflict, "not_mergeable", "pull request cannot be merged in its current state")
	case errors.Is(err, git.ErrMergeConflict):
		writeError(w, http.StatusConflict, "merge_conflict", "the pull request cannot be merged cleanly")
	case errors.Is(err, git.ErrRefUpdateConflict):
		writeError(w, http.StatusConflict, "ref_conflict", "the target branch changed; retry the merge")
	case errors.Is(err, git.ErrRevisionNotFound), errors.Is(err, git.ErrRefNotFound):
		writeError(w, http.StatusNotFound, "revision_not_found", "revision or branch not found")
	case errors.Is(err, git.ErrNotTree):
		writeError(w, http.StatusBadRequest, "not_a_tree", "path is not a directory")
	case errors.Is(err, git.ErrNotBlob):
		writeError(w, http.StatusNotFound, "not_a_blob", "file not found")
	case errors.Is(err, git.ErrTooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, "too_large", "file is too large to display")
	case errors.Is(err, git.ErrInvalidRef), errors.Is(err, git.ErrInvalidRevision), errors.Is(err, git.ErrInvalidPath):
		writeError(w, http.StatusUnprocessableEntity, "validation_error", err.Error())
	case errors.Is(err, auth.ErrInvalidCredentials), errors.Is(err, auth.ErrInvalidToken), errors.Is(err, auth.ErrSessionNotFound):
		writeError(w, http.StatusUnauthorized, "unauthorized", "invalid credentials")
	case errors.Is(err, auth.ErrEmailTaken):
		writeError(w, http.StatusConflict, "email_taken", "email is already in use")
	case errors.Is(err, auth.ErrInvalidEmail):
		writeError(w, http.StatusUnprocessableEntity, "validation_error", "invalid email address")
	case errors.Is(err, auth.ErrRegistrationDisabled):
		writeError(w, http.StatusForbidden, "registration_disabled", "registration is disabled")
	case errors.Is(err, auth.ErrUsernameTaken):
		writeError(w, http.StatusConflict, "username_taken", "username is already taken")
	case errors.Is(err, auth.ErrInvalidPassword), errors.Is(err, storage.ErrInvalidInput):
		writeError(w, http.StatusUnprocessableEntity, "validation_error", err.Error())
	default:
		s.writeInternalError(w, operation, err)
	}
}
