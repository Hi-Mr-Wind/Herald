// 云片短信（script-js）。协议参照 sms4j 3.3.6 的 yunpian 实现。
// 只做协议适配：重试次数、退避与路由由 Herald 引擎决定。
//
// 模板参数取值顺序（序列化为 #key#=value&... 的 tpl_value）：
//   1. payload.template_params（对象，或数组 + config.param_keys / template_name）
//   2. msg.variables（对象；有 param_keys 时按 param_keys 取）
//   3. 单变量 { config.template_name || "code": payload.content || payload.title || "通知" }

function s(v) {
    if (v === undefined || v === null) return "";
    return String(v);
}

function trim(v) {
    return s(v).replace(/^\s+|\s+$/g, "");
}

function isArray(v) {
    return Object.prototype.toString.call(v) === "[object Array]";
}

function isObject(v) {
    return v !== null && typeof v === "object" && !isArray(v);
}

function csv(v) {
    var out = [];
    var parts = trim(v).split(",");
    for (var i = 0; i < parts.length; i++) {
        var p = trim(parts[i]);
        if (p) out.push(p);
    }
    return out;
}

function messageText(msg) {
    var p = msg.payload || {};
    var content = s(p.content);
    if (content) return content;
    var title = s(p.title);
    if (title) return title;
    return "通知";
}

function namedParams(msg, cfg) {
    var p = msg.payload || {};
    var keys = csv(cfg.param_keys);
    var raw = p.template_params;
    var i;
    if (isObject(raw)) {
        var out = {};
        var rawKeys = Object.keys(raw);
        for (i = 0; i < rawKeys.length; i++) out[rawKeys[i]] = s(raw[rawKeys[i]]);
        return { value: out };
    }
    if (isArray(raw)) {
        if (keys.length) {
            var mapped = {};
            for (i = 0; i < keys.length; i++) mapped[keys[i]] = s(raw[i]);
            return { value: mapped };
        }
        if (raw.length === 1) {
            var singleFromArray = {};
            singleFromArray[trim(cfg.template_name) || "code"] = s(raw[0]);
            return { value: singleFromArray };
        }
        return { error: "payload.template_params 为数组时必须配置 param_keys（或只传一个元素）" };
    }
    var vars = msg.variables || {};
    var varKeys = Object.keys(vars);
    if (varKeys.length) {
        var picked = {};
        if (keys.length) {
            for (i = 0; i < keys.length; i++) picked[keys[i]] = s(vars[keys[i]]);
        } else {
            for (i = 0; i < varKeys.length; i++) picked[varKeys[i]] = s(vars[varKeys[i]]);
        }
        return { value: picked };
    }
    var single = {};
    single[trim(cfg.template_name) || "code"] = messageText(msg);
    return { value: single };
}

function summarize(resp) {
    var text = "";
    if (resp.json) {
        try {
            text = JSON.stringify(resp.json);
        } catch (e) {
            text = s(resp.text);
        }
    } else {
        text = s(resp.text);
    }
    return text.slice(0, 300);
}

// 网络错误/超时返回可重试失败（重试次数由引擎决定）；白名单/URL/参数类错误不可重试。
function postHTTP(host, url, opts) {
    try {
        return { resp: host.http.post(url, opts) };
    } catch (e) {
        var message = String((e && e.message) || e);
        var permanent = message.indexOf("白名单") >= 0 || message.indexOf("非法 URL") >= 0 ||
            message.indexOf("URL 不能为空") >= 0 || message.indexOf("构造请求") >= 0 ||
            message.indexOf("opts") >= 0 || message.indexOf("必须") >= 0;
        return { error: message, retryable: !permanent };
    }
}

function send(msg, cfg, host) {
    var payload = msg.payload || {};
    var phone = trim(msg.target);
    if (!phone) {
        return { ok: false, retryable: false, error: "缺少接收手机号（msg.target）" };
    }
    var templateId = trim(payload.template_id) || trim(cfg.template_id);
    if (!templateId) {
        return { ok: false, retryable: false, error: "缺少模板 ID：请配置 template_id，或在 payload.template_id 中传入" };
    }
    var resolved = namedParams(msg, cfg);
    if (resolved.error) {
        return { ok: false, retryable: false, error: resolved.error };
    }

    var keys = Object.keys(resolved.value);
    var valueParts = [];
    for (var i = 0; i < keys.length; i++) {
        valueParts.push("#" + keys[i] + "#=" + s(resolved.value[keys[i]]));
    }
    var fields = [
        ["apikey", s(cfg.api_key)],
        ["mobile", phone],
        ["tpl_id", templateId],
        ["tpl_value", valueParts.join("&")]
    ];
    var callbackUrl = trim(cfg.callback_url);
    if (callbackUrl) fields.push(["callback_url", callbackUrl]);
    var bodyParts = [];
    for (i = 0; i < fields.length; i++) {
        bodyParts.push(host.url_encode(fields[i][0]) + "=" + host.url_encode(fields[i][1]));
    }

    var endpoint = trim(cfg.endpoint) || "https://sms.yunpian.com/v2/sms/tpl_single_send.json";
    var call = postHTTP(host, endpoint, {
        headers: {
            "Accept": "application/json; charset=utf-8",
            "Content-Type": "application/x-www-form-urlencoded; charset=utf-8"
        },
        body: bodyParts.join("&")
    });
    if (call.error) return { ok: false, retryable: call.retryable, error: "HTTP 请求失败: " + call.error };
    var resp = call.resp;

    if (resp.status >= 500 || resp.status === 429) {
        return { ok: false, retryable: true, error: "HTTP " + resp.status + " " + summarize(resp) };
    }
    var j = resp.json;
    if (resp.status >= 200 && resp.status < 300 && j && Number(j.code) === 0) {
        return { ok: true, external_id: s(j.sid) };
    }
    var code = j && j.code !== undefined && j.code !== null ? s(j.code) : "";
    var message = j && (j.msg || j.message) ? s(j.msg || j.message) : summarize(resp);
    return {
        ok: false,
        retryable: false,
        error: "HTTP " + resp.status + (code ? " code=" + code + ": " : " ") + message
    };
}
