package admin

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/senshinya/blog-comment/internal/importer"
	"github.com/senshinya/blog-comment/internal/store"
)

const (
	defaultAdminJobPollInterval        = 5 * time.Second
	defaultAdminCancelPollInterval     = 100 * time.Millisecond
	defaultAdminProgressInterval       = 500 * time.Millisecond
	defaultAdminJobFinalizationTimeout = 5 * time.Second
)

var (
	errUnsafeJobProgress     = errors.New("任务进度不符合安全边界")
	errProgressPersistence   = errors.New("任务进度写入失败")
	errCancellationRequested = errors.New("任务已请求取消")
	errCancellationProbe     = errors.New("读取任务取消状态失败")
	errExecutorPanic         = errors.New("任务执行器发生 panic")
	errJobFinalization       = errors.New("任务终态写入失败")
)

// ProgressSink receives already structured, non-secret operational progress.
type ProgressSink interface {
	Report(context.Context, map[string]any) error
}

type ProgressSinkFunc func(context.Context, map[string]any) error

func (f ProgressSinkFunc) Report(ctx context.Context, progress map[string]any) error {
	if f == nil {
		return nil
	}
	return f(ctx, progress)
}

// Executor adapts one maintenance engine to a persisted admin job.
type Executor interface {
	Execute(context.Context, *store.AdminJob, ProgressSink) (map[string]any, error)
}

type ExecutorFunc func(context.Context, *store.AdminJob, ProgressSink) (map[string]any, error)

func (f ExecutorFunc) Execute(ctx context.Context, job *store.AdminJob, sink ProgressSink) (map[string]any, error) {
	return f(ctx, job, sink)
}

// Runner serially executes persisted maintenance work while it owns the
// PostgreSQL session advisory lock.
type Runner struct {
	Store     *store.Store
	Executors map[string]Executor
	Log       *slog.Logger
	wake      chan struct{}

	cancelRequested func(context.Context, int64) (bool, error)

	PollInterval       time.Duration
	CancelPollInterval time.Duration
	ProgressInterval   time.Duration
	FinalizeTimeout    time.Duration
}

func NewRunner(st *store.Store, executors map[string]Executor, log *slog.Logger) *Runner {
	if log == nil {
		log = slog.Default()
	}
	return &Runner{
		Store: st, Executors: executors, Log: log, wake: make(chan struct{}, 1),
		cancelRequested:    st.AdminJobCancellationRequested,
		PollInterval:       defaultAdminJobPollInterval,
		CancelPollInterval: defaultAdminCancelPollInterval,
		ProgressInterval:   defaultAdminProgressInterval,
		FinalizeTimeout:    defaultAdminJobFinalizationTimeout,
	}
}

func (r *Runner) Wake() {
	if r == nil || r.wake == nil {
		return
	}
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// Run stays passive while another process owns the lock. Once it becomes the
// owner it recovers inherited work before claiming any queued job.
func (r *Runner) Run(ctx context.Context) {
	if r == nil || r.Store == nil || ctx == nil {
		return
	}
	for ctx.Err() == nil {
		lock, acquired, err := r.Store.AcquireAdminRunnerLock(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			r.logger().Warn("获取维护任务执行权失败")
			if !r.wait(ctx) {
				return
			}
			continue
		}
		if !acquired {
			if !r.wait(ctx) {
				return
			}
			continue
		}

		if _, err := r.Store.InterruptRunningAdminJobs(ctx); err != nil {
			r.logger().Warn("恢复遗留维护任务失败")
			if releaseErr := lock.Release(context.Background()); releaseErr != nil {
				r.logger().Warn("释放维护任务执行权失败")
			}
			if !r.wait(ctx) {
				return
			}
			continue
		}
		ownedErr := r.runOwned(ctx)
		if err := lock.Release(context.Background()); err != nil {
			r.logger().Warn("释放维护任务执行权失败")
		}
		if ctx.Err() != nil || ownedErr == nil {
			return
		}
		if !r.wait(ctx) {
			return
		}
	}
}

func (r *Runner) runOwned(ctx context.Context) error {
	for ctx.Err() == nil {
		job, err := r.Store.ClaimAdminJob(ctx)
		if err != nil {
			r.logger().Warn("领取维护任务失败")
			if !r.wait(ctx) {
				return nil
			}
			continue
		}
		if job == nil {
			if !r.wait(ctx) {
				return nil
			}
			continue
		}
		if err := r.execute(ctx, job); err != nil {
			return err
		}
	}
	return nil
}

func (r *Runner) execute(parent context.Context, job *store.AdminJob) error {
	execCtx, cancelExec := context.WithCancel(parent)
	monitorCtx, stopMonitor := context.WithCancel(parent)
	monitorDone := make(chan error, 1)
	go func() {
		monitorDone <- r.monitorCancellation(monitorCtx, job.ID, cancelExec)
	}()

	sink := newProgressSink(job.ID, r.progressInterval(), time.Now, r.Store.UpdateAdminJobProgress)
	executor := r.Executors[job.Kind]
	var result map[string]any
	var executeErr error
	if executor == nil {
		executeErr = errors.New("缺少任务执行器")
	} else {
		result, executeErr = executeSafely(executor, execCtx, job, sink)
	}
	executionContextCancelled := execCtx.Err() != nil
	stopMonitor()
	monitorErr := <-monitorDone
	cancelExec()

	finalCtx, cancelFinal := context.WithTimeout(context.Background(), r.finalizeTimeout())
	defer cancelFinal()
	if err := sink.Flush(finalCtx); err != nil && executeErr == nil {
		executeErr = err
	}
	if monitorErr != nil {
		executeErr = monitorErr
	}

	finish := store.FinishAdminJobParams{}
	switch {
	case errors.Is(monitorErr, errCancellationProbe):
		finish.Status = "failed"
		finish.ErrorCode, finish.ErrorSummary = fixedJobError("database_error")
	case executionContextCancelled, errors.Is(executeErr, errCancellationRequested), parent.Err() != nil:
		finish.Status = "cancelled"
		finish.ErrorCode, finish.ErrorSummary = fixedJobError("cancelled")
	case executeErr != nil:
		finish.Status = "failed"
		code := failureCode(job.Kind, executeErr)
		finish.ErrorCode, finish.ErrorSummary = fixedJobError(code)
	default:
		safeResult, err := sanitizeJobPayload(result)
		if err != nil {
			finish.Status = "failed"
			finish.ErrorCode, finish.ErrorSummary = fixedJobError("internal_error")
		} else {
			finish.Status = "succeeded"
			finish.Result = safeResult
		}
	}
	if err := r.Store.FinishAdminJob(finalCtx, job.ID, finish); err != nil {
		r.logger().Warn("完成维护任务状态写入失败", "job_id", job.ID, "kind", job.Kind)
		return errJobFinalization
	}
	return nil
}

func executeSafely(executor Executor, ctx context.Context, job *store.AdminJob, sink ProgressSink) (result map[string]any, err error) {
	defer func() {
		if recover() != nil {
			result = nil
			err = errExecutorPanic
		}
	}()
	return executor.Execute(ctx, job, sink)
}

func (r *Runner) monitorCancellation(ctx context.Context, jobID int64, cancel context.CancelFunc) error {
	ticker := time.NewTicker(r.cancelPollInterval())
	defer ticker.Stop()
	for {
		probe := r.cancelRequested
		if probe == nil {
			probe = r.Store.AdminJobCancellationRequested
		}
		requested, err := probe(ctx, jobID)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			cancel()
			return errCancellationProbe
		}
		if requested {
			cancel()
			return errCancellationRequested
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func failureCode(kind string, err error) string {
	if errors.Is(err, errExecutorPanic) {
		return "internal_error"
	}
	if errors.Is(err, errProgressPersistence) || errors.Is(err, errCancellationProbe) {
		return "database_error"
	}
	switch kind {
	case "import_giscus":
		return "import_failed"
	case "rerender":
		return "rerender_failed"
	default:
		return "internal_error"
	}
}

func fixedJobError(code string) (*string, *string) {
	codePtr, summaryPtr := safeJobError(&code)
	return codePtr, summaryPtr
}

func (r *Runner) wait(ctx context.Context) bool {
	timer := time.NewTimer(r.pollInterval())
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-r.wake:
		return true
	case <-timer.C:
		return true
	}
}

func (r *Runner) pollInterval() time.Duration {
	if r.PollInterval <= 0 {
		return defaultAdminJobPollInterval
	}
	return r.PollInterval
}

func (r *Runner) cancelPollInterval() time.Duration {
	if r.CancelPollInterval <= 0 {
		return defaultAdminCancelPollInterval
	}
	return r.CancelPollInterval
}

func (r *Runner) progressInterval() time.Duration {
	if r.ProgressInterval < defaultAdminProgressInterval {
		return defaultAdminProgressInterval
	}
	return r.ProgressInterval
}

func (r *Runner) finalizeTimeout() time.Duration {
	if r.FinalizeTimeout <= 0 {
		return defaultAdminJobFinalizationTimeout
	}
	return r.FinalizeTimeout
}

func (r *Runner) logger() *slog.Logger {
	if r.Log == nil {
		return slog.Default()
	}
	return r.Log
}

type progressSink struct {
	mu       sync.Mutex
	jobID    int64
	interval time.Duration
	now      func() time.Time
	update   func(context.Context, int64, map[string]any) error
	latest   map[string]any
	last     time.Time
	reported bool
}

func newProgressSink(
	jobID int64,
	interval time.Duration,
	now func() time.Time,
	update func(context.Context, int64, map[string]any) error,
) *progressSink {
	return &progressSink{jobID: jobID, interval: interval, now: now, update: update}
}

func (s *progressSink) Report(ctx context.Context, progress map[string]any) error {
	safe, err := sanitizeJobPayload(progress)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.latest = safe
	s.reported = true
	now := s.now()
	if !s.last.IsZero() && now.Sub(s.last) < s.interval {
		return nil
	}
	if err := s.update(ctx, s.jobID, safe); err != nil {
		return errProgressPersistence
	}
	s.last = now
	return nil
}

func (s *progressSink) Flush(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.reported {
		return nil
	}
	if err := s.update(ctx, s.jobID, s.latest); err != nil {
		return errProgressPersistence
	}
	return nil
}

func sanitizeJobPayload(raw map[string]any) (map[string]any, error) {
	safe := safeJobDataMap(raw)
	if rawMappings, ok := raw["mappings"].([]any); ok {
		safeMappings, _ := safe["mappings"].([]any)
		truncated := len(rawMappings) - len(safeMappings)
		if truncated > 0 {
			omitted, ok := nonNegativeJobCount(safe["omitted"])
			if !ok {
				omitted = 0
			}
			const maxInt64 = int64(^uint64(0) >> 1)
			if int64(truncated) > maxInt64-omitted {
				return nil, errUnsafeJobProgress
			}
			safe["omitted"] = omitted + int64(truncated)
		}
	}
	encoded, err := json.Marshal(safe)
	if err != nil || len(encoded) >= importer.MaxImportProgressBytes {
		return nil, errUnsafeJobProgress
	}
	return safe, nil
}

func nonNegativeJobCount(value any) (int64, bool) {
	switch count := value.(type) {
	case nil:
		return 0, true
	case int:
		return int64(count), count >= 0
	case int64:
		return count, count >= 0
	case float64:
		if count < 0 || count > float64(int64(^uint64(0)>>1)) || float64(int64(count)) != count {
			return 0, false
		}
		return int64(count), true
	default:
		return 0, false
	}
}
