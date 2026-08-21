package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/importer"
	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

func TestAdminRunnerRecoversBeforeClaimAndWakeRunsQueuedJob(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	owner := runnerUser(t, st, 7101)
	inherited, err := st.CreateAdminJob(ctx, store.CreateAdminJobParams{
		Kind: "rerender", Params: map[string]any{"batch": 1}, RequestedBy: owner.ID,
	})
	require.NoError(t, err)
	_, err = st.ClaimAdminJob(ctx)
	require.NoError(t, err)

	executed := make(chan int64, 1)
	runner := NewRunner(st, map[string]Executor{
		"rerender": ExecutorFunc(func(_ context.Context, job *store.AdminJob, sink ProgressSink) (map[string]any, error) {
			if err := sink.Report(context.Background(), map[string]any{"processed": 1, "updated": 1}); err != nil {
				return nil, err
			}
			executed <- job.ID
			return map[string]any{"processed": 1, "updated": 1}, nil
		}),
	}, discardRunnerLog())
	runner.PollInterval = time.Hour
	runner.CancelPollInterval = 5 * time.Millisecond
	startAdminRunner(t, runner)

	waitAdminJob(t, st, inherited.ID, func(job *store.AdminJob) bool { return job.Status == "interrupted" })
	recovered, err := st.GetAdminJob(ctx, inherited.ID)
	require.NoError(t, err)
	require.NotNil(t, recovered.ErrorCode)
	assert.Equal(t, "interrupted", *recovered.ErrorCode)

	queued, err := st.CreateAdminJob(ctx, store.CreateAdminJobParams{
		Kind: "rerender", Params: map[string]any{"batch": 1}, RequestedBy: owner.ID,
	})
	require.NoError(t, err)
	runner.Wake()
	select {
	case id := <-executed:
		assert.Equal(t, queued.ID, id)
	case <-time.After(3 * time.Second):
		t.Fatal("wake did not execute queued job")
	}
	finished := waitAdminJob(t, st, queued.ID, func(job *store.AdminJob) bool { return job.Status == "succeeded" })
	assert.Equal(t, float64(1), finished.Progress["processed"])
	assert.Equal(t, float64(1), finished.Result["updated"])
}

func TestAdminRunnerCancelAPIReachesInFlightContextAndPersistsSafeStatus(t *testing.T) {
	st := storetest.Open(t)
	owner := runnerUser(t, st, 7102)
	job, err := st.CreateAdminJob(context.Background(), store.CreateAdminJobParams{
		Kind: "rerender", Params: map[string]any{"batch": 1}, RequestedBy: owner.ID,
	})
	require.NoError(t, err)

	started := make(chan struct{})
	cancelObserved := make(chan struct{})
	runner := NewRunner(st, map[string]Executor{
		"rerender": ExecutorFunc(func(ctx context.Context, _ *store.AdminJob, _ ProgressSink) (map[string]any, error) {
			close(started)
			<-ctx.Done()
			close(cancelObserved)
			return nil, ctx.Err()
		}),
	}, discardRunnerLog())
	runner.CancelPollInterval = 5 * time.Millisecond
	startAdminRunner(t, runner)

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("executor did not start")
	}
	svc := &Service{Store: st}
	require.NoError(t, svc.CancelJob(context.Background(), Actor{UserID: owner.ID, Owner: true}, job.ID, "req-runner-cancel"))
	select {
	case <-cancelObserved:
	case <-time.After(3 * time.Second):
		t.Fatal("database cancellation was not propagated to executor context")
	}
	finished := waitAdminJob(t, st, job.ID, func(job *store.AdminJob) bool { return job.Status == "cancelled" })
	require.NotNil(t, finished.ErrorCode)
	assert.Equal(t, "cancelled", *finished.ErrorCode)
	require.NotNil(t, finished.ErrorSummary)
	assert.Equal(t, "任务已取消", *finished.ErrorSummary)
}

func TestAdminRunnerExecutorErrorIsClassifiedWithoutRawFixture(t *testing.T) {
	st := storetest.Open(t)
	owner := runnerUser(t, st, 7103)
	job, err := st.CreateAdminJob(context.Background(), store.CreateAdminJobParams{
		Kind: "rerender", Params: map[string]any{"batch": 1}, RequestedBy: owner.ID,
	})
	require.NoError(t, err)
	const secret = "raw-token-private-body@example.com"
	runner := NewRunner(st, map[string]Executor{
		"rerender": ExecutorFunc(func(context.Context, *store.AdminJob, ProgressSink) (map[string]any, error) {
			return map[string]any{"private": secret}, errors.New(secret)
		}),
	}, discardRunnerLog())
	stopRunner := startAdminRunner(t, runner)
	finished := waitAdminJob(t, st, job.ID, func(job *store.AdminJob) bool { return job.Status == "failed" })
	stopRunner()
	require.NotNil(t, finished.ErrorCode)
	assert.Equal(t, "rerender_failed", *finished.ErrorCode)
	require.NotNil(t, finished.ErrorSummary)
	assert.Equal(t, "重渲染任务失败", *finished.ErrorSummary)
	encoded := *finished.ErrorCode + *finished.ErrorSummary
	assert.NotContains(t, encoded, secret)
	assert.Empty(t, finished.Result)
}

func TestAdminRunnerExecutorLocalDeadlineIsFailureNotCancellation(t *testing.T) {
	st := storetest.Open(t)
	owner := runnerUser(t, st, 7104)
	job, err := st.CreateAdminJob(context.Background(), store.CreateAdminJobParams{
		Kind: "rerender", Params: map[string]any{"batch": 1}, RequestedBy: owner.ID,
	})
	require.NoError(t, err)
	runner := NewRunner(st, map[string]Executor{
		"rerender": ExecutorFunc(func(context.Context, *store.AdminJob, ProgressSink) (map[string]any, error) {
			return nil, context.DeadlineExceeded
		}),
	}, discardRunnerLog())
	stopRunner := startAdminRunner(t, runner)
	finished := waitAdminJob(t, st, job.ID, func(job *store.AdminJob) bool {
		return job.Status == "failed" || job.Status == "cancelled"
	})
	stopRunner()
	assert.Equal(t, "failed", finished.Status)
	require.NotNil(t, finished.ErrorCode)
	assert.Equal(t, "rerender_failed", *finished.ErrorCode)
}

func TestAdminRunnerCancellationProbeFailureCancelsExecutorButPersistsDatabaseFailure(t *testing.T) {
	st := storetest.Open(t)
	owner := runnerUser(t, st, 7105)
	job, err := st.CreateAdminJob(context.Background(), store.CreateAdminJobParams{
		Kind: "rerender", Params: map[string]any{"batch": 1}, RequestedBy: owner.ID,
	})
	require.NoError(t, err)
	cancelObserved := make(chan struct{})
	runner := NewRunner(st, map[string]Executor{
		"rerender": ExecutorFunc(func(ctx context.Context, _ *store.AdminJob, _ ProgressSink) (map[string]any, error) {
			<-ctx.Done()
			close(cancelObserved)
			return nil, ctx.Err()
		}),
	}, discardRunnerLog())
	runner.cancelRequested = func(context.Context, int64) (bool, error) {
		return false, errors.New("raw database fixture")
	}
	stopRunner := startAdminRunner(t, runner)
	select {
	case <-cancelObserved:
	case <-time.After(3 * time.Second):
		t.Fatal("probe failure did not cancel executor context")
	}
	finished := waitAdminJob(t, st, job.ID, func(job *store.AdminJob) bool {
		return job.Status == "failed" || job.Status == "cancelled"
	})
	stopRunner()
	assert.Equal(t, "failed", finished.Status)
	require.NotNil(t, finished.ErrorCode)
	assert.Equal(t, "database_error", *finished.ErrorCode)
	require.NotNil(t, finished.ErrorSummary)
	assert.Equal(t, "数据库操作失败", *finished.ErrorSummary)
	assert.NotContains(t, *finished.ErrorSummary, "raw database fixture")
}

func TestAdminRunnerSecondInstanceStaysPassiveThenTakesOverAfterLockRelease(t *testing.T) {
	st := storetest.Open(t)
	owner := runnerUser(t, st, 7106)
	job, err := st.CreateAdminJob(context.Background(), store.CreateAdminJobParams{
		Kind: "rerender", Params: map[string]any{"batch": 1}, RequestedBy: owner.ID,
	})
	require.NoError(t, err)
	ownerLock, acquired, err := st.AcquireAdminRunnerLock(context.Background())
	require.NoError(t, err)
	require.True(t, acquired)
	t.Cleanup(func() {
		if err := ownerLock.Release(context.Background()); err != nil {
			t.Errorf("release owner lock: %v", err)
		}
	})

	executed := make(chan int64, 1)
	runner := NewRunner(st, map[string]Executor{
		"rerender": ExecutorFunc(func(_ context.Context, job *store.AdminJob, _ ProgressSink) (map[string]any, error) {
			executed <- job.ID
			return map[string]any{"processed": 0, "updated": 0}, nil
		}),
	}, discardRunnerLog())
	runner.PollInterval = time.Hour
	passiveCtx, stopPassive := context.WithTimeout(context.Background(), 50*time.Millisecond)
	runner.Run(passiveCtx)
	stopPassive()
	stillQueued, err := st.GetAdminJob(context.Background(), job.ID)
	require.NoError(t, err)
	assert.Equal(t, "queued", stillQueued.Status)
	select {
	case <-executed:
		t.Fatal("passive runner executed work without owning the lock")
	default:
	}

	require.NoError(t, ownerLock.Release(context.Background()))
	stopTakeover := startAdminRunner(t, runner)
	select {
	case executedID := <-executed:
		assert.Equal(t, job.ID, executedID)
	case <-time.After(3 * time.Second):
		t.Fatal("passive runner did not take over after lock release")
	}
	waitAdminJob(t, st, job.ID, func(job *store.AdminJob) bool { return job.Status == "succeeded" })
	stopTakeover()
}

func TestAdminRunnerExecutorPanicIsPrivateAndDoesNotStopLaterJobs(t *testing.T) {
	st := storetest.Open(t)
	owner := runnerUser(t, st, 7107)
	first, err := st.CreateAdminJob(context.Background(), store.CreateAdminJobParams{
		Kind: "rerender", Params: map[string]any{"batch": 1}, RequestedBy: owner.ID,
	})
	require.NoError(t, err)
	const privatePanic = "token=github_secret email=owner@example.com body=private search=needle"
	var logs bytes.Buffer
	var calls atomic.Int32
	runner := NewRunner(st, map[string]Executor{
		"rerender": ExecutorFunc(func(ctx context.Context, _ *store.AdminJob, sink ProgressSink) (map[string]any, error) {
			call := calls.Add(1)
			if call == 1 {
				if err := sink.Report(ctx, map[string]any{"processed": 1}); err != nil {
					return nil, err
				}
				panic(privatePanic)
			}
			return map[string]any{"processed": 2, "updated": 2}, nil
		}),
	}, slog.New(slog.NewTextHandler(&logs, nil)))
	runner.PollInterval = 5 * time.Millisecond
	stopRunner := startAdminRunner(t, runner)

	panicked := waitAdminJob(t, st, first.ID, func(job *store.AdminJob) bool { return job.Status == "failed" })
	require.NotNil(t, panicked.ErrorCode)
	assert.Equal(t, "internal_error", *panicked.ErrorCode)
	require.NotNil(t, panicked.ErrorSummary)
	assert.Equal(t, "任务执行失败", *panicked.ErrorSummary)
	assert.Equal(t, float64(1), panicked.Progress["processed"], "panic path must flush final progress")
	assert.NotContains(t, *panicked.ErrorSummary, privatePanic)
	assert.NotContains(t, logs.String(), privatePanic)

	second, err := st.CreateAdminJob(context.Background(), store.CreateAdminJobParams{
		Kind: "rerender", Params: map[string]any{"batch": 1}, RequestedBy: owner.ID,
	})
	require.NoError(t, err)
	runner.Wake()
	waitAdminJob(t, st, second.ID, func(job *store.AdminJob) bool { return job.Status == "succeeded" })
	assert.EqualValues(t, 2, calls.Load())

	stopRunner()
	lock, acquired, err := st.AcquireAdminRunnerLock(context.Background())
	require.NoError(t, err)
	require.True(t, acquired, "panic path leaked runner advisory lock")
	require.NoError(t, lock.Release(context.Background()))
}

func TestAdminRunnerTransientFinalizeFailureRecoversWithoutReexecutingCompletedJob(t *testing.T) {
	st := storetest.Open(t)
	installOneShotAdminJobFinalizeFailure(t)
	owner := runnerUser(t, st, 7108)
	first, err := st.CreateAdminJob(context.Background(), store.CreateAdminJobParams{
		Kind: "rerender", Params: map[string]any{"batch": 1}, RequestedBy: owner.ID,
	})
	require.NoError(t, err)
	calls := make(chan int64, 2)
	runner := NewRunner(st, map[string]Executor{
		"rerender": ExecutorFunc(func(_ context.Context, job *store.AdminJob, _ ProgressSink) (map[string]any, error) {
			calls <- job.ID
			return map[string]any{"processed": 1, "updated": 1}, nil
		}),
	}, discardRunnerLog())
	runner.PollInterval = 5 * time.Millisecond
	stopRunner := startAdminRunner(t, runner)

	interrupted := waitAdminJob(t, st, first.ID, func(job *store.AdminJob) bool { return job.Status == "interrupted" })
	require.NotNil(t, interrupted.ErrorCode)
	assert.Equal(t, "interrupted", *interrupted.ErrorCode)
	select {
	case id := <-calls:
		assert.Equal(t, first.ID, id)
	case <-time.After(3 * time.Second):
		t.Fatal("first executor call was not observed")
	}
	select {
	case id := <-calls:
		t.Fatalf("completed external work was automatically re-executed for job %d", id)
	default:
	}

	second, err := st.CreateAdminJob(context.Background(), store.CreateAdminJobParams{
		Kind: "rerender", Params: map[string]any{"batch": 1}, RequestedBy: owner.ID,
	})
	require.NoError(t, err, "automatic recovery must free the active-job uniqueness slot")
	runner.Wake()
	waitAdminJob(t, st, second.ID, func(job *store.AdminJob) bool { return job.Status == "succeeded" })
	select {
	case id := <-calls:
		assert.Equal(t, second.ID, id)
	case <-time.After(3 * time.Second):
		t.Fatal("runner did not continue after finalize recovery")
	}
	stopRunner()
}

func TestAdminRunnerProgressTruncationAddsToOmittedAndStaysBounded(t *testing.T) {
	mappings := make([]any, importer.MaxImportMappingRecords+3)
	for i := range mappings {
		mappings[i] = map[string]any{
			"phase": "mapping", "outcome": "mapped", "discussion_number": i + 1, "page_key": "/post",
		}
	}
	safe, err := sanitizeJobPayload(map[string]any{"mappings": mappings, "omitted": 2})
	require.NoError(t, err)
	require.Len(t, safe["mappings"], importer.MaxImportMappingRecords)
	assert.EqualValues(t, 5, safe["omitted"])
	encoded, err := json.Marshal(safe)
	require.NoError(t, err)
	assert.Less(t, len(encoded), importer.MaxImportProgressBytes)
}

func TestAdminRunnerProgressSinkThrottlesFinalizesAndBounds(t *testing.T) {
	now := time.Unix(1000, 0)
	var mu sync.Mutex
	var writes []map[string]any
	sink := newProgressSink(42, 500*time.Millisecond, func() time.Time { return now }, func(_ context.Context, _ int64, progress map[string]any) error {
		mu.Lock()
		defer mu.Unlock()
		writes = append(writes, progress)
		return nil
	})

	require.NoError(t, sink.Report(context.Background(), map[string]any{"processed": 1, "private": "secret"}))
	for i := 2; i <= 10; i++ {
		require.NoError(t, sink.Report(context.Background(), map[string]any{"processed": i}))
	}
	assert.Len(t, writes, 1)
	now = now.Add(499 * time.Millisecond)
	require.NoError(t, sink.Report(context.Background(), map[string]any{"processed": 11}))
	assert.Len(t, writes, 1)
	now = now.Add(time.Millisecond)
	require.NoError(t, sink.Report(context.Background(), map[string]any{"processed": 12}))
	assert.Len(t, writes, 2)
	require.NoError(t, sink.Report(context.Background(), map[string]any{"processed": 13}))
	require.NoError(t, sink.Flush(context.Background()))
	require.Len(t, writes, 3, "final flush is allowed in addition to throttled writes")
	assert.Equal(t, 13, writes[2]["processed"])
	assert.NotContains(t, writes[0], "private")

	tooLargeMappings := make([]any, 500)
	for i := range tooLargeMappings {
		tooLargeMappings[i] = map[string]any{"phase": "mapping", "outcome": "mapped", "page_key": strings.Repeat("x", 2048)}
	}
	err := sink.Report(context.Background(), map[string]any{"mappings": tooLargeMappings})
	require.Error(t, err)
	assert.ErrorIs(t, err, errUnsafeJobProgress)
}

func TestAdminRunnerProgressIntervalCannotBeConfiguredBelowFiveHundredMilliseconds(t *testing.T) {
	runner := NewRunner(nil, nil, discardRunnerLog())
	for _, configured := range []time.Duration{0, time.Nanosecond, 499 * time.Millisecond} {
		runner.ProgressInterval = configured
		assert.Equal(t, 500*time.Millisecond, runner.progressInterval())
	}
	runner.ProgressInterval = time.Second
	assert.Equal(t, time.Second, runner.progressInterval())
}

func runnerUser(t *testing.T, st *store.Store, githubID int64) *store.User {
	t.Helper()
	user, err := st.UpsertUserFromOAuth(context.Background(), store.UpsertUserParams{
		GitHubID: githubID, Login: "owner", AvatarURL: "https://avatars.example/owner",
	})
	require.NoError(t, err)
	return user
}

func waitAdminJob(t *testing.T, st *store.Store, id int64, predicate func(*store.AdminJob) bool) *store.AdminJob {
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		job, err := st.GetAdminJob(context.Background(), id)
		if err == nil && predicate(job) {
			return job
		}
		select {
		case <-ticker.C:
		case <-deadline.C:
			t.Fatalf("job %d did not reach expected state (last=%v, err=%v)", id, job, err)
		}
	}
}

func discardRunnerLog() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func startAdminRunner(t *testing.T, runner *Runner) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var once sync.Once
	stop := func() {
		once.Do(func() {
			cancel()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Error("runner did not stop")
			}
		})
	}
	t.Cleanup(stop)
	go func() {
		runner.Run(ctx)
		close(done)
	}()
	return stop
}

func installOneShotAdminJobFinalizeFailure(t *testing.T) {
	t.Helper()
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	require.NotEmpty(t, databaseURL)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, databaseURL)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = conn.Exec(context.Background(), `DROP TRIGGER IF EXISTS admin_job_finalize_fault ON admin_jobs`)
		_, _ = conn.Exec(context.Background(), `DROP FUNCTION IF EXISTS admin_job_finalize_fault()`)
		_, _ = conn.Exec(context.Background(), `DROP SEQUENCE IF EXISTS admin_job_finalize_fault_seq`)
		_ = conn.Close(context.Background())
	})
	_, err = conn.Exec(ctx, `CREATE SEQUENCE admin_job_finalize_fault_seq START 1`)
	require.NoError(t, err)
	_, err = conn.Exec(ctx, `
		CREATE FUNCTION admin_job_finalize_fault() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF OLD.status = 'running'
				AND NEW.status IN ('succeeded', 'failed', 'cancelled', 'interrupted')
				AND nextval('admin_job_finalize_fault_seq') = 1 THEN
				RAISE EXCEPTION 'raw transient finalize database fixture';
			END IF;
			RETURN NEW;
		END $$`)
	require.NoError(t, err)
	_, err = conn.Exec(ctx, `
		CREATE TRIGGER admin_job_finalize_fault
		BEFORE UPDATE ON admin_jobs
		FOR EACH ROW EXECUTE FUNCTION admin_job_finalize_fault()`)
	require.NoError(t, err)
}
