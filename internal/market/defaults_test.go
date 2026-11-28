package market

import (
	"context"
	"testing"

	"github.com/hi-mr-wind/herald/internal/store/memstore"
)

func TestEnsureDefaultSourcesSeedsOnce(t *testing.T) {
	st := memstore.New()
	ctx := context.Background()

	n, err := EnsureDefaultSources(ctx, st, DefaultSources)
	if err != nil {
		t.Fatalf("首次写入: %v", err)
	}
	if n != len(DefaultSources) {
		t.Fatalf("首次应写入 %d 条，实际 %d", len(DefaultSources), n)
	}
	list, err := st.ListPluginSources(ctx)
	if err != nil {
		t.Fatalf("列源: %v", err)
	}
	if len(list) != len(DefaultSources) {
		t.Fatalf("源数量 = %d，期望 %d", len(list), len(DefaultSources))
	}

	// 已有源时不再写入（用户删改后重启不会复活）。
	n, err = EnsureDefaultSources(ctx, st, DefaultSources)
	if err != nil {
		t.Fatalf("二次写入: %v", err)
	}
	if n != 0 {
		t.Fatalf("已有源时不应写入，实际 %d", n)
	}
}

func TestEnsureDefaultSourcesSkipsInvalidURL(t *testing.T) {
	st := memstore.New()
	n, err := EnsureDefaultSources(context.Background(), st, []string{
		"ftp://git.example.com/acme/demo",
		"https://git.example.com/acme/demo",
		"https://git.example.com/acme/demo", // 重复地址只写一条
	})
	if err != nil {
		t.Fatalf("EnsureDefaultSources: %v", err)
	}
	if n != 1 {
		t.Fatalf("应只写入 1 条，实际 %d", n)
	}
}

func TestDefaultSourcesParse(t *testing.T) {
	for _, raw := range DefaultSources {
		ref, err := ParseSourceURL(raw)
		if err != nil {
			t.Fatalf("内置源 %s 不合法: %v", raw, err)
		}
		if ref.Owner == "" || ref.Repo == "" {
			t.Fatalf("内置源 %s 解析不完整: %+v", raw, ref)
		}
	}
}
