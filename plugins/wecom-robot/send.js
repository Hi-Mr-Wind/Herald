// 企业微信群机器人（text / markdown，docs/message-format.md）。
// 原为 declarative 驱动；因 markdown/text 分支 + card/附件降级需要条件拼接，
// 模板表达困难，按 plugin-spec §5 改为 script-js，判定逻辑与声明式版一致
// （status == 200 && errcode == 0 成功；status >= 500 || 429 可重试）。
//
// 消息格式：
//   - 富渲染触发：payload.markdown / payload.card 存在，或 msg.format 为 markdown|card；
//   - 触发后发 markdown 消息（企微 markdown 语法：标题/加粗/链接/行内代码/引用，
//     不支持图片）：正文（markdown > content > title > "通知"）+ 附件链接行；
//   - card.image → [图片](url) 链接行（图片语法不支持，降级为链接）；
//   - card.link  → [文案](url) 行（按钮降级为链接）；
//   - 其余情况保持 text 消息：content > title > "通知"（纯文本降级兜底）。
function send(msg, cfg, host) {
    var p = msg.payload || {};
    var card = p.card || {};
    var rich = !!(p.markdown || p.card) || msg.format === "markdown" || msg.format === "card";

    var body;
    if (rich) {
        var md = p.markdown || p.content || p.title || "通知";
        if (card.image) {
            md += "\n[图片](" + card.image + ")";
        }
        if (card.link) {
            md += "\n[" + (card.link_text || "查看详情") + "](" + card.link + ")";
        }
        md += attachmentLines(msg, p);
        body = { msgtype: "markdown", markdown: { content: md } };
    } else {
        body = { msgtype: "text", text: { content: p.content || p.title || "通知" } };
    }

    var resp = host.http.post(cfg.webhook, {
        headers: { "Content-Type": "application/json" },
        json: body
    });
    // 企业微信固定以 HTTP 200 + {"errcode":0,"errmsg":"ok"} 表示成功，业务错误也走 errcode。
    if (resp.status === 200 && resp.json && resp.json.errcode === 0) {
        return { ok: true };
    }
    var errcode = resp.json && resp.json.errcode !== undefined ? resp.json.errcode : "";
    var errmsg = resp.json && resp.json.errmsg ? resp.json.errmsg : resp.text;
    if (resp.status >= 500 || resp.status === 429) {
        return { ok: false, retryable: true, error: "errcode=" + errcode + " " + errmsg };
    }
    return { ok: false, retryable: false, error: "errcode=" + errcode + " " + errmsg };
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
