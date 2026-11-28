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
