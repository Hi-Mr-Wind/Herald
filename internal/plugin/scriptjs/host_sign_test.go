package scriptjs_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/plugin"
	"github.com/hi-mr-wind/herald/internal/plugin/scriptjs"
)

// RFC 4231 HMAC-SHA256 测试向量 + URL 编码（钉钉/飞书加签的原语）。
func TestHost_签名原语(t *testing.T) {
	rt := scriptjs.New()
	src := []byte(`
function send(msg, cfg, host) {
    var mac = host.crypto.hmac_sha256_base64("Jefe", "what do ya want for nothing?");
    return { ok: true, external_id: mac + "|" + host.url_encode("a b/c?d=e") };
}`)
	prog, err := rt.Compile("send.js", src, plugin.Caps{Crypto: true}, plugin.Limits{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	res, err := prog.Send(context.Background(), plugin.ScriptMessage{}, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	want := "W9zBRr9gdU5qBCQmCJV1x1oAPwidJzmDnexYuWTsOEM=|a%20b%2Fc%3Fd%3De"
	if res == nil || res.ExternalID != want {
		got := "<nil>"
		if res != nil {
			got = res.ExternalID
		}
		t.Fatalf("签名原语结果 %q，期望 %q", got, want)
	}
	_ = strings.TrimSpace
}

// SHA-1 / HMAC-SHA1 / 原始摘要 / 编码密钥链：阿里云、腾讯云、华为云、七牛、网易云信签名所需原语。
func TestHost_签名原语扩展(t *testing.T) {
	rt := scriptjs.New()
	src := []byte(`
function send(msg, cfg, host) {
    var text = "The quick brown fox jumps over the lazy dog";
    var out = {
        h1: host.crypto.hmac_sha1("key", text),
        h1b64: host.crypto.hmac_sha1_base64("key", text),
        s256b64: host.crypto.sha256_base64("abc"),
        s1: host.crypto.sha1("abc"),
        chainH1: host.crypto.hmac("sha1", "a2V5", text, { key_encoding: "base64" }),
        chainH256: host.crypto.hmac("sha256", "a2V5", text, { key_encoding: "base64", output_encoding: "base64" }),
        hexKey: host.crypto.hmac("sha1", "6b6579", text, { key_encoding: "hex" }),
        b64url: host.crypto.hmac("sha1", "key", text, { output_encoding: "base64url" })
    };
    return { ok: true, external_id: host.json.encode(out) };
}`)
	prog, err := rt.Compile("send.js", src, plugin.Caps{Crypto: true}, plugin.Limits{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	res, err := prog.Send(context.Background(), plugin.ScriptMessage{}, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if res == nil || !res.OK {
		t.Fatalf("签名原语执行失败: %+v", res)
	}
	var got map[string]string
	if err := json.Unmarshal([]byte(res.ExternalID), &got); err != nil {
		t.Fatalf("结果不是 JSON: %v (%q)", err, res.ExternalID)
	}
	want := map[string]string{
		"h1":        "de7c9b85b8b78aa6bc8a7a36f70a90701c9db4d9",
		"h1b64":     "3nybhbi3iqa8ino29wqQcBydtNk=",
		"s256b64":   "ungWv48Bz+pBQUDeXa4iI7ADYaOWF3qctBD/YfIAFa0=",
		"s1":        "a9993e364706816aba3e25717850c26c9cd0d89d",
		"chainH1":   "de7c9b85b8b78aa6bc8a7a36f70a90701c9db4d9",
		"chainH256": "97yD9DBThCSxMpjmqm+xQ+9NWaFJRhdZl0edvC0aPNg=",
		"hexKey":    "de7c9b85b8b78aa6bc8a7a36f70a90701c9db4d9",
		"b64url":    "3nybhbi3iqa8ino29wqQcBydtNk=",
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s = %q，期望 %q", k, got[k], w)
		}
	}
}
