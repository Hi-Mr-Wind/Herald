// community_test.go：社区短信插件（community/*-sms）的端到端验收测试。
//
// 覆盖：配置 schema 校验、请求形状、厂商签名独立复算、模板参数来源、
// 成功/可重试/不可重试分类、external_id 提取。
//
// 测试把插件目录复制到临时目录并把 manifest 的 hosts 白名单改为 []，
// 以便把 endpoint 指向 httptest 本地服务；真实 manifest 仍保留厂商域名白名单。
package plugin_test

import (
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/plugin"
	"github.com/hi-mr-wind/herald/internal/plugin/scriptjs"
)

// ---------------------------------------------------------------------------
// 社区插件测试公共工具
// ---------------------------------------------------------------------------

func communitySMSDir(name string) string {
	return filepath.Join("..", "..", "community", name)
}

// loadCommunitySMS 复制社区插件到临时目录并清空 hosts 白名单（仅测试用）。
func loadCommunitySMS(t *testing.T, name string) core.Provider {
	t.Helper()
	src := communitySMSDir(name)
	dst := t.TempDir()
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatalf("读取社区插件目录 %s: %v", src, err)
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(src, e.Name()))
		if err != nil {
			t.Fatalf("读取 %s: %v", e.Name(), err)
		}
		if e.Name() == "plugin.yaml" {
			lines := strings.Split(string(raw), "\n")
			for i, line := range lines {
				if strings.HasPrefix(strings.TrimSpace(line), "hosts:") {
					indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
					lines[i] = indent + "hosts: []"
				}
			}
			raw = []byte(strings.Join(lines, "\n"))
		}
		if err := os.WriteFile(filepath.Join(dst, e.Name()), raw, 0o644); err != nil {
			t.Fatalf("写入测试插件 %s: %v", e.Name(), err)
		}
	}
	return loadPluginFrom(t, dst)
}

func smsTestMessage(target string, payload map[string]any, vars map[string]string) *core.Message {
	if payload == nil {
		payload = map[string]any{}
	}
	return &core.Message{
		Targets:   []core.Target{{Kind: "phone", ID: target}},
		Payload:   payload,
		Variables: vars,
	}
}

func sha1Hex(s string) string {
	sum := sha1.Sum([]byte(s))
	return hex.EncodeToString(sum[:])
}

func sha256HexBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func hmacSHA256Raw(key []byte, msg string) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(msg))
	return mac.Sum(nil)
}

func parseForm(t *testing.T, body []byte) url.Values {
	t.Helper()
	v, err := url.ParseQuery(string(body))
	if err != nil {
		t.Fatalf("body 不是合法 form-urlencoded: %v\n%s", err, body)
	}
	return v
}

func decodeJSONMap(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("body 不是合法 JSON 对象: %v\n%s", err, raw)
	}
	return m
}

func assertRetryableCases(t *testing.T, p core.Provider, cfgFor func(endpoint string) string, cases []struct {
	name      string
	status    int
	respBody  string
	wantRetry bool
}) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := startCapture(t, tc.status, tc.respBody)
			res := mustSend(t, p, smsTestMessage("13800000000", map[string]any{"content": "x"}, nil), cfgFor(srv.URL))
			if res.OK || res.Retryable != tc.wantRetry {
				t.Errorf("结果不符: %+v", res)
			}
			if res.Error == "" {
				t.Errorf("失败结果应带 error: %+v", res)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// 1. aliyun-sms
// ---------------------------------------------------------------------------

func aliyunPercent(s string) string {
	e := url.QueryEscape(s)
	e = strings.ReplaceAll(e, "+", "%20")
	e = strings.ReplaceAll(e, "*", "%2A")
	e = strings.ReplaceAll(e, "%7E", "~")
	return e
}

func verifyAliyunSignature(t *testing.T, vals url.Values, secret string) {
	t.Helper()
	sig := vals.Get("Signature")
	if sig == "" {
		t.Fatal("缺少 Signature")
	}
	unsigned := url.Values{}
	for k, vs := range vals {
		if k == "Signature" {
			continue
		}
		unsigned[k] = vs
	}
	keys := make([]string, 0, len(unsigned))
	for k := range unsigned {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, aliyunPercent(k)+"="+aliyunPercent(unsigned.Get(k)))
	}
	stringToSign := "POST&%2F&" + aliyunPercent(strings.Join(parts, "&"))
	mac := hmac.New(sha1.New, []byte(secret+"&"))
	_, _ = mac.Write([]byte(stringToSign))
	if want := base64.StdEncoding.EncodeToString(mac.Sum(nil)); sig != want {
		t.Errorf("阿里云 Signature 不符\n实际 %s\n期望 %s", sig, want)
	}
}

func TestCommunityAliyunSMS(t *testing.T) {
	p := loadCommunitySMS(t, "aliyun-sms")
	const secret = "sk-test"
	cfgFor := func(endpoint, extra string) string {
		cfg := fmt.Sprintf(`{"access_key_id":"ak-test","access_key_secret":%q,"sign_name":"Herald","template_id":"SMS_123","template_name":"code","endpoint":%q`, secret, endpoint)
		if extra != "" {
			cfg += "," + extra
		}
		return cfg + "}"
	}

	t.Run("成功：请求形状与 RPC 签名可复算", func(t *testing.T) {
		srv, got := startCapture(t, http.StatusOK, `{"Code":"OK","BizId":"biz-42","Message":"OK","RequestId":"req-1"}`)
		cfg := cfgFor(srv.URL, "")
		if err := p.Validate(json.RawMessage(cfg)); err != nil {
			t.Fatalf("配置校验失败: %v", err)
		}
		msg := smsTestMessage("13800000000", map[string]any{
			"content":         "回退正文",
			"template_params": map[string]any{"code": "123456", "expire": "5"},
		}, nil)
		res := mustSend(t, p, msg, cfg)
		if !res.OK || res.ExternalID != "biz-42" {
			t.Fatalf("期望成功且 external_id=biz-42: %+v", res)
		}
		req := got.last()
		if req.method != http.MethodPost {
			t.Errorf("method 期望 POST，实际 %q", req.method)
		}
		if ct := req.header.Get("Content-Type"); !strings.HasPrefix(ct, "application/x-www-form-urlencoded") {
			t.Errorf("Content-Type 不符: %q", ct)
		}
		vals := parseForm(t, req.body)
		wantFields := map[string]string{
			"Action": "SendSms", "Version": "2017-05-25", "AccessKeyId": "ak-test",
			"SignatureMethod": "HMAC-SHA1", "SignatureVersion": "1.0", "RegionId": "cn-hangzhou",
			"SignName": "Herald", "TemplateCode": "SMS_123", "PhoneNumbers": "13800000000",
		}
		for k, want := range wantFields {
			if got := vals.Get(k); got != want {
				t.Errorf("%s = %q，期望 %q", k, got, want)
			}
		}
		if vals.Get("SignatureNonce") == "" {
			t.Error("SignatureNonce 为空")
		}
		if _, err := time.Parse("2006-01-02T15:04:05Z", vals.Get("Timestamp")); err != nil {
			t.Errorf("Timestamp 不是 UTC RPC 格式: %q", vals.Get("Timestamp"))
		}
		var tp map[string]string
		if err := json.Unmarshal([]byte(vals.Get("TemplateParam")), &tp); err != nil {
			t.Fatalf("TemplateParam 不是 JSON 对象: %v (%q)", err, vals.Get("TemplateParam"))
		}
		if !reflect.DeepEqual(tp, map[string]string{"code": "123456", "expire": "5"}) {
			t.Errorf("TemplateParam 不符: %v", tp)
		}
		verifyAliyunSignature(t, vals, secret)
	})

	t.Run("模板参数来源", func(t *testing.T) {
		cases := []struct {
			name      string
			extra     string
			payload   map[string]any
			variables map[string]string
			want      map[string]string
		}{
			{"对象", "", map[string]any{"template_params": map[string]any{"code": "1", "expire": "5"}}, nil, map[string]string{"code": "1", "expire": "5"}},
			{"数组+param_keys", `"param_keys":"code,expire"`, map[string]any{"template_params": []any{"2", "9"}}, nil, map[string]string{"code": "2", "expire": "9"}},
			{"variables", "", map[string]any{"content": "忽略"}, map[string]string{"code": "3"}, map[string]string{"code": "3"}},
			{"content 单变量回退", "", map[string]any{"content": "正文X"}, nil, map[string]string{"code": "正文X"}},
			{"title 单变量回退", "", map[string]any{"title": "标题Y"}, nil, map[string]string{"code": "标题Y"}},
			{"默认通知", "", map[string]any{}, nil, map[string]string{"code": "通知"}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				srv, got := startCapture(t, http.StatusOK, `{"Code":"OK","BizId":"b"}`)
				res := mustSend(t, p, smsTestMessage("13800000000", tc.payload, tc.variables), cfgFor(srv.URL, tc.extra))
				if !res.OK {
					t.Fatalf("期望成功: %+v", res)
				}
				vals := parseForm(t, got.last().body)
				var tp map[string]string
				if err := json.Unmarshal([]byte(vals.Get("TemplateParam")), &tp); err != nil {
					t.Fatalf("TemplateParam 解析失败: %v (%q)", err, vals.Get("TemplateParam"))
				}
				if !reflect.DeepEqual(tp, tc.want) {
					t.Errorf("TemplateParam = %v，期望 %v", tp, tc.want)
				}
			})
		}
	})

	t.Run("失败分类", func(t *testing.T) {
		assertRetryableCases(t, p, func(ep string) string { return cfgFor(ep, "") }, []struct {
			name      string
			status    int
			respBody  string
			wantRetry bool
		}{
			{"业务参数错不可重试", http.StatusOK, `{"Code":"isv.MOBILE_NUMBER_ILLEGAL","Message":"bad"}`, false},
			{"流控可重试", http.StatusOK, `{"Code":"isv.BUSINESS_LIMIT_CONTROL","Message":"limit"}`, true},
			{"系统错误可重试", http.StatusOK, `{"Code":"isv.SYSTEM_ERROR","Message":"sys"}`, true},
			{"503 可重试", http.StatusServiceUnavailable, `{}`, true},
			{"429 可重试", http.StatusTooManyRequests, `{}`, true},
			{"400 不可重试", http.StatusBadRequest, `{"Code":"InvalidParameter","Message":"bad"}`, false},
		})
	})

	t.Run("缺少手机号或模板 ID", func(t *testing.T) {
		cfg := cfgFor("http://127.0.0.1:1", "")
		if res := mustSend(t, p, smsTestMessage("", map[string]any{"content": "x"}, nil), cfg); res.OK || res.Retryable || !strings.Contains(res.Error, "手机号") {
			t.Errorf("缺手机号结果不符: %+v", res)
		}
		cfgNoTpl := fmt.Sprintf(`{"access_key_id":"ak","access_key_secret":%q,"sign_name":"Herald","endpoint":"http://127.0.0.1:1"}`, secret)
		if res := mustSend(t, p, smsTestMessage("13800000000", map[string]any{"content": "x"}, nil), cfgNoTpl); res.OK || res.Retryable || !strings.Contains(res.Error, "模板") {
			t.Errorf("缺模板 ID 结果不符: %+v", res)
		}
	})
}

// ---------------------------------------------------------------------------
// 2. tencent-sms
// ---------------------------------------------------------------------------

func verifyTencentSignature(t *testing.T, req capturedReq, endpointHost, secretID, secretKey string) {
	t.Helper()
	ts := req.header.Get("X-TC-Timestamp")
	if ts == "" {
		t.Fatal("缺少 X-TC-Timestamp")
	}
	date := time.Unix(mustAtoi64(t, ts), 0).UTC().Format("2006-01-02")
	payloadHash := sha256HexBytes(req.body)
	canonicalHeaders := "content-type:application/json; charset=utf-8\nhost:" + endpointHost + "\n"
	canonicalRequest := "POST\n/\n\n" + canonicalHeaders + "\ncontent-type;host\n" + payloadHash
	scope := date + "/sms/tc3_request"
	stringToSign := "TC3-HMAC-SHA256\n" + ts + "\n" + scope + "\n" + sha256HexBytes([]byte(canonicalRequest))
	secretDate := hmacSHA256Raw([]byte("TC3"+secretKey), date)
	secretService := hmacSHA256Raw(secretDate, "sms")
	secretSigning := hmacSHA256Raw(secretService, "tc3_request")
	sig := hex.EncodeToString(hmacSHA256Raw(secretSigning, stringToSign))
	want := "TC3-HMAC-SHA256 Credential=" + secretID + "/" + scope + ", SignedHeaders=content-type;host, Signature=" + sig
	if got := req.header.Get("Authorization"); got != want {
		t.Errorf("腾讯云 Authorization 不符\n实际 %s\n期望 %s", got, want)
	}
}

func mustAtoi64(t *testing.T, s string) int64 {
	t.Helper()
	var n int64
	if _, err := fmt.Sscan(s, &n); err != nil {
		t.Fatalf("解析整数 %q 失败: %v", s, err)
	}
	return n
}

func TestCommunityTencentSMS(t *testing.T) {
	p := loadCommunitySMS(t, "tencent-sms")
	const secretKey = "tencent-secret"
	cfgFor := func(endpoint, extra string) string {
		cfg := fmt.Sprintf(`{"secret_id":"AKIDtest","secret_key":%q,"sdk_app_id":"1400000000","sign_name":"Herald","template_id":"1603670","endpoint":%q`, secretKey, endpoint)
		if extra != "" {
			cfg += "," + extra
		}
		return cfg + "}"
	}

	t.Run("成功：请求形状与 TC3 签名可复算", func(t *testing.T) {
		srv, got := startCapture(t, http.StatusOK, `{"Response":{"SendStatusSet":[{"SerialNo":"serial-1","Code":"Ok","Message":"send success"}],"RequestId":"req-1"}}`)
		cfg := cfgFor(srv.URL, "")
		if err := p.Validate(json.RawMessage(cfg)); err != nil {
			t.Fatalf("配置校验失败: %v", err)
		}
		msg := smsTestMessage("13800000000", map[string]any{
			"template_params": []any{"123456", "5"},
		}, nil)
		res := mustSend(t, p, msg, cfg)
		if !res.OK || res.ExternalID != "serial-1" {
			t.Fatalf("期望成功且 external_id=serial-1: %+v", res)
		}
		req := got.last()
		if req.method != http.MethodPost {
			t.Errorf("method 期望 POST，实际 %q", req.method)
		}
		for k, want := range map[string]string{
			"Content-Type": "application/json; charset=utf-8",
			"X-TC-Action":  "SendSms", "X-TC-Version": "2021-01-11", "X-TC-Region": "ap-guangzhou",
		} {
			if got := req.header.Get(k); got != want {
				t.Errorf("%s = %q，期望 %q", k, got, want)
			}
		}
		body := decodeJSONMap(t, req.body)
		for k, want := range map[string]any{
			"SmsSdkAppId": "1400000000", "SignName": "Herald", "TemplateId": "1603670",
		} {
			if body[k] != want {
				t.Errorf("%s = %v，期望 %v", k, body[k], want)
			}
		}
		if !reflect.DeepEqual(body["PhoneNumberSet"], []any{"+8613800000000"}) {
			t.Errorf("PhoneNumberSet 不符: %v", body["PhoneNumberSet"])
		}
		if !reflect.DeepEqual(body["TemplateParamSet"], []any{"123456", "5"}) {
			t.Errorf("TemplateParamSet 不符: %v", body["TemplateParamSet"])
		}
		verifyTencentSignature(t, req, strings.TrimPrefix(srv.URL, "http://"), "AKIDtest", secretKey)
	})

	t.Run("模板参数来源", func(t *testing.T) {
		cases := []struct {
			name      string
			extra     string
			payload   map[string]any
			variables map[string]string
			want      []any
		}{
			{"数组", "", map[string]any{"template_params": []any{"a", "b"}}, nil, []any{"a", "b"}},
			{"对象+param_keys", `"param_keys":"code,expire"`, map[string]any{"template_params": map[string]any{"code": "1", "expire": "5"}}, nil, []any{"1", "5"}},
			{"variables 单变量", "", map[string]any{}, map[string]string{"code": "3"}, []any{"3"}},
			{"content 单变量回退", "", map[string]any{"content": "正文X"}, nil, []any{"正文X"}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				srv, got := startCapture(t, http.StatusOK, `{"Response":{"SendStatusSet":[{"SerialNo":"s","Code":"Ok"}],"RequestId":"r"}}`)
				res := mustSend(t, p, smsTestMessage("13800000000", tc.payload, tc.variables), cfgFor(srv.URL, tc.extra))
				if !res.OK {
					t.Fatalf("期望成功: %+v", res)
				}
				body := decodeJSONMap(t, got.last().body)
				if !reflect.DeepEqual(body["TemplateParamSet"], tc.want) {
					t.Errorf("TemplateParamSet = %v，期望 %v", body["TemplateParamSet"], tc.want)
				}
			})
		}
	})

	t.Run("失败分类", func(t *testing.T) {
		assertRetryableCases(t, p, func(ep string) string { return cfgFor(ep, "") }, []struct {
			name      string
			status    int
			respBody  string
			wantRetry bool
		}{
			{"鉴权失败不可重试", http.StatusOK, `{"Response":{"Error":{"Code":"AuthFailure.SignatureFailure","Message":"bad"},"RequestId":"r"}}`, false},
			{"频控可重试", http.StatusOK, `{"Response":{"SendStatusSet":[{"Code":"LimitExceeded.PhoneNumberThirtySecondLimit","Message":"limit"}],"RequestId":"r"}}`, true},
			{"内部错误可重试", http.StatusOK, `{"Response":{"Error":{"Code":"InternalError","Message":"sys"},"RequestId":"r"}}`, true},
			{"503 可重试", http.StatusServiceUnavailable, `{}`, true},
			{"429 可重试", http.StatusTooManyRequests, `{}`, true},
		})
	})

	t.Run("成功必须所有状态为 Ok 且存在发送结果", func(t *testing.T) {
		for _, resp := range []string{
			`{"Response":{"SendStatusSet":[{"Code":"Ok"}],"Error":{"Code":"FailedOperation","Message":"bad"}}}`,
			`{"Response":{"SendStatusSet":[{"Code":"FailedOperation.TemplateIncorrectOrUnapproved","Message":"bad"}]}}`,
			`{"Response":{"SendStatusSet":[],"RequestId":"r"}}`,
			`{"Response":{"RequestId":"r"}}`,
		} {
			srv, _ := startCapture(t, http.StatusOK, resp)
			res := mustSend(t, p, smsTestMessage("13800000000", map[string]any{"content": "x"}, nil), cfgFor(srv.URL, ""))
			if res.OK {
				t.Errorf("不应判定成功: %s -> %+v", resp, res)
			}
		}
	})
}

// ---------------------------------------------------------------------------
// 3. huawei-sms
// ---------------------------------------------------------------------------

var wsseAttrRe = regexp.MustCompile(`(\w+)="([^"]*)"`)

func TestCommunityHuaweiSMS(t *testing.T) {
	p := loadCommunitySMS(t, "huawei-sms")
	const appSecret = "hw-secret"
	cfgFor := func(appURL, extra string) string {
		cfg := fmt.Sprintf(`{"app_key":"hw-key","app_secret":%q,"sender":"csms100000001","signature":"华为测试","template_id":"tpl-1","status_callback":"https://cb.example.com/hook","app_url":%q`, appSecret, appURL)
		if extra != "" {
			cfg += "," + extra
		}
		return cfg + "}"
	}

	t.Run("成功：请求形状与 X-WSSE 摘要可复算", func(t *testing.T) {
		srv, got := startCapture(t, http.StatusOK, `{"code":"000000","description":"Success","result":[{"smsMsgId":"sms-1","status":"000000"}]}`)
		cfg := cfgFor(srv.URL, "")
		if err := p.Validate(json.RawMessage(cfg)); err != nil {
			t.Fatalf("配置校验失败: %v", err)
		}
		msg := smsTestMessage("13800000000", map[string]any{"template_params": []any{"123456", "5"}}, nil)
		res := mustSend(t, p, msg, cfg)
		if !res.OK || res.ExternalID != "sms-1" {
			t.Fatalf("期望成功且 external_id=sms-1: %+v", res)
		}
		req := got.last()
		if req.method != http.MethodPost || req.path != "/sms/batchSendSms/v1" {
			t.Errorf("请求行不符: %s %s", req.method, req.path)
		}
		if ct := req.header.Get("Content-Type"); !strings.HasPrefix(ct, "application/x-www-form-urlencoded") {
			t.Errorf("Content-Type 不符: %q", ct)
		}
		if auth := req.header.Get("Authorization"); auth != `WSSE realm="SDP",profile="UsernameToken",type="Appkey"` {
			t.Errorf("Authorization 不符: %q", auth)
		}
		attrs := map[string]string{}
		for _, m := range wsseAttrRe.FindAllStringSubmatch(req.header.Get("X-WSSE"), -1) {
			attrs[m[1]] = m[2]
		}
		if attrs["Username"] != "hw-key" {
			t.Errorf("X-WSSE Username 不符: %v", attrs)
		}
		if len(attrs["Nonce"]) < 16 || len(attrs["Nonce"]) > 128 {
			t.Errorf("X-WSSE Nonce 长度不合法: %q", attrs["Nonce"])
		}
		if _, err := time.Parse("2006-01-02T15:04:05Z", attrs["Created"]); err != nil {
			t.Errorf("X-WSSE Created 格式错误: %q", attrs["Created"])
		}
		sum := sha256.Sum256([]byte(attrs["Nonce"] + attrs["Created"] + appSecret))
		if want := base64.StdEncoding.EncodeToString(sum[:]); attrs["PasswordDigest"] != want {
			t.Errorf("PasswordDigest 不符\n实际 %s\n期望 %s", attrs["PasswordDigest"], want)
		}
		vals := parseForm(t, req.body)
		for k, want := range map[string]string{
			"from": "csms100000001", "to": "13800000000", "templateId": "tpl-1",
			"statusCallback": "https://cb.example.com/hook", "signature": "华为测试",
		} {
			if got := vals.Get(k); got != want {
				t.Errorf("%s = %q，期望 %q", k, got, want)
			}
		}
		var paras []string
		if err := json.Unmarshal([]byte(vals.Get("templateParas")), &paras); err != nil {
			t.Fatalf("templateParas 不是 JSON 数组: %v (%q)", err, vals.Get("templateParas"))
		}
		if !reflect.DeepEqual(paras, []string{"123456", "5"}) {
			t.Errorf("templateParas 不符: %v", paras)
		}
	})

	t.Run("模板参数来源", func(t *testing.T) {
		cases := []struct {
			name      string
			extra     string
			payload   map[string]any
			variables map[string]string
			want      []string
		}{
			{"数组", "", map[string]any{"template_params": []any{"a", "b"}}, nil, []string{"a", "b"}},
			{"对象+param_keys", `"param_keys":"code,expire"`, map[string]any{"template_params": map[string]any{"code": "1", "expire": "5"}}, nil, []string{"1", "5"}},
			{"variables 单变量", "", map[string]any{}, map[string]string{"code": "3"}, []string{"3"}},
			{"content 单变量回退", "", map[string]any{"content": "正文X"}, nil, []string{"正文X"}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				srv, got := startCapture(t, http.StatusOK, `{"code":"000000","result":[{"smsMsgId":"m"}]}`)
				res := mustSend(t, p, smsTestMessage("13800000000", tc.payload, tc.variables), cfgFor(srv.URL, tc.extra))
				if !res.OK {
					t.Fatalf("期望成功: %+v", res)
				}
				vals := parseForm(t, got.last().body)
				var paras []string
				if err := json.Unmarshal([]byte(vals.Get("templateParas")), &paras); err != nil {
					t.Fatalf("templateParas 解析失败: %v (%q)", err, vals.Get("templateParas"))
				}
				if !reflect.DeepEqual(paras, tc.want) {
					t.Errorf("templateParas = %v，期望 %v", paras, tc.want)
				}
			})
		}
	})

	t.Run("失败分类", func(t *testing.T) {
		assertRetryableCases(t, p, func(ep string) string { return cfgFor(ep, "") }, []struct {
			name      string
			status    int
			respBody  string
			wantRetry bool
		}{
			{"鉴权失败不可重试", http.StatusOK, `{"code":"E000102","description":"Invalid app_key"}`, false},
			{"参数错不可重试", http.StatusOK, `{"code":"E000027","description":"Invalid request"}`, false},
			{"503 可重试", http.StatusServiceUnavailable, `{}`, true},
			{"429 可重试", http.StatusTooManyRequests, `{}`, true},
		})
	})
}

// ---------------------------------------------------------------------------
// 4. yunpian-sms
// ---------------------------------------------------------------------------

func parseYunpianTplValue(t *testing.T, raw string) map[string]string {
	t.Helper()
	out := map[string]string{}
	if raw == "" {
		return out
	}
	for _, part := range strings.Split(raw, "&") {
		idx := strings.LastIndex(part, "=")
		if idx < 0 || !strings.HasPrefix(part[:idx], "#") || !strings.HasSuffix(part[:idx], "#") {
			t.Fatalf("tpl_value 片段格式不符: %q", part)
		}
		out[strings.Trim(part[:idx], "#")] = part[idx+1:]
	}
	return out
}

func TestCommunityYunpianSMS(t *testing.T) {
	p := loadCommunitySMS(t, "yunpian-sms")
	cfgFor := func(endpoint, extra string) string {
		cfg := fmt.Sprintf(`{"api_key":"yp-key","template_id":"tpl-1","endpoint":%q`, endpoint)
		if extra != "" {
			cfg += "," + extra
		}
		return cfg + "}"
	}

	t.Run("成功：表单字段与 tpl_value 组装", func(t *testing.T) {
		srv, got := startCapture(t, http.StatusOK, `{"code":0,"msg":"OK","sid":"sid-9"}`)
		cfg := cfgFor(srv.URL, `"callback_url":"https://cb.example.com/hook","template_name":"code"`)
		if err := p.Validate(json.RawMessage(cfg)); err != nil {
			t.Fatalf("配置校验失败: %v", err)
		}
		msg := smsTestMessage("13800000000", map[string]any{"template_params": map[string]any{"code": "123456", "expire": "5"}}, nil)
		res := mustSend(t, p, msg, cfg)
		if !res.OK || res.ExternalID != "sid-9" {
			t.Fatalf("期望成功且 external_id=sid-9: %+v", res)
		}
		req := got.last()
		if req.method != http.MethodPost {
			t.Errorf("method 期望 POST，实际 %q", req.method)
		}
		if ct := req.header.Get("Content-Type"); !strings.HasPrefix(ct, "application/x-www-form-urlencoded") {
			t.Errorf("Content-Type 不符: %q", ct)
		}
		vals := parseForm(t, req.body)
		for k, want := range map[string]string{
			"apikey": "yp-key", "mobile": "13800000000", "tpl_id": "tpl-1", "callback_url": "https://cb.example.com/hook",
		} {
			if got := vals.Get(k); got != want {
				t.Errorf("%s = %q，期望 %q", k, got, want)
			}
		}
		wantTpl := map[string]string{"code": "123456", "expire": "5"}
		if got := parseYunpianTplValue(t, vals.Get("tpl_value")); !reflect.DeepEqual(got, wantTpl) {
			t.Errorf("tpl_value = %v，期望 %v", got, wantTpl)
		}
	})

	t.Run("模板参数来源", func(t *testing.T) {
		cases := []struct {
			name      string
			extra     string
			payload   map[string]any
			variables map[string]string
			want      map[string]string
		}{
			{"对象", "", map[string]any{"template_params": map[string]any{"code": "1"}}, nil, map[string]string{"code": "1"}},
			{"数组+param_keys", `"param_keys":"code,expire"`, map[string]any{"template_params": []any{"2", "9"}}, nil, map[string]string{"code": "2", "expire": "9"}},
			{"variables", "", map[string]any{}, map[string]string{"code": "3"}, map[string]string{"code": "3"}},
			{"content 单变量回退", "", map[string]any{"content": "正文X"}, nil, map[string]string{"code": "正文X"}},
			{"title 单变量回退", "", map[string]any{"title": "标题Y"}, nil, map[string]string{"code": "标题Y"}},
			{"默认通知", "", map[string]any{}, nil, map[string]string{"code": "通知"}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				srv, got := startCapture(t, http.StatusOK, `{"code":0,"sid":"s"}`)
				res := mustSend(t, p, smsTestMessage("13800000000", tc.payload, tc.variables), cfgFor(srv.URL, tc.extra))
				if !res.OK {
					t.Fatalf("期望成功: %+v", res)
				}
				vals := parseForm(t, got.last().body)
				if got := parseYunpianTplValue(t, vals.Get("tpl_value")); !reflect.DeepEqual(got, tc.want) {
					t.Errorf("tpl_value = %v，期望 %v", got, tc.want)
				}
			})
		}
	})

	t.Run("失败分类", func(t *testing.T) {
		assertRetryableCases(t, p, func(ep string) string { return cfgFor(ep, "") }, []struct {
			name      string
			status    int
			respBody  string
			wantRetry bool
		}{
			{"余额不足不可重试", http.StatusOK, `{"code":3,"msg":"余额不足"}`, false},
			{"APIKEY 错不可重试", http.StatusOK, `{"code":1,"msg":"bad key"}`, false},
			{"503 可重试", http.StatusServiceUnavailable, `{}`, true},
			{"429 可重试", http.StatusTooManyRequests, `{}`, true},
		})
	})
}

// ---------------------------------------------------------------------------
// 5. qiniu-sms
// ---------------------------------------------------------------------------

var qiniuDateRe = regexp.MustCompile(`^\d{8}T\d{6}Z$`)

func TestCommunityQiniuSMS(t *testing.T) {
	p := loadCommunitySMS(t, "qiniu-sms")
	const secretKey = "qn-sk"
	cfgFor := func(endpoint, extra string) string {
		cfg := fmt.Sprintf(`{"access_key_id":"qn-ak","access_key_secret":%q,"signature_id":"sig-1","template_id":"tpl-1","template_name":"code","endpoint":%q`, secretKey, endpoint)
		if extra != "" {
			cfg += "," + extra
		}
		return cfg + "}"
	}

	t.Run("成功：请求形状与 Qiniu 签名可复算", func(t *testing.T) {
		srv, got := startCapture(t, http.StatusOK, `{"job_id":"job-7"}`)
		cfg := cfgFor(srv.URL+"/v1/message", "")
		if err := p.Validate(json.RawMessage(cfg)); err != nil {
			t.Fatalf("配置校验失败: %v", err)
		}
		msg := smsTestMessage("13800000000", map[string]any{"template_params": map[string]any{"code": "123456", "expire": "5"}}, nil)
		res := mustSend(t, p, msg, cfg)
		if !res.OK || res.ExternalID != "job-7" {
			t.Fatalf("期望成功且 external_id=job-7: %+v", res)
		}
		req := got.last()
		if req.method != http.MethodPost || req.path != "/v1/message" {
			t.Errorf("请求行不符: %s %s", req.method, req.path)
		}
		if ct := req.header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("Content-Type 不符: %q", ct)
		}
		date := req.header.Get("X-Qiniu-Date")
		if !qiniuDateRe.MatchString(date) {
			t.Errorf("X-Qiniu-Date 格式不符: %q", date)
		}
		body := decodeJSONMap(t, req.body)
		for k, want := range map[string]any{"signature_id": "sig-1", "template_id": "tpl-1"} {
			if body[k] != want {
				t.Errorf("%s = %v，期望 %v", k, body[k], want)
			}
		}
		if !reflect.DeepEqual(body["mobiles"], []any{"13800000000"}) {
			t.Errorf("mobiles 不符: %v", body["mobiles"])
		}
		if !reflect.DeepEqual(body["parameters"], map[string]any{"code": "123456", "expire": "5"}) {
			t.Errorf("parameters 不符: %v", body["parameters"])
		}
		hostHeader := strings.TrimPrefix(srv.URL, "http://")
		dataToSign := "POST /v1/message\nHost: " + hostHeader + "\nContent-Type: application/json\nX-Qiniu-Date: " + date + "\n\n" + string(req.body)
		mac := hmac.New(sha1.New, []byte(secretKey))
		_, _ = mac.Write([]byte(dataToSign))
		want := "Qiniu qn-ak:" + base64.URLEncoding.EncodeToString(mac.Sum(nil))
		if got := req.header.Get("Authorization"); got != want {
			t.Errorf("七牛 Authorization 不符\n实际 %s\n期望 %s", got, want)
		}
	})

	t.Run("模板参数来源", func(t *testing.T) {
		cases := []struct {
			name      string
			extra     string
			payload   map[string]any
			variables map[string]string
			want      map[string]any
		}{
			{"对象", "", map[string]any{"template_params": map[string]any{"code": "1"}}, nil, map[string]any{"code": "1"}},
			{"数组+param_keys", `"param_keys":"code,expire"`, map[string]any{"template_params": []any{"2", "9"}}, nil, map[string]any{"code": "2", "expire": "9"}},
			{"variables", "", map[string]any{}, map[string]string{"code": "3"}, map[string]any{"code": "3"}},
			{"content 单变量回退", "", map[string]any{"content": "正文X"}, nil, map[string]any{"code": "正文X"}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				srv, got := startCapture(t, http.StatusOK, `{"job_id":"j"}`)
				res := mustSend(t, p, smsTestMessage("13800000000", tc.payload, tc.variables), cfgFor(srv.URL+"/v1/message", tc.extra))
				if !res.OK {
					t.Fatalf("期望成功: %+v", res)
				}
				body := decodeJSONMap(t, got.last().body)
				if !reflect.DeepEqual(body["parameters"], tc.want) {
					t.Errorf("parameters = %v，期望 %v", body["parameters"], tc.want)
				}
			})
		}
	})

	t.Run("失败分类", func(t *testing.T) {
		assertRetryableCases(t, p, func(ep string) string { return cfgFor(ep+"/v1/message", "") }, []struct {
			name      string
			status    int
			respBody  string
			wantRetry bool
		}{
			{"业务错误不可重试", http.StatusOK, `{"error":"invalid template"}`, false},
			{"缺 job_id 不可重试", http.StatusOK, `{}`, false},
			{"503 可重试", http.StatusServiceUnavailable, `{}`, true},
			{"429 可重试", http.StatusTooManyRequests, `{}`, true},
		})
	})
}

// ---------------------------------------------------------------------------
// 6. netease-sms
// ---------------------------------------------------------------------------

func TestCommunityNeteaseSMS(t *testing.T) {
	p := loadCommunitySMS(t, "netease-sms")
	const appSecret = "ne-secret"
	cfgFor := func(endpoint, extra string) string {
		cfg := fmt.Sprintf(`{"app_key":"ne-key","app_secret":%q,"template_id":"tpl-1","endpoint":%q`, appSecret, endpoint)
		if extra != "" {
			cfg += "," + extra
		}
		return cfg + "}"
	}

	t.Run("成功：请求形状与 CheckSum 可复算", func(t *testing.T) {
		srv, got := startCapture(t, http.StatusOK, `{"code":200,"msg":"ok","obj":"obj-5"}`)
		cfg := cfgFor(srv.URL, `"need_up":true`)
		if err := p.Validate(json.RawMessage(cfg)); err != nil {
			t.Fatalf("配置校验失败: %v", err)
		}
		msg := smsTestMessage("13800000000", map[string]any{"template_params": []any{"123456", "5"}}, nil)
		res := mustSend(t, p, msg, cfg)
		if !res.OK || res.ExternalID != "obj-5" {
			t.Fatalf("期望成功且 external_id=obj-5: %+v", res)
		}
		req := got.last()
		if req.method != http.MethodPost {
			t.Errorf("method 期望 POST，实际 %q", req.method)
		}
		if ct := req.header.Get("Content-Type"); !strings.HasPrefix(ct, "application/x-www-form-urlencoded") {
			t.Errorf("Content-Type 不符: %q", ct)
		}
		nonce := req.header.Get("Nonce")
		curTime := req.header.Get("CurTime")
		if req.header.Get("AppKey") != "ne-key" {
			t.Errorf("AppKey 不符: %q", req.header.Get("AppKey"))
		}
		if nonce == "" || curTime == "" {
			t.Errorf("Nonce/CurTime 缺失: %q %q", nonce, curTime)
		}
		if want := sha1Hex(appSecret + nonce + curTime); req.header.Get("CheckSum") != want {
			t.Errorf("CheckSum 不符\n实际 %s\n期望 %s", req.header.Get("CheckSum"), want)
		}
		vals := parseForm(t, req.body)
		if vals.Get("templateid") != "tpl-1" || vals.Get("needUp") != "true" {
			t.Errorf("templateid/needUp 不符: %v", vals)
		}
		var mobiles, params []string
		if err := json.Unmarshal([]byte(vals.Get("mobiles")), &mobiles); err != nil {
			t.Fatalf("mobiles 不是 JSON 数组: %v (%q)", err, vals.Get("mobiles"))
		}
		if err := json.Unmarshal([]byte(vals.Get("params")), &params); err != nil {
			t.Fatalf("params 不是 JSON 数组: %v (%q)", err, vals.Get("params"))
		}
		if !reflect.DeepEqual(mobiles, []string{"13800000000"}) {
			t.Errorf("mobiles 不符: %v", mobiles)
		}
		if !reflect.DeepEqual(params, []string{"123456", "5"}) {
			t.Errorf("params 不符: %v", params)
		}
	})

	t.Run("模板参数来源与 need_up 默认值", func(t *testing.T) {
		cases := []struct {
			name      string
			extra     string
			payload   map[string]any
			variables map[string]string
			want      []string
		}{
			{"数组", "", map[string]any{"template_params": []any{"a", "b"}}, nil, []string{"a", "b"}},
			{"对象+param_keys", `"param_keys":"code,expire"`, map[string]any{"template_params": map[string]any{"code": "1", "expire": "5"}}, nil, []string{"1", "5"}},
			{"variables 单变量", "", map[string]any{}, map[string]string{"code": "3"}, []string{"3"}},
			{"content 单变量回退", "", map[string]any{"content": "正文X"}, nil, []string{"正文X"}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				srv, got := startCapture(t, http.StatusOK, `{"code":200,"obj":"o"}`)
				res := mustSend(t, p, smsTestMessage("13800000000", tc.payload, tc.variables), cfgFor(srv.URL, tc.extra))
				if !res.OK {
					t.Fatalf("期望成功: %+v", res)
				}
				vals := parseForm(t, got.last().body)
				var params []string
				if err := json.Unmarshal([]byte(vals.Get("params")), &params); err != nil {
					t.Fatalf("params 解析失败: %v (%q)", err, vals.Get("params"))
				}
				if !reflect.DeepEqual(params, tc.want) {
					t.Errorf("params = %v，期望 %v", params, tc.want)
				}
				if vals.Get("needUp") != "false" {
					t.Errorf("needUp 默认值应为 false，实际 %q", vals.Get("needUp"))
				}
			})
		}
	})

	t.Run("失败分类", func(t *testing.T) {
		assertRetryableCases(t, p, func(ep string) string { return cfgFor(ep, "") }, []struct {
			name      string
			status    int
			respBody  string
			wantRetry bool
		}{
			{"模板不存在不可重试", http.StatusOK, `{"code":414,"msg":"template not exist"}`, false},
			{"鉴权失败不可重试", http.StatusOK, `{"code":403,"msg":"checkSum error"}`, false},
			{"503 可重试", http.StatusServiceUnavailable, `{}`, true},
			{"429 可重试", http.StatusTooManyRequests, `{}`, true},
		})
	})
}

// ---------------------------------------------------------------------------
// 7. 社区插件清单安全与打包签名
// ---------------------------------------------------------------------------

type communitySMSCase struct {
	name string
	cfg  func(local string) string
}

func communitySMSCases() []communitySMSCase {
	return []communitySMSCase{
		{"aliyun-sms", func(local string) string {
			return fmt.Sprintf(`{"access_key_id":"ak","access_key_secret":"sk","sign_name":"Herald","template_id":"SMS_1","endpoint":%q}`, local)
		}},
		{"tencent-sms", func(local string) string {
			return fmt.Sprintf(`{"secret_id":"id","secret_key":"key","sdk_app_id":"1400","sign_name":"Herald","template_id":"1","endpoint":%q}`, local)
		}},
		{"huawei-sms", func(local string) string {
			return fmt.Sprintf(`{"app_key":"k","app_secret":"s","sender":"csms1","template_id":"1","app_url":%q}`, local)
		}},
		{"yunpian-sms", func(local string) string {
			return fmt.Sprintf(`{"api_key":"k","template_id":"1","endpoint":%q}`, local)
		}},
		{"qiniu-sms", func(local string) string {
			return fmt.Sprintf(`{"access_key_id":"ak","access_key_secret":"sk","signature_id":"sig","template_id":"1","endpoint":%q}`, local+"/v1/message")
		}},
		{"netease-sms", func(local string) string {
			return fmt.Sprintf(`{"app_key":"k","app_secret":"s","template_id":"1","endpoint":%q}`, local)
		}},
	}
}

// TestCommunitySMSHostWhitelist 确认真实 manifest 的 hosts 白名单会挡住任意本地/第三方地址。
func TestCommunitySMSHostWhitelist(t *testing.T) {
	msg := smsTestMessage("13800000000", map[string]any{"content": "x", "template_params": []any{"1"}}, nil)
	for _, tc := range communitySMSCases() {
		t.Run(tc.name, func(t *testing.T) {
			p := loadPluginFrom(t, communitySMSDir(tc.name))
			srv, _ := startCapture(t, http.StatusOK, `{}`)
			res, err := p.Send(t.Context(), msg, json.RawMessage(tc.cfg(srv.URL)))
			if err != nil {
				t.Fatalf("白名单拒绝应返回不可重试结果，而不是适配器错误: %v", err)
			}
			if res.OK || res.Retryable || !strings.Contains(res.Error, "白名单") {
				t.Errorf("期望不可重试的白名单错误，实际 %+v", res)
			}
		})
	}
}

// TestCommunitySMSNetworkErrorIsRetryable 确认连接类故障被翻译为 retryable=true（而非适配器异常）。
func TestCommunitySMSNetworkErrorIsRetryable(t *testing.T) {
	msg := smsTestMessage("13800000000", map[string]any{"content": "x", "template_params": []any{"1"}}, nil)
	for _, tc := range communitySMSCases() {
		t.Run(tc.name, func(t *testing.T) {
			p := loadCommunitySMS(t, tc.name)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
			endpoint := srv.URL
			srv.Close()
			res := mustSend(t, p, msg, tc.cfg(endpoint))
			if res.OK || !res.Retryable || res.Error == "" {
				t.Errorf("连接失败应返回可重试失败: %+v", res)
			}
		})
	}
}

// TestCommunityPluginsSignAndVerify 验证社区插件都能被加载、打包签名并验签（发布流程走同一路径）。
func TestCommunityPluginsSignAndVerify(t *testing.T) {
	const communityDir = "../../community"
	entries, err := os.ReadDir(communityDir)
	if err != nil {
		t.Fatalf("读取社区插件目录: %v", err)
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if _, err := os.Stat(filepath.Join(communityDir, e.Name(), "plugin.yaml")); err != nil {
			continue
		}
		names = append(names, e.Name())
	}
	sort.Strings(names)
	if len(names) < 6 {
		t.Fatalf("社区短信插件应至少 6 个，实际 %d: %v", len(names), names)
	}
	pub, priv := plugin.GenerateKeyPair()
	ts := plugin.NewTrustStore()
	if err := ts.Add(pub, "test-key"); err != nil {
		t.Fatal(err)
	}
	pol := &plugin.SignPolicy{Trusted: ts}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(communityDir, name)
			if _, err := plugin.LoadPluginWith(dir, map[string]plugin.Runtime{"script-js": scriptjs.New()}); err != nil {
				t.Fatalf("加载社区插件 %s: %v", name, err)
			}
			pkg, err := plugin.BuildSignedPackage(dir, priv)
			if err != nil {
				t.Fatalf("打包签名 %s: %v", name, err)
			}
			if err := plugin.VerifyPackage(pkg, pol); err != nil {
				t.Fatalf("验签 %s: %v", name, err)
			}
		})
	}
}
