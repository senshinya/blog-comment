package store_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

type adminOutboxFixture struct {
	ToEmail       string
	Subject       string
	Kind          string
	Status        string
	Attempts      int
	NextAttemptAt time.Time
	LastError     *string
	CreatedAt     time.Time
	SentAt        *time.Time
}

func insertAdminOutboxFixture(t *testing.T, st *store.Store, f adminOutboxFixture) int64 {
	t.Helper()
	if f.Subject == "" {
		f.Subject = "safe subject"
	}
	if f.Kind == "" {
		f.Kind = "reply"
	}
	if f.Status == "" {
		f.Status = "pending"
	}
	if f.NextAttemptAt.IsZero() {
		f.NextAttemptAt = f.CreatedAt
	}
	var id int64
	err := st.QueryRow(context.Background(), `
		INSERT INTO email_outbox (
			to_email, subject, body_text, body_html, kind, status, attempts,
			next_attempt_at, last_error, headers, created_at, sent_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		RETURNING id`,
		f.ToEmail, f.Subject, "private body text", "<p>private body html</p>", f.Kind, f.Status, f.Attempts,
		f.NextAttemptAt, f.LastError, map[string]string{"Authorization": "secret header"}, f.CreatedAt, f.SentAt,
	).Scan(&id)
	require.NoError(t, err)
	return id
}

func TestAdminOutboxQuerySearchesFiltersPaginatesAndProjectsSafely(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	base := time.Date(2026, 8, 22, 1, 2, 3, 0, time.UTC)
	raw := "535 Authentication failed for hidden@example.com\r\npassword=secret dsn=postgres://user:pass@db/private SMTP text"

	exactID := insertAdminOutboxFixture(t, st, adminOutboxFixture{
		ToEmail: "Recipient@Example.com", Kind: "reply", Status: "pending", CreatedAt: base,
	})
	partialID := insertAdminOutboxFixture(t, st, adminOutboxFixture{
		ToEmail: "prefix-recipient@example.com", Kind: "owner_new_comment", Status: "dead",
		Attempts: 5, LastError: &raw, CreatedAt: base.Add(time.Minute),
	})
	shortID := insertAdminOutboxFixture(t, st, adminOutboxFixture{
		ToEmail: "A@B", Kind: "reply", Status: "sent", CreatedAt: base.Add(2 * time.Minute), SentAt: timePtr(base.Add(3 * time.Minute)),
	})

	rows, err := st.QueryAdminOutbox(ctx, store.AdminOutboxQuery{Search: "recipient@example.COM", Limit: 10})
	require.NoError(t, err)
	require.Len(t, rows, 1, "complete email search must be exact and case insensitive")
	assert.Equal(t, exactID, rows[0].ID)
	assert.Equal(t, "Recipient@Example.com", rows[0].ToEmail, "stored recipient casing is preserved")

	rows, err = st.QueryAdminOutbox(ctx, store.AdminOutboxQuery{Search: "RECIPIENT@", Limit: 10})
	require.NoError(t, err)
	require.Len(t, rows, 2, "ordinary fragments use case-insensitive partial matching")
	assert.Equal(t, []int64{partialID, exactID}, []int64{rows[0].ID, rows[1].ID})

	rows, err = st.QueryAdminOutbox(ctx, store.AdminOutboxQuery{Search: "a@b", Limit: 10})
	require.NoError(t, err)
	require.Len(t, rows, 1, "syntactically complete short emails still use exact matching")
	assert.Equal(t, shortID, rows[0].ID)

	rows, err = st.QueryAdminOutbox(ctx, store.AdminOutboxQuery{
		Status: "dead", Kind: "owner_new_comment", CreatedAfter: timePtr(base.Add(time.Minute)),
		CreatedBefore: timePtr(base.Add(time.Minute)), Limit: 10,
	})
	require.NoError(t, err)
	require.Len(t, rows, 1, "created_at boundaries are inclusive")
	assert.Equal(t, partialID, rows[0].ID)
	assert.Equal(t, 5, rows[0].Attempts)
	assert.Equal(t, raw, derefString(rows[0].RawLastError))

	encoded, err := json.Marshal(rows)
	require.NoError(t, err)
	for _, secret := range []string{"private body text", "private body html", "secret header", raw, "RawLastError", "raw_last_error"} {
		assert.NotContains(t, string(encoded), secret)
	}

	first, err := st.QueryAdminOutbox(ctx, store.AdminOutboxQuery{Limit: 2})
	require.NoError(t, err)
	require.Len(t, first, 2)
	assert.Equal(t, []int64{shortID, partialID}, []int64{first[0].ID, first[1].ID})
	last, err := st.QueryAdminOutbox(ctx, store.AdminOutboxQuery{BeforeID: partialID, Limit: 2})
	require.NoError(t, err)
	require.Len(t, last, 1)
	assert.Equal(t, exactID, last[0].ID)
}

func TestAdminOutboxQueryTreatsSQLWildcardsAsLiteralCharacters(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	now := time.Date(2026, 8, 22, 2, 0, 0, 0, time.UTC)
	percentID := insertAdminOutboxFixture(t, st, adminOutboxFixture{ToEmail: "literal%marker@example.com", CreatedAt: now})
	underscoreID := insertAdminOutboxFixture(t, st, adminOutboxFixture{ToEmail: "literal_marker@example.com", CreatedAt: now.Add(time.Second)})
	backslashID := insertAdminOutboxFixture(t, st, adminOutboxFixture{ToEmail: `literal\\marker@example.com`, CreatedAt: now.Add(2 * time.Second)})
	insertAdminOutboxFixture(t, st, adminOutboxFixture{ToEmail: "ordinary@example.com", CreatedAt: now.Add(3 * time.Second)})

	for _, tc := range []struct {
		search string
		id     int64
	}{
		{search: "%", id: percentID},
		{search: "_", id: underscoreID},
		{search: `\\`, id: backslashID},
	} {
		rows, err := st.QueryAdminOutbox(ctx, store.AdminOutboxQuery{Search: tc.search, Limit: 10})
		require.NoError(t, err, tc.search)
		require.Len(t, rows, 1, tc.search)
		assert.Equal(t, tc.id, rows[0].ID)
	}
}

func timePtr(value time.Time) *time.Time { return &value }

func derefString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func TestAdminCommentQueryFiltersOrdersAndProjectsSafeFields(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	alice := overviewUser(t, st, 10, "AliceNeedle")
	bob := overviewUser(t, st, 11, "bob")
	page, err := st.UpsertPage(ctx, "/needle-page", "Needle title")
	require.NoError(t, err)
	otherPage, err := st.UpsertPage(ctx, "/other", "Other")
	require.NoError(t, err)

	first, err := st.InsertComment(ctx, store.InsertCommentParams{
		PageID: page.ID, UserID: alice.ID, BodyMD: "body needle", BodyHTML: `<script>body-html-secret</script>`,
	})
	require.NoError(t, err)
	second, err := st.InsertComment(ctx, store.InsertCommentParams{
		PageID: page.ID, ParentID: &first.ID, UserID: bob.ID, Depth: 1,
		BodyMD: "literal 100%_match", BodyHTML: "body-html-secret-two",
	})
	require.NoError(t, err)
	third, err := st.InsertComment(ctx, store.InsertCommentParams{
		PageID: otherPage.ID, UserID: bob.ID, BodyMD: "ordinary", BodyHTML: "body-html-secret-three",
	})
	require.NoError(t, err)
	require.NoError(t, st.SoftDeleteComment(ctx, third.ID))

	for name, tc := range map[string]struct {
		query store.AdminCommentQuery
		ids   []int64
	}{
		"body substring":  {query: store.AdminCommentQuery{Search: "Dy NeEd", State: "live", Limit: 10}, ids: []int64{first.ID}},
		"login substring": {query: store.AdminCommentQuery{Search: "ICENE", State: "live", Limit: 10}, ids: []int64{first.ID}},
		"page substring":  {query: store.AdminCommentQuery{Search: "DLE-PA", State: "live", Limit: 10}, ids: []int64{second.ID, first.ID}},
	} {
		t.Run(name, func(t *testing.T) {
			rows, queryErr := st.QueryAdminComments(ctx, tc.query)
			require.NoError(t, queryErr)
			actual := make([]int64, len(rows))
			for i := range rows {
				actual[i] = rows[i].ID
			}
			assert.Equal(t, tc.ids, actual)
		})
	}

	rows, err := st.QueryAdminComments(ctx, store.AdminCommentQuery{PageKey: "/needle-page", State: "live", Limit: 10})
	require.NoError(t, err)
	require.Len(t, rows, 2)
	assert.Equal(t, []int64{second.ID, first.ID}, []int64{rows[0].ID, rows[1].ID})
	assert.Equal(t, first.ID, *rows[0].ParentID)
	assert.Equal(t, "literal 100%_match", rows[0].BodyMD)
	assert.Equal(t, "/needle-page", rows[0].PageKey)
	assert.Equal(t, "Needle title", rows[0].PageTitle)
	assert.Equal(t, "bob", rows[0].AuthorLogin)
	assert.Equal(t, bob.GitHubID, rows[0].AuthorGitHubID)

	encoded, err := json.Marshal(rows)
	require.NoError(t, err)
	assert.NotContains(t, string(encoded), "body-html-secret")
	assert.NotContains(t, string(encoded), "email")

	deleted, err := st.QueryAdminComments(ctx, store.AdminCommentQuery{State: "deleted", Limit: 10})
	require.NoError(t, err)
	require.Len(t, deleted, 1)
	assert.Equal(t, third.ID, deleted[0].ID)

	before, err := st.QueryAdminComments(ctx, store.AdminCommentQuery{State: "live", BeforeID: second.ID, Limit: 1})
	require.NoError(t, err)
	require.Len(t, before, 1)
	assert.Equal(t, first.ID, before[0].ID)
}

func TestAdminCommentQueryTimeBoundariesPaginationAndParentContext(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	parentAuthor := overviewUser(t, st, 1201, "parent-author")
	childAuthor := overviewUser(t, st, 1202, "child-author")
	page, err := st.UpsertPage(ctx, "/context", "Context")
	require.NoError(t, err)
	parentAt := time.Date(2026, 8, 22, 9, 30, 0, 0, time.FixedZone("UTC+09", 9*60*60))
	childAt := parentAt.Add(time.Hour)
	outsideAt := childAt.Add(time.Second)
	parent, err := st.InsertComment(ctx, store.InsertCommentParams{
		PageID: page.ID, UserID: parentAuthor.ID, BodyMD: "parent plain text", BodyHTML: "<p>parent-html-secret</p>", CreatedAt: &parentAt,
	})
	require.NoError(t, err)
	child, err := st.InsertComment(ctx, store.InsertCommentParams{
		PageID: page.ID, ParentID: &parent.ID, UserID: childAuthor.ID, Depth: 1,
		BodyMD: "child plain text", BodyHTML: "<p>child-html-secret</p>", CreatedAt: &childAt,
	})
	require.NoError(t, err)
	_, err = st.InsertComment(ctx, store.InsertCommentParams{
		PageID: page.ID, UserID: childAuthor.ID, BodyMD: "outside", BodyHTML: "outside-html-secret", CreatedAt: &outsideAt,
	})
	require.NoError(t, err)
	require.NoError(t, st.SoftDeleteComment(ctx, parent.ID))

	boundaryInUTC := childAt.In(time.UTC)
	rows, err := st.QueryAdminComments(ctx, store.AdminCommentQuery{
		CreatedAfter: &boundaryInUTC, CreatedBefore: &boundaryInUTC, Limit: 10,
	})
	require.NoError(t, err)
	require.Len(t, rows, 1, "created_at boundaries must be inclusive across time zones")
	assert.Equal(t, child.ID, rows[0].ID)
	require.NotNil(t, rows[0].Parent)
	assert.Equal(t, parent.ID, rows[0].Parent.ID)
	assert.Equal(t, "parent plain text", rows[0].Parent.BodyMD)
	assert.Equal(t, "parent-author", rows[0].Parent.AuthorLogin)
	assert.Equal(t, "parent-author", rows[0].Parent.AuthorName)
	assert.True(t, rows[0].Parent.CreatedAt.Equal(parentAt))
	require.NotNil(t, rows[0].Parent.DeletedAt, "soft-deleted parent state must be explicit")

	encoded, err := json.Marshal(rows)
	require.NoError(t, err)
	for _, secret := range []string{"parent-html-secret", "child-html-secret", "outside-html-secret", "email"} {
		assert.NotContains(t, string(encoded), secret)
	}

	windowStart := parentAt.In(time.UTC)
	windowEnd := childAt.In(time.UTC)
	first, err := st.QueryAdminComments(ctx, store.AdminCommentQuery{CreatedAfter: &windowStart, CreatedBefore: &windowEnd, Limit: 1})
	require.NoError(t, err)
	require.Len(t, first, 1)
	assert.Equal(t, child.ID, first[0].ID)
	second, err := st.QueryAdminComments(ctx, store.AdminCommentQuery{CreatedAfter: &windowStart, CreatedBefore: &windowEnd, BeforeID: child.ID, Limit: 1})
	require.NoError(t, err)
	require.Len(t, second, 1)
	assert.Equal(t, parent.ID, second[0].ID)
	assert.Nil(t, second[0].Parent)
}

func TestAdminCommentQueryTreatsSQLWildcardsAsLiteralCharacters(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	user := overviewUser(t, st, 12, "wildcard-user")
	page, err := st.UpsertPage(ctx, "/wildcard", "Wildcard")
	require.NoError(t, err)
	literal, err := st.InsertComment(ctx, store.InsertCommentParams{PageID: page.ID, UserID: user.ID, BodyMD: "literal %_ token", BodyHTML: "x"})
	require.NoError(t, err)
	_, err = st.InsertComment(ctx, store.InsertCommentParams{PageID: page.ID, UserID: user.ID, BodyMD: "literal ab token", BodyHTML: "x"})
	require.NoError(t, err)

	rows, err := st.QueryAdminComments(ctx, store.AdminCommentQuery{Search: "%_", Limit: 10})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, literal.ID, rows[0].ID)

	backslash, err := st.InsertComment(ctx, store.InsertCommentParams{PageID: page.ID, UserID: user.ID, BodyMD: `literal \ marker`, BodyHTML: "x"})
	require.NoError(t, err)
	rows, err = st.QueryAdminComments(ctx, store.AdminCommentQuery{Search: `\`, Limit: 10})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, backslash.ID, rows[0].ID)
}

func TestAdminUserQuerySearchesEmailLoginAndGitHubID(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	alice := adminQueryUser(t, st, 71001, "AliceNeedle", "Alice.One@Example.COM")
	bob := adminQueryUser(t, st, 72, "bob-needle", "other@example.com")
	carol := adminQueryUser(t, st, 73, "carol", "prefix-alice.one@example.com")

	for name, tc := range map[string]struct {
		search string
		ids    []int64
	}{
		"partial email is case insensitive":            {search: "ALICE.ONE@", ids: []int64{carol.ID, alice.ID}},
		"complete email is exact and case insensitive": {search: "alice.one@example.com", ids: []int64{alice.ID}},
		"login is case insensitive":                    {search: "NEEDLE", ids: []int64{bob.ID, alice.ID}},
		"numeric GitHub ID is exact":                   {search: "72", ids: []int64{bob.ID}},
	} {
		t.Run(name, func(t *testing.T) {
			rows, err := st.QueryAdminUsers(ctx, store.AdminUserQuery{Search: tc.search, Limit: 20})
			require.NoError(t, err)
			actual := make([]int64, len(rows))
			for i := range rows {
				actual[i] = rows[i].User.ID
			}
			assert.Equal(t, tc.ids, actual)
		})
	}

	rows, err := st.QueryAdminUsers(ctx, store.AdminUserQuery{Search: "alice.one@example.com", Limit: 20})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.NotNil(t, rows[0].User.Email)
	assert.Equal(t, "Alice.One@Example.COM", *rows[0].User.Email, "query preserves stored email casing")
}

func TestAdminUserQueryFiltersPaginatesTreatsWildcardsLiterallyAndCountsAllComments(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	live := adminQueryUser(t, st, 801, `live%_\\needle`, `literal%_\\needle@example.com`)
	banned := adminQueryUser(t, st, 802, "banned-user", "banned@example.com")
	_, err := st.BanUser(ctx, banned.ID, "spam")
	require.NoError(t, err)

	page, err := st.UpsertPage(ctx, "/admin-users", "Admin users")
	require.NoError(t, err)
	older := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	newer := older.Add(time.Minute)
	first, err := st.InsertComment(ctx, store.InsertCommentParams{
		PageID: page.ID, UserID: live.ID, BodyMD: "one", BodyHTML: "one", CreatedAt: &older,
	})
	require.NoError(t, err)
	second, err := st.InsertComment(ctx, store.InsertCommentParams{
		PageID: page.ID, UserID: live.ID, BodyMD: "two", BodyHTML: "two", CreatedAt: &newer,
	})
	require.NoError(t, err)
	require.NoError(t, st.SoftDeleteComment(ctx, second.ID))
	assert.NotZero(t, first.ID)

	liveRows, err := st.QueryAdminUsers(ctx, store.AdminUserQuery{State: "live", Limit: 10})
	require.NoError(t, err)
	require.Len(t, liveRows, 1)
	assert.Equal(t, live.ID, liveRows[0].User.ID)
	assert.Equal(t, int64(2), liveRows[0].CommentCount, "comment count includes soft-deleted comments")
	require.NotNil(t, liveRows[0].LastCommentAt)
	assert.WithinDuration(t, newer, *liveRows[0].LastCommentAt, time.Second, "last comment includes soft-deleted comments")

	bannedRows, err := st.QueryAdminUsers(ctx, store.AdminUserQuery{State: "banned", Limit: 10})
	require.NoError(t, err)
	require.Len(t, bannedRows, 1)
	assert.Equal(t, banned.ID, bannedRows[0].User.ID)
	assert.Zero(t, bannedRows[0].CommentCount)
	assert.Nil(t, bannedRows[0].LastCommentAt)

	for _, search := range []string{"%", "_", `\\`} {
		rows, queryErr := st.QueryAdminUsers(ctx, store.AdminUserQuery{Search: search, Limit: 10})
		require.NoError(t, queryErr)
		require.Len(t, rows, 1, search)
		assert.Equal(t, live.ID, rows[0].User.ID)
	}

	all, err := st.QueryAdminUsers(ctx, store.AdminUserQuery{Limit: 10})
	require.NoError(t, err)
	require.Len(t, all, 2)
	assert.Equal(t, []int64{banned.ID, live.ID}, []int64{all[0].User.ID, all[1].User.ID})
	before, err := st.QueryAdminUsers(ctx, store.AdminUserQuery{BeforeID: banned.ID, Limit: 1})
	require.NoError(t, err)
	require.Len(t, before, 1)
	assert.Equal(t, live.ID, before[0].User.ID)
}

func TestAdminOverviewCounts(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	since := now.Add(-24 * time.Hour)

	alice := overviewUser(t, st, 1, "alice")
	bob := overviewUser(t, st, 2, "bob")
	carol := overviewUser(t, st, 3, "carol")
	_, err := st.BanUser(ctx, carol.ID, "spam")
	require.NoError(t, err)
	page, err := st.UpsertPage(ctx, "/post", "Post")
	require.NoError(t, err)

	oldAt := since.Add(-time.Second)
	recentAt := since.Add(time.Second)
	oldComment, err := st.InsertComment(ctx, store.InsertCommentParams{
		PageID: page.ID, UserID: carol.ID, BodyMD: "old", BodyHTML: "<p>old</p>", CreatedAt: &oldAt,
	})
	require.NoError(t, err)
	_, err = st.InsertComment(ctx, store.InsertCommentParams{
		PageID: page.ID, UserID: alice.ID, BodyMD: "recent", BodyHTML: "<p>recent</p>", CreatedAt: &recentAt,
	})
	require.NoError(t, err)
	_, err = st.InsertComment(ctx, store.InsertCommentParams{
		PageID: page.ID, UserID: alice.ID, BodyMD: "another recent", BodyHTML: "<p>another recent</p>", CreatedAt: &recentAt,
	})
	require.NoError(t, err)
	deleted, err := st.InsertComment(ctx, store.InsertCommentParams{
		PageID: page.ID, UserID: bob.ID, BodyMD: "deleted", BodyHTML: "<p>deleted</p>", CreatedAt: &recentAt,
	})
	require.NoError(t, err)
	require.NoError(t, st.SoftDeleteComment(ctx, deleted.ID))
	assert.NotZero(t, oldComment.ID)

	oldestPending := now.Add(-2 * time.Hour)
	newerPending := now.Add(-time.Hour)
	deadAt := now.Add(-3 * time.Hour)
	for i, p := range []store.EnqueueEmailParams{
		{ToEmail: "oldest@example.com", Subject: "pending", BodyText: "x", BodyHTML: "x", Kind: "reply", NextAttemptAt: oldestPending},
		{ToEmail: "newer@example.com", Subject: "pending", BodyText: "x", BodyHTML: "x", Kind: "reply", NextAttemptAt: newerPending},
		{ToEmail: "dead@example.com", Subject: "dead", BodyText: "x", BodyHTML: "x", Kind: "reply", NextAttemptAt: deadAt},
	} {
		inserted, enqueueErr := st.EnqueueEmail(ctx, p)
		require.NoError(t, enqueueErr, "email %d", i)
		require.True(t, inserted)
	}
	dead, err := st.ClaimPendingEmails(ctx, now, 10)
	require.NoError(t, err)
	var deadID int64
	for _, email := range dead {
		if email.ToEmail == "dead@example.com" {
			deadID = email.ID
		}
	}
	require.NotZero(t, deadID)
	require.NoError(t, st.MarkEmailFailed(ctx, deadID, "raw smtp secret", now, true))

	got, err := st.GetAdminOverview(ctx, since)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, int64(4), got.CommentsTotal)
	assert.Equal(t, int64(3), got.CommentsRecent, "recent includes newly-created soft-deleted comments")
	assert.Equal(t, int64(1), got.CommentsDeleted)
	assert.Equal(t, int64(3), got.UsersTotal)
	assert.Equal(t, int64(1), got.UsersBanned)
	assert.Equal(t, int64(2), got.UsersRecentActive, "activity is distinct recent comment authors")
	assert.Equal(t, int64(2), got.MailPending)
	assert.Equal(t, int64(1), got.MailDead)
	require.NotNil(t, got.OldestPendingAt)
	assert.WithinDuration(t, oldestPending, *got.OldestPendingAt, time.Second)
}

func TestAdminOverviewHasNilOldestPendingWhenQueueEmpty(t *testing.T) {
	st := storetest.Open(t)
	got, err := st.GetAdminOverview(context.Background(), time.Now().Add(-24*time.Hour))
	require.NoError(t, err)
	assert.Nil(t, got.OldestPendingAt)
}

func overviewUser(t *testing.T, st *store.Store, githubID int64, login string) *store.User {
	t.Helper()
	u, err := st.UpsertUserFromOAuth(context.Background(), store.UpsertUserParams{
		GitHubID: githubID, Login: login, Name: login, AvatarURL: "https://avatars.githubusercontent.com/u/1",
	})
	require.NoError(t, err)
	return u
}

func adminQueryUser(t *testing.T, st *store.Store, githubID int64, login, email string) *store.User {
	t.Helper()
	u, err := st.UpsertUserFromOAuth(context.Background(), store.UpsertUserParams{
		GitHubID: githubID, Login: login, Name: login, AvatarURL: "https://avatars.githubusercontent.com/u/1", Email: &email,
	})
	require.NoError(t, err)
	return u
}
