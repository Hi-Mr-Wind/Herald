// 钉钉群自定义机器人（text / markdown / card 降级渲染，docs/message-format.md）。
//
// 消息格式：
//   - 富渲染触发：payload.markdown / payload.card 存在，或 msg.format 为 markdown|card；
//   - 正文源（渲染优先级 card > markdown > content/title，card 不含正文）：
//     markdown > content > title > "通知"；
//   - card.image → markdown 末尾追加 ![](url)（钉钉 markdown 支持图片语法）；
//   - card.link  → 追加 [文案](url) 行（按钮降级为链接）；
//   - attachments → [名称](url) 链接列表（msg.attachments 优先，回退 payload.attachments）；
//   - 其余情况保持 text 消息：content > title > "通知"（纯文本降级兜底）。
//
// 安全模式：勾选「加签」时填写 secret —— 本脚本按官方算法在 URL 上附
// timestamp 与 sign：stringToSign = timestamp + "\n" + secret，
// sign = urlencode(base64(hmac_sha256(key=secret, stringToSign)))。
// 关键词/IP 白名单模式无需 secret。
function send(msg, cfg, host) {
    var p = msg.payload || {};
    var card = p.card || {};
    var rich = !!(p.markdown || p.card) || msg.format === "markdown" || msg.format === "card";
    var url = cfg.webhook;
    if (cfg.secret) {
        var ts = String(Date.now());
        var sign = host.crypto.hmac_sha256_base64(cfg.secret, ts + "\n" + cfg.secret);
        url += (url.indexOf("?") >= 0 ? "&" : "?") +
            "timestamp=" + host.url_encode(ts) + "&sign=" + host.url_encode(sign);
    }

    var body;
    if (rich) {
        var md = p.markdown || p.content || p.title || "通知";
        if (card.image) {
            md += "\n![](" + card.image + ")";
        }
        if (card.link) {
            md += "\n[" + (card.link_text || "查看详情") + "](" + card.link + ")";
        }
        md += attachmentLines(msg, p);
        body = { msgtype: "markdown", markdown: { title: title(msg, p), text: md } };
    } else {
        body = { msgtype: "text", text: { content: p.content || p.title || "通知" } };
    }

    var resp = host.http.post(url, {
        headers: { "Content-Type": "application/json" },
        json: body
    });
    if (resp.json && resp.json.errcode === 0) {
        return { ok: true };
    }
    var errcode = resp.json && resp.json.errcode !== undefined ? resp.json.errcode : "";
    var errmsg = resp.json && resp.json.errmsg ? resp.json.errmsg : resp.text;
    if (resp.status >= 500 || resp.status === 429) {
        return { ok: false, retryable: true, error: "errcode=" + errcode + " " + errmsg };
    }
    return { ok: false, retryable: false, error: "errcode=" + errcode + " " + errmsg };
}

// title：payload.title，缺省取纯文本首行（去掉 markdown 标题标记），再兜底"通知"。
function title(msg, p) {
    if (p.title) {
        return p.title;
    }
    var line = String(p.content || p.markdown || "").split("\n")[0].replace(/^\s*#+\s*/, "").trim();
    return line || "通知";
}

// attachmentLines 把附件降级为 markdown 链接行（名称缺省"附件"，无 URL 的跳过）。
// 键兼容两种拼写：msg.attachments 为信封结构体（Type/URL/Name），
// payload.attachments 为 JSON 引用数组（type/url/name）。
function attachmentLines(msg, p) {
    var src = (msg.attachments && msg.attachments.length) ? msg.attachments : (p.attachments || []);
    var out = "";
    for (var i = 0; i < src.length; i++) {
        var a = src[i] || {};
        var u = a.url || a.URL || "";
        if (!u) {
            continue;
        }
        out += "\n[" + (a.name || a.Name || "附件") + "](" + u + ")";
    }
    return out;
}
