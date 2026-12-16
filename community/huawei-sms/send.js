// 华为云短信（script-js）。协议参照 sms4j 3.3.6 的 huawei 实现与华为云 batchSendSms/v1 文档。
// 只做协议适配：重试次数、退避与路由由 Herald 引擎决定。
//
// 模板参数取值顺序（转换为 templateParas JSON 数组字符串）：
//   1. payload.template_params：数组直接使用；对象需配置 param_keys 指定顺序
//   2. msg.variables：单变量直接取值，多变量需 param_keys
//   3. 单元素数组 [payload.content || payload.title || "通知"]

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

function valuesByKeys(map, keys) {
    var out = [];
    for (var i = 0; i < keys.length; i++) out.push(s(map[keys[i]]));
    return out;
}

function stringArray(v) {
    var out = [];
    if (!isArray(v)) return out;
    for (var i = 0; i < v.length; i++) out.push(s(v[i]));
    return out;
}

function arrayParams(msg, cfg) {
    var p = msg.payload || {};
    var keys = csv(cfg.param_keys);
    var raw = p.template_params;
    if (isArray(raw)) return { value: stringArray(raw) };
    if (isObject(raw)) {
        if (!keys.length) return { error: "payload.template_params 为对象时必须配置 param_keys 指定参数顺序" };
        return { value: valuesByKeys(raw, keys) };
    }
    var vars = msg.variables || {};
    var varKeys = Object.keys(vars);
    if (varKeys.length) {
        if (keys.length) return { value: valuesByKeys(vars, keys) };
        if (varKeys.length === 1) return { value: [s(vars[varKeys[0]])] };
        return { error: "模板有多个变量，请用 payload.template_params 数组或 config.param_keys 指定顺序" };
    }
    return { value: [messageText(msg)] };
}

function randomHex(n) {
    var chars = "0123456789abcdef";
    var out = "";
    for (var i = 0; i < n; i++) out += chars.charAt(Math.floor(Math.random() * 16));
    return out;
}

function utcStamp() {
    return new Date().toISOString().replace(/\.\d{3}Z$/, "Z");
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
    var base = trim(cfg.app_url).replace(/\/+$/, "");
    if (!base) {
        return { ok: false, retryable: false, error: "缺少 APP 接入地址（app_url）" };
    }
    var resolved = arrayParams(msg, cfg);
    if (resolved.error) {
        return { ok: false, retryable: false, error: resolved.error };
    }

    var created = utcStamp();
    var nonce = randomHex(32);
    var passwordDigest = host.crypto.sha256_base64(nonce + created + s(cfg.app_secret));
    var wsse = 'UsernameToken Username="' + s(cfg.app_key) + '",PasswordDigest="' + passwordDigest +
        '",Nonce="' + nonce + '",Created="' + created + '"';

    var fields = [
        ["from", s(cfg.sender)],
        ["to", phone],
        ["templateId", templateId]
    ];
    if (resolved.value.length > 0) {
        fields.push(["templateParas", host.json.encode(resolved.value)]);
    }
    var statusCallback = trim(cfg.status_callback);
    if (statusCallback) fields.push(["statusCallback", statusCallback]);
    var signature = trim(cfg.signature);
    if (signature) fields.push(["signature", signature]);

    var bodyParts = [];
    for (var i = 0; i < fields.length; i++) {
        bodyParts.push(host.url_encode(fields[i][0]) + "=" + host.url_encode(fields[i][1]));
    }
    var endpoint = base;
    if (endpoint.indexOf("/sms/batchSendSms/v1") < 0) endpoint += "/sms/batchSendSms/v1";
    var call = postHTTP(host, endpoint, {
        headers: {
            "Authorization": 'WSSE realm="SDP",profile="UsernameToken",type="Appkey"',
            "X-WSSE": wsse,
            "Content-Type": "application/x-www-form-urlencoded"
        },
        body: bodyParts.join("&")
    });
    if (call.error) return { ok: false, retryable: call.retryable, error: "HTTP 请求失败: " + call.error };
    var resp = call.resp;

    if (resp.status >= 500 || resp.status === 429) {
        return { ok: false, retryable: true, error: "HTTP " + resp.status + " " + summarize(resp) };
    }
    var j = resp.json;
    if (resp.status >= 200 && resp.status < 300 && j && s(j.code) === "000000") {
        var ext = "";
        if (isArray(j.result) && j.result.length > 0 && j.result[0]) ext = s(j.result[0].smsMsgId);
        return { ok: true, external_id: ext };
    }
    var code = j && j.code ? s(j.code) : "";
    var description = j && j.description ? s(j.description) : summarize(resp);
    return {
        ok: false,
        retryable: false,
        error: "HTTP " + resp.status + (code ? " " + code + ": " : " ") + description
    };
}
