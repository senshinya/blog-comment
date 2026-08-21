package importer_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/comment"
	"github.com/senshinya/blog-comment/internal/importer"
	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

type userNode struct {
	Typename   string  `json:"__typename,omitempty"`
	ID         string  `json:"id"`
	DatabaseID int64   `json:"databaseId"`
	Login      string  `json:"login"`
	Name       *string `json:"name"`
	AvatarURL  string  `json:"avatarUrl"`
	Email      string  `json:"email"`
}

type commentNode struct {
	ID           string     `json:"id"`
	Body         string     `json:"body"`
	CreatedAt    time.Time  `json:"createdAt"`
	LastEditedAt *time.Time `json:"lastEditedAt"`
	Author       *userNode  `json:"author"`
}

type reactionNode struct {
	Content   string    `json:"content"`
	CreatedAt time.Time `json:"createdAt"`
	User      *userNode `json:"user"`
}

type fixturePage[T any] struct {
	PageInfo struct {
		HasNextPage bool    `json:"hasNextPage"`
		EndCursor   *string `json:"endCursor"`
	} `json:"pageInfo"`
	Nodes []T `json:"nodes"`
}

func onePage[T any](nodes ...T) []fixturePage[T] {
	return []fixturePage[T]{{Nodes: nodes}}
}

func twoPages[T any](first, second T) []fixturePage[T] {
	cursor := "cur1"
	p1 := fixturePage[T]{Nodes: []T{first}}
	p1.PageInfo.HasNextPage, p1.PageInfo.EndCursor = true, &cursor
	p2 := fixturePage[T]{Nodes: []T{second}}
	return []fixturePage[T]{p1, p2}
}

var (
	t0    = time.Date(2024, 3, 1, 10, 0, 0, 0, time.UTC)
	alice = &userNode{Typename: "User", ID: "U_alice", DatabaseID: 11, Login: "alice", Name: stringPtr("Alice"), AvatarURL: "https://a/alice", Email: "a@x.com"}
	bob   = &userNode{Typename: "User", ID: "U_bob", DatabaseID: 12, Login: "bob", AvatarURL: "https://a/bob"}
	carol = &userNode{Typename: "User", ID: "U_carol", DatabaseID: 13, Login: "carol", AvatarURL: "https://a/carol", Email: "c@x.com"}
	botty = &userNode{Typename: "Bot", ID: "B_1", Login: "some-bot", AvatarURL: "https://a/bot"}
)

func stringPtr(value string) *string { return &value }

type gqlCall struct {
	OperationName string
	Query         string
	Variables     map[string]any
}

type fixture struct {
	categories  []map[string]string
	discussions map[string][]fixturePage[map[string]any]
	comments    map[string][]fixturePage[commentNode]
	replies     map[string][]fixturePage[commentNode]
	reactions   map[string][]fixturePage[reactionNode]
	commitMails map[string][]string

	mu    sync.Mutex
	calls []gqlCall
}

func defaultFixture() *fixture {
	edited := t0.Add(2 * time.Hour)
	return &fixture{
		categories: []map[string]string{{"id": "CAT1", "name": "Announcements"}, {"id": "CAT2", "name": "Memos"}, {"id": "CAT3", "name": "Other"}},
		discussions: map[string][]fixturePage[map[string]any]{
			"CAT1": onePage(
				map[string]any{"id": "D1", "number": 1, "title": "/posts/hello"},
				map[string]any{"id": "D2", "number": 2, "title": "Not a path"},
			),
			"CAT2": onePage(map[string]any{"id": "D3", "number": 3, "title": "memo/7"}),
		},
		comments: map[string][]fixturePage[commentNode]{
			"D1": twoPages(
				commentNode{ID: "C1", Body: "**hi** from alice", CreatedAt: t0, Author: alice},
				commentNode{ID: "C2", Body: "deleted account", CreatedAt: t0.Add(time.Minute), Author: nil},
			),
			"D3": onePage(commentNode{ID: "C3", Body: "memo comment", CreatedAt: t0.Add(time.Hour), Author: alice}),
		},
		replies: map[string][]fixturePage[commentNode]{
			"C2": twoPages(
				commentNode{ID: "R1", Body: "bob reply", CreatedAt: t0.Add(5 * time.Minute), LastEditedAt: &edited, Author: bob},
				commentNode{ID: "R2", Body: "bot reply", CreatedAt: t0.Add(6 * time.Minute), Author: botty},
			),
		},
		reactions: map[string][]fixturePage[reactionNode]{
			"D1": onePage(reactionNode{Content: "THUMBS_UP", CreatedAt: t0, User: carol}),
			"C1": twoPages(
				reactionNode{Content: "HEART", CreatedAt: t0, User: bob},
				reactionNode{Content: "PARTY", CreatedAt: t0, User: bob},
			),
			"R1": onePage(
				reactionNode{Content: "ROCKET", CreatedAt: t0, User: alice},
				reactionNode{Content: "PARTY", CreatedAt: t0, User: alice},
				reactionNode{Content: "EYES", CreatedAt: t0, User: nil},
			),
		},
		commitMails: map[string][]string{"bob": {"b@x.com", "b@x.com", "12@users.noreply.github.com"}},
	}
}

func (f *fixture) callCount(operation string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	count := 0
	for _, call := range f.calls {
		if call.OperationName == operation {
			count++
		}
	}
	return count
}

func (f *fixture) callsFor(operation string) []gqlCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var calls []gqlCall
	for _, call := range f.calls {
		if call.OperationName == operation {
			calls = append(calls, call)
		}
	}
	return calls
}

func (f *fixture) server(t *testing.T) *httptest.Server {
	t.Helper()
	pageOf := func(pages any, after string) any {
		raw, err := json.Marshal(pages)
		require.NoError(t, err)
		var generic []map[string]any
		require.NoError(t, json.Unmarshal(raw, &generic))
		if len(generic) == 0 {
			return map[string]any{"pageInfo": map[string]any{"hasNextPage": false, "endCursor": nil}, "nodes": []any{}}
		}
		if after == "" {
			return generic[0]
		}
		for i := 0; i < len(generic)-1; i++ {
			pageInfo, _ := generic[i]["pageInfo"].(map[string]any)
			if pageInfo["endCursor"] == after {
				return generic[i+1]
			}
		}
		t.Errorf("unknown cursor %q", after)
		return generic[len(generic)-1]
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer test-token", r.Header.Get("Authorization"))
		var request struct {
			OperationName string         `json:"operationName"`
			Query         string         `json:"query"`
			Variables     map[string]any `json:"variables"`
		}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&request))
		f.mu.Lock()
		f.calls = append(f.calls, gqlCall(request))
		f.mu.Unlock()

		after, _ := request.Variables["after"].(string)
		id, _ := request.Variables["id"].(string)
		var data any
		switch request.OperationName {
		case "Categories":
			data = map[string]any{"repository": map[string]any{"discussionCategories": map[string]any{"nodes": f.categories}}}
		case "Discussions":
			category, _ := request.Variables["category"].(string)
			data = map[string]any{"repository": map[string]any{"discussions": pageOf(f.discussions[category], after)}}
		case "Comments":
			data = map[string]any{"node": map[string]any{"comments": pageOf(f.comments[id], after)}}
		case "Replies":
			data = map[string]any{"node": map[string]any{"replies": pageOf(f.replies[id], after)}}
		case "DiscussionReactions", "CommentReactions":
			data = map[string]any{"node": map[string]any{"reactions": pageOf(f.reactions[id], after)}}
		case "CommitEmails":
			login, _ := request.Variables["login"].(string)
			var nodes []map[string]any
			for _, email := range f.commitMails[login] {
				nodes = append(nodes, map[string]any{"author": map[string]any{"email": email}})
			}
			data = map[string]any{"user": map[string]any{"repositories": map[string]any{"nodes": []any{
				map[string]any{"defaultBranchRef": map[string]any{"target": map[string]any{"history": map[string]any{"nodes": nodes}}}},
			}}}}
		default:
			t.Errorf("unknown operation %s", request.OperationName)
		}
		assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{"data": data}))
	}))
}

func siteServer(t *testing.T, calls *int) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*calls++
		if r.URL.Path == "/posts/hello" {
			_, _ = w.Write([]byte(`<html><head><meta property="og:title" content="Hello 标题"></head></html>`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
}

func newImporter(t *testing.T, st *store.Store, gh *httptest.Server, siteClient *http.Client, out io.Writer) *importer.Importer {
	t.Helper()
	return &importer.Importer{
		Store: st,
		GQL:   &importer.GraphQLClient{Endpoint: gh.URL, Token: "test-token", HTTP: gh.Client()},
		HTTP:  siteClient,
		Log:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		Out:   out,
	}
}

func TestImporter_FullRunAndRerun(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	f := defaultFixture()
	gh := f.server(t)
	defer gh.Close()
	siteCalls := 0
	site := siteServer(t, &siteCalls)
	defer site.Close()
	var out bytes.Buffer
	im := newImporter(t, st, gh, site.Client(), &out)
	opts := importer.Options{Repo: "senshinya/blog", Categories: []string{"Announcements", "Memos"}, SiteOrigin: site.URL}

	sum, err := im.Run(ctx, opts)
	require.NoError(t, err)
	require.Len(t, sum.Categories, 2)
	assert.Equal(t, importer.CategorySummary{Name: "Announcements", Found: 2, Mapped: 1, Skipped: 1}, sum.Categories[0])
	assert.Equal(t, importer.CategorySummary{Name: "Memos", Found: 1, Mapped: 1, Skipped: 0}, sum.Categories[1])
	assert.Equal(t, 5, sum.CommentsNew, "C1 C2 R1 R2 C3")
	assert.Equal(t, 0, sum.CommentsExisting)
	assert.Equal(t, 4, sum.UsersNew, "alice bob carol ghost")
	assert.Equal(t, 2, sum.EmailsPublic)
	assert.Equal(t, 1, sum.EmailsCommit)
	assert.Equal(t, 1, sum.EmailsNone, "ghost")
	assert.Equal(t, 3, sum.ReactionsNew, "THUMBS_UP HEART ROCKET; unknown and nil-user reactions are skipped")
	assert.Contains(t, out.String(), `[Announcements] #2 "Not a path" → 跳过`)
	assert.Contains(t, out.String(), `[Memos] #3 "memo/7" → /memos/7`)
	assert.Equal(t, 3, f.callCount("Comments"), "D1 has two pages and D3 has one")
	assert.Equal(t, 4, f.callCount("Replies"), "the C2 reply connection is fully paginated")
	assert.Equal(t, 6, f.callCount("CommentReactions"), "comment reactions include the second C1 page")
	assert.Equal(t, 2, siteCalls)

	// Every paginated operation carries the expected variables and query shape.
	for _, call := range f.callsFor("Discussions") {
		assert.Equal(t, "senshinya", call.Variables["owner"])
		assert.Equal(t, "blog", call.Variables["name"])
		assert.Contains(t, call.Query, "discussions(first: 100, after: $after")
		assert.Contains(t, call.Query, "pageInfo { hasNextPage endCursor }")
	}
	assert.Contains(t, f.callsFor("Comments")[0].Query, "comments(first: 100, after: $after)")
	assert.Contains(t, f.callsFor("Comments")[0].Query, "author { __typename ...UserFields }")
	replyCalls := f.callsFor("Replies")
	assert.Contains(t, replyCalls[0].Query, "replies(first: 100, after: $after)")
	assert.Contains(t, replyCalls[0].Query, "fragment UserFields on User")
	assert.Equal(t, "cur1", replyCalls[2].Variables["after"])
	assert.Contains(t, f.callsFor("DiscussionReactions")[0].Query, "reactions(first: 100, after: $after)")
	commentReactionCalls := f.callsFor("CommentReactions")
	assert.Contains(t, commentReactionCalls[0].Query, "reactions(first: 100, after: $after)")
	assert.Contains(t, commentReactionCalls[0].Query, "user { ...UserFields }")
	assert.Equal(t, "cur1", commentReactionCalls[1].Variables["after"])

	hello, err := st.GetPageByKey(ctx, "/posts/hello")
	require.NoError(t, err)
	assert.Equal(t, "Hello 标题", hello.Title)
	memo, err := st.GetPageByKey(ctx, "/memos/7")
	require.NoError(t, err)
	assert.Equal(t, "", memo.Title, "missing og:title stays blank")

	c1, err := st.GetCommentByNodeID(ctx, "C1")
	require.NoError(t, err)
	assert.Equal(t, hello.ID, c1.PageID)
	assert.Equal(t, 0, c1.Depth)
	assert.Nil(t, c1.ParentID)
	assert.Contains(t, c1.BodyHTML, "<strong>hi</strong>")
	assert.True(t, c1.CreatedAt.Equal(t0))
	c2, err := st.GetCommentByNodeID(ctx, "C2")
	require.NoError(t, err)
	r1, err := st.GetCommentByNodeID(ctx, "R1")
	require.NoError(t, err)
	assert.Equal(t, 1, r1.Depth)
	require.NotNil(t, r1.ParentID)
	assert.Equal(t, c2.ID, *r1.ParentID)
	require.NotNil(t, r1.EditedAt)
	assert.True(t, r1.EditedAt.Equal(t0.Add(2*time.Hour)))

	var ghostLogin, bobEmail, bobSource, aliceSource string
	require.NoError(t, st.QueryRow(ctx, `SELECT login FROM users WHERE id = $1`, c2.UserID).Scan(&ghostLogin))
	assert.Equal(t, "ghost", ghostLogin)
	r2, err := st.GetCommentByNodeID(ctx, "R2")
	require.NoError(t, err)
	assert.Equal(t, c2.UserID, r2.UserID, "non-User authors also map to ghost")
	require.NoError(t, st.QueryRow(ctx, `SELECT email, email_source FROM users WHERE github_id = 12`).Scan(&bobEmail, &bobSource))
	assert.Equal(t, "b@x.com", bobEmail)
	assert.Equal(t, "commit", bobSource)
	require.NoError(t, st.QueryRow(ctx, `SELECT email_source FROM users WHERE github_id = 11`).Scan(&aliceSource))
	assert.Equal(t, "public_profile", aliceSource)
	var ghostCount int
	require.NoError(t, st.QueryRow(ctx, `SELECT count(*) FROM users WHERE github_id = 10137`).Scan(&ghostCount))
	assert.Equal(t, 1, ghostCount)

	reactionSums, err := st.ReactionSummaries(ctx, []store.Target{
		{Type: store.TargetPage, ID: hello.ID},
		{Type: store.TargetComment, ID: c1.ID},
		{Type: store.TargetComment, ID: r1.ID},
	})
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"+1": 1}, reactionSums[store.Target{Type: store.TargetPage, ID: hello.ID}])
	assert.Equal(t, map[string]int{"heart": 1}, reactionSums[store.Target{Type: store.TargetComment, ID: c1.ID}])
	assert.Equal(t, map[string]int{"rocket": 1}, reactionSums[store.Target{Type: store.TargetComment, ID: r1.ID}])

	var outboxCount int
	require.NoError(t, st.QueryRow(ctx, `SELECT count(*) FROM email_outbox`).Scan(&outboxCount))
	assert.Zero(t, outboxCount)

	_, err = st.UpsertUserFromOAuth(ctx, store.UpsertUserParams{GitHubID: 12, Login: "bob", AvatarURL: "x", Email: stringPtr("bob@oauth.com")})
	require.NoError(t, err)
	out.Reset()
	sum2, err := im.Run(ctx, opts)
	require.NoError(t, err)
	assert.Equal(t, 0, sum2.CommentsNew)
	assert.Equal(t, 5, sum2.CommentsExisting)
	assert.Equal(t, 0, sum2.UsersNew)
	assert.Equal(t, 0, sum2.ReactionsNew)
	require.NoError(t, st.QueryRow(ctx, `SELECT email, email_source FROM users WHERE github_id = 12`).Scan(&bobEmail, &bobSource))
	assert.Equal(t, "bob@oauth.com", bobEmail)
	assert.Equal(t, "oauth", bobSource)
	var total int
	require.NoError(t, st.QueryRow(ctx, `SELECT count(*) FROM comments`).Scan(&total))
	assert.Equal(t, 5, total)
}

func TestImporter_DryRunOnlyMapsInRequestedOrder(t *testing.T) {
	f := defaultFixture()
	gh := f.server(t)
	defer gh.Close()
	var out bytes.Buffer
	panicSiteClient := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("dry-run must not fetch site titles")
		return nil, nil
	})}
	im := newImporter(t, nil, gh, panicSiteClient, &out)
	sum, err := im.Run(context.Background(), importer.Options{
		Repo: "senshinya/blog", Categories: []string{"Memos", "Announcements"}, DryRun: true, SiteOrigin: "https://site.invalid",
	})
	require.NoError(t, err)
	assert.True(t, sum.DryRun)
	require.Len(t, sum.Categories, 2)
	assert.Equal(t, "Memos", sum.Categories[0].Name)
	assert.Equal(t, "Announcements", sum.Categories[1].Name)
	assert.Equal(t, 0, sum.CommentsNew)
	assert.Equal(t, 0, f.callCount("Comments"), "dry-run must not fetch comments")
	assert.Equal(t, 0, f.callCount("CommitEmails"), "dry-run must not resolve email")
	assert.Less(t, strings.Index(out.String(), "[Memos]"), strings.Index(out.String(), "[Announcements]"))
	assert.Contains(t, sum.String(), "dry-run")
}

func TestImporter_ReporterEmitsDeterministicOrderAndSummarySnapshot(t *testing.T) {
	f := defaultFixture()
	gh := f.server(t)
	defer gh.Close()
	var events []importer.ImportProgress
	im := newImporter(t, nil, gh, nil, io.Discard)
	im.Reporter = importer.ReporterFunc(func(_ context.Context, progress importer.ImportProgress) error {
		events = append(events, progress)
		if progress.Summary != nil {
			progress.Summary.Categories[0].Name = "mutated by reporter"
		}
		return nil
	})

	sum, err := im.Run(context.Background(), importer.Options{
		Repo: "senshinya/blog", Categories: []string{"Memos", "Announcements"}, DryRun: true,
	})
	require.NoError(t, err)
	require.Len(t, events, 6)
	assert.Equal(t, []string{
		"mapping/mapped/Memos/3",
		"category/completed/Memos/0",
		"mapping/mapped/Announcements/1",
		"mapping/skipped/Announcements/2",
		"category/completed/Announcements/0",
		"summary/completed//0",
	}, progressSignatures(events))
	assert.Equal(t, "/memos/7", events[0].PageKey)
	assert.Equal(t, "", events[3].PageKey)
	assert.Equal(t, 2, events[4].Found)
	assert.Equal(t, 1, events[4].Mapped)
	assert.Equal(t, 1, events[4].Skipped)
	require.NotNil(t, events[5].Summary)
	assert.Equal(t, "mutated by reporter", events[5].Summary.Categories[0].Name)
	assert.Equal(t, "Memos", sum.Categories[0].Name, "the reporter must receive a deep copy")
}

func TestImporter_ReporterErrorsStopAtMappingCategoryAndFinalWithoutLeaking(t *testing.T) {
	sentinel := errors.New("reporter sentinel")
	tests := []struct {
		name       string
		phase      string
		wantEvents int
	}{
		{name: "mapping", phase: importer.ImportPhaseMapping, wantEvents: 1},
		{name: "category", phase: importer.ImportPhaseCategory, wantEvents: 2},
		{name: "final", phase: importer.ImportPhaseSummary, wantEvents: 6},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := defaultFixture()
			gh := f.server(t)
			defer gh.Close()
			calls := 0
			im := newImporter(t, nil, gh, nil, io.Discard)
			im.Reporter = importer.ReporterFunc(func(_ context.Context, progress importer.ImportProgress) error {
				calls++
				if progress.Phase == tt.phase {
					return &privateReporterFailure{
						cause:   sentinel,
						details: fmt.Sprintf("title=%s body=private-body email=private@example.com token=test-token", progress.Title),
					}
				}
				return nil
			})

			_, err := im.Run(context.Background(), importer.Options{
				Repo: "senshinya/blog", Categories: []string{"Memos", "Announcements"}, DryRun: true,
			})
			require.Error(t, err)
			assert.ErrorIs(t, err, sentinel)
			assert.Nil(t, errors.Unwrap(err), "the raw reporter error must not be reachable through Unwrap")
			var raw *privateReporterFailure
			assert.False(t, errors.As(err, &raw), "the raw reporter error must not be reachable through As")
			assert.Equal(t, tt.wantEvents, calls)
			for _, secret := range []string{"memo/7", "private-body", "private@example.com", "test-token"} {
				assert.NotContains(t, err.Error(), secret)
			}
		})
	}
}

type privateReporterFailure struct {
	cause   error
	details string
}

func (e *privateReporterFailure) Error() string { return e.details }
func (e *privateReporterFailure) Unwrap() error { return e.cause }

func TestImporter_ReporterMappingErrorKeepsPriorCommitAndDoesNotStartCurrentDiscussion(t *testing.T) {
	st := storetest.Open(t)
	f := defaultFixture()
	f.discussions["CAT1"] = onePage(
		map[string]any{"id": "D1", "number": 1, "title": "/posts/one"},
		map[string]any{"id": "D2", "number": 2, "title": "/posts/two"},
	)
	f.comments["D1"] = []fixturePage[commentNode]{{Nodes: []commentNode{}}}
	f.comments["D2"] = []fixturePage[commentNode]{{Nodes: []commentNode{}}}
	f.replies = map[string][]fixturePage[commentNode]{}
	f.reactions = map[string][]fixturePage[reactionNode]{}
	gh := f.server(t)
	defer gh.Close()
	sentinel := errors.New("stop second mapping")
	mappingEvents := 0
	im := newImporter(t, st, gh, nil, io.Discard)
	im.Reporter = importer.ReporterFunc(func(_ context.Context, progress importer.ImportProgress) error {
		if progress.Phase == importer.ImportPhaseMapping {
			mappingEvents++
			if mappingEvents == 2 {
				return sentinel
			}
		}
		return nil
	})

	_, err := im.Run(context.Background(), importer.Options{
		Repo: "senshinya/blog", Categories: []string{"Announcements"},
	})
	require.ErrorIs(t, err, sentinel)
	var firstPages, secondPages int
	require.NoError(t, st.QueryRow(context.Background(), `SELECT count(*) FROM pages WHERE key = '/posts/one'`).Scan(&firstPages))
	require.NoError(t, st.QueryRow(context.Background(), `SELECT count(*) FROM pages WHERE key = '/posts/two'`).Scan(&secondPages))
	assert.Equal(t, 1, firstPages, "the prior Discussion remains committed")
	assert.Zero(t, secondPages, "the Discussion whose mapping report failed never starts a transaction")
}

func TestImporter_ReporterCategoryAndFinalErrorsKeepCompletedDiscussion(t *testing.T) {
	for _, phase := range []string{importer.ImportPhaseCategory, importer.ImportPhaseSummary} {
		t.Run(phase, func(t *testing.T) {
			st := storetest.Open(t)
			f := pageOnlyFixture()
			gh := f.server(t)
			defer gh.Close()
			sentinel := errors.New("stop after completed Discussion")
			im := newImporter(t, st, gh, nil, io.Discard)
			im.Reporter = importer.ReporterFunc(func(_ context.Context, progress importer.ImportProgress) error {
				if progress.Phase == phase {
					return sentinel
				}
				return nil
			})

			_, err := im.Run(context.Background(), importer.Options{
				Repo: "senshinya/blog", Categories: []string{"Announcements"},
			})
			require.ErrorIs(t, err, sentinel)
			var pages int
			require.NoError(t, st.QueryRow(context.Background(), `SELECT count(*) FROM pages WHERE key = '/posts/hello'`).Scan(&pages))
			assert.Equal(t, 1, pages, "the completed Discussion remains committed")
		})
	}
}

func TestImporter_ReporterSanitizesBoundsAndExcludesPrivatePayloads(t *testing.T) {
	category := "Announcements\n\x00\u2028\u2029" + strings.Repeat("界", importer.MaxImportCategoryRunes)
	f := defaultFixture()
	f.categories[0]["name"] = category
	f.discussions["CAT1"] = onePage(map[string]any{
		"id": "D1", "number": 1,
		"title": string([]byte{'b', 'a', 'd', 0xff}) + "\n\x1b" + strings.Repeat("界", importer.MaxImportTitleRunes),
	})
	gh := f.server(t)
	defer gh.Close()
	var events []importer.ImportProgress
	im := newImporter(t, nil, gh, nil, io.Discard)
	im.Reporter = importer.ReporterFunc(func(_ context.Context, progress importer.ImportProgress) error {
		events = append(events, progress)
		return nil
	})

	_, err := im.Run(context.Background(), importer.Options{
		Repo: "senshinya/blog", Categories: []string{category}, DryRun: true,
	})
	require.NoError(t, err)
	require.Len(t, events, 3)
	for _, event := range events {
		serialized := fmt.Sprintf("%+v", event)
		assert.NotContains(t, serialized, "test-token")
		assert.NotContains(t, serialized, "a@x.com")
		assert.NotContains(t, serialized, "**hi**")
		for _, value := range []string{event.Category, event.Title, event.PageKey} {
			assert.NotContains(t, value, "\x1b")
			assert.NotContains(t, value, "\n")
			assert.NotContains(t, value, "\x00")
			assert.NotContains(t, value, "\u2028")
			assert.NotContains(t, value, "\u2029")
		}
		if event.Summary != nil {
			for _, categorySummary := range event.Summary.Categories {
				assert.NotContains(t, categorySummary.Name, "\n")
				assert.NotContains(t, categorySummary.Name, "\x00")
				assert.NotContains(t, categorySummary.Name, "\u2028")
				assert.NotContains(t, categorySummary.Name, "\u2029")
			}
		}
	}
	assert.True(t, utf8.ValidString(events[0].Title))
	assert.LessOrEqual(t, utf8.RuneCountInString(events[0].Category), importer.MaxImportCategoryRunes)
	assert.LessOrEqual(t, utf8.RuneCountInString(events[0].Title), importer.MaxImportTitleRunes)
}

func progressSignatures(events []importer.ImportProgress) []string {
	result := make([]string, 0, len(events))
	for _, event := range events {
		result = append(result, fmt.Sprintf("%s/%s/%s/%d", event.Phase, event.Outcome, event.Category, event.DiscussionNumber))
	}
	return result
}

func TestImporter_ReactionOnlyUserIsImportedAndZeroIDMapsToGhost(t *testing.T) {
	st := storetest.Open(t)
	f := defaultFixture()
	dave := &userNode{ID: "U_dave", DatabaseID: 14, Login: "dave", AvatarURL: "https://a/dave", Email: "d@x.com"}
	zero := &userNode{ID: "", DatabaseID: 0, Login: "not-a-user"}
	f.reactions["D1"] = onePage(
		reactionNode{Content: "LAUGH", CreatedAt: t0, User: dave},
		reactionNode{Content: "HOORAY", CreatedAt: t0, User: zero},
	)
	gh := f.server(t)
	defer gh.Close()
	im := newImporter(t, st, gh, nil, io.Discard)

	sum, err := im.Run(context.Background(), importer.Options{Repo: "senshinya/blog", Categories: []string{"Announcements"}})
	require.NoError(t, err)
	assert.Equal(t, 4, sum.UsersNew, "alice bob, reaction-only dave, and ghost")
	var daveCount int
	require.NoError(t, st.QueryRow(context.Background(), `SELECT count(*) FROM users WHERE github_id = 14`).Scan(&daveCount))
	assert.Equal(t, 1, daveCount)
	var invalidCount int
	require.NoError(t, st.QueryRow(context.Background(), `SELECT count(*) FROM users WHERE github_id = 0`).Scan(&invalidCount))
	assert.Zero(t, invalidCount)
}

func TestImporter_PerDiscussionTransactionRollsBackOnlyFailingDiscussion(t *testing.T) {
	st := storetest.Open(t)
	f := defaultFixture()
	eve := &userNode{Typename: "User", ID: "U_eve", DatabaseID: 99, Login: "eve", AvatarURL: "https://a/eve", Email: "eve@example.com"}
	f.comments["D3"] = onePage(commentNode{ID: " ", Body: "invalid node id", CreatedAt: t0, Author: eve})
	gh := f.server(t)
	defer gh.Close()
	im := newImporter(t, st, gh, nil, io.Discard)

	_, err := im.Run(context.Background(), importer.Options{Repo: "senshinya/blog", Categories: []string{"Announcements", "Memos"}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "#3")

	var firstComments, secondPages, rolledBackUsers int
	require.NoError(t, st.QueryRow(context.Background(), `SELECT count(*) FROM comments WHERE github_node_id IN ('C1','C2','R1','R2')`).Scan(&firstComments))
	assert.Equal(t, 4, firstComments, "the previously committed Discussion remains")
	require.NoError(t, st.QueryRow(context.Background(), `SELECT count(*) FROM pages WHERE key = '/memos/7'`).Scan(&secondPages))
	assert.Zero(t, secondPages, "the failing Discussion rolls back its page")
	require.NoError(t, st.QueryRow(context.Background(), `SELECT count(*) FROM users WHERE github_id = 99`).Scan(&rolledBackUsers))
	assert.Zero(t, rolledBackUsers, "the failing Discussion rolls back its newly inserted users")
}

func TestImporter_RerunRejectsCommentMovedToAnotherPage(t *testing.T) {
	st := storetest.Open(t)
	f := defaultFixture()
	f.discussions["CAT1"] = onePage(map[string]any{"id": "D1", "number": 1, "title": "/posts/old"})
	f.comments["D1"] = onePage(commentNode{ID: "C1", Body: "root", CreatedAt: t0, Author: alice})
	f.replies = map[string][]fixturePage[commentNode]{}
	f.reactions = map[string][]fixturePage[reactionNode]{}
	gh := f.server(t)
	defer gh.Close()
	im := newImporter(t, st, gh, nil, io.Discard)
	opts := importer.Options{Repo: "senshinya/blog", Categories: []string{"Announcements"}}

	_, err := im.Run(context.Background(), opts)
	require.NoError(t, err)
	f.discussions["CAT1"][0].Nodes[0]["title"] = "/posts/new"
	f.replies["C1"] = onePage(commentNode{ID: "R-new", Body: "new reply", CreatedAt: t0.Add(time.Hour), Author: bob})

	_, err = im.Run(context.Background(), opts)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "结构")
	var newPages, newReplies int
	require.NoError(t, st.QueryRow(context.Background(), `SELECT count(*) FROM pages WHERE key = '/posts/new'`).Scan(&newPages))
	assert.Zero(t, newPages, "the remapped Discussion transaction is rolled back")
	require.NoError(t, st.QueryRow(context.Background(), `SELECT count(*) FROM comments WHERE github_node_id = 'R-new'`).Scan(&newReplies))
	assert.Zero(t, newReplies)
}

func TestImporter_UnknownReactionOnlyUserIsNotResolvedOrCounted(t *testing.T) {
	st := storetest.Open(t)
	f := defaultFixture()
	dave := &userNode{ID: "U_dave", DatabaseID: 14, Login: "dave", AvatarURL: "https://a/dave"}
	f.discussions["CAT1"] = onePage(map[string]any{"id": "D1", "number": 1, "title": "/posts/hello"})
	f.comments["D1"] = []fixturePage[commentNode]{{Nodes: []commentNode{}}}
	f.replies = map[string][]fixturePage[commentNode]{}
	f.reactions = map[string][]fixturePage[reactionNode]{
		"D1": onePage(reactionNode{Content: "PARTY", CreatedAt: t0, User: dave}),
	}
	gh := f.server(t)
	defer gh.Close()
	im := newImporter(t, st, gh, nil, io.Discard)

	sum, err := im.Run(context.Background(), importer.Options{Repo: "senshinya/blog", Categories: []string{"Announcements"}})
	require.NoError(t, err)
	assert.Zero(t, sum.UsersNew)
	assert.Zero(t, sum.EmailsPublic)
	assert.Zero(t, sum.EmailsCommit)
	assert.Zero(t, sum.EmailsNone)
	assert.Zero(t, sum.ReactionsNew)
	assert.Zero(t, f.callCount("CommitEmails"))
}

func TestImporter_RejectsInvalidBodiesBeforeDiscussionTransaction(t *testing.T) {
	const marker = "LEAK_SENTINEL"
	tooLong := marker + strings.Repeat("界", comment.MaxBodyChars+1-len([]rune(marker)))
	tests := []struct {
		name      string
		rootBody  string
		replyBody *string
	}{
		{name: "blank root comment", rootBody: " \t\n "},
		{name: "oversized reply", rootBody: "valid root", replyBody: &tooLong},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			st := storetest.Open(t)
			f := defaultFixture()
			f.discussions["CAT1"] = onePage(map[string]any{"id": "D1", "number": 1, "title": "/posts/body"})
			f.comments["D1"] = onePage(commentNode{ID: "C-body", Body: tt.rootBody, CreatedAt: t0, Author: alice})
			f.replies = map[string][]fixturePage[commentNode]{}
			if tt.replyBody != nil {
				f.replies["C-body"] = onePage(commentNode{ID: "R-body", Body: *tt.replyBody, CreatedAt: t0, Author: bob})
			}
			f.reactions = map[string][]fixturePage[reactionNode]{}
			gh := f.server(t)
			defer gh.Close()
			im := newImporter(t, st, gh, nil, io.Discard)

			_, err := im.Run(context.Background(), importer.Options{Repo: "senshinya/blog", Categories: []string{"Announcements"}})
			require.Error(t, err)
			assert.Contains(t, err.Error(), "body_md")
			assert.Less(t, len(err.Error()), 200)
			assert.NotContains(t, err.Error(), marker)

			for _, table := range []string{"pages", "users", "comments", "reactions", "email_outbox"} {
				var count int
				require.NoError(t, st.QueryRow(context.Background(), `SELECT count(*) FROM `+table).Scan(&count))
				assert.Zero(t, count, table+" must not be written for an invalid Discussion")
			}
		})
	}
}

func TestImporter_AcceptsAndTrimsTenThousandRuneReply(t *testing.T) {
	st := storetest.Open(t)
	want := strings.Repeat("界", comment.MaxBodyChars)
	f := defaultFixture()
	f.discussions["CAT1"] = onePage(map[string]any{"id": "D1", "number": 1, "title": "/posts/body"})
	f.comments["D1"] = onePage(commentNode{ID: "C-body", Body: "root", CreatedAt: t0, Author: alice})
	f.replies = map[string][]fixturePage[commentNode]{
		"C-body": onePage(commentNode{ID: "R-body", Body: " \n" + want + "\t ", CreatedAt: t0, Author: bob}),
	}
	f.reactions = map[string][]fixturePage[reactionNode]{}
	gh := f.server(t)
	defer gh.Close()
	im := newImporter(t, st, gh, nil, io.Discard)

	sum, err := im.Run(context.Background(), importer.Options{Repo: "senshinya/blog", Categories: []string{"Announcements"}})
	require.NoError(t, err)
	assert.Equal(t, 2, sum.CommentsNew)
	reply, err := st.GetCommentByNodeID(context.Background(), "R-body")
	require.NoError(t, err)
	assert.Equal(t, want, reply.BodyMD)
	assert.Contains(t, reply.BodyHTML, want[:30])
}

func TestImporter_PaginationRejectsMissingOrRepeatedCursor(t *testing.T) {
	tests := []struct {
		name   string
		cursor any
		want   string
	}{
		{name: "null cursor", cursor: nil, want: "cursor"},
		{name: "empty cursor", cursor: "", want: "cursor"},
		{name: "repeated cursor", cursor: "same", want: "cursor"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					OperationName string         `json:"operationName"`
					Variables     map[string]any `json:"variables"`
				}
				require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
				if req.OperationName == "Categories" {
					_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": map[string]any{"discussionCategories": map[string]any{"nodes": []any{map[string]any{"id": "CAT", "name": "Announcements"}}}}}})
					return
				}
				calls++
				_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": map[string]any{"discussions": map[string]any{
					"pageInfo": map[string]any{"hasNextPage": true, "endCursor": tt.cursor}, "nodes": []any{},
				}}}})
			}))
			defer srv.Close()
			im := &importer.Importer{GQL: &importer.GraphQLClient{Endpoint: srv.URL, HTTP: srv.Client()}, Out: io.Discard}
			_, err := im.Run(context.Background(), importer.Options{Repo: "o/r", Categories: []string{"Announcements"}, DryRun: true})
			require.Error(t, err)
			assert.Contains(t, strings.ToLower(err.Error()), tt.want)
			if tt.cursor == "same" {
				assert.Equal(t, 2, calls, "a repeated cursor is detected deterministically")
			} else {
				assert.Equal(t, 1, calls)
			}
		})
	}
}

func TestImporter_RejectsNullRepositoryAndNullNodes(t *testing.T) {
	tests := []struct {
		name string
		data any
	}{
		{name: "null repository", data: map[string]any{"repository": nil}},
		{name: "null category node", data: map[string]any{"repository": map[string]any{"discussionCategories": map[string]any{"nodes": []any{nil}}}}},
		{name: "null category nodes", data: map[string]any{"repository": map[string]any{"discussionCategories": map[string]any{"nodes": nil}}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{"data": tt.data})
			}))
			defer srv.Close()
			im := &importer.Importer{GQL: &importer.GraphQLClient{Endpoint: srv.URL, HTTP: srv.Client()}, Out: io.Discard}
			_, err := im.Run(context.Background(), importer.Options{Repo: "o/r", Categories: []string{"Announcements"}, DryRun: true})
			require.Error(t, err)
			assert.Contains(t, err.Error(), "Categories")
		})
	}
}

func TestImporter_ValidationAndNilDependencies(t *testing.T) {
	f := defaultFixture()
	gh := f.server(t)
	defer gh.Close()

	tests := []struct {
		name string
		im   *importer.Importer
		ctx  context.Context
		opts importer.Options
		want string
	}{
		{name: "nil context", im: newImporter(t, nil, gh, nil, io.Discard), ctx: nil, opts: importer.Options{Repo: "a/b", Categories: []string{"Memos"}, DryRun: true}, want: "context"},
		{name: "bad repo", im: newImporter(t, nil, gh, nil, io.Discard), ctx: context.Background(), opts: importer.Options{Repo: "bad", Categories: []string{"Memos"}, DryRun: true}, want: "owner/name"},
		{name: "empty categories", im: newImporter(t, nil, gh, nil, io.Discard), ctx: context.Background(), opts: importer.Options{Repo: "a/b", DryRun: true}, want: "category"},
		{name: "nil graphql", im: &importer.Importer{}, ctx: context.Background(), opts: importer.Options{Repo: "a/b", Categories: []string{"Memos"}, DryRun: true}, want: "GraphQL"},
		{name: "nil store", im: newImporter(t, nil, gh, nil, io.Discard), ctx: context.Background(), opts: importer.Options{Repo: "a/b", Categories: []string{"Memos"}}, want: "database"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tt.im.Run(tt.ctx, tt.opts)
			require.Error(t, err)
			assert.Contains(t, strings.ToLower(err.Error()), strings.ToLower(tt.want))
		})
	}

	im := newImporter(t, nil, gh, nil, io.Discard)
	_, err := im.Run(context.Background(), importer.Options{Repo: "senshinya/blog", Categories: []string{"Nope"}, DryRun: true})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Nope")
}

func TestImporter_ValidatesSiteOriginEarlyIncludingDryRun(t *testing.T) {
	f := defaultFixture()
	gh := f.server(t)
	defer gh.Close()
	invalid := []string{
		"/relative",
		"ftp://example.com",
		"https://",
		"https://user:secret@example.com",
		"https://example.com/path",
		"https://example.com//",
		"https://example.com?query=1",
		"https://example.com/?",
		"https://example.com#fragment",
		"https://example.com:0",
		"https://example.com:65536",
		"https://example.com:",
		"https://example.com:not-a-port",
	}
	for _, origin := range invalid {
		t.Run(origin, func(t *testing.T) {
			before := f.callCount("Categories")
			im := newImporter(t, nil, gh, http.DefaultClient, io.Discard)
			_, err := im.Run(context.Background(), importer.Options{
				Repo: "senshinya/blog", Categories: []string{"Announcements"}, DryRun: true, SiteOrigin: origin,
			})
			require.Error(t, err)
			assert.Contains(t, err.Error(), "SiteOrigin")
			assert.NotContains(t, err.Error(), "secret")
			assert.Equal(t, before, f.callCount("Categories"), "invalid origins fail before GraphQL")
		})
	}

	im := newImporter(t, nil, gh, nil, io.Discard)
	_, err := im.Run(context.Background(), importer.Options{
		Repo: "senshinya/blog", Categories: []string{"Announcements"}, DryRun: true, SiteOrigin: "https://example.com/",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "HTTP")
}

func TestImporter_SiteTitleRedirectPolicy(t *testing.T) {
	t.Run("same origin redirect is allowed and caller policy is preserved", func(t *testing.T) {
		st := storetest.Open(t)
		f := pageOnlyFixture()
		gh := f.server(t)
		defer gh.Close()
		site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/posts/hello":
				http.Redirect(w, r, "/title", http.StatusFound)
			case "/title":
				_, _ = io.WriteString(w, `<meta property="og:title" content="Redirected title">`)
			default:
				http.NotFound(w, r)
			}
		}))
		defer site.Close()
		client := site.Client()
		var policyCalls atomic.Int32
		client.CheckRedirect = func(*http.Request, []*http.Request) error {
			policyCalls.Add(1)
			return nil
		}
		require.Zero(t, client.Timeout)
		im := newImporter(t, st, gh, client, io.Discard)

		_, err := im.Run(context.Background(), importer.Options{
			Repo: "senshinya/blog", Categories: []string{"Announcements"}, SiteOrigin: site.URL,
		})
		require.NoError(t, err)
		page, err := st.GetPageByKey(context.Background(), "/posts/hello")
		require.NoError(t, err)
		assert.Equal(t, "Redirected title", page.Title)
		assert.Equal(t, int32(1), policyCalls.Load())
		assert.Zero(t, client.Timeout, "the caller's shared client must not be mutated")
	})

	t.Run("cross origin redirect is blocked before contacting target", func(t *testing.T) {
		st := storetest.Open(t)
		f := pageOnlyFixture()
		gh := f.server(t)
		defer gh.Close()
		var targetCalls atomic.Int32
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			targetCalls.Add(1)
			_, _ = io.WriteString(w, `<meta property="og:title" content="must not be fetched">`)
		}))
		defer target.Close()
		source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL+"/private", http.StatusFound)
		}))
		defer source.Close()
		im := newImporter(t, st, gh, source.Client(), io.Discard)

		_, err := im.Run(context.Background(), importer.Options{
			Repo: "senshinya/blog", Categories: []string{"Announcements"}, SiteOrigin: source.URL,
		})
		require.NoError(t, err, "blocked title redirects keep the import running with an empty title")
		assert.Zero(t, targetCalls.Load())
		page, err := st.GetPageByKey(context.Background(), "/posts/hello")
		require.NoError(t, err)
		assert.Empty(t, page.Title)
	})

	t.Run("https to http downgrade is blocked before contacting target", func(t *testing.T) {
		st := storetest.Open(t)
		f := pageOnlyFixture()
		gh := f.server(t)
		defer gh.Close()
		var targetCalls atomic.Int32
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			targetCalls.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		defer target.Close()
		source := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL+"/downgrade", http.StatusFound)
		}))
		defer source.Close()
		im := newImporter(t, st, gh, source.Client(), io.Discard)

		_, err := im.Run(context.Background(), importer.Options{
			Repo: "senshinya/blog", Categories: []string{"Announcements"}, SiteOrigin: source.URL,
		})
		require.NoError(t, err)
		assert.Zero(t, targetCalls.Load())
	})

	t.Run("hostname case and explicit default port are the same origin", func(t *testing.T) {
		st := storetest.Open(t)
		f := pageOnlyFixture()
		gh := f.server(t)
		defer gh.Close()
		var siteCalls atomic.Int32
		client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			siteCalls.Add(1)
			if req.URL.Path == "/posts/hello" {
				return redirectResponse(req, "http://example.TEST:80/title"), nil
			}
			return htmlResponse(req, "Equivalent origin"), nil
		})}
		im := newImporter(t, st, gh, client, io.Discard)

		_, err := im.Run(context.Background(), importer.Options{
			Repo: "senshinya/blog", Categories: []string{"Announcements"}, SiteOrigin: "HTTP://EXAMPLE.test",
		})
		require.NoError(t, err)
		assert.Equal(t, int32(2), siteCalls.Load())
		page, err := st.GetPageByKey(context.Background(), "/posts/hello")
		require.NoError(t, err)
		assert.Equal(t, "Equivalent origin", page.Title)
	})

	t.Run("zero timeout gets a finite fallback and default redirect cap", func(t *testing.T) {
		st := storetest.Open(t)
		f := pageOnlyFixture()
		gh := f.server(t)
		defer gh.Close()
		var siteCalls atomic.Int32
		client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			siteCalls.Add(1)
			deadline, ok := req.Context().Deadline()
			assert.True(t, ok, "the cloned client must install a finite timeout")
			if ok {
				assert.Positive(t, time.Until(deadline))
				assert.LessOrEqual(t, time.Until(deadline), 10*time.Second)
			}
			return redirectResponse(req, "/loop"), nil
		})}
		im := newImporter(t, st, gh, client, io.Discard)

		_, err := im.Run(context.Background(), importer.Options{
			Repo: "senshinya/blog", Categories: []string{"Announcements"}, SiteOrigin: "http://example.test",
		})
		require.NoError(t, err)
		assert.Equal(t, int32(10), siteCalls.Load())
		assert.Zero(t, client.Timeout, "the fallback applies only to the clone")
	})
}

func redirectResponse(req *http.Request, location string) *http.Response {
	header := make(http.Header)
	header.Set("Location", location)
	return &http.Response{
		StatusCode: http.StatusFound,
		Header:     header,
		Body:       io.NopCloser(strings.NewReader("")),
		Request:    req,
	}
}

func htmlResponse(req *http.Request, title string) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(`<meta property="og:title" content="` + title + `">`)),
		Request:    req,
	}
}

func pageOnlyFixture() *fixture {
	f := defaultFixture()
	f.discussions["CAT1"] = onePage(map[string]any{"id": "D1", "number": 1, "title": "/posts/hello"})
	f.comments["D1"] = []fixturePage[commentNode]{{Nodes: []commentNode{}}}
	f.replies = map[string][]fixturePage[commentNode]{}
	f.reactions = map[string][]fixturePage[reactionNode]{}
	return f
}

func TestImporter_OutputErrorsBeforeWritingAndSanitizesControlCharacters(t *testing.T) {
	st := storetest.Open(t)
	f := defaultFixture()
	f.categories[0]["name"] = "Announcements\nunsafe"
	f.discussions["CAT1"] = onePage(map[string]any{"id": "D1", "number": 1, "title": "/posts/hello\n\x1b[31m"})
	gh := f.server(t)
	defer gh.Close()

	im := newImporter(t, st, gh, nil, errorWriter{})
	_, err := im.Run(context.Background(), importer.Options{Repo: "senshinya/blog", Categories: []string{"Announcements\nunsafe"}})
	require.ErrorIs(t, err, errOutput)
	var pages int
	require.NoError(t, st.QueryRow(context.Background(), `SELECT count(*) FROM pages`).Scan(&pages))
	assert.Zero(t, pages)

	var out bytes.Buffer
	im.Out = &out
	_, err = im.Run(context.Background(), importer.Options{Repo: "senshinya/blog", Categories: []string{"Announcements\nunsafe"}, DryRun: true})
	require.NoError(t, err)
	assert.NotContains(t, out.String(), "\x1b")
	assert.NotContains(t, out.String(), "Announcements\nunsafe")
}

var errOutput = errors.New("write output")

type errorWriter struct{}

func (errorWriter) Write([]byte) (int, error) { return 0, errOutput }

func TestImporter_RemoteErrorsDoNotExposeResponseBody(t *testing.T) {
	const secret = "private@example.com github_pat_secret"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, secret, http.StatusBadGateway)
	}))
	defer srv.Close()
	im := &importer.Importer{GQL: &importer.GraphQLClient{Endpoint: srv.URL, Token: "github_pat_secret", HTTP: srv.Client()}, Out: io.Discard}
	_, err := im.Run(context.Background(), importer.Options{Repo: "o/r", Categories: []string{"Announcements"}, DryRun: true})
	require.Error(t, err)
	assert.NotContains(t, err.Error(), secret)
	assert.NotContains(t, err.Error(), "private@example.com")
	assert.NotContains(t, err.Error(), "github_pat_secret")
}

func TestImporter_ContextCancellationIsPreserved(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	im := &importer.Importer{GQL: &importer.GraphQLClient{Endpoint: "http://127.0.0.1:1"}, Out: io.Discard}
	_, err := im.Run(ctx, importer.Options{Repo: "o/r", Categories: []string{"Announcements"}, DryRun: true})
	require.Error(t, err)
	assert.ErrorIs(t, err, context.Canceled)
}

func TestSummary_String(t *testing.T) {
	s := &importer.Summary{
		Categories:       []importer.CategorySummary{{Name: "Memos", Found: 3, Mapped: 2, Skipped: 1}},
		CommentsNew:      4,
		CommentsExisting: 1,
		UsersNew:         2,
		EmailsPublic:     1,
		EmailsCommit:     1,
		ReactionsNew:     5,
	}
	str := s.String()
	assert.Contains(t, str, "Memos：发现 3，映射 2，跳过 1")
	assert.Contains(t, str, "评论：新增 4，已存在 1")
	assert.Contains(t, str, "用户：新增 2")
	assert.Contains(t, str, "public_profile 1，commit 1，未解析 0")
	assert.Contains(t, str, "reaction：新增 5")

	s.DryRun = true
	s.Categories[0].Name = "Memos\n\x1b[31m"
	str = s.String()
	assert.Contains(t, str, "dry-run")
	assert.NotContains(t, str, "\x1b")
	assert.NotContains(t, str, "Memos\n")
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }
