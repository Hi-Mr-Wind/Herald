package market

import (
	"context"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/store"
)

// DefaultSources 是内置的官方插件市场源：发布包首次启动时写入数据库，
// 用户随后可以删改，或用配置 market.sources（HERALD_MARKET_SOURCES）整体替换成
// Gitee 镜像 / 自建 Git（Gitea、GitLab、Gogs 等）。
var DefaultSources = []string{
	"https://github.com/Hi-Mr-Wind/Herald",
	"https://gitee.com/MR-wind/herald",
}

// EnsureDefaultSources 在源表为空时写入默认源，返回新增条数。
// 表里已有任何源就什么都不做——用户删改过的列表在重启后不会被重新写回。
func EnsureDefaultSources(ctx context.Context, st store.Store, urls []string) (int, error) {
	existing, err := st.ListPluginSources(ctx)
	if err != nil {
		return 0, err
	}
	if len(existing) > 0 {
		return 0, nil
	}
	added := 0
	seen := map[string]bool{}
	for _, raw := range urls {
		ref, err := ParseSourceURL(raw)
		if err != nil {
			continue // 配置里的坏地址跳过，不阻断启动
		}
		if seen[ref.URL] {
			continue
		}
		seen[ref.URL] = true
		rec := store.PluginSource{
			ID:        core.NewID("src"),
			URL:       ref.URL,
			Host:      ref.Kind,
			Owner:     ref.Owner,
			Repo:      ref.Repo,
			CreatedAt: time.Now(),
		}
		if err := st.CreatePluginSource(ctx, rec); err != nil {
			return added, err
		}
		added++
	}
	return added, nil
}
