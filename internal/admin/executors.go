package admin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/senshinya/blog-comment/internal/importer"
	"github.com/senshinya/blog-comment/internal/maintenance"
	"github.com/senshinya/blog-comment/internal/store"
)

// ImportExecutor owns server-side import credentials and bounded HTTP clients.
// Its configuration string intentionally excludes the token.
type ImportExecutor struct {
	Store       *store.Store
	token       string
	endpoint    string
	siteOrigin  string
	Log         *slog.Logger
	graphQLHTTP *http.Client
	siteHTTP    *http.Client
}

func NewImportExecutor(
	st *store.Store,
	token, endpoint, siteOrigin string,
	log *slog.Logger,
) (*ImportExecutor, error) {
	if token == "" {
		return nil, errors.New("GITHUB_TOKEN 未配置")
	}
	if strings.IndexFunc(token, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return nil, errors.New("GITHUB_TOKEN 格式不正确")
	}
	validated, err := importer.ValidateGraphQLEndpoint(endpoint)
	if err != nil {
		return nil, err
	}
	if log == nil {
		log = slog.Default()
	}
	return &ImportExecutor{
		Store: st, token: token, endpoint: validated, siteOrigin: siteOrigin, Log: log,
		graphQLHTTP: importer.NewGraphQLHTTPClient(),
		siteHTTP:    &http.Client{Timeout: 10 * time.Second},
	}, nil
}

func (e *ImportExecutor) Execute(ctx context.Context, job *store.AdminJob, sink ProgressSink) (map[string]any, error) {
	if e == nil || job == nil || job.Kind != "import_giscus" {
		return nil, errors.New("导入任务参数无效")
	}
	params, ok := safeStoredJobParams(job.Kind, job.Params)
	if !ok {
		return nil, errors.New("导入任务参数无效")
	}
	repo, _ := params["repo"].(string)
	categories, _ := params["categories"].([]string)
	dryRun, _ := params["dry_run"].(bool)

	validated, err := importer.ValidateGraphQLEndpoint(e.endpoint)
	if err != nil {
		return nil, errors.New("GitHub GraphQL endpoint 配置无效")
	}
	if e.token == "" || strings.IndexFunc(e.token, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return nil, errors.New("GitHub token 配置无效")
	}
	var importStore *store.Store
	if !dryRun {
		if e.Store == nil {
			return nil, errors.New("正式导入缺少数据库连接")
		}
		importStore = e.Store
	}
	reporter := &importProgressReporter{sink: sink}
	im := &importer.Importer{
		Store: importStore,
		GQL: &importer.GraphQLClient{
			Endpoint: validated,
			Token:    e.token,
			HTTP:     e.graphQLClient(),
		},
		HTTP: e.siteClient(), Log: e.logger(), Out: io.Discard, Reporter: reporter,
	}
	summary, err := im.Run(ctx, importer.Options{
		Repo: repo, Categories: categories, DryRun: dryRun, SiteOrigin: e.siteOrigin,
	})
	if err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(summary)
	if err != nil {
		return nil, errors.New("编码导入结果失败")
	}
	var safeSummary map[string]any
	if err := json.Unmarshal(encoded, &safeSummary); err != nil {
		return nil, errors.New("编码导入结果失败")
	}
	return map[string]any{"summary": safeSummary}, nil
}

// SafeConfig exposes only non-secret executor configuration for diagnostics.
func (e *ImportExecutor) SafeConfig() string {
	if e == nil {
		return ""
	}
	return e.endpoint + "|" + e.siteOrigin
}

func (e *ImportExecutor) graphQLClient() *http.Client {
	if e.graphQLHTTP != nil {
		return e.graphQLHTTP
	}
	return importer.NewGraphQLHTTPClient()
}

func (e *ImportExecutor) siteClient() *http.Client {
	if e.siteHTTP != nil {
		return e.siteHTTP
	}
	return &http.Client{Timeout: 10 * time.Second}
}

func (e *ImportExecutor) logger() *slog.Logger {
	if e.Log == nil {
		return slog.Default()
	}
	return e.Log
}

type importProgressReporter struct {
	buffer importer.ImportProgressBuffer
	sink   ProgressSink
}

func (r *importProgressReporter) ReportImport(ctx context.Context, progress importer.ImportProgress) error {
	if !r.buffer.Apply(progress) {
		return errors.New("导入进度不符合安全边界")
	}
	if r.sink == nil {
		return nil
	}
	encoded, err := json.Marshal(r.buffer)
	if err != nil {
		return errors.New("编码导入进度失败")
	}
	var payload map[string]any
	if err := json.Unmarshal(encoded, &payload); err != nil {
		return errors.New("编码导入进度失败")
	}
	return r.sink.Report(ctx, payload)
}

type RerenderExecutor struct {
	Store *store.Store
}

func NewRerenderExecutor(st *store.Store) *RerenderExecutor {
	return &RerenderExecutor{Store: st}
}

func (e *RerenderExecutor) Execute(ctx context.Context, job *store.AdminJob, sink ProgressSink) (map[string]any, error) {
	if e == nil || e.Store == nil || job == nil || job.Kind != "rerender" {
		return nil, errors.New("重渲染任务参数无效")
	}
	params, ok := safeStoredJobParams(job.Kind, job.Params)
	if !ok {
		return nil, errors.New("重渲染任务参数无效")
	}
	batch, _ := params["batch"].(int)
	result, err := maintenance.Rerender(ctx, e.Store, maintenance.RerenderOptions{
		Batch: batch, Reporter: rerenderProgressReporter{sink: sink},
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"processed": result.Processed, "updated": result.Updated}, nil
}

type rerenderProgressReporter struct {
	sink ProgressSink
}

func (r rerenderProgressReporter) ReportRerender(ctx context.Context, progress maintenance.RerenderProgress) error {
	if r.sink == nil {
		return nil
	}
	return r.sink.Report(ctx, map[string]any{"processed": progress.Processed, "updated": progress.Updated})
}
