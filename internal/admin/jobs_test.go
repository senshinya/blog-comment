package admin_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/admin"
	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

func TestAdminJobEnqueueImportRequiresOwnerAndNormalizesSafeParams(t *testing.T) {
	ctx := context.Background()
	request := admin.ImportJobRequest{
		Repo: " senshinya/blog ", Categories: []string{" Memos ", "", "Memos", " Announcements "}, DryRun: true,
	}
	unauthorized := &admin.Service{}
	_, err := unauthorized.EnqueueImport(ctx, admin.Actor{UserID: 7}, request, "bad request id")
	assert.ErrorIs(t, err, apperr.ErrForbidden, "owner gate must run before validation and store access")

	st := storetest.Open(t)
	owner := serviceUser(t, st, 1000, "owner")
	actor := admin.Actor{UserID: owner.ID, Owner: true}
	withoutToken := &admin.Service{Store: st}
	_, err = withoutToken.EnqueueImport(ctx, actor, request, "req-no-token")
	assert.ErrorIs(t, err, apperr.ErrConflict)

	woke := 0
	svc := &admin.Service{Store: st, GitHubTokenAvailable: true, Wake: func() { woke++ }}
	job, err := svc.EnqueueImport(ctx, actor, request, "req-import")
	require.NoError(t, err)
	assert.Equal(t, "import_giscus", job.Kind)
	assert.Equal(t, owner.ID, job.RequestedBy)
	assert.Equal(t, "queued", job.Status)
	assert.Equal(t, "senshinya/blog", job.Params["repo"])
	assert.Equal(t, true, job.Params["dry_run"])
	assert.Equal(t, []any{"Memos", "Announcements"}, job.Params["categories"])
	assert.Equal(t, 1, woke)

	encoded, err := json.Marshal(job.Params)
	require.NoError(t, err)
	for _, forbidden := range []string{"token", "email", "body", "search", "secret-fixture"} {
		assert.NotContains(t, strings.ToLower(string(encoded)), forbidden)
	}

	audits, err := st.QueryAdminAudit(ctx, store.AdminAuditQuery{ResourceType: "job", Limit: 10})
	require.NoError(t, err)
	require.Len(t, audits, 1)
	assert.Equal(t, "job.enqueue", audits[0].Action)
	assert.Equal(t, "import_giscus", audits[0].Metadata["kind"])
	assert.Equal(t, true, audits[0].Metadata["dry_run"])
	assert.NotContains(t, audits[0].Metadata, "params")
	assert.NotContains(t, audits[0].Metadata, "repo")
}

func TestAdminJobImportValidationUsesFixedErrorsWithoutEchoingInput(t *testing.T) {
	st := storetest.Open(t)
	owner := serviceUser(t, st, 1000, "owner")
	svc := &admin.Service{Store: st, GitHubTokenAvailable: true}
	actor := admin.Actor{UserID: owner.ID, Owner: true}
	secret := "SECRET-REPO-FIXTURE"

	cases := map[string]admin.ImportJobRequest{
		"empty repo":      {Repo: "", Categories: []string{"Memos"}, DryRun: true},
		"one segment":     {Repo: secret, Categories: []string{"Memos"}, DryRun: true},
		"three segments":  {Repo: "a/b/c", Categories: []string{"Memos"}, DryRun: true},
		"invalid owner":   {Repo: "-owner/repo", Categories: []string{"Memos"}, DryRun: true},
		"double hyphen":   {Repo: "ow--ner/repo", Categories: []string{"Memos"}, DryRun: true},
		"invalid repo":    {Repo: "owner/repo?" + secret, Categories: []string{"Memos"}, DryRun: true},
		"long owner":      {Repo: strings.Repeat("a", 40) + "/repo", Categories: []string{"Memos"}, DryRun: true},
		"long repo":       {Repo: "owner/" + strings.Repeat("a", 101), Categories: []string{"Memos"}, DryRun: true},
		"no categories":   {Repo: "owner/repo", Categories: []string{" ", "\t"}, DryRun: true},
		"long category":   {Repo: "owner/repo", Categories: []string{strings.Repeat("界", 101)}, DryRun: true},
		"many categories": {Repo: "owner/repo", Categories: adminJobCategories(21), DryRun: true},
	}
	for name, request := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := svc.EnqueueImport(context.Background(), actor, request, "req-validation")
			var validation *apperr.Validation
			require.True(t, errors.As(err, &validation), "got %v", err)
			assert.NotContains(t, err.Error(), secret)
		})
	}
}

func adminJobCategories(count int) []string {
	result := make([]string, count)
	for i := range result {
		result[i] = strings.Repeat("x", i+1)
	}
	return result
}

func TestAdminJobEnqueueRerenderValidatesBatchAuditsAndWakesAfterCommit(t *testing.T) {
	ctx := context.Background()
	unauthorized := &admin.Service{}
	_, err := unauthorized.EnqueueRerender(ctx, admin.Actor{UserID: 7}, admin.RerenderJobRequest{Batch: 0}, "bad request id")
	assert.ErrorIs(t, err, apperr.ErrForbidden)

	st := storetest.Open(t)
	owner := serviceUser(t, st, 1000, "owner")
	actor := admin.Actor{UserID: owner.ID, Owner: true}
	var visibleAtWake bool
	svc := &admin.Service{Store: st, Wake: func() {
		jobs, listErr := st.ListAdminJobs(context.Background(), 0, 1, "", "")
		visibleAtWake = listErr == nil && len(jobs) == 1 && jobs[0].Status == "queued"
	}}
	for _, batch := range []int{0, -1, 10_001} {
		_, err = svc.EnqueueRerender(ctx, actor, admin.RerenderJobRequest{Batch: batch}, "req-invalid")
		var validation *apperr.Validation
		assert.ErrorAs(t, err, &validation)
	}
	job, err := svc.EnqueueRerender(ctx, actor, admin.RerenderJobRequest{Batch: 1}, "req-rerender")
	require.NoError(t, err)
	assert.True(t, visibleAtWake)
	require.NoError(t, svc.CancelJob(ctx, actor, job.ID, "req-cancel-rerender"))
	job, err = svc.EnqueueRerender(ctx, actor, admin.RerenderJobRequest{Batch: 10_000}, "req-rerender-max")
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"batch": float64(10_000)}, job.Params)
	assert.True(t, visibleAtWake)

	audits, err := st.QueryAdminAudit(ctx, store.AdminAuditQuery{ResourceType: "job", Limit: 10})
	require.NoError(t, err)
	require.Len(t, audits, 3)
	assert.Equal(t, "job.enqueue", audits[0].Action)
	assert.Equal(t, "rerender", audits[0].Metadata["kind"])
	assert.NotContains(t, audits[0].Metadata, "params")
}

func TestAdminJobFormalImportRequiresMatchingRecentSucceededDryRun(t *testing.T) {
	ctx := context.Background()
	st := storetest.Open(t)
	owner := serviceUser(t, st, 1000, "owner")
	other := serviceUser(t, st, 1001, "other")
	now := time.Now().UTC().Truncate(time.Microsecond).Add(500 * time.Nanosecond)
	svc := &admin.Service{Store: st, GitHubTokenAvailable: true, Now: func() time.Time { return now }}
	ownerActor := admin.Actor{UserID: owner.ID, Owner: true}
	request := admin.ImportJobRequest{Repo: "owner/repo", Categories: []string{"First", "Second"}, DryRun: true}

	dry, err := svc.EnqueueImport(ctx, ownerActor, request, "req-dry")
	require.NoError(t, err)
	claimed, err := st.ClaimAdminJob(ctx)
	require.NoError(t, err)
	require.Equal(t, dry.ID, claimed.ID)
	require.NoError(t, st.FinishAdminJob(ctx, dry.ID, store.FinishAdminJobParams{Status: "succeeded"}))
	require.NoError(t, st.QueryRow(ctx, `UPDATE admin_jobs SET finished_at = $2 WHERE id = $1 RETURNING id`, dry.ID, now.Add(-30*time.Minute)).Scan(new(int64)))

	formal := request
	formal.DryRun = false
	created, err := svc.EnqueueImport(ctx, ownerActor, formal, "req-formal")
	require.NoError(t, err, "the 30-minute boundary is inclusive")
	assert.Equal(t, false, created.Params["dry_run"])
	require.NoError(t, svc.CancelJob(ctx, ownerActor, created.ID, "req-cancel-formal"))

	for name, mutate := range map[string]func(*admin.ImportJobRequest, *admin.Actor){
		"different repo":           func(r *admin.ImportJobRequest, _ *admin.Actor) { r.Repo = "owner/other" },
		"different category order": func(r *admin.ImportJobRequest, _ *admin.Actor) { r.Categories = []string{"Second", "First"} },
		"different actor":          func(_ *admin.ImportJobRequest, a *admin.Actor) { *a = admin.Actor{UserID: other.ID, Owner: true} },
	} {
		t.Run(name, func(t *testing.T) {
			r := formal
			a := ownerActor
			mutate(&r, &a)
			_, enqueueErr := svc.EnqueueImport(ctx, a, r, "req-mismatch")
			assert.ErrorIs(t, enqueueErr, apperr.ErrConflict)
		})
	}

	// PostgreSQL timestamps have microsecond precision, so cross the boundary by
	// one full microsecond instead of relying on sub-microsecond clock precision.
	require.NoError(t, st.QueryRow(ctx, `UPDATE admin_jobs SET finished_at = $2 WHERE id = $1 RETURNING id`, dry.ID, now.Add(-30*time.Minute-time.Microsecond)).Scan(new(int64)))
	_, err = svc.EnqueueImport(ctx, ownerActor, formal, "req-stale")
	assert.ErrorIs(t, err, apperr.ErrConflict)
	require.NoError(t, st.QueryRow(ctx, `UPDATE admin_jobs SET finished_at = $2, status = 'failed' WHERE id = $1 RETURNING id`, dry.ID, now).Scan(new(int64)))
	_, err = svc.EnqueueImport(ctx, ownerActor, formal, "req-failed-dry")
	assert.ErrorIs(t, err, apperr.ErrConflict)
}

func TestAdminJobConcurrentEnqueueCreatesAndAuditsExactlyOne(t *testing.T) {
	st := storetest.Open(t)
	owner := serviceUser(t, st, 1000, "owner")
	svc := &admin.Service{Store: st}
	actor := admin.Actor{UserID: owner.ID, Owner: true}
	start := make(chan struct{})
	errs := make(chan error, 20)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, err := svc.EnqueueRerender(context.Background(), actor, admin.RerenderJobRequest{Batch: 500}, fmt.Sprintf("req-%d", i))
			errs <- err
		}(i)
	}
	close(start)
	wg.Wait()
	close(errs)
	succeeded, conflicted := 0, 0
	for err := range errs {
		switch {
		case err == nil:
			succeeded++
		case errors.Is(err, apperr.ErrConflict):
			conflicted++
		default:
			t.Fatalf("unexpected enqueue error: %v", err)
		}
	}
	assert.Equal(t, 1, succeeded)
	assert.Equal(t, 19, conflicted)
	audits, err := st.QueryAdminAudit(context.Background(), store.AdminAuditQuery{ResourceType: "job", Limit: 100})
	require.NoError(t, err)
	assert.Len(t, audits, 1)
}

func TestAdminJobCancelHandlesQueuedRunningAndRejectsTerminalOrMissing(t *testing.T) {
	ctx := context.Background()
	unauthorized := &admin.Service{}
	assert.ErrorIs(t, unauthorized.CancelJob(ctx, admin.Actor{UserID: 7}, -1, "bad request id"), apperr.ErrForbidden)

	st := storetest.Open(t)
	owner := serviceUser(t, st, 1000, "owner")
	actor := admin.Actor{UserID: owner.ID, Owner: true}
	wakes := 0
	svc := &admin.Service{Store: st, Wake: func() { wakes++ }}
	assert.Error(t, svc.CancelJob(ctx, actor, -1, "req-invalid"))
	assert.Error(t, svc.CancelJob(ctx, actor, 1, "bad request id"))

	queued, err := svc.EnqueueRerender(ctx, actor, admin.RerenderJobRequest{Batch: 500}, "req-queued")
	require.NoError(t, err)
	require.NoError(t, svc.CancelJob(ctx, actor, queued.ID, "req-cancel-queued"))
	got, err := st.GetAdminJob(ctx, queued.ID)
	require.NoError(t, err)
	assert.Equal(t, "cancelled", got.Status)
	assert.NotNil(t, got.FinishedAt)
	assert.Nil(t, got.CancelRequestedAt)

	running, err := svc.EnqueueRerender(ctx, actor, admin.RerenderJobRequest{Batch: 500}, "req-running")
	require.NoError(t, err)
	_, err = st.ClaimAdminJob(ctx)
	require.NoError(t, err)
	require.NoError(t, svc.CancelJob(ctx, actor, running.ID, "req-cancel-running"))
	got, err = st.GetAdminJob(ctx, running.ID)
	require.NoError(t, err)
	assert.Equal(t, "running", got.Status)
	assert.NotNil(t, got.CancelRequestedAt)
	assert.Nil(t, got.FinishedAt)
	require.NoError(t, st.FinishAdminJob(ctx, running.ID, store.FinishAdminJobParams{Status: "cancelled"}))
	assert.ErrorIs(t, svc.CancelJob(ctx, actor, running.ID, "req-cancel-terminal"), apperr.ErrConflict)
	assert.ErrorIs(t, svc.CancelJob(ctx, actor, 999999, "req-cancel-missing"), apperr.ErrNotFound)
	assert.Equal(t, 2, wakes, "cancel does not wake the runner")

	audits, err := st.QueryAdminAudit(ctx, store.AdminAuditQuery{Action: "job.cancel", Limit: 10})
	require.NoError(t, err)
	require.Len(t, audits, 2)
	assert.Equal(t, "running", audits[0].Metadata["previous_state"])
	assert.Equal(t, "queued", audits[1].Metadata["previous_state"])
	for _, audit := range audits {
		assert.NotContains(t, audit.Metadata, "params")
		assert.NotContains(t, audit.Metadata, "batch")
	}
}

func TestAdminJobRetryAllowsOnlyNonSuccessTerminalAndCopiesSafeParams(t *testing.T) {
	ctx := context.Background()
	unauthorized := &admin.Service{}
	_, err := unauthorized.RetryJob(ctx, admin.Actor{UserID: 7}, -1, "bad request id")
	assert.ErrorIs(t, err, apperr.ErrForbidden)

	st := storetest.Open(t)
	originalActor := serviceUser(t, st, 1000, "owner")
	retryActor := serviceUser(t, st, 1001, "current-owner")
	svc := &admin.Service{Store: st}
	actor := admin.Actor{UserID: retryActor.ID, Owner: true}
	secret := "RETRY-SECRET-TOKEN recipient@example.com private-body search-fixture"
	old, err := st.CreateAdminJob(ctx, store.CreateAdminJobParams{
		Kind: "import_giscus", RequestedBy: originalActor.ID,
		Params: map[string]any{
			"repo": "owner/repo", "categories": []string{"Memos"}, "dry_run": false,
			"token": secret, "email": secret, "body": secret, "search": secret,
		},
	})
	require.NoError(t, err)
	_, err = st.ClaimAdminJob(ctx)
	require.NoError(t, err)
	require.NoError(t, st.FinishAdminJob(ctx, old.ID, store.FinishAdminJobParams{Status: "failed"}))

	wakes := 0
	svc.Wake = func() { wakes++ }
	_, err = svc.RetryJob(ctx, actor, old.ID, "req-retry-no-token")
	assert.ErrorIs(t, err, apperr.ErrConflict)
	assert.Equal(t, 0, wakes)
	svc.GitHubTokenAvailable = true
	retried, err := svc.RetryJob(ctx, actor, old.ID, "req-retry-failed")
	require.NoError(t, err, "retry does not repeat the formal-import dry-run gate")
	assert.Equal(t, retryActor.ID, retried.RequestedBy)
	assert.Equal(t, old.ID, *retried.RetryOf)
	assert.Equal(t, "import_giscus", retried.Kind)
	assert.Equal(t, map[string]any{"repo": "owner/repo", "categories": []any{"Memos"}, "dry_run": false}, retried.Params)
	encoded, err := json.Marshal(retried.Params)
	require.NoError(t, err)
	assert.NotContains(t, string(encoded), secret)
	assert.Equal(t, 1, wakes)
	require.NoError(t, svc.CancelJob(ctx, actor, retried.ID, "req-cancel-retry"))

	for _, status := range []string{"cancelled", "interrupted"} {
		job := terminalRerenderJob(t, st, originalActor.ID, status)
		created, retryErr := svc.RetryJob(ctx, actor, job.ID, "req-retry-"+status)
		require.NoError(t, retryErr, status)
		assert.Equal(t, job.ID, *created.RetryOf)
		require.NoError(t, svc.CancelJob(ctx, actor, created.ID, "req-cancel-"+status))
	}
	assert.Equal(t, 3, wakes)

	for _, status := range []string{"succeeded", "queued", "running"} {
		job := jobInState(t, st, originalActor.ID, status)
		_, retryErr := svc.RetryJob(ctx, actor, job.ID, "req-reject-"+status)
		assert.ErrorIs(t, retryErr, apperr.ErrConflict, status)
		switch status {
		case "queued":
			_, err = st.CancelOrRequestAdminJob(ctx, job.ID)
			require.NoError(t, err)
		case "running":
			require.NoError(t, st.FinishAdminJob(ctx, job.ID, store.FinishAdminJobParams{Status: "failed"}))
		}
	}
	_, err = svc.RetryJob(ctx, actor, 999999, "req-retry-missing")
	assert.ErrorIs(t, err, apperr.ErrNotFound)

	audits, err := st.QueryAdminAudit(ctx, store.AdminAuditQuery{Action: "job.retry", Limit: 10})
	require.NoError(t, err)
	require.Len(t, audits, 3)
	for _, audit := range audits {
		assert.Equal(t, "succeeded", audit.Outcome)
		assert.NotContains(t, audit.Metadata, "params")
		assert.NotContains(t, audit.Metadata, "token")
	}
}

func terminalRerenderJob(t *testing.T, st *store.Store, requestedBy int64, status string) *store.AdminJob {
	t.Helper()
	job := jobInState(t, st, requestedBy, "running")
	if status == "interrupted" {
		count, err := st.InterruptRunningAdminJobs(context.Background())
		require.NoError(t, err)
		require.EqualValues(t, 1, count)
		return job
	}
	require.NoError(t, st.FinishAdminJob(context.Background(), job.ID, store.FinishAdminJobParams{Status: status}))
	return job
}

func jobInState(t *testing.T, st *store.Store, requestedBy int64, status string) *store.AdminJob {
	t.Helper()
	job, err := st.CreateAdminJob(context.Background(), store.CreateAdminJobParams{
		Kind: "rerender", Params: map[string]any{"batch": 500}, RequestedBy: requestedBy,
	})
	require.NoError(t, err)
	if status == "queued" {
		return job
	}
	_, err = st.ClaimAdminJob(context.Background())
	require.NoError(t, err)
	if status == "running" {
		return job
	}
	require.NoError(t, st.FinishAdminJob(context.Background(), job.ID, store.FinishAdminJobParams{Status: status}))
	return job
}

func TestAdminJobGetReturnsFailClosedDeepCopiedView(t *testing.T) {
	ctx := context.Background()
	unauthorized := &admin.Service{}
	_, err := unauthorized.GetJob(ctx, admin.Actor{UserID: 7}, -1)
	assert.ErrorIs(t, err, apperr.ErrForbidden)

	st := storetest.Open(t)
	owner := serviceUser(t, st, 1000, "owner")
	actor := admin.Actor{UserID: owner.ID, Owner: true}
	secret := "VIEW-SECRET-TOKEN recipient@example.com private-body search-fixture"
	job, err := st.CreateAdminJob(ctx, store.CreateAdminJobParams{
		Kind: "import_giscus", RequestedBy: owner.ID,
		Params: map[string]any{
			"repo": "owner/repo", "categories": []string{"Memos"}, "dry_run": true,
			"token": secret, "email": secret, "body": secret, "search": secret,
		},
	})
	require.NoError(t, err)
	_, err = st.ClaimAdminJob(ctx)
	require.NoError(t, err)
	require.NoError(t, st.UpdateAdminJobProgress(ctx, job.ID, map[string]any{
		"omitted": 2, "processed": 7, "token": secret, "email": secret, "body": secret, "search": secret,
		"final": map[string]any{"phase": "summary", "outcome": "completed", "token": secret},
	}))
	errorCode, errorSummary := "github_unavailable", secret
	require.NoError(t, st.FinishAdminJob(ctx, job.ID, store.FinishAdminJobParams{
		Status: "failed", ErrorCode: &errorCode, ErrorSummary: &errorSummary,
		Result: map[string]any{"comments_new": 3, "updated": 4, "token": secret, "email": secret, "body": secret, "search": secret},
	}))

	svc := &admin.Service{Store: st}
	assert.Error(t, func() error { _, getErr := svc.GetJob(ctx, actor, -1); return getErr }())
	_, err = svc.GetJob(ctx, actor, 999999)
	assert.ErrorIs(t, err, apperr.ErrNotFound)
	view, err := svc.GetJob(ctx, actor, job.ID)
	require.NoError(t, err)
	assert.Equal(t, job.ID, view.ID)
	assert.Equal(t, "import_giscus", view.Kind)
	assert.Equal(t, "failed", view.Status)
	assert.Equal(t, "owner/repo", view.Params["repo"])
	assert.Equal(t, []string{"Memos"}, view.Params["categories"])
	assert.EqualValues(t, 2, view.Progress["omitted"])
	assert.EqualValues(t, 3, view.Result["comments_new"])
	require.NotNil(t, view.ErrorCode)
	assert.Equal(t, "github_unavailable", *view.ErrorCode)
	require.NotNil(t, view.ErrorSummary)
	assert.Equal(t, "GitHub 服务暂时不可用", *view.ErrorSummary)

	encoded, err := json.Marshal(view)
	require.NoError(t, err)
	for _, forbidden := range []string{secret, "token", "email", "body", "search"} {
		assert.NotContains(t, strings.ToLower(string(encoded)), strings.ToLower(forbidden))
	}
	view.Params["repo"] = "mutated/private"
	view.Progress["omitted"] = 999
	again, err := svc.GetJob(ctx, actor, job.ID)
	require.NoError(t, err)
	assert.Equal(t, "owner/repo", again.Params["repo"])
	assert.EqualValues(t, 2, again.Progress["omitted"])
}

func TestAdminJobQueryValidatesFiltersCapsAndUsesStableCursor(t *testing.T) {
	ctx := context.Background()
	st := storetest.Open(t)
	owner := serviceUser(t, st, 1000, "owner")
	svc := &admin.Service{Store: st}
	actor := admin.Actor{UserID: owner.ID, Owner: true}

	_, err := svc.QueryJobs(ctx, admin.Actor{UserID: owner.ID}, admin.JobQuery{BeforeID: -1, Kind: "bad", Status: "bad"})
	assert.ErrorIs(t, err, apperr.ErrForbidden)
	for name, query := range map[string]admin.JobQuery{
		"negative cursor": {BeforeID: -1},
		"negative limit":  {Limit: -1},
		"invalid kind":    {Kind: "all"},
		"invalid status":  {Status: "terminal"},
	} {
		t.Run(name, func(t *testing.T) {
			_, queryErr := svc.QueryJobs(ctx, actor, query)
			var validation *apperr.Validation
			assert.ErrorAs(t, queryErr, &validation)
		})
	}

	for i := 0; i < 101; i++ {
		job, createErr := st.CreateAdminJob(ctx, store.CreateAdminJobParams{
			Kind: "rerender", Params: map[string]any{"batch": 500, "token": "QUERY-SECRET"}, RequestedBy: owner.ID,
		})
		require.NoError(t, createErr)
		_, cancelErr := st.CancelOrRequestAdminJob(ctx, job.ID)
		require.NoError(t, cancelErr)
	}
	page, err := svc.QueryJobs(ctx, actor, admin.JobQuery{Kind: "rerender", Status: "cancelled"})
	require.NoError(t, err)
	require.Len(t, page.Items, 50)
	assert.NotZero(t, page.NextBeforeID)
	assert.NotContains(t, string(mustJSON(t, page)), "QUERY-SECRET")

	capped, err := svc.QueryJobs(ctx, actor, admin.JobQuery{Kind: "rerender", Status: "cancelled", Limit: 1000})
	require.NoError(t, err)
	require.Len(t, capped.Items, 100)
	assert.NotZero(t, capped.NextBeforeID)
	last, err := svc.QueryJobs(ctx, actor, admin.JobQuery{
		Kind: "rerender", Status: "cancelled", Limit: 100, BeforeID: capped.NextBeforeID,
	})
	require.NoError(t, err)
	require.Len(t, last.Items, 1)
	assert.Zero(t, last.NextBeforeID)

	empty, err := svc.QueryJobs(ctx, actor, admin.JobQuery{Kind: "import_giscus", Status: "queued"})
	require.NoError(t, err)
	assert.NotNil(t, empty.Items)
	assert.Equal(t, `{"items":[]}`, string(mustJSON(t, empty)))
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	encoded, err := json.Marshal(value)
	require.NoError(t, err)
	return encoded
}

func TestAdminJobAuditAndCommitFailuresRollBackWithoutWake(t *testing.T) {
	ctx := context.Background()
	st := storetest.Open(t)
	owner := serviceUser(t, st, 1000, "owner")
	actor := admin.Actor{UserID: owner.ID, Owner: true}
	wakes := 0
	svc := &admin.Service{Store: st, Wake: func() { wakes++ }}

	removeAuditFailure := installAdminJobAuditFailure(t, "req-audit-fail")
	_, err := svc.EnqueueRerender(ctx, actor, admin.RerenderJobRequest{Batch: 500}, "req-audit-fail")
	require.Error(t, err)
	assert.Equal(t, 0, wakes)
	jobs, err := st.ListAdminJobs(ctx, 0, 10, "", "")
	require.NoError(t, err)
	assert.Empty(t, jobs, "job insert must roll back with its audit")
	audits, err := st.QueryAdminAudit(ctx, store.AdminAuditQuery{ResourceType: "job", Limit: 10})
	require.NoError(t, err)
	assert.Empty(t, audits)
	removeAuditFailure()

	removeCommitFailure := installAdminJobCommitFailure(t)
	_, err = svc.EnqueueRerender(ctx, actor, admin.RerenderJobRequest{Batch: 500}, "req-commit-fail")
	require.Error(t, err)
	assert.Equal(t, 0, wakes, "deferred commit failure must happen before wake")
	jobs, err = st.ListAdminJobs(ctx, 0, 10, "", "")
	require.NoError(t, err)
	assert.Empty(t, jobs)
	audits, err = st.QueryAdminAudit(ctx, store.AdminAuditQuery{ResourceType: "job", Limit: 10})
	require.NoError(t, err)
	assert.Empty(t, audits)
	removeCommitFailure()
}

func TestAdminJobCancelAndRetryAuditFailuresRollBackMutations(t *testing.T) {
	ctx := context.Background()
	st := storetest.Open(t)
	owner := serviceUser(t, st, 1000, "owner")
	actor := admin.Actor{UserID: owner.ID, Owner: true}
	svc := &admin.Service{Store: st}

	queued, err := st.CreateAdminJob(ctx, store.CreateAdminJobParams{
		Kind: "rerender", Params: map[string]any{"batch": 500}, RequestedBy: owner.ID,
	})
	require.NoError(t, err)
	removeCancelAuditFailure := installAdminJobAuditFailure(t, "req-cancel-audit-fail")
	err = svc.CancelJob(ctx, actor, queued.ID, "req-cancel-audit-fail")
	require.Error(t, err)
	stored, err := st.GetAdminJob(ctx, queued.ID)
	require.NoError(t, err)
	assert.Equal(t, "queued", stored.Status)
	assert.Nil(t, stored.FinishedAt)
	removeCancelAuditFailure()
	_, err = st.CancelOrRequestAdminJob(ctx, queued.ID)
	require.NoError(t, err)

	failed := terminalRerenderJob(t, st, owner.ID, "failed")
	wakes := 0
	svc.Wake = func() { wakes++ }
	removeRetryAuditFailure := installAdminJobAuditFailure(t, "req-retry-audit-fail")
	_, err = svc.RetryJob(ctx, actor, failed.ID, "req-retry-audit-fail")
	require.Error(t, err)
	assert.Equal(t, 0, wakes)
	jobs, err := st.ListAdminJobs(ctx, 0, 10, "", "")
	require.NoError(t, err)
	require.Len(t, jobs, 2, "retry insert must roll back with its audit")
	assert.Equal(t, failed.ID, jobs[0].ID)
	removeRetryAuditFailure()
}

func installAdminJobAuditFailure(t *testing.T, requestID string) func() {
	t.Helper()
	conn := openAdminJobTestConnection(t)
	_, err := conn.Exec(context.Background(), fmt.Sprintf(`
		DROP TRIGGER IF EXISTS test_admin_job_audit_failure_trigger ON admin_audit_logs;
		DROP FUNCTION IF EXISTS test_admin_job_audit_failure();
		CREATE OR REPLACE FUNCTION test_admin_job_audit_failure() RETURNS trigger LANGUAGE plpgsql AS $fn$
		BEGIN
			IF NEW.request_id = %s THEN
				RAISE EXCEPTION 'sentinel audit failure';
			END IF;
			RETURN NEW;
		END
		$fn$;
		CREATE TRIGGER test_admin_job_audit_failure_trigger
		BEFORE INSERT ON admin_audit_logs
		FOR EACH ROW EXECUTE FUNCTION test_admin_job_audit_failure();`, quotePostgresLiteral(requestID)))
	require.NoError(t, err)
	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			_, cleanupErr := conn.Exec(context.Background(), `
				DROP TRIGGER IF EXISTS test_admin_job_audit_failure_trigger ON admin_audit_logs;
				DROP FUNCTION IF EXISTS test_admin_job_audit_failure();`)
			assert.NoError(t, cleanupErr)
		})
	}
	t.Cleanup(cleanup)
	return cleanup
}

func installAdminJobCommitFailure(t *testing.T) func() {
	t.Helper()
	conn := openAdminJobTestConnection(t)
	_, err := conn.Exec(context.Background(), `
		DROP TRIGGER IF EXISTS test_admin_job_commit_failure_trigger ON admin_jobs;
		DROP FUNCTION IF EXISTS test_admin_job_commit_failure();
		CREATE OR REPLACE FUNCTION test_admin_job_commit_failure() RETURNS trigger LANGUAGE plpgsql AS $fn$
		BEGIN
			RAISE EXCEPTION 'sentinel commit failure';
		END
		$fn$;
		CREATE CONSTRAINT TRIGGER test_admin_job_commit_failure_trigger
		AFTER INSERT ON admin_jobs
		DEFERRABLE INITIALLY DEFERRED
		FOR EACH ROW EXECUTE FUNCTION test_admin_job_commit_failure();`)
	require.NoError(t, err)
	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			_, cleanupErr := conn.Exec(context.Background(), `
				DROP TRIGGER IF EXISTS test_admin_job_commit_failure_trigger ON admin_jobs;
				DROP FUNCTION IF EXISTS test_admin_job_commit_failure();`)
			assert.NoError(t, cleanupErr)
		})
	}
	t.Cleanup(cleanup)
	return cleanup
}

func openAdminJobTestConnection(t *testing.T) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), os.Getenv("TEST_DATABASE_URL"))
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, conn.Close(context.Background())) })
	return conn
}

func quotePostgresLiteral(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}
