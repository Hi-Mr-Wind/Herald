package retention

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 冷备：写文件成功后删库行；文件内容含消息/运行全量 JSON。
func TestArchiveWritesThenDeletes(t *testing.T) {
	j, st := newTestJob(t)
	ctx := context.Background()
	dir := t.TempDir()
	seedMessage(t, st, "msg_old", fixedNow.AddDate(0, 0, -5))
	seedMessage(t, st, "msg_new", fixedNow.AddDate(0, 0, -1))
	seedRun(t, st, "run_old", fixedNow.AddDate(0, 0, -5))
	seedRun(t, st, "run_new", fixedNow.AddDate(0, 0, -1))
	setRetention(t, st, ActionArchive, 3, 0, dir)

	rep, err := j.Sweep(ctx)
	if err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if rep.Messages != 1 || rep.Runs != 1 || rep.Skipped != 0 {
		t.Fatalf("report = %+v, want messages=1 runs=1 skipped=0", rep)
	}
	if rep.Bytes <= 0 {
		t.Fatalf("应统计写入字节: %+v", rep)
	}

	mustGoneMessage(t, st, "msg_old")
	mustExistMessage(t, st, "msg_new")
	mustGoneRun(t, st, "run_old")
	mustExistRun(t, st, "run_new")

	msgLines := readJSONL(t, filepath.Join(dir, "messages-20261126.jsonl"))
	runLines := readJSONL(t, filepath.Join(dir, "runs-20261126.jsonl"))
	if len(msgLines) != 1 || len(runLines) != 1 {
		t.Fatalf("文件行数 = 消息 %d / 运行 %d, want 1/1", len(msgLines), len(runLines))
	}

	// 消息行含全量 JSON（消息+投递+尝试）。
	var exp messageExport
	if err := json.Unmarshal([]byte(msgLines[0]), &exp); err != nil {
		t.Fatalf("解析消息行: %v", err)
	}
	if exp.Message.ID != "msg_old" || exp.Message.Payload["body"] != "hello-msg_old" {
		t.Fatalf("消息内容错误: %+v", exp.Message)
	}
	if len(exp.Deliveries) != 1 || exp.Deliveries[0].ID != "ob-msg_old" {
		t.Fatalf("投递内容错误: %+v", exp.Deliveries)
	}
	if len(exp.Attempts["ob-msg_old"]) != 1 || exp.Attempts["ob-msg_old"][0].Error != "boom-msg_old" {
		t.Fatalf("尝试内容错误: %+v", exp.Attempts)
	}

	// 运行行含节点记录（与 DeleteRunCascade 删除范围对齐）。
	var rexp runExport
	if err := json.Unmarshal([]byte(runLines[0]), &rexp); err != nil {
		t.Fatalf("解析运行行: %v", err)
	}
	if rexp.Run.ID != "run_old" {
		t.Fatalf("运行内容错误: %+v", rexp.Run)
	}
	if len(rexp.NodeRuns) != 1 || rexp.NodeRuns[0].NodeID != "n1" {
		t.Fatalf("节点记录错误: %+v", rexp.NodeRuns)
	}

	// 追加语义：再冷备一条新过期记录，落在同一文件。
	seedMessage(t, st, "msg_extra", fixedNow.AddDate(0, 0, -4))
	if _, err := j.Sweep(ctx); err != nil {
		t.Fatalf("Sweep(2): %v", err)
	}
	if got := len(readJSONL(t, filepath.Join(dir, "messages-20261126.jsonl"))); got != 2 {
		t.Fatalf("追加后行数 = %d, want 2", got)
	}
}

// 冷备脱敏：config_snapshot 敏感键 → ***，明文凭据不出现在文件里。
func TestArchiveRedactsConfigSnapshot(t *testing.T) {
	j, st := newTestJob(t)
	dir := t.TempDir()
	seedMessage(t, st, "msg_old", fixedNow.AddDate(0, 0, -5))
	setRetention(t, st, ActionArchive, 3, 0, dir)

	if _, err := j.Sweep(context.Background()); err != nil {
		t.Fatalf("Sweep: %v", err)
	}

	raw := strings.Join(readJSONL(t, filepath.Join(dir, "messages-20261126.jsonl")), "\n")
	for _, secret := range testSecrets {
		if strings.Contains(raw, secret) {
			t.Fatalf("冷备文件泄露明文凭据 %q:\n%s", secret, raw)
		}
	}
	if !strings.Contains(raw, redactedPlaceholder) {
		t.Fatalf("冷备文件应含脱敏占位符:\n%s", raw)
	}

	// 逐键断言脱敏结果。
	var exp messageExport
	if err := json.Unmarshal([]byte(raw), &exp); err != nil {
		t.Fatalf("解析: %v", err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(exp.Deliveries[0].ConfigSnapshot, &cfg); err != nil {
		t.Fatalf("解析 config_snapshot: %v", err)
	}
	if cfg["api_key"] != "***" || cfg["password"] != "***" {
		t.Fatalf("敏感键未脱敏: %v", cfg)
	}
	nested, _ := cfg["nested"].(map[string]any)
	if nested == nil || nested["access_token"] != "***" {
		t.Fatalf("嵌套敏感键未脱敏: %v", cfg["nested"])
	}
	if cfg["region"] != "cn" {
		t.Fatalf("非敏感键被误改: %v", cfg)
	}
}

// 冷备写失败（目录不可写）→ 不删库。
func TestArchiveWriteFailureKeepsRows(t *testing.T) {
	j, st := newTestJob(t)
	ctx := context.Background()
	// target 指向已存在的普通文件：MkdirAll 失败 → 写失败 → 保留库行。
	blocked := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blocked, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	seedMessage(t, st, "msg_old", fixedNow.AddDate(0, 0, -5))
	seedRun(t, st, "run_old", fixedNow.AddDate(0, 0, -5))
	setRetention(t, st, ActionArchive, 3, 0, blocked)

	rep, err := j.Sweep(ctx)
	if err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if rep.Messages != 0 || rep.Runs != 0 || rep.Bytes != 0 {
		t.Fatalf("写失败不应删除/计字节: %+v", rep)
	}
	mustExistMessage(t, st, "msg_old")
	mustExistRun(t, st, "run_old")
}

// 目录不存在 → 创建后写入。
func TestArchiveCreatesDir(t *testing.T) {
	j, st := newTestJob(t)
	dir := filepath.Join(t.TempDir(), "sub", "deep")
	seedMessage(t, st, "msg_old", fixedNow.AddDate(0, 0, -5))
	setRetention(t, st, ActionArchive, 3, 0, dir)

	if _, err := j.Sweep(context.Background()); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if got := len(readJSONL(t, filepath.Join(dir, "messages-20261126.jsonl"))); got != 1 {
		t.Fatalf("行数 = %d, want 1", got)
	}
	mustGoneMessage(t, st, "msg_old")
}

// archive/upload 目标缺失 → 跳过并记日志，不动数据。
func TestEmptyTargetSkips(t *testing.T) {
	for _, action := range []string{ActionArchive, ActionUpload} {
		t.Run(action, func(t *testing.T) {
			j, st := newTestJob(t)
			seedMessage(t, st, "msg_old", fixedNow.AddDate(0, 0, -5))
			seedRun(t, st, "run_old", fixedNow.AddDate(0, 0, -5))
			setRetention(t, st, action, 3, 0, "")

			rep, err := j.Sweep(context.Background())
			if err != nil {
				t.Fatalf("Sweep: %v", err)
			}
			if rep.Skipped != 1 || rep.Messages != 0 || rep.Runs != 0 {
				t.Fatalf("report = %+v, want skipped=1 其余 0", rep)
			}
			mustExistMessage(t, st, "msg_old")
			mustExistRun(t, st, "run_old")
		})
	}
}
