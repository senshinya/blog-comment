package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"
	"unicode"

	"github.com/senshinya/blog-comment/internal/importer"
	"github.com/senshinya/blog-comment/internal/store"
)

// runImportGiscus 把 GitHub Discussions（giscus 数据）导入数据库。
//
//	GITHUB_TOKEN=… blog-comment import-giscus --repo owner/name --category Announcements --category Memos [--dry-run]
func runImportGiscus(ctx context.Context, args []string, stdout io.Writer) error {
	if stdout == nil {
		stdout = io.Discard
	}
	fs := flag.NewFlagSet("import-giscus", flag.ContinueOnError)
	fs.SetOutput(stdout)
	repo := fs.String("repo", "", "GitHub 仓库，owner/name")
	var categories []string
	seenCategories := make(map[string]struct{})
	fs.Func("category", "Discussion 分类名，可重复", func(s string) error {
		s = strings.TrimSpace(s)
		if s == "" {
			return nil
		}
		if _, exists := seenCategories[s]; exists {
			return nil
		}
		seenCategories[s] = struct{}{}
		categories = append(categories, s)
		return nil
	})
	dryRun := fs.Bool("dry-run", false, "只打印映射与汇总，不写库")
	if err := fs.Parse(args); err != nil {
		return err
	}
	repoName := strings.TrimSpace(*repo)
	if repoName == "" {
		return errors.New("缺少 --repo owner/name")
	}
	if len(categories) == 0 {
		return errors.New("至少指定一个 --category")
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("多余参数: %s", strings.Join(fs.Args(), " "))
	}
	token := os.Getenv("GITHUB_TOKEN")
	if token == "" {
		return errors.New("GITHUB_TOKEN 未设置")
	}
	if strings.IndexFunc(token, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return errors.New("GITHUB_TOKEN 不能包含空白或控制字符")
	}

	var databaseURL string
	if !*dryRun {
		var err error
		databaseURL, err = databaseURLFromEnv()
		if err != nil {
			return fmt.Errorf("%w（--dry-run 可不连库）", err)
		}
	}

	endpoint := os.Getenv("GITHUB_GRAPHQL_URL")
	if endpoint == "" {
		endpoint = importer.DefaultGitHubGraphQLURL
	}
	endpoint, err := importer.ValidateGraphQLEndpoint(endpoint)
	if err != nil {
		return err
	}

	var st *store.Store
	if !*dryRun {
		if st, err = openCommandDatabase(ctx, databaseURL); err != nil {
			return err
		}
		defer st.Close()
	}

	im := &importer.Importer{
		Store: st,
		GQL: &importer.GraphQLClient{
			Endpoint: endpoint,
			Token:    token,
			HTTP:     importer.NewGraphQLHTTPClient(),
		},
		HTTP: &http.Client{Timeout: 10 * time.Second},
		Log:  slog.Default(),
		Out:  stdout,
	}
	sum, err := im.Run(ctx, importer.Options{
		Repo:       repoName,
		Categories: categories,
		DryRun:     *dryRun,
		SiteOrigin: os.Getenv("SITE_ORIGIN"),
	})
	if err != nil {
		return err
	}
	if _, err := fmt.Fprint(stdout, sum.String()); err != nil {
		return fmt.Errorf("写导入汇总: %w", err)
	}
	return nil
}
