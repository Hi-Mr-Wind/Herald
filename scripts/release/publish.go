package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	githubAPI = "https://api.github.com"
	giteeAPI  = "https://gitee.com/api/v5"
)

// httpClient 给发布上传留足超时（大附件在慢网络下也要传完）。
func httpClient() *http.Client { return &http.Client{Timeout: 20 * time.Minute} }

// errSkipped 表示缺少凭据等原因主动跳过了某个发布目标（不算失败）。
type errSkipped struct{ reason string }

func (e errSkipped) Error() string { return e.reason }

// isSkipped 判断错误是否为主动跳过。
func isSkipped(err error) bool {
	var e errSkipped
	return errors.As(err, &e)
}

// envAny 返回第一个非空环境变量。
func envAny(names ...string) string {
	for _, n := range names {
		if v := strings.TrimSpace(os.Getenv(n)); v != "" {
			return v
		}
	}
	return ""
}

// prerelease 判断是否预发布（版本号带预发布后缀）。
func isPrerelease(version string) bool {
	return strings.Contains(version, "-")
}

// --- GitHub ---

// githubRelease 是 GitHub Release 的响应子集。
type githubRelease struct {
	ID        int64  `json:"id"`
	UploadURL string `json:"upload_url"`
	HTMLURL   string `json:"html_url"`
	Assets    []struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	} `json:"assets"`
}

// publishGitHub 创建（或复用）GitHub Release 并上传全部附件。
func publishGitHub(repo, tag, notes string, assets []string) error {
	token := envAny("GITHUB_TOKEN", "GH_TOKEN")
	if token == "" {
		return errSkipped{"缺少 GITHUB_TOKEN / GH_TOKEN，跳过 GitHub 发布"}
	}
	rel, err := ensureGitHubRelease(repo, token, tag, notes)
	if err != nil {
		return err
	}

	// 同名附件先删后传，保证重跑幂等。
	wanted := map[string]bool{}
	for _, a := range assets {
		wanted[filepath.Base(a)] = true
	}
	for _, a := range rel.Assets {
		if wanted[a.Name] {
			if err := githubRequest("DELETE", fmt.Sprintf("%s/repos/%s/releases/assets/%d", githubAPI, repo, a.ID), token, nil, ""); err != nil {
				fmt.Printf("  ! 删除旧附件 %s 失败: %v\n", a.Name, err)
			}
		}
	}

	base := strings.Split(rel.UploadURL, "{")[0]
	for _, a := range assets {
		if err := uploadGitHubAsset(base, token, a); err != nil {
			return err
		}
		fmt.Printf("  · 已上传 %s\n", filepath.Base(a))
	}
	fmt.Printf("  GitHub Release: %s\n", rel.HTMLURL)
	return nil
}

// ensureGitHubRelease 创建 Release；已存在时取回既有 Release。
func ensureGitHubRelease(repo, token, tag, notes string) (*githubRelease, error) {
	payload := map[string]any{
		"tag_name":               tag,
		"name":                   "Herald " + tag,
		"body":                   notes,
		"draft":                  false,
		"prerelease":             isPrerelease(tag),
		"generate_release_notes": false,
	}
	raw, _ := json.Marshal(payload)
	status, body, err := githubDo("POST", fmt.Sprintf("%s/repos/%s/releases", githubAPI, repo), token, bytes.NewReader(raw), "application/json")
	if err != nil {
		return nil, err
	}
	if status == http.StatusUnprocessableEntity {
		// 已存在同 tag 的 Release：直接复用。
		status, body, err = githubDo("GET", fmt.Sprintf("%s/repos/%s/releases/tags/%s", githubAPI, repo, url.PathEscape(tag)), token, nil, "")
		if err != nil {
			return nil, err
		}
	}
	if status < 200 || status > 299 {
		return nil, fmt.Errorf("GitHub Release 接口返回 %d: %s", status, snippet(body))
	}
	var rel githubRelease
	if err := json.Unmarshal(body, &rel); err != nil {
		return nil, fmt.Errorf("解析 GitHub Release 响应: %w", err)
	}
	if rel.UploadURL == "" {
		return nil, errors.New("GitHub Release 响应缺少 upload_url")
	}
	return &rel, nil
}

// uploadGitHubAsset 上传单个附件到 Release。
func uploadGitHubAsset(uploadURL, token, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	u := uploadURL + "?name=" + url.QueryEscape(filepath.Base(path))
	req, err := http.NewRequest("POST", u, f)
	if err != nil {
		return err
	}
	req.ContentLength = info.Size()
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("User-Agent", "herald-release")
	resp, err := httpClient().Do(req)
	if err != nil {
		return fmt.Errorf("上传 %s: %w", filepath.Base(path), err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("上传 %s 返回 %d: %s", filepath.Base(path), resp.StatusCode, snippet(body))
	}
	return nil
}

// githubRequest 发起不带响应解析的 GitHub API 请求。
func githubRequest(method, u, token string, body io.Reader, contentType string) error {
	status, resp, err := githubDo(method, u, token, body, contentType)
	if err != nil {
		return err
	}
	if status < 200 || status > 299 {
		return fmt.Errorf("返回 %d: %s", status, snippet(resp))
	}
	return nil
}

// githubDo 统一拼 GitHub 请求头并返回状态码与响应体。
func githubDo(method, u, token string, body io.Reader, contentType string) (int, []byte, error) {
	req, err := http.NewRequest(method, u, body)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "herald-release")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := httpClient().Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, raw, nil
}

// --- Gitee ---

// giteeRelease 是 Gitee Release 的响应子集。
type giteeRelease struct {
	ID      int64  `json:"id"`
	TagName string `json:"tag_name"`
	HTMLURL string `json:"html_url"`
	Assets  []struct {
		Name string `json:"name"`
	} `json:"assets"`
}

// publishGitee 创建（或复用）Gitee Release 并上传全部附件。
func publishGitee(repo, tag, notes string, assets []string) error {
	token := envAny("GITEE_TOKEN", "GITEE_ACCESS_TOKEN")
	if token == "" {
		return errSkipped{"缺少 GITEE_TOKEN / GITEE_ACCESS_TOKEN，跳过 Gitee 发布"}
	}
	rel, err := ensureGiteeRelease(repo, token, tag, notes)
	if err != nil {
		return err
	}
	for _, a := range assets {
		if err := uploadGiteeAsset(repo, token, rel.ID, a); err != nil {
			return err
		}
		fmt.Printf("  · 已上传 %s\n", filepath.Base(a))
	}
	fmt.Printf("  Gitee Release: %s\n", rel.HTMLURL)
	return nil
}

// ensureGiteeRelease 创建 Release；已存在时取回既有 Release。
func ensureGiteeRelease(repo, token, tag, notes string) (*giteeRelease, error) {
	form := url.Values{
		"access_token":     {token},
		"tag_name":         {tag},
		"name":             {"Herald " + tag},
		"body":             {notes},
		"target_commitish": {"master"},
		"prerelease":       {fmt.Sprintf("%t", isPrerelease(tag))},
	}
	status, body, err := giteeDo("POST", fmt.Sprintf("%s/repos/%s/releases", giteeAPI, repo), strings.NewReader(form.Encode()), "application/x-www-form-urlencoded")
	if err != nil {
		return nil, err
	}
	if status < 200 || status > 299 {
		// 已存在同 tag 的 Release：改为查询。
		status, body, err = giteeDo("GET", fmt.Sprintf("%s/repos/%s/releases/tags/%s?access_token=%s", giteeAPI, repo, url.PathEscape(tag), url.QueryEscape(token)), nil, "")
		if err != nil {
			return nil, err
		}
		if status < 200 || status > 299 {
			return nil, fmt.Errorf("Gitee Release 接口返回 %d: %s", status, snippet(body))
		}
	}
	var rel giteeRelease
	if err := json.Unmarshal(body, &rel); err != nil {
		return nil, fmt.Errorf("解析 Gitee Release 响应: %w", err)
	}
	if rel.ID == 0 {
		return nil, errors.New("Gitee Release 响应缺少 id")
	}
	return &rel, nil
}

// uploadGiteeAsset 以 multipart 上传单个附件。
func uploadGiteeAsset(repo, token string, releaseID int64, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if err := mw.WriteField("access_token", token); err != nil {
		return err
	}
	part, err := mw.CreateFormFile("file", filepath.Base(path))
	if err != nil {
		return err
	}
	if _, err := io.Copy(part, f); err != nil {
		return err
	}
	if err := mw.Close(); err != nil {
		return err
	}

	u := fmt.Sprintf("%s/repos/%s/releases/%d/attach_files", giteeAPI, repo, releaseID)
	status, body, err := giteeDo("POST", u, &buf, mw.FormDataContentType())
	if err != nil {
		return fmt.Errorf("上传 %s: %w", filepath.Base(path), err)
	}
	if status < 200 || status > 299 {
		// 附件已存在时 Gitee 返回 4xx；重跑发布不应因此失败。
		if strings.Contains(string(body), "已存在") || status == http.StatusConflict {
			fmt.Printf("  ! %s 已存在，跳过\n", filepath.Base(path))
			return nil
		}
		return fmt.Errorf("上传 %s 返回 %d: %s", filepath.Base(path), status, snippet(body))
	}
	return nil
}

// giteeDo 发起 Gitee API 请求并返回状态码与响应体。
func giteeDo(method, u string, body io.Reader, contentType string) (int, []byte, error) {
	req, err := http.NewRequest(method, u, body)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "herald-release")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := httpClient().Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, raw, nil
}

// snippet 截断响应体用于错误信息。
func snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 400 {
		s = s[:400] + "…"
	}
	return s
}
