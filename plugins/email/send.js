// email 插件入口（script-js，docs/specs/plugin-spec.md §5）：
// 用 host.smtp.send 发一封邮件：富消息生成 HTML 正文 + text/plain 回退，
// 两者以 multipart/alternative 送出（host.smtp.send 同时收 text 与 html）。
//
// 消息格式（docs/message-format.md）：
//   - subject = payload.subject -> payload.title -> "通知"；
//   - HTML 正文：<h2>title</h2> + 正文（markdown 极简转 HTML 优先，缺省 content 段落）
//     + card.image <img> + card.link 按钮行 + attachments <a> 链接列表；
//   - text/plain 回退 = payload.text -> content/title + 链接罗列（card.link 与附件）；
//   - 附件取 msg.attachments（信封字段）优先，回退 payload.attachments（引用数组）；
//   - 收件人 = msg.targets（多收件人）-> msg.target（当前脚本边界只注入首个接收方）；
//     渠道配置的 default_target 由引擎/试发兜底成 msg.target，脚本只看消息。
function send(msg, cfg, host) {
    var to = (msg.targets || []).map(function (t) { return (t && t.id) || ""; });
    if (to.length === 0 && msg.target) {
        to = [msg.target];
    }
    to = to.filter(function (addr) { return String(addr).trim() !== ""; });
    if (to.length === 0) {
        // 收件人只来自消息（渠道配置不提供）：给出可操作的原因，别让管理台
        // 只看到宿主层的 "opts.to 不能为空"。
        return {
            ok: false,
            retryable: false,
            error: "收件人为空：email 渠道需要消息 target（收件人邮箱）。" +
                "试发时填「收件人 / target」，或在渠道配置里设 default_target；" +
                "正式发送请在消息 targets 里指定收件人。"
        };
    }
    var p = msg.payload || {};
    var card = p.card || {};
    var atts = attachments(msg, p);

    // text/plain 回退：既有 text/content 回退链 + 链接罗列。
    var plain = p.text || p.content || p.title || "";
    var links = "";
    if (card.link) {
        links += "\n" + (card.link_text || "查看详情") + ": " + card.link;
    }
    for (var i = 0; i < atts.length; i++) {
        links += "\n" + atts[i].name + ": " + atts[i].url;
    }
    plain += links;

    // HTML 正文：标题 + 正文（markdown 优先）+ 卡片图/按钮 + 附件列表。
    var html = "";
    if (p.title) {
        html += "<h2>" + esc(p.title) + "</h2>";
    }
    if (p.markdown) {
        html += mdToHtml(p.markdown);
    } else if (p.content || p.title) {
        html += "<p>" + esc(p.content || p.title).replace(/\n/g, "<br>") + "</p>";
    }
    if (card.image) {
        html += '<p><img src="' + esc(card.image) + '" alt=""></p>';
    }
    if (card.link) {
        html += '<p><a href="' + esc(card.link) + '">' + esc(card.link_text || "查看详情") + "</a></p>";
    }
    if (atts.length) {
        html += "<ul>";
        for (var j = 0; j < atts.length; j++) {
            html += '<li><a href="' + esc(atts[j].url) + '">' + esc(atts[j].name) + "</a></li>";
        }
        html += "</ul>";
    }

    try {
        host.smtp.send({
            server: {
                host: cfg.host,
                port: cfg.port,
                username: cfg.username,
                password: cfg.password,
                // schema 的 default 仅是表单提示，这里兜底 auto：465 自动走隐式 TLS，
                // 其余端口走 STARTTLS（端口与 tls 不匹配是这类渠道最常见的错误）。
                tls: cfg.tls || "auto"
            },
            from: cfg.from,
            to: to,
            subject: p.subject || p.title || "通知",
            text: plain,
            html: html
        });
        return { ok: true };
    } catch (e) {
        // SMTP 失败以配置/认证/收件人错误为主，统一按不可重试失败返回；
        // 网络类瞬时错误如需重试语义，可在此按错误信息自行判别后改 retryable。
        return { ok: false, retryable: false, error: String(e) };
    }
}

// esc：HTML 转义（& < > "），markdown 转换与拼接前先做。
function esc(s) {
    return String(s).replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;");
}

// mdToHtml：极简 markdown → HTML（≈30 行）：#→<h3>、**→<b>、*→<i>、
// [text](url)→<a>、换行→<br>。不支持嵌套/代码块等复杂语法，够用即可。
function mdToHtml(md) {
    var lines = esc(md).split("\n");
    for (var i = 0; i < lines.length; i++) {
        var m = lines[i].match(/^#{1,6}\s+(.*)$/);
        lines[i] = m ? "<h3>" + inline(m[1]) + "</h3>" : inline(lines[i]);
    }
    return lines.join("<br>");
}

// inline：行内语法——链接、加粗、斜体（先链接后强调，避免链接文本被截断）。
function inline(s) {
    return s
        .replace(/\[([^\]]+)\]\(([^()\s]+)\)/g, '<a href="$2">$1</a>')
        .replace(/\*\*([^*]+)\*\*/g, "<b>$1</b>")
        .replace(/\*([^*]+)\*/g, "<i>$1</i>");
}

// attachments：附件归一化（msg.attachments 优先，回退 payload.attachments）。
// 键兼容两种拼写：信封结构体为 Type/URL/Name/MIME/Size，JSON 引用数组为小写。
function attachments(msg, p) {
    var src = (msg.attachments && msg.attachments.length) ? msg.attachments : (p.attachments || []);
    var out = [];
    for (var i = 0; i < src.length; i++) {
        var a = src[i] || {};
        var url = a.url || a.URL || "";
        if (!url) {
            continue;
        }
        out.push({
            type: a.type || a.Type || "link",
            url: url,
            name: a.name || a.Name || "附件",
            mime: a.mime || a.MIME || "",
            size: a.size || a.Size || 0
        });
    }
    return out;
}
