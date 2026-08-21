package importer

import (
	"context"
	"log/slog"
	"sort"
	"strings"
)

// ghUser 是 GraphQL 里 `... on User { id databaseId login name avatarUrl email }` 的投影。
type ghUser struct {
	ID         string  `json:"id"`         // node ID，供 commit 查询的 author.id 过滤
	DatabaseID int64   `json:"databaseId"` // 即 github_id
	Login      string  `json:"login"`
	Name       *string `json:"name"`
	AvatarURL  string  `json:"avatarUrl"`
	Email      string  `json:"email"` // 公开邮箱，可能为空串
}

const userFragment = `fragment UserFields on User { id databaseId login name avatarUrl email }`

const queryCommitEmails = `
query CommitEmails($login: String!, $id: ID!) {
  user(login: $login) {
    repositories(first: 10, orderBy: {field: PUSHED_AT, direction: DESC}, ownerAffiliations: OWNER, isFork: false) {
      nodes {
        defaultBranchRef {
          target {
            ... on Commit {
              history(first: 30, author: {id: $id}) {
                nodes { author { email } }
              }
            }
          }
        }
      }
    }
  }
}`

type resolvedEmail struct {
	Email  *string
	Source *string
}

type emailResolver struct {
	gql   *GraphQLClient
	log   *slog.Logger
	cache map[string]resolvedEmail // login → 结果
}

func newEmailResolver(gql *GraphQLClient, log *slog.Logger) *emailResolver {
	if log == nil {
		log = slog.Default()
	}
	return &emailResolver{gql: gql, log: log, cache: map[string]resolvedEmail{}}
}

// Resolve 按 §9.3 三级解析邮箱；每个 login 只解析一次。
func (r *emailResolver) Resolve(ctx context.Context, u ghUser) resolvedEmail {
	if got, ok := r.cache[u.Login]; ok {
		return got
	}
	resolved := r.resolve(ctx, u)
	r.cache[u.Login] = resolved
	return resolved
}

func (r *emailResolver) resolve(ctx context.Context, u ghUser) resolvedEmail {
	if email := strings.TrimSpace(u.Email); email != "" {
		return resolvedEmail{Email: &email, Source: stringPointer("public_profile")}
	}
	if strings.TrimSpace(u.Login) == "" || r.gql == nil {
		r.warnUnresolved(u.Login)
		return resolvedEmail{}
	}

	var out struct {
		User *struct {
			Repositories struct {
				Nodes []struct {
					DefaultBranchRef *struct {
						Target struct {
							History struct {
								Nodes []struct {
									Author struct {
										Email string `json:"email"`
									} `json:"author"`
								} `json:"nodes"`
							} `json:"history"`
						} `json:"target"`
					} `json:"defaultBranchRef"`
				} `json:"nodes"`
			} `json:"repositories"`
		} `json:"user"`
	}
	if err := r.gql.Do(ctx, "CommitEmails", queryCommitEmails, map[string]any{"login": u.Login, "id": u.ID}, &out); err != nil {
		r.warnUnresolved(u.Login)
		return resolvedEmail{}
	}
	if out.User == nil {
		return resolvedEmail{}
	}

	counts := make(map[string]int)
	for _, repository := range out.User.Repositories.Nodes {
		if repository.DefaultBranchRef == nil {
			continue
		}
		for _, commit := range repository.DefaultBranchRef.Target.History.Nodes {
			email := strings.TrimSpace(commit.Author.Email)
			comparison := strings.ToLower(email)
			if email == "" || strings.HasSuffix(comparison, "@users.noreply.github.com") {
				continue
			}
			if at := strings.LastIndexByte(email, '@'); at >= 0 {
				email = email[:at+1] + strings.ToLower(email[at+1:])
			}
			counts[email]++
		}
	}
	if len(counts) == 0 {
		return resolvedEmail{}
	}

	emails := make([]string, 0, len(counts))
	for email := range counts {
		emails = append(emails, email)
	}
	sort.Slice(emails, func(i, j int) bool {
		if counts[emails[i]] != counts[emails[j]] {
			return counts[emails[i]] > counts[emails[j]]
		}
		return emails[i] < emails[j]
	})
	return resolvedEmail{Email: &emails[0], Source: stringPointer("commit")}
}

func (r *emailResolver) warnUnresolved(login string) {
	// GraphQL 错误文本由远端控制，可能包含邮箱或 token，因此不直接写日志。
	r.log.Warn("解析 commit 邮箱失败，跳过", "login", login)
}

func stringPointer(value string) *string { return &value }
