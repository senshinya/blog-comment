package main

import (
	"io"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/config"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

func TestBuildNotify(t *testing.T) {
	st := storetest.Open(t)
	cfg := &config.Config{OwnerEmail: "o@x.com", OwnerGitHubID: 1, SiteOrigin: "https://b", PublicURL: "https://c", SessionSecret: []byte("0123456789abcdef0123456789abcdef"),
		SMTP: config.SMTP{Host: "localhost", Port: 1025, From: "x@y"}}
	n, w := buildNotify(cfg, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NotNil(t, n)
	require.NotNil(t, w)
	assert.NotPanics(t, n.Wake, "Notifier 的 Wake 已接到 worker")
}
