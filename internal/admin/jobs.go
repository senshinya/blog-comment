package admin

import (
	"context"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/maintenance"
	"github.com/senshinya/blog-comment/internal/store"
)

const (
	maxImportCategories    = 20
	maxImportCategoryRunes = 100
	maxGitHubOwnerBytes    = 39
	maxGitHubRepoBytes     = 100
)

type ImportJobRequest struct {
	Repo       string   `json:"repo"`
	Categories []string `json:"categories"`
	DryRun     bool     `json:"dry_run"`
}

type RerenderJobRequest struct {
	Batch int `json:"batch"`
}

type JobQuery struct {
	BeforeID int64  `json:"before_id"`
	Limit    int    `json:"limit"`
	Kind     string `json:"kind"`
	Status   string `json:"status"`
}

type JobView struct {
	ID                int64          `json:"id"`
	Kind              string         `json:"kind"`
	Status            string         `json:"status"`
	Params            map[string]any `json:"params"`
	Progress          map[string]any `json:"progress"`
	Result            map[string]any `json:"result"`
	ErrorCode         *string        `json:"error_code,omitempty"`
	ErrorSummary      *string        `json:"error_summary,omitempty"`
	RetryOf           *int64         `json:"retry_of,omitempty"`
	CancelRequestedAt *time.Time     `json:"cancel_requested_at,omitempty"`
	StartedAt         *time.Time     `json:"started_at,omitempty"`
	FinishedAt        *time.Time     `json:"finished_at,omitempty"`
	CreatedAt         time.Time      `json:"created_at"`
	UpdatedAt         time.Time      `json:"updated_at"`
}

type JobPage struct {
	Items        []JobView `json:"items"`
	NextBeforeID int64     `json:"next_before_id,omitempty"`
}

func (s *Service) EnqueueImport(ctx context.Context, actor Actor, request ImportJobRequest, requestID string) (*store.AdminJob, error) {
	if err := actor.requireOwner(); err != nil {
		return nil, err
	}
	params, err := normalizeImportJobRequest(request)
	if err != nil {
		return nil, err
	}
	if safeRequestID(requestID) == "" {
		return nil, apperr.Invalid("request_id", "格式不正确")
	}
	if !s.GitHubTokenAvailable {
		return nil, apperr.ErrConflict
	}

	var job *store.AdminJob
	err = s.Store.Tx(ctx, func(tx *store.Store) error {
		if !request.DryRun {
			dryRunParams := cloneJobMap(params)
			dryRunParams["dry_run"] = true
			ok, gateErr := tx.HasRecentImportDryRun(ctx, actor.UserID, dryRunParams, s.now().Add(-30*time.Minute))
			if gateErr != nil {
				return gateErr
			}
			if !ok {
				return apperr.ErrConflict
			}
		}
		created, createErr := tx.CreateAdminJob(ctx, store.CreateAdminJobParams{
			Kind: "import_giscus", Params: params, RequestedBy: actor.UserID,
		})
		if createErr != nil {
			return createErr
		}
		resourceID := strconv.FormatInt(created.ID, 10)
		if auditErr := tx.InsertAdminAudit(ctx, store.AdminAudit{
			ActorUserID: actor.UserID, Action: "job.enqueue", ResourceType: "job", ResourceID: &resourceID,
			Outcome: "succeeded", RequestID: requestID,
			Metadata: map[string]any{"kind": "import_giscus", "dry_run": request.DryRun},
		}); auditErr != nil {
			return auditErr
		}
		job = created
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.wake()
	return job, nil
}

func (s *Service) EnqueueRerender(ctx context.Context, actor Actor, request RerenderJobRequest, requestID string) (*store.AdminJob, error) {
	if err := actor.requireOwner(); err != nil {
		return nil, err
	}
	if request.Batch <= 0 || request.Batch > maintenance.MaxRerenderBatch {
		return nil, apperr.Invalid("batch", "必须在 1 到 10000 之间")
	}
	if safeRequestID(requestID) == "" {
		return nil, apperr.Invalid("request_id", "格式不正确")
	}
	var job *store.AdminJob
	err := s.Store.Tx(ctx, func(tx *store.Store) error {
		created, createErr := tx.CreateAdminJob(ctx, store.CreateAdminJobParams{
			Kind: "rerender", Params: map[string]any{"batch": request.Batch}, RequestedBy: actor.UserID,
		})
		if createErr != nil {
			return createErr
		}
		resourceID := strconv.FormatInt(created.ID, 10)
		if auditErr := tx.InsertAdminAudit(ctx, store.AdminAudit{
			ActorUserID: actor.UserID, Action: "job.enqueue", ResourceType: "job", ResourceID: &resourceID,
			Outcome: "succeeded", RequestID: requestID, Metadata: map[string]any{"kind": "rerender"},
		}); auditErr != nil {
			return auditErr
		}
		job = created
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.wake()
	return job, nil
}

func (s *Service) CancelJob(ctx context.Context, actor Actor, id int64, requestID string) error {
	if err := actor.requireOwner(); err != nil {
		return err
	}
	if err := validateJobCommand(id, requestID); err != nil {
		return err
	}
	resourceID := strconv.FormatInt(id, 10)
	return s.Store.Tx(ctx, func(tx *store.Store) error {
		previousState, err := tx.CancelOrRequestAdminJob(ctx, id)
		if err != nil {
			return err
		}
		return tx.InsertAdminAudit(ctx, store.AdminAudit{
			ActorUserID: actor.UserID, Action: "job.cancel", ResourceType: "job", ResourceID: &resourceID,
			Outcome: "succeeded", RequestID: requestID, Metadata: map[string]any{"previous_state": previousState},
		})
	})
}

func (s *Service) RetryJob(ctx context.Context, actor Actor, id int64, requestID string) (*store.AdminJob, error) {
	if err := actor.requireOwner(); err != nil {
		return nil, err
	}
	if err := validateJobCommand(id, requestID); err != nil {
		return nil, err
	}
	var retried *store.AdminJob
	err := s.Store.Tx(ctx, func(tx *store.Store) error {
		old, err := tx.GetAdminJob(ctx, id)
		if err != nil {
			return err
		}
		switch old.Status {
		case "failed", "cancelled", "interrupted":
		default:
			return apperr.ErrConflict
		}
		if old.Kind == "import_giscus" && !s.GitHubTokenAvailable {
			return apperr.ErrConflict
		}
		params, ok := safeStoredJobParams(old.Kind, old.Params)
		if !ok {
			return apperr.ErrConflict
		}
		created, err := tx.CreateAdminJob(ctx, store.CreateAdminJobParams{
			Kind: old.Kind, Params: params, RequestedBy: actor.UserID, RetryOf: &old.ID,
		})
		if err != nil {
			return err
		}
		resourceID := strconv.FormatInt(created.ID, 10)
		if err := tx.InsertAdminAudit(ctx, store.AdminAudit{
			ActorUserID: actor.UserID, Action: "job.retry", ResourceType: "job", ResourceID: &resourceID,
			Outcome: "succeeded", RequestID: requestID,
			Metadata: map[string]any{"kind": old.Kind, "retry_of": old.ID},
		}); err != nil {
			return err
		}
		retried = created
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.wake()
	return retried, nil
}

func (s *Service) GetJob(ctx context.Context, actor Actor, id int64) (*JobView, error) {
	if err := actor.requireOwner(); err != nil {
		return nil, err
	}
	if id <= 0 {
		return nil, apperr.Invalid("id", "必须是正整数")
	}
	job, err := s.Store.GetAdminJob(ctx, id)
	if err != nil {
		return nil, err
	}
	return SafeJobView(*job), nil
}

func (s *Service) QueryJobs(ctx context.Context, actor Actor, query JobQuery) (*JobPage, error) {
	if err := actor.requireOwner(); err != nil {
		return nil, err
	}
	if query.BeforeID < 0 {
		return nil, apperr.Invalid("before_id", "不能为负数")
	}
	if query.Limit < 0 {
		return nil, apperr.Invalid("limit", "不能为负数")
	}
	if !validJobKind(query.Kind) {
		return nil, apperr.Invalid("kind", "值不正确")
	}
	if !validJobStatus(query.Status) {
		return nil, apperr.Invalid("status", "值不正确")
	}
	limit := query.Limit
	if limit == 0 {
		limit = defaultQueryLimit
	} else if limit > maxQueryLimit {
		limit = maxQueryLimit
	}
	jobs, err := s.Store.ListAdminJobs(ctx, query.BeforeID, limit+1, query.Kind, query.Status)
	if err != nil {
		return nil, err
	}
	hasMore := len(jobs) > limit
	if hasMore {
		jobs = jobs[:limit]
	}
	page := &JobPage{Items: make([]JobView, len(jobs))}
	for i := range jobs {
		page.Items[i] = *SafeJobView(jobs[i])
	}
	if hasMore {
		page.NextBeforeID = page.Items[len(page.Items)-1].ID
	}
	return page, nil
}

func validJobKind(kind string) bool {
	switch kind {
	case "", "import_giscus", "rerender":
		return true
	default:
		return false
	}
}

func validJobStatus(status string) bool {
	switch status {
	case "", "queued", "running", "succeeded", "failed", "cancelled", "interrupted":
		return true
	default:
		return false
	}
}

// SafeJobView returns a bounded, deep-copied response projection of a stored job.
func SafeJobView(job store.AdminJob) *JobView {
	params, ok := safeStoredJobParams(job.Kind, job.Params)
	if !ok {
		params = map[string]any{}
	}
	errorCode, errorSummary := safeJobError(job.ErrorCode)
	return &JobView{
		ID: job.ID, Kind: job.Kind, Status: job.Status,
		Params: params, Progress: safeJobDataMap(job.Progress), Result: safeJobDataMap(job.Result),
		ErrorCode: errorCode, ErrorSummary: errorSummary, RetryOf: cloneInt64(job.RetryOf),
		CancelRequestedAt: cloneTime(job.CancelRequestedAt), StartedAt: cloneTime(job.StartedAt), FinishedAt: cloneTime(job.FinishedAt),
		CreatedAt: job.CreatedAt, UpdatedAt: job.UpdatedAt,
	}
}

func safeJobError(raw *string) (*string, *string) {
	if raw == nil {
		return nil, nil
	}
	code := *raw
	summaries := map[string]string{
		"cancelled":          "任务已取消",
		"interrupted":        "任务因服务重启而中断",
		"invalid_params":     "任务参数无效",
		"github_unavailable": "GitHub 服务暂时不可用",
		"github_error":       "GitHub 请求失败",
		"database_error":     "数据库操作失败",
		"import_failed":      "导入任务失败",
		"rerender_failed":    "重渲染任务失败",
		"internal_error":     "任务执行失败",
		"job_failed":         "任务执行失败",
	}
	summary, ok := summaries[code]
	if !ok {
		code, summary = "job_failed", "任务执行失败"
	}
	return &code, &summary
}

var safeJobDataKeys = map[string]struct{}{
	"processed": {}, "updated": {}, "mappings": {}, "categories": {}, "final": {}, "omitted": {},
	"phase": {}, "category": {}, "discussion_number": {}, "title": {}, "page_key": {}, "outcome": {},
	"found": {}, "mapped": {}, "skipped": {}, "summary": {}, "name": {}, "dry_run": {},
	"comments_new": {}, "comments_existing": {}, "users_new": {}, "emails_public": {}, "emails_commit": {},
	"emails_none": {}, "reactions_new": {},
}

func safeJobDataMap(raw map[string]any) map[string]any {
	result := make(map[string]any)
	for key, value := range raw {
		if _, allowed := safeJobDataKeys[key]; !allowed {
			continue
		}
		if safe, ok := safeJobDataValue(key, value, 0); ok {
			result[key] = safe
		}
	}
	return result
}

func safeJobDataValue(key string, value any, depth int) (any, bool) {
	if depth >= 5 {
		return nil, false
	}
	switch typed := value.(type) {
	case map[string]any:
		return safeJobDataMapAtDepth(typed, depth+1), true
	case []any:
		limit := 20
		if key == "mappings" {
			limit = 500
		}
		if len(typed) > limit {
			typed = typed[:limit]
		}
		items := make([]any, 0, len(typed))
		for _, item := range typed {
			if safe, ok := safeJobDataValue(key, item, depth+1); ok {
				items = append(items, safe)
			}
		}
		return items, true
	case string:
		return safeJobDataString(key, typed)
	case bool:
		return typed, key == "dry_run"
	case float64:
		return typed, !math.IsNaN(typed) && !math.IsInf(typed, 0) && typed >= 0 && typed <= 1<<53
	case int:
		return typed, typed >= 0
	case int64:
		return typed, typed >= 0
	default:
		return nil, false
	}
}

func safeJobDataMapAtDepth(raw map[string]any, depth int) map[string]any {
	result := make(map[string]any)
	for key, value := range raw {
		if _, allowed := safeJobDataKeys[key]; !allowed {
			continue
		}
		if safe, ok := safeJobDataValue(key, value, depth); ok {
			result[key] = safe
		}
	}
	return result
}

func safeJobDataString(key, value string) (any, bool) {
	switch key {
	case "phase":
		if value != "mapping" && value != "category" && value != "summary" {
			return nil, false
		}
		return value, true
	case "outcome":
		if value != "mapped" && value != "skipped" && value != "completed" {
			return nil, false
		}
		return value, true
	case "category", "name":
		return boundedJobText(value, 128), true
	case "title":
		return boundedJobText(value, 200), true
	case "page_key":
		return boundedJobText(value, 2048), true
	default:
		return nil, false
	}
}

func boundedJobText(value string, limit int) string {
	value = strings.ToValidUTF8(value, "�")
	var result strings.Builder
	count := 0
	for _, r := range value {
		if count >= limit {
			break
		}
		if unsafeJobTextRune(r) {
			result.WriteByte(' ')
			count++
			continue
		}
		result.WriteRune(r)
		count++
	}
	return result.String()
}

func cloneInt64(value *int64) *int64 {
	if value == nil {
		return nil
	}
	cloned := *value
	return &cloned
}

func cloneTime(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	cloned := *value
	return &cloned
}

func safeStoredJobParams(kind string, raw map[string]any) (map[string]any, bool) {
	switch kind {
	case "import_giscus":
		repo, ok := raw["repo"].(string)
		if !ok {
			return nil, false
		}
		categories, ok := stringSlice(raw["categories"])
		if !ok {
			return nil, false
		}
		dryRun, ok := raw["dry_run"].(bool)
		if !ok {
			return nil, false
		}
		params, err := normalizeImportJobRequest(ImportJobRequest{Repo: repo, Categories: categories, DryRun: dryRun})
		return params, err == nil
	case "rerender":
		batch, ok := jsonInteger(raw["batch"])
		if !ok || batch <= 0 || batch > maintenance.MaxRerenderBatch {
			return nil, false
		}
		return map[string]any{"batch": batch}, true
	default:
		return nil, false
	}
}

func stringSlice(value any) ([]string, bool) {
	switch values := value.(type) {
	case []string:
		return append([]string(nil), values...), true
	case []any:
		result := make([]string, len(values))
		for i, value := range values {
			text, ok := value.(string)
			if !ok {
				return nil, false
			}
			result[i] = text
		}
		return result, true
	default:
		return nil, false
	}
}

func jsonInteger(value any) (int, bool) {
	switch number := value.(type) {
	case int:
		return number, true
	case int64:
		if int64(int(number)) != number {
			return 0, false
		}
		return int(number), true
	case float64:
		integer := int(number)
		return integer, float64(integer) == number
	default:
		return 0, false
	}
}

func validateJobCommand(id int64, requestID string) error {
	if id <= 0 {
		return apperr.Invalid("id", "必须是正整数")
	}
	if safeRequestID(requestID) == "" {
		return apperr.Invalid("request_id", "格式不正确")
	}
	return nil
}

func normalizeImportJobRequest(request ImportJobRequest) (map[string]any, error) {
	repo := strings.TrimSpace(request.Repo)
	if !validGitHubRepo(repo) {
		return nil, apperr.Invalid("repo", "必须是有效的 owner/repo")
	}

	categories := make([]string, 0, len(request.Categories))
	seen := make(map[string]struct{}, len(request.Categories))
	for _, raw := range request.Categories {
		category := strings.TrimSpace(raw)
		if category == "" {
			continue
		}
		if utf8.RuneCountInString(category) > maxImportCategoryRunes || strings.IndexFunc(category, unsafeJobTextRune) >= 0 {
			return nil, apperr.Invalid("categories", "分类名格式不正确或超过 100 个字符")
		}
		if _, exists := seen[category]; exists {
			continue
		}
		seen[category] = struct{}{}
		categories = append(categories, category)
		if len(categories) > maxImportCategories {
			return nil, apperr.Invalid("categories", "不能超过 20 项")
		}
	}
	if len(categories) == 0 {
		return nil, apperr.Invalid("categories", "至少指定一项")
	}
	return map[string]any{"repo": repo, "categories": categories, "dry_run": request.DryRun}, nil
}

func validGitHubRepo(value string) bool {
	if strings.Count(value, "/") != 1 {
		return false
	}
	owner, repo, _ := strings.Cut(value, "/")
	if len(owner) == 0 || len(owner) > maxGitHubOwnerBytes || len(repo) == 0 || len(repo) > maxGitHubRepoBytes {
		return false
	}
	if owner[0] == '-' || owner[len(owner)-1] == '-' || strings.Contains(owner, "--") {
		return false
	}
	for i := range owner {
		if !asciiAlphaNumeric(owner[i]) && owner[i] != '-' {
			return false
		}
	}
	if repo == "." || repo == ".." {
		return false
	}
	for i := range repo {
		if !asciiAlphaNumeric(repo[i]) && repo[i] != '-' && repo[i] != '_' && repo[i] != '.' {
			return false
		}
	}
	return true
}

func asciiAlphaNumeric(value byte) bool {
	return value >= 'a' && value <= 'z' || value >= 'A' && value <= 'Z' || value >= '0' && value <= '9'
}

func unsafeJobTextRune(r rune) bool {
	return unicode.IsControl(r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r)
}

func (s *Service) wake() {
	if s.Wake != nil {
		s.Wake()
	}
}

func cloneJobMap(source map[string]any) map[string]any {
	cloned := make(map[string]any, len(source))
	for key, value := range source {
		switch typed := value.(type) {
		case []string:
			cloned[key] = append([]string(nil), typed...)
		default:
			cloned[key] = typed
		}
	}
	return cloned
}
