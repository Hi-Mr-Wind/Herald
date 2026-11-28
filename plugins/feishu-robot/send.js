// 飞书群自定义机器人（text / interactive 卡片，docs/message-format.md）。
//
// 消息格式：
//   - 富渲染触发：payload.markdown / payload.card 存在，或 msg.format 为 markdown|card；
//   - 触发后发 interactive 卡片（元素顺序固定）：
//     [0] markdown 元素：正文（markdown > content > title > "通知"）+ 附件链接行；
//     [1] img 元素（card.image 存在时）：原图内嵌；
//     [2] action 元素（card.link 存在时）：primary 按钮，文案 card.link_text 缺省"查看详情"；
//   - 其余情况保持 text 消息：content > title > "通知"（纯文本降级兜底）。
//
// 加签模式（与钉钉同款算法）：URL 附 timestamp 与 sign，
// sign = urlencode(base64(hmac_sha256(key=secret, timestamp + "\n" + secret)))。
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
        var head = title(msg, p);
        var md = (p.markdown || p.content || p.title || "通知") + attachmentLines(msg, p);
        var elements = [{ tag: "markdown", text: md }];
        if (card.image) {
            elements.push({
                tag: "img",
                img: { src: card.image, alt: { tag: "plain_text", content: head } }
            });
        }
        if (card.link) {
            elements.push({
                tag: "action",
                actions: [{
                    tag: "button",
                    text: { tag: "plain_text", content: card.link_text || "查看详情" },
                    url: card.link,
                    type: "primary"
                }]
            });
        }
        body = {
            msg_type: "interactive",
            card: {
                config: { wide_screen_mode: true },
                header: { title: { tag: "plain_text", content: head } },
                elements: elements
            }
        };
    } else {
        body = { msg_type: "text", content: { text: p.content || p.title || "通知" } };
    }

    var resp = host.http.post(url, {
        headers: { "Content-Type": "application/json" },
        json: body
    });
    // 新版返回 {"code":0}，旧版返回 {"StatusCode":0}。
    if (resp.json && (resp.json.code === 0 || resp.json.StatusCode === 0)) {
        return { ok: true };
    }
    var code = resp.json && resp.json.code !== undefined ? resp.json.code : "";
    var errmsg = resp.json && resp.json.msg ? resp.json.msg : resp.text;
    if (resp.status >= 500 || resp.status === 429) {
        return { ok: false, retryable: true, error: "code=" + code + " " + errmsg };
    }
    return { ok: false, retryable: false, error: "code=" + code + " " + errmsg };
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
