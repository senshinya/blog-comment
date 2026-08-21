package store_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

func TestAdminJob_CreateRoundTripsQueuedJSONAndTimestamps(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	owner := mkUser(t, s, 1)

	job, err := s.CreateAdminJob(ctx, store.CreateAdminJobParams{
		Kind:        "import_giscus",
		Params:      map[string]any{"dry_run": true, "repo": "acme/blog"},
		RequestedBy: owner.ID,
	})
	require.NoError(t, err)
	assert.Equal(t, "queued", job.Status)
	assert.Equal(t, "import_giscus", job.Kind)
	assert.Equal(t, map[string]any{"dry_run": true, "repo": "acme/blog"}, job.Params)
	assert.Equal(t, map[string]any{}, job.Progress)
	assert.Equal(t, map[string]any{}, job.Result)
	assert.False(t, job.CreatedAt.IsZero())
	assert.False(t, job.UpdatedAt.IsZero())

	got, err := s.GetAdminJob(ctx, job.ID)
	require.NoError(t, err)
	assert.Equal(t, job, got)
}

func TestAdminJob_CreateNilParamsRoundTripAsEmptyObject(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	owner := mkUser(t, s, 1)

	job, err := s.CreateAdminJob(ctx, store.CreateAdminJobParams{Kind: "rerender", RequestedBy: owner.ID})
	require.NoError(t, err)
	assert.Equal(t, map[string]any{}, job.Params)

	got, err := s.GetAdminJob(ctx, job.ID)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{}, got.Params)
}

func TestAdminJob_CreateActiveConflictIsStableError(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	owner := mkUser(t, s, 1)
	_, err := s.CreateAdminJob(ctx, store.CreateAdminJobParams{Kind: "rerender", RequestedBy: owner.ID})
	require.NoError(t, err)

	_, err = s.CreateAdminJob(ctx, store.CreateAdminJobParams{Kind: "import_giscus", RequestedBy: owner.ID})
	require.ErrorIs(t, err, apperr.ErrConflict)
	assert.Equal(t, apperr.ErrConflict, err)
	assert.NotContains(t, err.Error(), "admin_jobs_one_active_idx")
}

func TestAdminJob_CreateConcurrentActiveJobsHasOneConflict(t *testing.T) {
	s := storetest.Open(t)
	owner := mkUser(t, s, 1)

	start := make(chan struct{})
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := s.CreateAdminJob(context.Background(), store.CreateAdminJobParams{
				Kind: "rerender", RequestedBy: owner.ID,
			})
			errs <- err
		}()
	}
	close(start)
	wg.Wait()
	close(errs)

	successes, conflicts := 0, 0
	for err := range errs {
		if err == nil {
			successes++
		}
		if errors.Is(err, apperr.ErrConflict) {
			conflicts++
		}
	}
	assert.Equal(t, 1, successes)
	assert.Equal(t, 1, conflicts)
}

func TestAdminJob_ClaimOldestQueuedAndReturnsNilWhenEmpty(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	owner := mkUser(t, s, 1)

	first, err := s.CreateAdminJob(ctx, store.CreateAdminJobParams{Kind: "rerender", RequestedBy: owner.ID})
	require.NoError(t, err)

	claimed, err := s.ClaimAdminJob(ctx)
	require.NoError(t, err)
	require.NotNil(t, claimed)
	assert.Equal(t, first.ID, claimed.ID)
	assert.Equal(t, "running", claimed.Status)
	assert.NotNil(t, claimed.StartedAt)

	require.NoError(t, s.FinishAdminJob(ctx, claimed.ID, store.FinishAdminJobParams{Status: "succeeded"}))
	none, err := s.ClaimAdminJob(ctx)
	require.NoError(t, err)
	assert.Nil(t, none)
}

func TestAdminJob_UpdateProgressOnlyWhileRunning(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	owner := mkUser(t, s, 1)
	job, err := s.CreateAdminJob(ctx, store.CreateAdminJobParams{Kind: "rerender", RequestedBy: owner.ID})
	require.NoError(t, err)

	assert.ErrorIs(t, s.UpdateAdminJobProgress(ctx, job.ID, map[string]any{"done": 1}), apperr.ErrConflict)
	claimed, err := s.ClaimAdminJob(ctx)
	require.NoError(t, err)
	require.NoError(t, s.UpdateAdminJobProgress(ctx, claimed.ID, map[string]any{"done": 2, "pages": []any{"a", "b"}}))

	got, err := s.GetAdminJob(ctx, claimed.ID)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"done": float64(2), "pages": []any{"a", "b"}}, got.Progress)
}

func TestAdminJob_CancelOrRequestDistinguishesQueuedRunningTerminalAndMissing(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	owner := mkUser(t, s, 1)

	queued, err := s.CreateAdminJob(ctx, store.CreateAdminJobParams{Kind: "rerender", RequestedBy: owner.ID})
	require.NoError(t, err)
	status, err := s.CancelOrRequestAdminJob(ctx, queued.ID)
	require.NoError(t, err)
	assert.Equal(t, "queued", status)
	got, err := s.GetAdminJob(ctx, queued.ID)
	require.NoError(t, err)
	assert.Equal(t, "cancelled", got.Status)
	assert.NotNil(t, got.FinishedAt)

	running, err := s.CreateAdminJob(ctx, store.CreateAdminJobParams{Kind: "rerender", RequestedBy: owner.ID})
	require.NoError(t, err)
	claimed, err := s.ClaimAdminJob(ctx)
	require.NoError(t, err)
	assert.Equal(t, running.ID, claimed.ID)
	status, err = s.CancelOrRequestAdminJob(ctx, running.ID)
	require.NoError(t, err)
	assert.Equal(t, "running", status)
	got, err = s.GetAdminJob(ctx, running.ID)
	require.NoError(t, err)
	assert.Equal(t, "running", got.Status)
	assert.NotNil(t, got.CancelRequestedAt)

	require.NoError(t, s.FinishAdminJob(ctx, running.ID, store.FinishAdminJobParams{Status: "cancelled"}))
	_, err = s.CancelOrRequestAdminJob(ctx, running.ID)
	assert.ErrorIs(t, err, apperr.ErrConflict)
	_, err = s.CancelOrRequestAdminJob(ctx, 9999)
	assert.ErrorIs(t, err, apperr.ErrNotFound)
}

func TestAdminJob_CancelConcurrentClaimReturnsActualRunningState(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	owner := mkUser(t, s, 1)
	job, err := s.CreateAdminJob(ctx, store.CreateAdminJobParams{Kind: "rerender", RequestedBy: owner.ID})
	require.NoError(t, err)

	claimReady := make(chan struct{})
	releaseClaim := make(chan struct{})
	claimDone := make(chan error, 1)
	go func() {
		claimDone <- s.Tx(ctx, func(tx *store.Store) error {
			claimed, err := tx.ClaimAdminJob(ctx)
			if err != nil {
				return err
			}
			if claimed == nil {
				return errors.New("未领取到任务")
			}
			close(claimReady)
			<-releaseClaim
			return nil
		})
	}()
	<-claimReady

	type cancelResult struct {
		status string
		err    error
	}
	cancelDone := make(chan cancelResult, 1)
	go func() {
		status, err := s.CancelOrRequestAdminJob(ctx, job.ID)
		cancelDone <- cancelResult{status: status, err: err}
	}()
	waitForAdminJobRowLock(t, s)
	close(releaseClaim)
	require.NoError(t, <-claimDone)

	result := <-cancelDone
	require.NoError(t, result.err)
	assert.Equal(t, "running", result.status)
	got, err := s.GetAdminJob(ctx, job.ID)
	require.NoError(t, err)
	assert.Equal(t, "running", got.Status)
	assert.NotNil(t, got.CancelRequestedAt)
	assert.Nil(t, got.FinishedAt)
}

func waitForAdminJobRowLock(t *testing.T, s *store.Store) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var blocked bool
		err := s.QueryRow(context.Background(), `
			SELECT EXISTS (
				SELECT 1 FROM pg_stat_activity
				WHERE datname = current_database()
					AND wait_event_type = 'Lock'
					AND query LIKE '%UPDATE admin_jobs%'
			)`).Scan(&blocked)
		require.NoError(t, err)
		if blocked {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("取消请求未等待任务行锁")
		}
	}
}

func TestAdminJob_FinishRequiresRunningAndTerminalStatus(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	owner := mkUser(t, s, 1)
	job, err := s.CreateAdminJob(ctx, store.CreateAdminJobParams{Kind: "rerender", RequestedBy: owner.ID})
	require.NoError(t, err)

	assert.Error(t, s.FinishAdminJob(ctx, job.ID, store.FinishAdminJobParams{Status: "running"}))
	assert.ErrorIs(t, s.FinishAdminJob(ctx, job.ID, store.FinishAdminJobParams{Status: "succeeded"}), apperr.ErrConflict)
	_, err = s.ClaimAdminJob(ctx)
	require.NoError(t, err)
	code, summary := "upstream", "remote service failed"
	require.NoError(t, s.FinishAdminJob(ctx, job.ID, store.FinishAdminJobParams{
		Status: "failed", Result: map[string]any{"processed": 4}, ErrorCode: &code, ErrorSummary: &summary,
	}))
	got, err := s.GetAdminJob(ctx, job.ID)
	require.NoError(t, err)
	assert.Equal(t, "failed", got.Status)
	assert.Equal(t, map[string]any{"processed": float64(4)}, got.Result)
	assert.Equal(t, &code, got.ErrorCode)
	assert.Equal(t, &summary, got.ErrorSummary)
	assert.NotNil(t, got.FinishedAt)
	assert.ErrorIs(t, s.FinishAdminJob(ctx, job.ID, store.FinishAdminJobParams{Status: "succeeded"}), apperr.ErrConflict)
	assert.ErrorIs(t, s.FinishAdminJob(ctx, 9999, store.FinishAdminJobParams{Status: "succeeded"}), apperr.ErrNotFound)
}

func TestAdminJob_FinishAcceptsEveryTerminalStatus(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	owner := mkUser(t, s, 1)

	for _, status := range []string{"succeeded", "failed", "cancelled", "interrupted"} {
		t.Run(status, func(t *testing.T) {
			job, err := s.CreateAdminJob(ctx, store.CreateAdminJobParams{Kind: "rerender", RequestedBy: owner.ID})
			require.NoError(t, err)
			_, err = s.ClaimAdminJob(ctx)
			require.NoError(t, err)
			require.NoError(t, s.FinishAdminJob(ctx, job.ID, store.FinishAdminJobParams{Status: status}))

			got, err := s.GetAdminJob(ctx, job.ID)
			require.NoError(t, err)
			assert.Equal(t, status, got.Status)
			assert.Equal(t, map[string]any{}, got.Result)
		})
	}
}

func TestAdminJob_InterruptRunning(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	owner := mkUser(t, s, 1)
	job, err := s.CreateAdminJob(ctx, store.CreateAdminJobParams{Kind: "rerender", RequestedBy: owner.ID})
	require.NoError(t, err)
	_, err = s.ClaimAdminJob(ctx)
	require.NoError(t, err)

	count, err := s.InterruptRunningAdminJobs(ctx)
	require.NoError(t, err)
	assert.EqualValues(t, 1, count)
	got, err := s.GetAdminJob(ctx, job.ID)
	require.NoError(t, err)
	assert.Equal(t, "interrupted", got.Status)
	assert.NotNil(t, got.FinishedAt)
	require.NotNil(t, got.ErrorCode)
	assert.Equal(t, "interrupted", *got.ErrorCode)
	require.NotNil(t, got.ErrorSummary)
	assert.NotContains(t, *got.ErrorSummary, "DATABASE_URL")
}

func TestAdminRunnerAdvisoryLockIsSingletonAndReacquirable(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()

	first, acquired, err := s.AcquireAdminRunnerLock(ctx)
	require.NoError(t, err)
	require.True(t, acquired)
	require.NotNil(t, first)
	t.Cleanup(func() { require.NoError(t, first.Release(context.Background())) })

	second, acquired, err := s.AcquireAdminRunnerLock(ctx)
	require.NoError(t, err)
	assert.False(t, acquired)
	assert.Nil(t, second)

	require.NoError(t, first.Release(ctx))
	reacquired, acquired, err := s.AcquireAdminRunnerLock(ctx)
	require.NoError(t, err)
	require.True(t, acquired)
	require.NotNil(t, reacquired)
	require.NoError(t, reacquired.Release(ctx))
	assert.NoError(t, reacquired.Release(ctx), "release must be idempotent")
}

func TestAdminRunnerCancellationProbeOnlyAcceptsRunningJobs(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	owner := mkUser(t, s, 1)
	job, err := s.CreateAdminJob(ctx, store.CreateAdminJobParams{Kind: "rerender", RequestedBy: owner.ID})
	require.NoError(t, err)

	_, err = s.AdminJobCancellationRequested(ctx, job.ID)
	assert.ErrorIs(t, err, apperr.ErrConflict)
	_, err = s.ClaimAdminJob(ctx)
	require.NoError(t, err)
	cancelled, err := s.AdminJobCancellationRequested(ctx, job.ID)
	require.NoError(t, err)
	assert.False(t, cancelled)
	_, err = s.CancelOrRequestAdminJob(ctx, job.ID)
	require.NoError(t, err)
	cancelled, err = s.AdminJobCancellationRequested(ctx, job.ID)
	require.NoError(t, err)
	assert.True(t, cancelled)
}

func TestAdminRunnerFinishLinearizesWithCancellationRequest(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	owner := mkUser(t, s, 1)
	job, err := s.CreateAdminJob(ctx, store.CreateAdminJobParams{Kind: "rerender", RequestedBy: owner.ID})
	require.NoError(t, err)
	_, err = s.ClaimAdminJob(ctx)
	require.NoError(t, err)
	_, err = s.CancelOrRequestAdminJob(ctx, job.ID)
	require.NoError(t, err)

	require.NoError(t, s.FinishAdminJob(ctx, job.ID, store.FinishAdminJobParams{
		Status: "succeeded", Result: map[string]any{"processed": 99},
	}))
	finished, err := s.GetAdminJob(ctx, job.ID)
	require.NoError(t, err)
	assert.Equal(t, "cancelled", finished.Status)
	assert.Empty(t, finished.Result)
	require.NotNil(t, finished.ErrorCode)
	assert.Equal(t, "cancelled", *finished.ErrorCode)
	require.NotNil(t, finished.ErrorSummary)
	assert.Equal(t, "任务已取消", *finished.ErrorSummary)
}

func TestAdminJob_HasRecentImportDryRunMatchesAllCriteria(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	owner := mkUser(t, s, 1)
	params := map[string]any{"dry_run": true, "repo": "acme/blog"}
	job, err := s.CreateAdminJob(ctx, store.CreateAdminJobParams{Kind: "import_giscus", Params: params, RequestedBy: owner.ID})
	require.NoError(t, err)
	_, err = s.ClaimAdminJob(ctx)
	require.NoError(t, err)
	require.NoError(t, s.FinishAdminJob(ctx, job.ID, store.FinishAdminJobParams{Status: "succeeded"}))

	ok, err := s.HasRecentImportDryRun(ctx, owner.ID, params, time.Now().Add(-time.Minute))
	require.NoError(t, err)
	assert.True(t, ok)
	for _, mismatch := range []map[string]any{
		{"dry_run": false, "repo": "acme/blog"},
		{"dry_run": true, "repo": "other/blog"},
	} {
		ok, err = s.HasRecentImportDryRun(ctx, owner.ID, mismatch, time.Now().Add(-time.Minute))
		require.NoError(t, err)
		assert.False(t, ok)
	}
	ok, err = s.HasRecentImportDryRun(ctx, owner.ID+1, params, time.Now().Add(-time.Minute))
	require.NoError(t, err)
	assert.False(t, ok)
	ok, err = s.HasRecentImportDryRun(ctx, owner.ID, params, time.Now().Add(time.Minute))
	require.NoError(t, err)
	assert.False(t, ok)
}

func TestAdminJob_ListFiltersOrdersAndPaginates(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	owner := mkUser(t, s, 1)

	first, err := s.CreateAdminJob(ctx, store.CreateAdminJobParams{Kind: "rerender", RequestedBy: owner.ID})
	require.NoError(t, err)
	_, err = s.CancelOrRequestAdminJob(ctx, first.ID)
	require.NoError(t, err)
	second, err := s.CreateAdminJob(ctx, store.CreateAdminJobParams{Kind: "import_giscus", RequestedBy: owner.ID})
	require.NoError(t, err)
	_, err = s.CancelOrRequestAdminJob(ctx, second.ID)
	require.NoError(t, err)
	third, err := s.CreateAdminJob(ctx, store.CreateAdminJobParams{Kind: "rerender", RequestedBy: owner.ID})
	require.NoError(t, err)
	_, err = s.CancelOrRequestAdminJob(ctx, third.ID)
	require.NoError(t, err)

	jobs, err := s.ListAdminJobs(ctx, 0, 10, "rerender", "cancelled")
	require.NoError(t, err)
	require.Len(t, jobs, 2)
	assert.Equal(t, []int64{third.ID, first.ID}, []int64{jobs[0].ID, jobs[1].ID})

	jobs, err = s.ListAdminJobs(ctx, third.ID, 1, "", "")
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	assert.Equal(t, second.ID, jobs[0].ID)
}

func TestAdminJob_ListUsesCreatedAtCursorOrderAcrossTransactions(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	owner := mkUser(t, s, 1)

	releaseA, doneA := holdTimestampedInsert(t, s, func(tx *store.Store) (int64, error) {
		return insertAdminJobForOrder(ctx, tx, "rerender", owner.ID)
	})
	bID, err := insertAdminJobInTransaction(ctx, s, "import_giscus", owner.ID)
	require.NoError(t, err)
	close(releaseA)
	a := <-doneA
	require.NoError(t, a.err)
	assert.Greater(t, a.id, bID, "A 在 B 提交后插入，应获得更大的 ID")

	all, err := s.ListAdminJobs(ctx, 0, 10, "", "")
	require.NoError(t, err)
	require.Len(t, all, 2)
	assert.Equal(t, []int64{bID, a.id}, []int64{all[0].ID, all[1].ID})
	assert.True(t, all[0].CreatedAt.After(all[1].CreatedAt), "B 应有较新的 created_at")

	firstPage, err := s.ListAdminJobs(ctx, 0, 1, "", "")
	require.NoError(t, err)
	require.Len(t, firstPage, 1)
	secondPage, err := s.ListAdminJobs(ctx, firstPage[0].ID, 1, "", "")
	require.NoError(t, err)
	require.Len(t, secondPage, 1)
	assert.Equal(t, []int64{bID, a.id}, []int64{firstPage[0].ID, secondPage[0].ID})

	filtered, err := s.ListAdminJobs(ctx, bID, 1, "rerender", "succeeded")
	require.NoError(t, err)
	require.Len(t, filtered, 1, "cursor lookup must not apply result filters")
	assert.Equal(t, a.id, filtered[0].ID)

	absent, err := s.ListAdminJobs(ctx, 9999, 10, "", "")
	require.NoError(t, err)
	assert.Empty(t, absent)
}

func TestAdminJob_OversizedJSONIsRejectedByConstraints(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	owner := mkUser(t, s, 1)
	tooBigParams := map[string]any{"x": string(make([]byte, 16_385))}
	_, err := s.CreateAdminJob(ctx, store.CreateAdminJobParams{Kind: "rerender", Params: tooBigParams, RequestedBy: owner.ID})
	require.Error(t, err)

	job, err := s.CreateAdminJob(ctx, store.CreateAdminJobParams{Kind: "rerender", RequestedBy: owner.ID})
	require.NoError(t, err)
	_, err = s.ClaimAdminJob(ctx)
	require.NoError(t, err)
	tooBigJSON := map[string]any{"x": string(make([]byte, 65_537))}
	assert.Error(t, s.UpdateAdminJobProgress(ctx, job.ID, tooBigJSON))
	assert.Error(t, s.FinishAdminJob(ctx, job.ID, store.FinishAdminJobParams{Status: "succeeded", Result: tooBigJSON}))
}

type heldInsertResult struct {
	id  int64
	err error
}

func holdTimestampedInsert(t *testing.T, s *store.Store, insert func(*store.Store) (int64, error)) (chan<- struct{}, <-chan heldInsertResult) {
	t.Helper()
	ready := make(chan error, 1)
	release := make(chan struct{})
	done := make(chan heldInsertResult, 1)
	go func() {
		var id int64
		err := s.Tx(context.Background(), func(tx *store.Store) error {
			var timestamp time.Time
			if err := tx.QueryRow(context.Background(), `SELECT now()`).Scan(&timestamp); err != nil {
				return err
			}
			ready <- nil
			<-release
			var err error
			id, err = insert(tx)
			return err
		})
		done <- heldInsertResult{id: id, err: err}
	}()
	require.NoError(t, <-ready)
	return release, done
}

func insertAdminJobInTransaction(ctx context.Context, s *store.Store, kind string, requestedBy int64) (int64, error) {
	var id int64
	err := s.Tx(ctx, func(tx *store.Store) error {
		var err error
		id, err = insertAdminJobForOrder(ctx, tx, kind, requestedBy)
		return err
	})
	return id, err
}

func insertAdminJobForOrder(ctx context.Context, s *store.Store, kind string, requestedBy int64) (int64, error) {
	var id int64
	err := s.QueryRow(ctx, `
		INSERT INTO admin_jobs (kind, status, requested_by)
		VALUES ($1, 'succeeded', $2)
		RETURNING id`, kind, requestedBy).Scan(&id)
	return id, err
}
