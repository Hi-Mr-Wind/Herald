// qq-bot 插件入口（script-js）：QQ 机器人官方 API v2。
// 流程：无 access_token 先换取（业务失败 HTTP 仍 200，错误在 body 的 code 字段），
// 再向群发文本主动消息。只做协议适配，重试策略由引擎决定。
//
// payload 约定（回退链）：content = payload.content -> payload.title -> "通知"
// 目标 = msg.target（group_openid）。
function send(msg, cfg, host) {
    var apiBase = cfg.api_base || "https://api.bot.qq.com";
    var content = msg.payload.content || msg.payload.title || "通知";
    var token = cfg.access_token;
    if (!token) {
        // 1) 换取 app access_token：POST {api_base}/app/getAppAccessToken
        // 业务失败（如 100016=appid/secret 错）HTTP 仍 200，错误在 body 的 code 字段；
        // 有效期内重复取返回相同 token，无需缓存。
        var tr = host.http.post(apiBase + "/app/getAppAccessToken", {
            json: { appId: cfg.app_id, clientSecret: cfg.client_secret }
        });
        if (tr.status === 429 || tr.status >= 500) {
            return { ok: false, retryable: true, error: "HTTP " + tr.status + " 换取 access_token 失败" };
        }
        if (!tr.json || !tr.json.access_token) {
            var tCode = tr.json && tr.json.code !== undefined ? tr.json.code : "";
            var tMsg = (tr.json && tr.json.message) ? tr.json.message : tr.text;
            return { ok: false, retryable: false, error: "换取 access_token 失败: code=" + tCode + " " + tMsg };
        }
        token = tr.json.access_token;
    }

    // 2) 发送群消息：POST {api_base}/v2/groups/{group_openid}/messages
    var resp = host.http.post(apiBase + "/v2/groups/" + msg.target + "/messages", {
        headers: { Authorization: "QQBot " + token },
        json: { msg_type: 0, content: content }
    });
    if (resp.json && resp.json.id) {
        return { ok: true, external_id: resp.json.id };
    }
    // 失败体 {err_code, message}（如 40034100=主动消息超频、40054003=机器人不在群）。
    // status 429/5xx 或 err_code==40034100 → 可重试；其余业务错误 → 不可重试。
    var errCode = resp.json && resp.json.err_code !== undefined ? resp.json.err_code : "";
    var message = (resp.json && resp.json.message) ? resp.json.message : resp.text;
    var retryable = resp.status === 429 || resp.status >= 500 || errCode === 40034100;
    return { ok: false, retryable: retryable, error: "err_code=" + errCode + " " + message };
}
