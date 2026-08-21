package importer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	commentdomain "github.com/senshinya/blog-comment/internal/comment"
	"github.com/senshinya/blog-comment/internal/markdown"
	"github.com/senshinya/blog-comment/internal/store"
)

type Options struct {
	Repo       string
	Categories []string
	DryRun     bool
	SiteOrigin string
}

type CategorySummary struct {
	Name    string `json:"name"`
	Found   int    `json:"found"`
	Mapped  int    `json:"mapped"`
	Skipped int    `json:"skipped"`
}

type Summary struct {
	DryRun           bool              `json:"dry_run"`
	Categories       []CategorySummary `json:"categories"`
	CommentsNew      int               `json:"comments_new"`
	CommentsExisting int               `json:"comments_existing"`
	UsersNew         int               `json:"users_new"`
	EmailsPublic     int               `json:"emails_public"`
	EmailsCommit     int               `json:"emails_commit"`
	EmailsNone       int               `json:"emails_none"`
	ReactionsNew     int               `json:"reactions_new"`
}

func (s *Summary) String() string {
	var b strings.Builder
	if s.DryRun {
		b.WriteString("导入汇总（dry-run，未写库）：\n")
	} else {
		b.WriteString("导入汇总：\n")
	}
	for _, category := range s.Categories {
		fmt.Fprintf(&b, "  分类 %s：发现 %d，映射 %d，跳过 %d\n",
			sanitizeLogText(category.Name), category.Found, category.Mapped, category.Skipped)
	}
	fmt.Fprintf(&b, "  评论：新增 %d，已存在 %d\n", s.CommentsNew, s.CommentsExisting)
	fmt.Fprintf(&b, "  用户：新增 %d\n", s.UsersNew)
	fmt.Fprintf(&b, "  邮箱：public_profile %d，commit %d，未解析 %d\n", s.EmailsPublic, s.EmailsCommit, s.EmailsNone)
	fmt.Fprintf(&b, "  reaction：新增 %d\n", s.ReactionsNew)
	return b.String()
}

// Importer 把 GitHub Discussions 导入本服务。Store 在 DryRun 时可为 nil。
type Importer struct {
	Store    *store.Store
	GQL      *GraphQLClient
	HTTP     *http.Client
	Log      *slog.Logger
	Out      io.Writer
	Reporter Reporter
}

type connection[T any] struct {
	PageInfo *pageInfo `json:"pageInfo"`
	Nodes    []*T      `json:"nodes"`
}

type ghDiscussion struct {
	ID     string `json:"id"`
	Number int    `json:"number"`
	Title  string `json:"title"`
}

// ghActor 对应 author { __typename ...UserFields }；非 User 和 null 都归 ghost。
type ghActor struct {
	Typename string `json:"__typename"`
	ghUser
}

type ghComment struct {
	ID           string     `json:"id"`
	Body         string     `json:"body"`
	CreatedAt    time.Time  `json:"createdAt"`
	LastEditedAt *time.Time `json:"lastEditedAt"`
	Author       *ghActor   `json:"author"`
}

type ghReaction struct {
	Content   string    `json:"content"`
	CreatedAt time.Time `json:"createdAt"`
	User      *ghUser   `json:"user"`
}

type commentData struct {
	ghComment
	Replies   []commentData
	Reactions []ghReaction
	BodyMD    string
	BodyHTML  string
}

type discussionData struct {
	Key       string
	Title     string
	Comments  []commentData
	Reactions []ghReaction
}

type runState struct {
	sum        *Summary
	resolver   *emailResolver
	userIDs    map[int64]int64
	emailSeen  map[int64]bool
	siteOrigin string
	siteHTTP   *http.Client
}

type importDelta struct {
	commentsNew      int
	commentsExisting int
	usersNew         int
	reactionsNew     int
	userIDs          map[int64]int64
}

const siteHTTPFallbackTimeout = 10 * time.Second

type originIdentity struct {
	scheme   string
	hostname string
	port     string
}

func prepareSiteHTTP(rawOrigin string, client *http.Client) (string, *http.Client, error) {
	if rawOrigin == "" {
		return "", nil, nil
	}
	originURL, err := url.Parse(rawOrigin)
	if err != nil || strings.TrimSpace(rawOrigin) != rawOrigin || originURL.Opaque != "" ||
		originURL.User != nil || originURL.Host == "" || originURL.Hostname() == "" ||
		(originURL.Scheme != "http" && originURL.Scheme != "https") ||
		(originURL.EscapedPath() != "" && originURL.EscapedPath() != "/") ||
		originURL.RawQuery != "" || originURL.ForceQuery || originURL.Fragment != "" ||
		strings.Contains(rawOrigin, "#") || strings.HasSuffix(originURL.Host, ":") {
		return "", nil, errors.New("SiteOrigin 必须是无凭据、路径、查询和片段的绝对 http(s) origin")
	}
	allowedOrigin, ok := effectiveOrigin(originURL)
	if !ok {
		return "", nil, errors.New("SiteOrigin 包含无效端口")
	}
	if client == nil {
		return "", nil, errors.New("配置 SiteOrigin 时需要 HTTP 客户端")
	}

	cloned := *client
	if cloned.Timeout <= 0 {
		cloned.Timeout = siteHTTPFallbackTimeout
	}
	callerRedirectPolicy := cloned.CheckRedirect
	cloned.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		redirectOrigin, valid := effectiveOrigin(req.URL)
		if !valid || redirectOrigin != allowedOrigin {
			return errors.New("页面标题抓取拒绝跨 origin 重定向")
		}
		if callerRedirectPolicy != nil {
			return callerRedirectPolicy(req, via)
		}
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		return nil
	}
	canonicalOrigin := strings.ToLower(originURL.Scheme) + "://" + originURL.Host
	return canonicalOrigin, &cloned, nil
}

func effectiveOrigin(value *url.URL) (originIdentity, bool) {
	if value == nil {
		return originIdentity{}, false
	}
	scheme := strings.ToLower(value.Scheme)
	if scheme != "http" && scheme != "https" {
		return originIdentity{}, false
	}
	hostname := strings.ToLower(value.Hostname())
	if hostname == "" {
		return originIdentity{}, false
	}
	port := value.Port()
	if port == "" {
		if scheme == "http" {
			port = "80"
		} else {
			port = "443"
		}
	} else {
		portNumber, err := strconv.Atoi(port)
		if err != nil || portNumber < 1 || portNumber > 65535 {
			return originIdentity{}, false
		}
		port = strconv.Itoa(portNumber)
	}
	return originIdentity{scheme: scheme, hostname: hostname, port: port}, true
}

func splitRepo(repo string) (string, string, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", "", fmt.Errorf("--repo 必须是 owner/name 形式，收到 %q", repo)
	}
	return owner, name, nil
}

// Run 按 Categories 的给定顺序拉取 Discussions；每个 Discussion 单独原子写入。
func (im *Importer) Run(ctx context.Context, opts Options) (*Summary, error) {
	if ctx == nil {
		return nil, errors.New("context 不能为空")
	}
	owner, name, err := splitRepo(opts.Repo)
	if err != nil {
		return nil, err
	}
	if len(opts.Categories) == 0 {
		return nil, errors.New("至少指定一个 --category")
	}
	if im.GQL == nil {
		return nil, errors.New("需要 GraphQL 客户端")
	}
	if !opts.DryRun && im.Store == nil {
		return nil, errors.New("非 dry-run 需要 database 连接")
	}
	siteOrigin, siteHTTP, err := prepareSiteHTTP(opts.SiteOrigin, im.HTTP)
	if err != nil {
		return nil, err
	}

	logger := im.Log
	if logger == nil {
		logger = slog.Default()
	}
	out := im.Out
	if out == nil {
		out = io.Discard
	}
	state := &runState{
		sum:        &Summary{DryRun: opts.DryRun},
		resolver:   newEmailResolver(im.GQL, logger),
		userIDs:    make(map[int64]int64),
		siteOrigin: siteOrigin,
		siteHTTP:   siteHTTP,
	}

	categoryIDs, err := im.categoryIDs(ctx, owner, name, opts.Categories)
	if err != nil {
		return nil, err
	}
	for _, categoryName := range opts.Categories {
		categorySummary := CategorySummary{Name: categoryName}
		err := im.paginate(ctx, "Discussions", func(after *string) (*pageInfo, error) {
			var response struct {
				Repository *struct {
					Discussions *connection[ghDiscussion] `json:"discussions"`
				} `json:"repository"`
			}
			variables := map[string]any{"owner": owner, "name": name, "category": categoryIDs[categoryName]}
			if after != nil {
				variables["after"] = *after
			}
			if err := im.gqlDo(ctx, "Discussions", queryDiscussions, variables, &response); err != nil {
				return nil, err
			}
			if response.Repository == nil || response.Repository.Discussions == nil {
				return nil, errors.New("GraphQL Discussions 响应缺少 repository.discussions")
			}
			if response.Repository.Discussions.Nodes == nil {
				return nil, errors.New("GraphQL Discussions 响应的 nodes 为 null")
			}
			for _, discussion := range response.Repository.Discussions.Nodes {
				if discussion == nil {
					return nil, errors.New("GraphQL Discussions 响应包含 null node")
				}
				categorySummary.Found++
				key, ok := MapTitle(categoryName, discussion.Title)
				if !ok {
					categorySummary.Skipped++
					if err := writeMapping(out, categoryName, discussion, "跳过（标题不符合映射规则）"); err != nil {
						return nil, err
					}
					if err := reportImport(ctx, im.Reporter, ImportProgress{
						Phase: ImportPhaseMapping, Outcome: ImportOutcomeSkipped,
						Category: categoryName, DiscussionNumber: discussion.Number, Title: discussion.Title,
					}); err != nil {
						return nil, err
					}
					continue
				}
				categorySummary.Mapped++
				if err := writeMapping(out, categoryName, discussion, key); err != nil {
					return nil, err
				}
				if err := reportImport(ctx, im.Reporter, ImportProgress{
					Phase: ImportPhaseMapping, Outcome: ImportOutcomeMapped,
					Category: categoryName, DiscussionNumber: discussion.Number, Title: discussion.Title, PageKey: key,
				}); err != nil {
					return nil, err
				}
				if opts.DryRun {
					continue
				}
				if err := im.importDiscussion(ctx, state, *discussion, key); err != nil {
					return nil, fmt.Errorf("导入 #%d (%s): %w", discussion.Number, key, err)
				}
			}
			return response.Repository.Discussions.PageInfo, nil
		})
		if err != nil {
			return nil, err
		}
		state.sum.Categories = append(state.sum.Categories, categorySummary)
		if err := reportImport(ctx, im.Reporter, ImportProgress{
			Phase: ImportPhaseCategory, Outcome: ImportOutcomeCompleted,
			Category: categorySummary.Name, Found: categorySummary.Found,
			Mapped: categorySummary.Mapped, Skipped: categorySummary.Skipped,
		}); err != nil {
			return nil, err
		}
	}
	if err := reportImport(ctx, im.Reporter, ImportProgress{
		Phase: ImportPhaseSummary, Outcome: ImportOutcomeCompleted, Summary: state.sum,
	}); err != nil {
		return nil, err
	}
	return state.sum, nil
}

func writeMapping(out io.Writer, category string, discussion *ghDiscussion, result string) error {
	_, err := fmt.Fprintf(out, "[%s] #%d %q → %s\n",
		sanitizeLogText(category), discussion.Number, discussion.Title, result)
	if err != nil {
		return fmt.Errorf("写导入输出: %w", err)
	}
	return nil
}

func (im *Importer) gqlDo(ctx context.Context, operation, query string, variables map[string]any, out any) error {
	if err := im.GQL.Do(ctx, operation, query, variables, out); err != nil {
		switch {
		case ctx.Err() != nil:
			return fmt.Errorf("GitHub GraphQL %s: %w", operation, ctx.Err())
		case errors.Is(err, context.Canceled):
			return fmt.Errorf("GitHub GraphQL %s: %w", operation, context.Canceled)
		case errors.Is(err, context.DeadlineExceeded):
			return fmt.Errorf("GitHub GraphQL %s: %w", operation, context.DeadlineExceeded)
		default:
			// Remote errors and HTTP bodies may contain tokens, private emails, or user content.
			return fmt.Errorf("GitHub GraphQL %s 请求失败", operation)
		}
	}
	return nil
}

func (im *Importer) categoryIDs(ctx context.Context, owner, name string, wanted []string) (map[string]string, error) {
	var response struct {
		Repository *struct {
			DiscussionCategories *struct {
				Nodes []*struct {
					ID   string `json:"id"`
					Name string `json:"name"`
				} `json:"nodes"`
			} `json:"discussionCategories"`
		} `json:"repository"`
	}
	if err := im.gqlDo(ctx, "Categories", queryCategories, map[string]any{"owner": owner, "name": name}, &response); err != nil {
		return nil, err
	}
	if response.Repository == nil || response.Repository.DiscussionCategories == nil {
		return nil, errors.New("GraphQL Categories 响应缺少 repository.discussionCategories")
	}
	if response.Repository.DiscussionCategories.Nodes == nil {
		return nil, errors.New("GraphQL Categories 响应的 nodes 为 null")
	}
	byName := make(map[string]string)
	for _, category := range response.Repository.DiscussionCategories.Nodes {
		if category == nil {
			return nil, errors.New("GraphQL Categories 响应包含 null node")
		}
		if category.ID == "" {
			return nil, errors.New("GraphQL Categories 响应包含空 id")
		}
		byName[category.Name] = category.ID
	}
	ids := make(map[string]string, len(wanted))
	for _, category := range wanted {
		id, ok := byName[category]
		if !ok {
			return nil, fmt.Errorf("仓库里没有名为 %q 的 Discussion 分类", category)
		}
		ids[category] = id
	}
	return ids, nil
}

func (im *Importer) paginate(ctx context.Context, operation string, fetch func(after *string) (*pageInfo, error)) error {
	var after *string
	seen := make(map[string]struct{})
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		info, err := fetch(after)
		if err != nil {
			return err
		}
		if info == nil {
			return fmt.Errorf("GraphQL %s 响应的 pageInfo 为 null", operation)
		}
		if !info.HasNextPage {
			return nil
		}
		cursor := info.EndCursor
		if cursor == "" {
			return fmt.Errorf("GraphQL %s 分页 cursor 为空", operation)
		}
		if _, exists := seen[cursor]; exists {
			return fmt.Errorf("GraphQL %s 分页 cursor 重复", operation)
		}
		seen[cursor] = struct{}{}
		after = &cursor
	}
}

// importDiscussion completes all HTTP work before opening its transaction.
func (im *Importer) importDiscussion(ctx context.Context, state *runState, discussion ghDiscussion, key string) error {
	data, err := im.fetchDiscussion(ctx, discussion, key)
	if err != nil {
		return err
	}
	if err := prepareDiscussionBodies(data); err != nil {
		return err
	}
	if state.siteOrigin != "" {
		data.Title = FetchOGTitle(ctx, state.siteHTTP, state.siteOrigin+key)
	}

	params := make(map[int64]store.ImportUserParams)
	for _, actor := range collectActors(data) {
		param := im.userParams(ctx, state, actor)
		params[param.GitHubID] = param
	}

	delta := importDelta{userIDs: make(map[int64]int64)}
	err = im.Store.Tx(ctx, func(tx *store.Store) error {
		page, err := tx.UpsertPage(ctx, data.Key, data.Title)
		if err != nil {
			return err
		}

		ensureUser := func(githubID int64) (int64, error) {
			if githubID == 0 {
				githubID = GhostGitHubID
			}
			if id, ok := state.userIDs[githubID]; ok {
				return id, nil
			}
			if id, ok := delta.userIDs[githubID]; ok {
				return id, nil
			}
			param, ok := params[githubID]
			if !ok {
				return 0, fmt.Errorf("缺少 github_id=%d 的导入用户参数", githubID)
			}
			user, created, err := tx.UpsertUserFromImport(ctx, param)
			if err != nil {
				return 0, err
			}
			if created {
				delta.usersNew++
			}
			delta.userIDs[githubID] = user.ID
			return user.ID, nil
		}

		writeReactions := func(target store.Target, reactions []ghReaction) error {
			for _, reaction := range reactions {
				emoji, ok := MapReaction(reaction.Content)
				if !ok || reaction.User == nil {
					continue
				}
				userID, err := ensureUser(userGitHubID(reaction.User))
				if err != nil {
					return err
				}
				inserted, err := tx.InsertReactionIfAbsent(ctx, userID, target, emoji, reaction.CreatedAt)
				if err != nil {
					return err
				}
				if inserted {
					delta.reactionsNew++
				}
			}
			return nil
		}

		writeComment := func(comment commentData, parentID *int64, depth int) (*store.Comment, error) {
			userID, err := ensureUser(actorGitHubID(comment.Author))
			if err != nil {
				return nil, err
			}
			nodeID := comment.ID
			createdAt := comment.CreatedAt
			stored, inserted, err := tx.InsertCommentIfAbsent(ctx, store.InsertCommentParams{
				PageID:       page.ID,
				ParentID:     parentID,
				UserID:       userID,
				Depth:        depth,
				BodyMD:       comment.BodyMD,
				BodyHTML:     comment.BodyHTML,
				CreatedAt:    &createdAt,
				EditedAt:     comment.LastEditedAt,
				GitHubNodeID: &nodeID,
			})
			if err != nil {
				return nil, err
			}
			if inserted {
				delta.commentsNew++
			} else {
				if stored.PageID != page.ID || stored.Depth != depth || !sameOptionalID(stored.ParentID, parentID) {
					return nil, errors.New("github_node_id 冲突的评论结构与本次导入不一致")
				}
				delta.commentsExisting++
			}
			if err := writeReactions(store.Target{Type: store.TargetComment, ID: stored.ID}, comment.Reactions); err != nil {
				return nil, err
			}
			return stored, nil
		}

		for _, comment := range data.Comments {
			stored, err := writeComment(comment, nil, 0)
			if err != nil {
				return err
			}
			for _, reply := range comment.Replies {
				if _, err := writeComment(reply, &stored.ID, 1); err != nil {
					return err
				}
			}
		}
		return writeReactions(store.Target{Type: store.TargetPage, ID: page.ID}, data.Reactions)
	})
	if err != nil {
		return err
	}
	// Transaction-derived state becomes visible only after Commit succeeds.
	for githubID, userID := range delta.userIDs {
		state.userIDs[githubID] = userID
	}
	state.sum.CommentsNew += delta.commentsNew
	state.sum.CommentsExisting += delta.commentsExisting
	state.sum.UsersNew += delta.usersNew
	state.sum.ReactionsNew += delta.reactionsNew
	return nil
}

func prepareDiscussionBodies(discussion *discussionData) error {
	prepare := func(data *commentData) error {
		body, err := commentdomain.NormalizeBody(data.Body)
		if err != nil {
			return fmt.Errorf("导入评论正文不合法: %w", err)
		}
		bodyHTML, err := markdown.Render(body)
		if err != nil {
			return fmt.Errorf("渲染导入评论 Markdown: %w", err)
		}
		data.BodyMD = body
		data.BodyHTML = bodyHTML
		return nil
	}
	for i := range discussion.Comments {
		if err := prepare(&discussion.Comments[i]); err != nil {
			return err
		}
		for j := range discussion.Comments[i].Replies {
			if err := prepare(&discussion.Comments[i].Replies[j]); err != nil {
				return err
			}
		}
	}
	return nil
}

func (im *Importer) fetchDiscussion(ctx context.Context, discussion ghDiscussion, key string) (*discussionData, error) {
	data := &discussionData{Key: key}
	var err error
	data.Reactions, err = im.fetchReactions(ctx, "DiscussionReactions", queryDiscussionReactions, discussion.ID)
	if err != nil {
		return nil, err
	}
	comments, err := im.fetchComments(ctx, "Comments", queryComments, "comments", discussion.ID)
	if err != nil {
		return nil, err
	}
	for _, comment := range comments {
		commentRecord := commentData{ghComment: comment}
		commentRecord.Reactions, err = im.fetchReactions(ctx, "CommentReactions", queryCommentReactions, comment.ID)
		if err != nil {
			return nil, err
		}
		replies, err := im.fetchComments(ctx, "Replies", queryReplies, "replies", comment.ID)
		if err != nil {
			return nil, err
		}
		for _, reply := range replies {
			replyData := commentData{ghComment: reply}
			replyData.Reactions, err = im.fetchReactions(ctx, "CommentReactions", queryCommentReactions, reply.ID)
			if err != nil {
				return nil, err
			}
			commentRecord.Replies = append(commentRecord.Replies, replyData)
		}
		data.Comments = append(data.Comments, commentRecord)
	}
	return data, nil
}

func (im *Importer) fetchComments(ctx context.Context, operation, query, field, nodeID string) ([]ghComment, error) {
	var all []ghComment
	err := im.paginate(ctx, operation, func(after *string) (*pageInfo, error) {
		var response struct {
			Node *struct {
				Comments *connection[ghComment] `json:"comments"`
				Replies  *connection[ghComment] `json:"replies"`
			} `json:"node"`
		}
		variables := map[string]any{"id": nodeID}
		if after != nil {
			variables["after"] = *after
		}
		if err := im.gqlDo(ctx, operation, query, variables, &response); err != nil {
			return nil, err
		}
		if response.Node == nil {
			return nil, fmt.Errorf("GraphQL %s 响应的 node 为 null", operation)
		}
		var conn *connection[ghComment]
		switch field {
		case "comments":
			conn = response.Node.Comments
		case "replies":
			conn = response.Node.Replies
		default:
			return nil, fmt.Errorf("未知 comment 连接 %q", field)
		}
		if conn == nil {
			return nil, fmt.Errorf("GraphQL %s 响应缺少 %s", operation, field)
		}
		if conn.Nodes == nil {
			return nil, fmt.Errorf("GraphQL %s 响应的 nodes 为 null", operation)
		}
		for _, comment := range conn.Nodes {
			if comment == nil {
				return nil, fmt.Errorf("GraphQL %s 响应包含 null node", operation)
			}
			all = append(all, *comment)
		}
		return conn.PageInfo, nil
	})
	return all, err
}

func (im *Importer) fetchReactions(ctx context.Context, operation, query, nodeID string) ([]ghReaction, error) {
	var all []ghReaction
	err := im.paginate(ctx, operation, func(after *string) (*pageInfo, error) {
		var response struct {
			Node *struct {
				Reactions *connection[ghReaction] `json:"reactions"`
			} `json:"node"`
		}
		variables := map[string]any{"id": nodeID}
		if after != nil {
			variables["after"] = *after
		}
		if err := im.gqlDo(ctx, operation, query, variables, &response); err != nil {
			return nil, err
		}
		if response.Node == nil || response.Node.Reactions == nil {
			return nil, fmt.Errorf("GraphQL %s 响应缺少 node.reactions", operation)
		}
		if response.Node.Reactions.Nodes == nil {
			return nil, fmt.Errorf("GraphQL %s 响应的 nodes 为 null", operation)
		}
		for _, reaction := range response.Node.Reactions.Nodes {
			if reaction == nil {
				return nil, fmt.Errorf("GraphQL %s 响应包含 null node", operation)
			}
			all = append(all, *reaction)
		}
		return response.Node.Reactions.PageInfo, nil
	})
	return all, err
}

func sameOptionalID(left, right *int64) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}

func collectActors(discussion *discussionData) []*ghActor {
	seen := make(map[int64]bool)
	var actors []*ghActor
	add := func(actor *ghActor) {
		githubID := actorGitHubID(actor)
		if seen[githubID] {
			return
		}
		seen[githubID] = true
		actors = append(actors, actor)
	}
	addUser := func(user *ghUser) {
		if user == nil {
			return
		}
		add(&ghActor{Typename: "User", ghUser: *user})
	}
	addReactionUser := func(reaction ghReaction) {
		if _, ok := MapReaction(reaction.Content); ok {
			addUser(reaction.User)
		}
	}
	for _, reaction := range discussion.Reactions {
		addReactionUser(reaction)
	}
	for _, comment := range discussion.Comments {
		add(comment.Author)
		for _, reaction := range comment.Reactions {
			addReactionUser(reaction)
		}
		for _, reply := range comment.Replies {
			add(reply.Author)
			for _, reaction := range reply.Reactions {
				addReactionUser(reaction)
			}
		}
	}
	return actors
}

func actorGitHubID(actor *ghActor) int64 {
	if actor == nil || actor.Typename != "User" || actor.DatabaseID == 0 {
		return GhostGitHubID
	}
	return actor.DatabaseID
}

func userGitHubID(user *ghUser) int64 {
	if user == nil || user.DatabaseID == 0 {
		return GhostGitHubID
	}
	return user.DatabaseID
}

func (im *Importer) userParams(ctx context.Context, state *runState, actor *ghActor) store.ImportUserParams {
	githubID := actorGitHubID(actor)
	if githubID == GhostGitHubID {
		if !state.seenEmail(githubID) {
			state.sum.EmailsNone++
		}
		return store.ImportUserParams{
			GitHubID: GhostGitHubID, Login: GhostLogin, AvatarURL: GhostAvatarURL,
		}
	}

	name := ""
	if actor.Name != nil {
		name = *actor.Name
	}
	param := store.ImportUserParams{
		GitHubID: githubID, Login: actor.Login, Name: name, AvatarURL: actor.AvatarURL,
	}
	first := !state.seenEmail(githubID)
	resolved := state.resolver.Resolve(ctx, actor.ghUser)
	param.Email, param.EmailSource = resolved.Email, resolved.Source
	if first {
		switch {
		case resolved.Source == nil:
			state.sum.EmailsNone++
		case *resolved.Source == "public_profile":
			state.sum.EmailsPublic++
		case *resolved.Source == "commit":
			state.sum.EmailsCommit++
		}
	}
	return param
}

func (state *runState) seenEmail(githubID int64) bool {
	if state.emailSeen == nil {
		state.emailSeen = make(map[int64]bool)
	}
	if state.emailSeen[githubID] {
		return true
	}
	state.emailSeen[githubID] = true
	return false
}
