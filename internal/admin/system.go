package admin

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/importer"
	"github.com/senshinya/blog-comment/internal/store"
)

const systemCheckTimeout = 3 * time.Second

type CheckKind string

const (
	CheckDatabase CheckKind = "database"
	CheckSMTP     CheckKind = "smtp"
	CheckGitHub   CheckKind = "github"
)

type Checker interface {
	Check(context.Context) error
}

type DatabaseChecker struct {
	store *store.Store
}

func NewDatabaseChecker(st *store.Store) *DatabaseChecker { return &DatabaseChecker{store: st} }

func (c *DatabaseChecker) Check(ctx context.Context) error {
	if c == nil || c.store == nil {
		return errors.New("数据库检查不可用")
	}
	return c.store.Ping(ctx)
}

type CheckResult struct {
	Kind      CheckKind `json:"kind"`
	Status    string    `json:"status"`
	Code      string    `json:"code,omitempty"`
	CheckedAt time.Time `json:"checked_at"`
}

type SystemConfigured struct {
	Database     bool `json:"database"`
	SMTP         bool `json:"smtp"`
	GitHubImport bool `json:"github_import"`
}

type SystemStatus struct {
	Version       string                    `json:"version"`
	StartedAt     time.Time                 `json:"started_at"`
	UptimeSeconds int64                     `json:"uptime_seconds"`
	SiteOrigin    string                    `json:"site_origin"`
	PublicURL     string                    `json:"public_url"`
	Configured    SystemConfigured          `json:"configured"`
	Checks        map[CheckKind]CheckResult `json:"checks"`
}

type SystemServiceConfig struct {
	Store      *store.Store
	Version    string
	StartedAt  time.Time
	SiteOrigin string
	PublicURL  string
	Configured SystemConfigured
	Checkers   map[CheckKind]Checker
	Log        *slog.Logger
	Now        func() time.Time
}

// SystemService owns process-local connectivity results. Its configuration contains only
// public values and booleans; credential-bearing checkers stay behind the Checker interface.
type SystemService struct {
	store      *store.Store
	version    string
	startedAt  time.Time
	siteOrigin string
	publicURL  string
	configured SystemConfigured
	checkers   map[CheckKind]Checker
	log        *slog.Logger
	now        func() time.Time

	mu   sync.RWMutex
	last map[CheckKind]CheckResult
}

func NewSystemService(cfg SystemServiceConfig) *SystemService {
	checkers := make(map[CheckKind]Checker, len(cfg.Checkers))
	for kind, checker := range cfg.Checkers {
		if validCheckKind(kind) && checker != nil {
			checkers[kind] = checker
		}
	}
	log := cfg.Log
	if log == nil {
		log = slog.Default()
	}
	return &SystemService{
		store: cfg.Store, version: cfg.Version, startedAt: cfg.StartedAt,
		siteOrigin: cfg.SiteOrigin, publicURL: cfg.PublicURL, configured: cfg.Configured,
		checkers: checkers, log: log, now: cfg.Now, last: make(map[CheckKind]CheckResult),
	}
}

func (s *SystemService) System(_ context.Context, actor Actor) (*SystemStatus, error) {
	if err := actor.requireOwner(); err != nil {
		return nil, err
	}
	now := s.currentTime()
	uptime := now.Sub(s.startedAt)
	if s.startedAt.IsZero() || uptime < 0 {
		uptime = 0
	}
	s.mu.RLock()
	checks := make(map[CheckKind]CheckResult, len(s.last))
	for kind, result := range s.last {
		checks[kind] = result
	}
	s.mu.RUnlock()
	return &SystemStatus{
		Version: s.version, StartedAt: s.startedAt, UptimeSeconds: int64(uptime / time.Second),
		SiteOrigin: s.siteOrigin, PublicURL: s.publicURL,
		Configured: s.configured, Checks: checks,
	}, nil
}

func (s *SystemService) Check(ctx context.Context, actor Actor, kind CheckKind, requestID string) (CheckResult, error) {
	if err := actor.requireOwner(); err != nil {
		return CheckResult{}, err
	}
	if !validCheckKind(kind) {
		return CheckResult{}, apperr.Invalid("kind", "值不正确")
	}

	result := CheckResult{Kind: kind}
	if !s.isConfigured(kind) {
		result.Status = "unavailable"
		result.Code = "not_configured"
	} else if checker := s.checkers[kind]; checker == nil {
		result.Status = "unavailable"
		result.Code = "checker_unavailable"
	} else {
		checkCtx, cancel := context.WithTimeout(ctx, systemCheckTimeout)
		err := checker.Check(checkCtx)
		cancel()
		if err == nil {
			result.Status = "ok"
		} else {
			result.Status = "failed"
			result.Code = string(kind) + "_check_failed"
		}
	}
	result.CheckedAt = s.currentTime()
	s.mu.Lock()
	s.last[kind] = result
	s.mu.Unlock()

	s.auditCheck(ctx, actor, result, requestID)
	return result, nil
}

func (s *SystemService) auditCheck(ctx context.Context, actor Actor, result CheckResult, requestID string) {
	outcome := "failed"
	switch result.Status {
	case "ok":
		outcome = "succeeded"
	case "unavailable":
		outcome = "rejected"
	}
	if s.store != nil {
		err := s.store.InsertAdminAudit(ctx, store.AdminAudit{
			ActorUserID: actor.UserID, Action: "system.check", ResourceType: "system", Outcome: outcome,
			Metadata:  map[string]any{"kind": string(result.Kind), "status": result.Status, "code": result.Code},
			RequestID: safeRequestID(requestID),
		})
		if err == nil {
			return
		}
	}
	s.log.Error("系统连通检查审计不可用", "kind", result.Kind, "status", result.Status, "code", result.Code)
}

func (s *SystemService) currentTime() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *SystemService) isConfigured(kind CheckKind) bool {
	switch kind {
	case CheckDatabase:
		return s.configured.Database
	case CheckSMTP:
		return s.configured.SMTP
	case CheckGitHub:
		return s.configured.GitHubImport
	default:
		return false
	}
}

func validCheckKind(kind CheckKind) bool {
	switch kind {
	case CheckDatabase, CheckSMTP, CheckGitHub:
		return true
	default:
		return false
	}
}

var errGitHubCheck = errors.New("GitHub 连通检查失败")

type GitHubChecker struct {
	token    string
	endpoint string
	http     *http.Client
}

func NewGitHubChecker(token, endpoint string) (*GitHubChecker, error) {
	if token == "" || strings.IndexFunc(token, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) >= 0 {
		return nil, errors.New("GitHub 检查配置无效")
	}
	validated, err := importer.ValidateGraphQLEndpoint(endpoint)
	if err != nil {
		return nil, errors.New("GitHub 检查配置无效")
	}
	return &GitHubChecker{token: token, endpoint: validated, http: importer.NewGraphQLHTTPClient()}, nil
}

func (c *GitHubChecker) Check(ctx context.Context) error {
	if c == nil || c.token == "" || c.endpoint == "" || c.http == nil {
		return errGitHubCheck
	}
	var response struct {
		Viewer struct {
			Login string `json:"login"`
		} `json:"viewer"`
	}
	client := importer.GraphQLClient{Endpoint: c.endpoint, Token: c.token, HTTP: c.http}
	if err := client.Do(ctx, "AdminSystemViewer", "query AdminSystemViewer { viewer { login } }", nil, &response); err != nil {
		return errGitHubCheck
	}
	if response.Viewer.Login == "" {
		return errGitHubCheck
	}
	return nil
}
