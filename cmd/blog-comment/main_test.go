package main

import (
	"bytes"
	"context"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRun_NoArgsPrintsUsageAndFails(t *testing.T) {
	var out bytes.Buffer
	err := run(context.Background(), nil, &out)
	require.Error(t, err)
	assert.Contains(t, out.String(), "serve")
	assert.Contains(t, out.String(), "migrate")
}

func TestRun_UnknownCommand(t *testing.T) {
	var out bytes.Buffer
	err := run(context.Background(), []string{"bogus"}, &out)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "bogus")
}

func TestRun_Version(t *testing.T) {
	var out bytes.Buffer
	require.NoError(t, run(context.Background(), []string{"version"}, &out))
	assert.Equal(t, "dev\n", out.String())
}

func TestRun_Help(t *testing.T) {
	var out bytes.Buffer
	require.NoError(t, run(context.Background(), []string{"help"}, &out))
	assert.Contains(t, out.String(), "用法")
	assert.Contains(t, out.String(), "import-giscus")
	assert.Contains(t, out.String(), "rerender")
}

func TestREADME_AdminControlPanel(t *testing.T) {
	body, err := os.ReadFile("../../README.md")
	require.NoError(t, err)

	for _, phrase := range []string{
		"/admin",
		"OWNER_GITHUB_ID",
		"GITHUB_TOKEN",
		"GitHub OAuth",
		"完整邮箱",
		"30 分钟",
		"一个维护任务",
		"Discussion",
		"全部回滚",
		"不显示密钥",
		"删除不会立即把 dead",
		"恢复时会永久取消",
		"首次创建",
		"重试不重新检查",
		"公开仓库",
		"私有仓库",
		"resource owner",
	} {
		t.Run(phrase, func(t *testing.T) {
			assert.Contains(t, string(body), phrase)
		})
	}
}
