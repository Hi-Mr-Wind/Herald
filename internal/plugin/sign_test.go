package plugin_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"crypto/hmac"
	"crypto/sha256"

	"github.com/hi-mr-wind/herald/internal/core"
)

// 加签模式端到端：URL 必须携带 timestamp 与按官方算法计算的 sign
// （sign = urlencode(base64(hmac_sha256(secret, timestamp + "\n" + secret)))）。
// 回归钉钉 errcode 310000「签名不匹配」问题。
func TestSign_钉钉与飞书加签(t *testing.T) {
	for _, tc := range []struct {
		pluginID string
		okBody   string
	}{
		{"dingtalk-robot", `{"errcode":0,"errmsg":"ok"}`},
		{"feishu-robot", `{"code":0,"msg":"success"}`},
	} {
		t.Run(tc.pluginID, func(t *testing.T) {
			p := loadOfficial(t, tc.pluginID)
			var gotURL string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotURL = r.URL.String()
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, tc.okBody)
			}))
			defer srv.Close()

			secret := "SECtest-secret"
			cfg, _ := json.Marshal(map[string]any{
				"webhook": srv.URL + "/robot/send?access_token=abc",
				"secret":  secret,
			})
			msg := &core.Message{Payload: map[string]any{"title": "加签测试"}}
			res, err := p.Send(context.Background(), msg, cfg)
			if err != nil || res == nil || !res.OK {
				t.Fatalf("发送应成功: res=%+v err=%v", res, err)
			}

			u, err := url.Parse(gotURL)
			if err != nil {
				t.Fatal(err)
			}
			q := u.Query()
			if q.Get("access_token") != "abc" {
				t.Fatalf("原 query 参数应保留: %s", gotURL)
			}
			ts := q.Get("timestamp")
			sign := q.Get("sign")
			if ts == "" || sign == "" {
				t.Fatalf("应携带 timestamp/sign: %s", gotURL)
			}
			mac := hmac.New(sha256.New, []byte(secret))
			mac.Write([]byte(ts + "\n" + secret))
			want := base64.StdEncoding.EncodeToString(mac.Sum(nil))
			// url.Values.Get 返回的是解码后的值，直接与 base64 原文比对。
			if sign != want {
				t.Fatalf("sign 不匹配官方算法: got %q want %q", sign, want)
			}
		})
	}
}

// 无 secret 时不加签（关键词/IP 白名单模式不受影响）。
func TestSign_无Secret不加签(t *testing.T) {
	p := loadOfficial(t, "dingtalk-robot")
	var gotURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotURL = r.URL.String()
		fmt.Fprint(w, `{"errcode":0}`)
	}))
	defer srv.Close()
	cfg, _ := json.Marshal(map[string]any{"webhook": srv.URL + "/robot/send?access_token=abc"})
	res, err := p.Send(context.Background(), &core.Message{Payload: map[string]any{"title": "x"}}, cfg)
	if err != nil || res == nil || !res.OK {
		t.Fatalf("发送应成功: res=%+v err=%v", res, err)
	}
	if strings.Contains(gotURL, "sign=") || strings.Contains(gotURL, "timestamp=") {
		t.Fatalf("无 secret 不应附加签名参数: %s", gotURL)
	}
}

// 富消息（markdown 分支）的加签不受渲染分支影响：
// URL 照常携带 timestamp/sign 且算法一致，body 走 markdown 消息。
func TestSign_富消息加签(t *testing.T) {
	p := loadOfficial(t, "dingtalk-robot")
	var gotURL string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotURL = r.URL.String()
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"errcode":0,"errmsg":"ok"}`)
	}))
	defer srv.Close()

	secret := "SECrich-secret"
	cfg, _ := json.Marshal(map[string]any{
		"webhook": srv.URL + "/robot/send?access_token=abc",
		"secret":  secret,
	})
	msg := &core.Message{Payload: map[string]any{"title": "加签测试", "markdown": "**富**消息"}}
	res, err := p.Send(context.Background(), msg, cfg)
	if err != nil || res == nil || !res.OK {
		t.Fatalf("发送应成功: res=%+v err=%v", res, err)
	}

	u, err := url.Parse(gotURL)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	ts := q.Get("timestamp")
	sign := q.Get("sign")
	if ts == "" || sign == "" {
		t.Fatalf("markdown 分支应携带 timestamp/sign: %s", gotURL)
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(ts + "\n" + secret))
	if want := base64.StdEncoding.EncodeToString(mac.Sum(nil)); sign != want {
		t.Fatalf("sign 不匹配官方算法: got %q want %q", sign, want)
	}

	var body map[string]any
	if err := json.Unmarshal(gotBody, &body); err != nil {
		t.Fatalf("body 不是合法 JSON: %v\n%s", err, gotBody)
	}
	if body["msgtype"] != "markdown" {
		t.Errorf("富消息应走 markdown 分支，实际 msgtype=%v: %s", body["msgtype"], gotBody)
	}
}
