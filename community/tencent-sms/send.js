// 腾讯云短信（script-js）。协议参照 sms4j 3.3.6 的 tencent 实现（TC3-HMAC-SHA256）。
// 只做协议适配：重试次数、退避与路由由 Herald 引擎决定。
//
// 模板参数取值顺序：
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

// 腾讯云要求 E.164 格式；大陆 11 位手机号自动补 +86。
function e164(phone) {
    var p = phone.replace(/[\s-]/g, "");
    if (p.charAt(0) === "+") return p;
    if (/^1\d{10}$/.test(p)) return "+86" + p;
    if (/^86\d{11}$/.test(p)) return "+" + p;
    return "+" + p;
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
    var resolved = arrayParams(msg, cfg);
    if (resolved.error) {
        return { ok: false, retryable: false, error: resolved.error };
    }

    var endpoint = trim(cfg.endpoint) || "https://sms.tencentcloudapi.com/";
    var hostMatch = endpoint.match(/^https?:\/\/([^\/]+)/);
    if (!hostMatch) {
        return { ok: false, retryable: false, error: "endpoint 不是合法的 HTTP(S) 地址" };
    }
    var hostHeader = hostMatch[1];
    var afterHost = endpoint.replace(/^https?:\/\/[^\/]+/, "");
    var q = afterHost.indexOf("?");
    if (q >= 0) afterHost = afterHost.substring(0, q);
    var canonicalUri = afterHost || "/";

    var timestamp = String(Math.floor(new Date().getTime() / 1000));
    var date = new Date(Number(timestamp) * 1000).toISOString().slice(0, 10);
    var region = trim(cfg.region) || "ap-guangzhou";
    var action = "SendSms";
    var version = "2021-01-11";
    var service = "sms";
    var contentType = "application/json; charset=utf-8";

    // 先序列化再签名；发送同一字符串，避免请求体与签名原文不一致。
    var body = host.json.encode({
        PhoneNumberSet: [e164(phone)],
        SmsSdkAppId: s(cfg.sdk_app_id),
        SignName: s(cfg.sign_name),
        TemplateId: templateId,
        TemplateParamSet: resolved.value
    });
    var hashedPayload = host.crypto.sha256(body);
    var canonicalHeaders = "content-type:" + contentType + "\nhost:" + hostHeader + "\n";
    var signedHeaders = "content-type;host";
    var canonicalRequest = "POST\n" + canonicalUri + "\n\n" + canonicalHeaders + "\n" + signedHeaders + "\n" + hashedPayload;
    var scope = date + "/" + service + "/tc3_request";
    var stringToSign = "TC3-HMAC-SHA256\n" + timestamp + "\n" + scope + "\n" + host.crypto.sha256(canonicalRequest);

    // 腾讯云 TC3 签名需要把上一轮 HMAC 的原始字节作为下一轮密钥：
    // 宿主 hmac 的 key_encoding/output_encoding=base64 让二进制密钥在脚本间无损传递。
    var secretDate = host.crypto.hmac("sha256", "TC3" + s(cfg.secret_key), date, { output_encoding: "base64" });
    var secretService = host.crypto.hmac("sha256", secretDate, service, { key_encoding: "base64", output_encoding: "base64" });
    var secretSigning = host.crypto.hmac("sha256", secretService, "tc3_request", { key_encoding: "base64", output_encoding: "base64" });
    var signature = host.crypto.hmac("sha256", secretSigning, stringToSign, { key_encoding: "base64", output_encoding: "hex" });
    var authorization = "TC3-HMAC-SHA256 Credential=" + s(cfg.secret_id) + "/" + scope +
        ", SignedHeaders=" + signedHeaders + ", Signature=" + signature;

    var call = postHTTP(host, endpoint, {
        headers: {
            "Authorization": authorization,
            "Content-Type": contentType,
            "X-TC-Action": action,
            "X-TC-Timestamp": timestamp,
            "X-TC-Version": version,
            "X-TC-Region": region
        },
        body: body
    });
    if (call.error) return { ok: false, retryable: call.retryable, error: "HTTP 请求失败: " + call.error };
    var resp = call.resp;

    if (resp.status >= 500 || resp.status === 429) {
        return { ok: false, retryable: true, error: "HTTP " + resp.status + " " + summarize(resp) };
    }
    var j = resp.json;
    var r = j && j.Response ? j.Response : null;
    var set = r && isArray(r.SendStatusSet) ? r.SendStatusSet : [];
    var firstCode = "";
    var firstMessage = "";
    if (r && r.Error) {
        firstCode = s(r.Error.Code);
        firstMessage = s(r.Error.Message);
    } else if (set.length) {
        firstCode = s(set[0].Code);
        firstMessage = s(set[0].Message);
    }
    if (resp.status >= 200 && resp.status < 300 && r && !r.Error && set.length > 0) {
        var allOk = true;
        for (var i = 0; i < set.length; i++) {
            if (s(set[i].Code) !== "Ok") {
                allOk = false;
                firstCode = s(set[i].Code);
                firstMessage = s(set[i].Message);
                break;
            }
        }
        if (allOk) {
            return { ok: true, external_id: s(set[0].SerialNo) || s(r.RequestId) };
        }
    }
    var retryable = /(^|\.)(LimitExceeded|RequestLimitExceeded|InternalError|ServiceUnavailable)/.test(firstCode);
    return {
        ok: false,
        retryable: retryable,
        error: "HTTP " + resp.status + (firstCode ? " " + firstCode + ": " : " ") + (firstMessage || summarize(resp))
    };
}
