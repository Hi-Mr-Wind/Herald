package api

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/hi-mr-wind/herald/internal/store"
)

// —— 附件资产库（内容寻址）——
//
// POST /v1/assets          multipart 上传（鉴权）；≤5MB；MIME 以魔数嗅探为准；
//                          id = ast_ + sha256 前 32 hex；同内容重复上传返回
//                          原条目（200 而非 201，不改名不改时间）。
// GET /v1/assets/{id}      公开只读（免鉴权，authWhitelisted 白名单）：
//                          正确 Content-Type + immutable 强缓存（前端 <img> 用）。
// GET /v1/admin/assets     列表分页 {items, total, limit, offset}。
// DELETE /v1/admin/assets/{id} 删元数据 + 文件。
//
// 文件布局：<AssetsDir>/<id2>/<id>（缺省 data/assets/<id2>/<id>，两级目录，
// id2 = id 的 hex 前 2 位分片）。文件名只存展示名（不落路径）。

const (
	// maxAssetBytes 单个附件内容上限 5MB。
	maxAssetBytes = 5 << 20
	// assetUploadSlack multipart 编码开销余量（边界/头部/其他字段）。
	assetUploadSlack = 1 << 20
)

// assetMIMEWhitelist 允许入库的 MIME 白名单（魔数嗅探所得基类型）。
var assetMIMEWhitelist = map[string]bool{
	"image/png":       true,
	"image/jpeg":      true,
	"image/gif":       true,
	"image/webp":      true,
	"application/pdf": true,
	"text/plain":      true,
}

// assetIDPattern 资产 ID 形状：ast_ + sha256 前 32 hex。
// 先校验再拼文件路径 —— ID 不含路径成分，杜绝路径穿越。
var assetIDPattern = regexp.MustCompile(`^ast_[0-9a-f]{32}$`)

// assetDTO 是资产的 API 形态（上传响应与列表行同形）。
type assetDTO struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	MIME string `json:"mime"`
	Size int64  `json:"size"`
	// URL 是公开只读地址（可直接放进消息 attachments.url）。
	URL       string    `json:"url"`
	CreatedAt time.Time `json:"created_at"`
}

func toAssetDTO(a store.AssetRecord) assetDTO {
	return assetDTO{
		ID: a.ID, Name: a.Name, MIME: a.MIME, Size: a.Size,
		URL: "/v1/assets/" + a.ID, CreatedAt: a.CreatedAt,
	}
}

// registerAssetRoutes 挂附件资产库路由（server.Handler 调用）。
func (s *Server) registerAssetRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/assets", s.handleUploadAsset)
	mux.HandleFunc("GET /v1/assets/{id}", s.handleGetAsset)
	mux.HandleFunc("GET /v1/admin/assets", s.handleListAssets)
	mux.HandleFunc("DELETE /v1/admin/assets/{id}", s.handleDeleteAsset)
}

// assetsDir 资产根目录（缺省 data/assets；Server.AssetsDir 可覆盖，测试注入临时目录）。
func (s *Server) assetsDir() string {
	if s.AssetsDir != "" {
		return s.AssetsDir
	}
	return "data/assets"
}

// assetPath 返回资产文件路径：<root>/<id2>/<id>（两级目录）。
// id2 = id 的 hex 前 2 位（内容寻址分片）；id 须已过 assetIDPattern 校验。
func (s *Server) assetPath(id string) string {
	shard := "xx"
	if len(id) >= 6 {
		shard = id[4:6]
	}
	return filepath.Join(s.assetsDir(), shard, id)
}

// writeAssetFile 写入内容寻址文件；文件已存在时不重写（同内容同路径）。
func (s *Server) writeAssetFile(id string, data []byte) error {
	path := s.assetPath(id)
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

// sanitizeAssetName 把上传文件名收敛为纯展示名：剥掉任何路径部分（/ 与 \），
// 去掉控制字符，截断到 255 字符；空名回落 "asset"。库只存展示名，不落路径。
func sanitizeAssetName(raw string) string {
	raw = strings.ReplaceAll(raw, "\\", "/")
	if i := strings.LastIndexByte(raw, '/'); i >= 0 {
		raw = raw[i+1:]
	}
	raw = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, raw)
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "asset"
	}
	if r := []rune(raw); len(r) > 255 {
		raw = string(r[:255])
	}
	return raw
}

// handleUploadAsset POST /v1/assets（multipart/form-data，字段 file）。
//
// 校验链：≤5MB（413）→ 魔数嗅探 MIME 白名单（415）→ 内容寻址去重：
// 同内容重复上传返回原条目 200（非 201）。文件名只作展示名（不落路径）。
func (s *Server) handleUploadAsset(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxAssetBytes+assetUploadSlack)
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) || strings.Contains(err.Error(), "request body too large") {
			writeErr(w, http.StatusRequestEntityTooLarge, "文件超过 5MB 上限")
			return
		}
		writeErr(w, http.StatusBadRequest, "multipart/form-data 解析失败: "+err.Error())
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		if errors.Is(err, http.ErrMissingFile) {
			writeErr(w, http.StatusBadRequest, "缺少 multipart 字段 file")
			return
		}
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeErr(w, http.StatusRequestEntityTooLarge, "文件超过 5MB 上限")
			return
		}
		writeErr(w, http.StatusBadRequest, "读取 file 字段失败: "+err.Error())
		return
	}
	defer file.Close()

	data, err := io.ReadAll(io.LimitReader(file, maxAssetBytes+1))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "读取文件内容失败: "+err.Error())
		return
	}
	if len(data) > maxAssetBytes {
		writeErr(w, http.StatusRequestEntityTooLarge, "文件超过 5MB 上限")
		return
	}
	if len(data) == 0 {
		writeErr(w, http.StatusBadRequest, "文件为空")
		return
	}

	// MIME 以魔数嗅探为准（http.DetectContentType）；客户端 Content-Type 不采信。
	ct := http.DetectContentType(data)
	mediaType, _, err := mime.ParseMediaType(ct)
	if err != nil || !assetMIMEWhitelist[mediaType] {
		writeErr(w, http.StatusUnsupportedMediaType,
			"不支持的文件类型（白名单：png/jpeg/gif/webp/pdf/txt，以魔数嗅探为准）: "+ct)
		return
	}

	name := sanitizeAssetName(header.Filename)
	sum := sha256.Sum256(data)
	hexSum := hex.EncodeToString(sum[:])
	id := "ast_" + hexSum[:32]

	// 内容寻址去重：同 sha256 已存在 → 返回原条目（200，不改名、不刷新时间）。
	if existing, err := s.Store.GetAssetBySHA256(r.Context(), hexSum); err == nil {
		if werr := s.writeAssetFile(id, data); werr != nil {
			writeErr(w, http.StatusInternalServerError, "写入资产文件失败: "+werr.Error())
			return
		}
		writeJSON(w, http.StatusOK, toAssetDTO(*existing))
		return
	} else if !errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusInternalServerError, "读取资产失败")
		return
	}

	if werr := s.writeAssetFile(id, data); werr != nil {
		writeErr(w, http.StatusInternalServerError, "写入资产文件失败: "+werr.Error())
		return
	}
	rec, created, err := s.Store.CreateAsset(r.Context(), store.AssetRecord{
		ID: id, SHA256: hexSum, Name: name, MIME: mediaType,
		Size: int64(len(data)), CreatedAt: time.Now(),
	})
	if err != nil {
		// 并发重复上传（唯一约束兜底）→ 回读原条目，语义同去重。
		if errors.Is(err, store.ErrConflict) {
			if old, gerr := s.Store.GetAssetBySHA256(r.Context(), hexSum); gerr == nil {
				writeJSON(w, http.StatusOK, toAssetDTO(*old))
				return
			}
		}
		writeErr(w, http.StatusInternalServerError, "写入资产失败: "+err.Error())
		return
	}
	if !created {
		writeJSON(w, http.StatusOK, toAssetDTO(rec))
		return
	}
	s.audit(r, "asset.upload", "asset", id, name)
	writeJSON(w, http.StatusCreated, toAssetDTO(rec))
}

// handleGetAsset GET /v1/assets/{id} —— 公开只读（免鉴权，前端 <img> 直连）。
// 内容寻址不可变 → Cache-Control: public, max-age=31536000, immutable。
func (s *Server) handleGetAsset(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !assetIDPattern.MatchString(id) {
		writeErr(w, http.StatusNotFound, "资产不存在")
		return
	}
	rec, err := s.Store.GetAsset(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "资产不存在")
			return
		}
		writeErr(w, http.StatusInternalServerError, "读取资产失败")
		return
	}
	data, err := os.ReadFile(s.assetPath(id))
	if err != nil {
		writeErr(w, http.StatusNotFound, "资产文件缺失")
		return
	}
	h := w.Header()
	h.Set("Content-Type", rec.MIME)
	h.Set("Content-Length", strconv.Itoa(len(data)))
	h.Set("Cache-Control", "public, max-age=31536000, immutable")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// handleListAssets GET /v1/admin/assets?limit=&offset=
// 分页列资产（created_at 新→旧），响应 {items, total, limit, offset}。
func (s *Server) handleListAssets(w http.ResponseWriter, r *http.Request) {
	limit, offset := pageParams(r)
	list, total, err := s.Store.ListAssets(r.Context(), limit, offset)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取资产列表失败")
		return
	}
	out := make([]assetDTO, 0, len(list))
	for _, a := range list {
		out = append(out, toAssetDTO(a))
	}
	writeJSON(w, http.StatusOK, pageResult[assetDTO]{Items: out, Total: total, Limit: limit, Offset: offset})
}

// handleDeleteAsset DELETE /v1/admin/assets/{id} —— 删元数据 + 文件。
// 元数据删除以库为准；文件与空分片目录清理是 best-effort。
func (s *Server) handleDeleteAsset(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !assetIDPattern.MatchString(id) {
		writeErr(w, http.StatusBadRequest, "资产 id 格式非法（应为 ast_ + 32 位十六进制）")
		return
	}
	if err := s.Store.DeleteAsset(r.Context(), id); err != nil {
		mapStoreErr(w, err)
		return
	}
	path := s.assetPath(id)
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) && s.Log != nil {
		s.Log.Warn("删除资产文件失败", "id", id, "err", err)
	}
	// 空分片目录顺手回收（非空时 os.Remove 失败，忽略）。
	if dir := filepath.Dir(path); dir != s.assetsDir() {
		_ = os.Remove(dir)
	}
	s.audit(r, "asset.delete", "asset", id, "")
	w.WriteHeader(http.StatusNoContent)
}
