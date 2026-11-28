// sms-generic 插件入口（script-js）：通用签名 HTTP 短信网关示例。
// 只做协议适配，重试策略由引擎决定。
//
// 签名规则是示例：HMAC-SHA256(app_secret, app_key + timestamp + phone + content)，
// 结果为 hex 小写（64 字符）；拼接顺序与算法按你的网关调整。
//
// payload 约定（回退链）：content = payload.content -> payload.title -> "通知"
function send(msg, cfg, host) {
    var timestamp = host.time.now();
    var phone = msg.target;
    var content = msg.payload.content || msg.payload.title || "通知";
    var sign = host.crypto.hmac_sha256(cfg.app_secret, cfg.app_key + timestamp + phone + content);
    var resp = host.http.post(cfg.endpoint, {
        json: {
            app_key: cfg.app_key,
            timestamp: timestamp,
            phone: phone,
            content: content,
            sign: sign
        }
    });
    // status >= 500 或 429 → 可重试；业务成功按 code == 0 判定。
    if (resp.status >= 500 || resp.status === 429) {
        return { ok: false, retryable: true, error: "HTTP " + resp.status };
    }
    if (resp.json && resp.json.code === 0) {
        return { ok: true, external_id: resp.json.biz_id || "" };
    }
    return {
        ok: false,
        retryable: false,
        error: "HTTP " + resp.status + " " + (resp.json ? host.json.encode(resp.json) : resp.text)
    };
}
