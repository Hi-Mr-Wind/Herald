package memstore

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/store"
)

// TestAssetsCRUD 验证内容寻址资产库：写入 / 去重 / 查询 / 分页 / 删除。
func TestAssetsCRUD(t *testing.T) {
	ctx := context.Background()
	m := New()

	a1 := store.AssetRecord{
		ID: "ast_" + "aaaa", SHA256: "sha-1", Name: "chart.png",
		MIME: "image/png", Size: 1234, CreatedAt: time.Now(),
	}
	rec, created, err := m.CreateAsset(ctx, a1)
	if err != nil || !created {
		t.Fatalf("CreateAsset 首次应创建: created=%v err=%v", created, err)
	}
	if rec.ID != a1.ID || rec.Name != "chart.png" {
		t.Fatalf("CreateAsset 返回记录不符: %+v", rec)
	}

	// 同内容（sha256）重复上传 → 返回原条目、created=false、不改名。
	dup := a1
	dup.Name = "renamed.png"
	rec2, created2, err := m.CreateAsset(ctx, dup)
	if err != nil {
		t.Fatalf("CreateAsset 重复: %v", err)
	}
	if created2 {
		t.Fatal("重复内容不应 created=true")
	}
	if rec2.ID != a1.ID || rec2.Name != "chart.png" {
		t.Fatalf("重复上传应返回原条目（原名）, got %+v", rec2)
	}

	// ID 相同、内容不同（理论不可达）→ ErrConflict。
	clash := store.AssetRecord{ID: a1.ID, SHA256: "sha-2", Name: "x", MIME: "image/png", CreatedAt: time.Now()}
	if _, _, err := m.CreateAsset(ctx, clash); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("ID 冲突应 ErrConflict, got %v", err)
	}

	// GetAsset / GetAssetBySHA256。
	got, err := m.GetAsset(ctx, a1.ID)
	if err != nil || got.SHA256 != "sha-1" {
		t.Fatalf("GetAsset: %+v err=%v", got, err)
	}
	bySHA, err := m.GetAssetBySHA256(ctx, "sha-1")
	if err != nil || bySHA.ID != a1.ID {
		t.Fatalf("GetAssetBySHA256: %+v err=%v", bySHA, err)
	}
	if _, err := m.GetAsset(ctx, "ast_missing"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("缺失应 ErrNotFound, got %v", err)
	}

	// 第二条 + 分页/total。
	a2 := store.AssetRecord{ID: "ast_" + "bbbb", SHA256: "sha-2b", Name: "b.pdf", MIME: "application/pdf", Size: 9, CreatedAt: time.Now().Add(time.Second)}
	if _, created, err := m.CreateAsset(ctx, a2); err != nil || !created {
		t.Fatalf("CreateAsset a2: %v", err)
	}
	list, total, err := m.ListAssets(ctx, 1, 0)
	if err != nil || total != 2 || len(list) != 1 {
		t.Fatalf("ListAssets: total=%d len=%d err=%v", total, len(list), err)
	}
	if list[0].ID != a2.ID {
		t.Fatalf("应按 created_at 新→旧, got %s", list[0].ID)
	}

	// 删除 + 二次删除。
	if err := m.DeleteAsset(ctx, a1.ID); err != nil {
		t.Fatalf("DeleteAsset: %v", err)
	}
	if err := m.DeleteAsset(ctx, a1.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("重复删除应 ErrNotFound, got %v", err)
	}
	if _, err := m.GetAssetBySHA256(ctx, "sha-1"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("删除后按 sha 不应命中, got %v", err)
	}
	_, total, _ = m.ListAssets(ctx, 0, 0)
	if total != 1 {
		t.Fatalf("删除后 total 应为 1, got %d", total)
	}
}
