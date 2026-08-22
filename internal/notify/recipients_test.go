package notify_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/senshinya/blog-comment/internal/notify"
	"github.com/senshinya/blog-comment/internal/store"
)

func ptr[T any](v T) *T { return &v }

func user(id, gh int64, email *string) *store.User {
	return &store.User{ID: id, GitHubID: gh, Login: "u", Email: email, NotifyReplies: true}
}

func kinds(rs []notify.Recipient) []string {
	out := []string{}
	for _, r := range rs {
		out = append(out, r.Kind+":"+r.Email)
	}
	return out
}

func TestRecipients(t *testing.T) {
	const ownerGH = 1000
	owner := user(1, ownerGH, ptr("owner-acct@x.com"))
	alice := user(2, 2, ptr("alice@x.com"))
	bob := user(3, 3, ptr("bob@x.com"))
	noEmail := user(4, 4, nil)
	optedOut := user(5, 5, ptr("out@x.com"))
	optedOut.NotifyReplies = false
	banned := user(6, 6, ptr("banned@x.com"))
	banned.BannedAt = ptr(owner.CreatedAt)

	withOwner := notify.Policy{OwnerEmail: "owner@x.com", OwnerGitHubID: ownerGH}
	noOwner := notify.Policy{OwnerGitHubID: ownerGH}

	cases := []struct {
		name   string
		p      notify.Policy
		author *store.User
		parent *store.User
		want   []string
	}{
		{"顶层评论 → 只通知博主", withOwner, alice, nil, []string{"owner_new_comment:owner@x.com"}},
		{"博主自己评论 → 不通知博主", withOwner, owner, nil, []string{}},
		{"回复别人 → 博主 + 父作者", withOwner, bob, alice, []string{"owner_new_comment:owner@x.com", "reply:alice@x.com"}},
		{"回复自己 → 只通知博主", withOwner, alice, alice, []string{"owner_new_comment:owner@x.com"}},
		{"回复博主且 OWNER_EMAIL 已配 → 只一封博主信", withOwner, alice, owner, []string{"owner_new_comment:owner@x.com"}},
		{"回复博主但 OWNER_EMAIL 未配 → 博主按普通用户收 reply", noOwner, alice, owner, []string{"reply:owner-acct@x.com"}},
		{"OWNER_EMAIL 未配 → 顶层评论无人收", noOwner, alice, nil, []string{}},
		{"父作者无邮箱 → 跳过", withOwner, bob, noEmail, []string{"owner_new_comment:owner@x.com"}},
		{"父作者退订 → 跳过", withOwner, bob, optedOut, []string{"owner_new_comment:owner@x.com"}},
		{"父作者被封禁 → 跳过", withOwner, bob, banned, []string{"owner_new_comment:owner@x.com"}},
		{"博主回复别人 → 只有 reply", withOwner, owner, alice, []string{"reply:alice@x.com"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.p.Recipients(tc.author, tc.parent, nil)
			assert.Equal(t, tc.want, kinds(got))
			for _, r := range got {
				if r.Kind == notify.KindReply {
					assert.NotNil(t, r.User, "reply 必须带收件用户")
				} else {
					assert.Nil(t, r.User)
				}
			}
		})
	}
}

func TestPageSubscriptionRecipients_PriorityDedupAndEligibility(t *testing.T) {
	const ownerGH = 1000
	author := user(20, 20, ptr("author@example.com"))
	parent := user(21, 21, ptr(" Shared@Example.com "))
	sameMailbox := user(22, 22, ptr("shared@example.COM"))
	pageOnly := user(23, 23, ptr("page@example.com"))
	noEmail := user(24, 24, nil)
	optedOut := user(25, 25, ptr("out@example.com"))
	optedOut.NotifyReplies = false
	banned := user(26, 26, ptr("banned@example.com"))
	banned.BannedAt = ptr(time.Now())
	ownerSubscriber := user(27, ownerGH, ptr("owner-account@example.com"))

	policy := notify.Policy{OwnerEmail: " OWNER@example.com ", OwnerGitHubID: ownerGH}
	got := policy.Recipients(author, parent, []store.User{
		*sameMailbox, *pageOnly, *noEmail, *optedOut, *banned, *ownerSubscriber, *author,
	})
	assert.Equal(t, []string{
		"owner_new_comment:OWNER@example.com",
		"reply:Shared@Example.com",
		"page_subscription:page@example.com",
	}, kinds(got))
	assert.Equal(t, pageOnly.ID, got[2].User.ID)
}
