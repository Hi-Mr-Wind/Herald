package retention

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/hi-mr-wind/herald/internal/store"
)

// errUploadFailed 表示一批上传失败：库行保留、下一轮重试，
// 本轮不再继续该实体的后续批次（远端不可用时避免空转）。
var errUploadFailed = errors.New("retention: upload batch failed")

// messageExport 是单条消息的归档/上传形态（GetMessage 全量：消息+投递+尝试）。
type messageExport struct {
	Message    store.MessageRecord              `json:"message"`
	Deliveries []store.OutboxRecord             `json:"deliveries,omitempty"`
	Attempts   map[string][]store.AttemptRecord `json:"attempts,omitempty"`
}

// runExport 是单条运行的归档/上传形态（运行+节点记录，
// 与 DeleteRunCascade 的删除范围对齐）。
type runExport struct {
	Run      store.RunRecord       `json:"run"`
	NodeRuns []store.NodeRunRecord `json:"node_runs,omitempty"`
}

// ---------------------------------------------------------------------------
// delete：直接级联清理
// ---------------------------------------------------------------------------

// deleteMessages 按候选清理消息（级联 outbox/attempt）。
func (j *Job) deleteMessages(ctx context.Context, olderThan time.Time, keepNewest int) (int, int64, error) {
	var deleted int
	err := pageBatches(ctx,
		func(ctx context.Context) ([]string, error) {
			return j.st.ListMessageRetentionCandidates(ctx, olderThan, keepNewest, batchLimit)
		},
		func(ctx context.Context, ids []string) error {
			for _, id := range ids {
				if err := ctx.Err(); err != nil {
					return err
				}
				if err := j.st.DeleteMessageCascade(ctx, id); err != nil && !errors.Is(err, store.ErrNotFound) {
					j.log.Error("retention: 删除消息失败（下一轮再试）", "id", id, "err", err)
					continue
				}
				deleted++
			}
			return nil
		})
	return deleted, 0, err
}

// deleteRuns 按候选清理运行（级联 node_runs）。
func (j *Job) deleteRuns(ctx context.Context, olderThan time.Time, keepNewest int) (int, int64, error) {
	var deleted int
	err := pageBatches(ctx,
		func(ctx context.Context) ([]string, error) {
			return j.st.ListRunRetentionCandidates(ctx, olderThan, keepNewest, batchLimit)
		},
		func(ctx context.Context, ids []string) error {
			for _, id := range ids {
				if err := ctx.Err(); err != nil {
					return err
				}
				if err := j.st.DeleteRunCascade(ctx, id); err != nil && !errors.Is(err, store.ErrNotFound) {
					j.log.Error("retention: 删除运行失败（下一轮再试）", "id", id, "err", err)
					continue
				}
				deleted++
			}
			return nil
		})
	return deleted, 0, err
}

// ---------------------------------------------------------------------------
// archive：先导后删（冷备 JSONL 到本地目录）
// ---------------------------------------------------------------------------

// archiveMessages 把消息全量 JSONL 追加写入 target/messages-YYYYMMDD.jsonl，
// 写成功（Close 即落盘）才删库行；写失败保留库行，下一轮再试。
func (j *Job) archiveMessages(ctx context.Context, target string, olderThan time.Time, keepNewest int) (int, int64, error) {
	var deleted int
	var total int64
	name := "messages-" + j.now().Format("20060102") + ".jsonl"
	err := pageBatches(ctx,
		func(ctx context.Context) ([]string, error) {
			return j.st.ListMessageRetentionCandidates(ctx, olderThan, keepNewest, batchLimit)
		},
		func(ctx context.Context, ids []string) error {
			for _, id := range ids {
				if err := ctx.Err(); err != nil {
					return err
				}
				d, err := j.st.GetMessage(ctx, id)
				if err != nil {
					if errors.Is(err, store.ErrNotFound) {
						continue // 已被并发清理
					}
					j.log.Error("retention: 冷备读取消息失败（跳过该条）", "id", id, "err", err)
					continue
				}
				line, err := encodeMessageLine(d)
				if err != nil {
					j.log.Error("retention: 冷备序列化消息失败（跳过该条）", "id", id, "err", err)
					continue
				}
				if err := appendLine(target, name, line); err != nil {
					j.log.Error("retention: 冷备写入失败（保留库行，下一轮再试）", "file", filepath.Join(target, name), "id", id, "err", err)
					continue
				}
				total += int64(len(line))
				if err := j.st.DeleteMessageCascade(ctx, id); err != nil && !errors.Is(err, store.ErrNotFound) {
					j.log.Error("retention: 冷备后删除消息失败（文件已写入）", "id", id, "err", err)
					continue
				}
				deleted++
			}
			return nil
		})
	return deleted, total, err
}

// archiveRuns 把运行全量 JSONL（运行+节点记录）追加写入 target/runs-YYYYMMDD.jsonl，
// 写成功才删库行。
func (j *Job) archiveRuns(ctx context.Context, target string, olderThan time.Time, keepNewest int) (int, int64, error) {
	var deleted int
	var total int64
	name := "runs-" + j.now().Format("20060102") + ".jsonl"
	err := pageBatches(ctx,
		func(ctx context.Context) ([]string, error) {
			return j.st.ListRunRetentionCandidates(ctx, olderThan, keepNewest, batchLimit)
		},
		func(ctx context.Context, ids []string) error {
			for _, id := range ids {
				if err := ctx.Err(); err != nil {
					return err
				}
				r, nodes, err := j.st.GetRunDetail(ctx, id)
				if err != nil {
					if errors.Is(err, store.ErrNotFound) {
						continue
					}
					j.log.Error("retention: 冷备读取运行失败（跳过该条）", "id", id, "err", err)
					continue
				}
				line, err := encodeRunLine(r, nodes)
				if err != nil {
					j.log.Error("retention: 冷备序列化运行失败（跳过该条）", "id", id, "err", err)
					continue
				}
				if err := appendLine(target, name, line); err != nil {
					j.log.Error("retention: 冷备写入失败（保留库行，下一轮再试）", "file", filepath.Join(target, name), "id", id, "err", err)
					continue
				}
				total += int64(len(line))
				if err := j.st.DeleteRunCascade(ctx, id); err != nil && !errors.Is(err, store.ErrNotFound) {
					j.log.Error("retention: 冷备后删除运行失败（文件已写入）", "id", id, "err", err)
					continue
				}
				deleted++
			}
			return nil
		})
	return deleted, total, err
}

// ---------------------------------------------------------------------------
// upload：每批一个 POST（Content-Type: application/x-ndjson），2xx 才删库行
// ---------------------------------------------------------------------------

// uploadMessages 把消息 JSONL 批量 POST 到 target URL；2xx 后删库行，
// 非 2xx/网络错误保留库行、下一轮再试。
func (j *Job) uploadMessages(ctx context.Context, target string, olderThan time.Time, keepNewest int) (int, int64, error) {
	var deleted int
	var total int64
	err := pageBatches(ctx,
		func(ctx context.Context) ([]string, error) {
			return j.st.ListMessageRetentionCandidates(ctx, olderThan, keepNewest, batchLimit)
		},
		func(ctx context.Context, ids []string) error {
			var buf bytes.Buffer
			var okIDs []string
			for _, id := range ids {
				if err := ctx.Err(); err != nil {
					return err
				}
				d, err := j.st.GetMessage(ctx, id)
				if err != nil {
					if errors.Is(err, store.ErrNotFound) {
						continue
					}
					j.log.Error("retention: 上传读取消息失败（跳过该条）", "id", id, "err", err)
					continue
				}
				line, err := encodeMessageLine(d)
				if err != nil {
					j.log.Error("retention: 上传序列化消息失败（跳过该条）", "id", id, "err", err)
					continue
				}
				buf.Write(line)
				okIDs = append(okIDs, id)
			}
			if len(okIDs) == 0 {
				return nil
			}
			if err := j.postNDJSON(ctx, target, buf.Bytes()); err != nil {
				j.log.Error("retention: 上传消息批次失败（保留库行，下一轮再试）", "url", target, "count", len(okIDs), "err", err)
				return errUploadFailed
			}
			total += int64(buf.Len())
			for _, id := range okIDs {
				if err := j.st.DeleteMessageCascade(ctx, id); err != nil && !errors.Is(err, store.ErrNotFound) {
					j.log.Error("retention: 上传后删除消息失败", "id", id, "err", err)
					continue
				}
				deleted++
			}
			return nil
		})
	if errors.Is(err, errUploadFailed) {
		return deleted, total, nil // 已记录日志：行保留，下一轮重试
	}
	return deleted, total, err
}

// uploadRuns 把运行 JSONL 批量 POST 到 target URL；2xx 后删库行。
func (j *Job) uploadRuns(ctx context.Context, target string, olderThan time.Time, keepNewest int) (int, int64, error) {
	var deleted int
	var total int64
	err := pageBatches(ctx,
		func(ctx context.Context) ([]string, error) {
			return j.st.ListRunRetentionCandidates(ctx, olderThan, keepNewest, batchLimit)
		},
		func(ctx context.Context, ids []string) error {
			var buf bytes.Buffer
			var okIDs []string
			for _, id := range ids {
				if err := ctx.Err(); err != nil {
					return err
				}
				r, nodes, err := j.st.GetRunDetail(ctx, id)
				if err != nil {
					if errors.Is(err, store.ErrNotFound) {
						continue
					}
					j.log.Error("retention: 上传读取运行失败（跳过该条）", "id", id, "err", err)
					continue
				}
				line, err := encodeRunLine(r, nodes)
				if err != nil {
					j.log.Error("retention: 上传序列化运行失败（跳过该条）", "id", id, "err", err)
					continue
				}
				buf.Write(line)
				okIDs = append(okIDs, id)
			}
			if len(okIDs) == 0 {
				return nil
			}
			if err := j.postNDJSON(ctx, target, buf.Bytes()); err != nil {
				j.log.Error("retention: 上传运行批次失败（保留库行，下一轮再试）", "url", target, "count", len(okIDs), "err", err)
				return errUploadFailed
			}
			total += int64(buf.Len())
			for _, id := range okIDs {
				if err := j.st.DeleteRunCascade(ctx, id); err != nil && !errors.Is(err, store.ErrNotFound) {
					j.log.Error("retention: 上传后删除运行失败", "id", id, "err", err)
					continue
				}
				deleted++
			}
			return nil
		})
	if errors.Is(err, errUploadFailed) {
		return deleted, total, nil
	}
	return deleted, total, err
}

// ---------------------------------------------------------------------------
// 编码与 IO
// ---------------------------------------------------------------------------

// encodeMessageLine 把消息聚合序列化为 JSONL 行（含换行），
// 投递的 config_snapshot 按敏感键脱敏。
func encodeMessageLine(d *store.MessageDetail) ([]byte, error) {
	out := messageExport{
		Message:    d.Message,
		Attempts:   d.Attempts,
		Deliveries: make([]store.OutboxRecord, len(d.Deliveries)),
	}
	copy(out.Deliveries, d.Deliveries)
	for i := range out.Deliveries {
		out.Deliveries[i].ConfigSnapshot = redactJSON(out.Deliveries[i].ConfigSnapshot)
	}
	b, err := json.Marshal(&out)
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// encodeRunLine 把运行+节点记录序列化为 JSONL 行（含换行）。
func encodeRunLine(r *store.RunRecord, nodes []store.NodeRunRecord) ([]byte, error) {
	b, err := json.Marshal(&runExport{Run: *r, NodeRuns: nodes})
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// appendLine 向 dir/name 追加一行（含换行）。目录不存在则创建；
// Close 即落盘屏障（fsync 语义），Close/写入任一步失败返回错误，
// 由调用方决定不删库。
func appendLine(dir, name string, line []byte) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(line); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// postNDJSON 把一批 JSONL 以 Content-Type: application/x-ndjson POST 到 url；
// 仅 2xx 视为成功，其余返回错误由调用方保留库行。
func (j *Job) postNDJSON(ctx context.Context, url string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-ndjson")
	resp, err := j.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}
