// 阿里云短信（script-js）。协议参照 sms4j 3.3.6 的 aliyun 实现并按其官方 RPC 规则校验。
// 只做协议适配：重试次数、退避与路由由 Herald 引擎决定。
//
// 模板参数取值顺序：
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

function nonce() {
    return String(new Date().getTime()) + String(Math.floor(Math.random() * 1e12));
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
    var resolved = namedParams(msg, cfg);
    if (resolved.error) {
        return { ok: false, retryable: false, error: resolved.error };
    }

    var api = {
        Format: "JSON",
        Version: "2017-05-25",
        AccessKeyId: s(cfg.access_key_id),
        SignatureMethod: "HMAC-SHA1",
        SignatureVersion: "1.0",
        SignatureNonce: nonce(),
        Timestamp: utcStamp(),
        RegionId: trim(cfg.region_id) || "cn-hangzhou",
        Action: "SendSms",
        PhoneNumbers: phone,
        SignName: s(cfg.sign_name),
        TemplateCode: templateId,
        TemplateParam: host.json.encode(resolved.value)
    };

    // 阿里云 RPC 签名：参数名按字典序，RFC3986 编码后拼 CanonicalizedQueryString。
    var keys = Object.keys(api).sort();
    var canonical = [];
    var i;
    for (i = 0; i < keys.length; i++) {
        canonical.push(host.url_encode(keys[i]) + "=" + host.url_encode(s(api[keys[i]])));
    }
    var stringToSign = "POST&" + host.url_encode("/") + "&" + host.url_encode(canonical.join("&"));
    api.Signature = host.crypto.hmac_sha1_base64(s(cfg.access_key_secret) + "&", stringToSign);

    // 全部参数以 application/x-www-form-urlencoded 放入 POST body。
    var bodyPairs = [];
    var bodyKeys = Object.keys(api);
    for (i = 0; i < bodyKeys.length; i++) {
        bodyPairs.push(host.url_encode(bodyKeys[i]) + "=" + host.url_encode(s(api[bodyKeys[i]])));
    }
    var endpoint = trim(cfg.endpoint) || "https://dysmsapi.aliyuncs.com/";
    var call = postHTTP(host, endpoint, {
        headers: { "Content-Type": "application/x-www-form-urlencoded" },
        body: bodyPairs.join("&")
    });
    if (call.error) return { ok: false, retryable: call.retryable, error: "HTTP 请求失败: " + call.error };
    var resp = call.resp;

    if (resp.status >= 500 || resp.status === 429) {
        return { ok: false, retryable: true, error: "HTTP " + resp.status + " " + summarize(resp) };
    }
    var j = resp.json;
    if (resp.status >= 200 && resp.status < 300 && j && j.Code === "OK") {
        return { ok: true, external_id: s(j.BizId) };
    }
    var code = j && j.Code ? s(j.Code) : "";
    var message = j && j.Message ? s(j.Message) : summarize(resp);
    var retryable = code === "isv.BUSINESS_LIMIT_CONTROL" || code === "isv.SYSTEM_ERROR" || code === "Throttling" || code === "ServiceUnavailable";
    return {
        ok: false,
        retryable: retryable,
        error: "HTTP " + resp.status + (code ? " " + code + ": " : " ") + message
    };
}
