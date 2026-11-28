// mqtt-generic 插件入口（script-js）：把通知发布为一条 MQTT 消息。
// 仅发布（outbound）：订阅/消费请用工作流的 MQTT 触发器，本插件不收消息。
//
// topic：cfg.topic_template 非空则按模板渲染（text/template，可用 {{ .msg.target }}），
//        否则直接用 msg.target 作为 topic。
// payload：cfg.payload_template 非空则按模板渲染，
//          否则为消息 JSON 信封 {id, target, format, payload, attachments}。
// qos/retain 取渠道配置；qos 仅支持 0|1。
function send(msg, cfg, host) {
    var topic = cfg.topic_template
        ? host.render(cfg.topic_template, { msg: msg })
        : msg.target;
    var payload;
    if (cfg.payload_template) {
        payload = host.render(cfg.payload_template, { msg: msg });
    } else {
        payload = host.json.encode({
            id: msg.id || (msg.metadata && msg.metadata.id) || "",
            target: msg.target,
            format: msg.format,
            payload: msg.payload,
            attachments: msg.attachments
        });
    }

    var b = brokerOf(cfg);
    var opts = {
        host: b.host,
        port: b.port,
        topic: topic,
        payload: payload,
        qos: cfg.qos === undefined || cfg.qos === null ? 0 : cfg.qos,
        retain: !!cfg.retain
    };
    if (b.tls) opts.tls = true;
    if (cfg.client_id) opts.client_id = cfg.client_id;
    if (cfg.username) opts.username = cfg.username;
    if (cfg.password) opts.password = cfg.password;

    try {
        host.mqtt.publish(opts);
    } catch (e) {
        var s = String((e && e.message) || e);
        // 鉴权失败 / topic 非法 / QoS 不支持 → 不可重试；
        // 连接失败 / 超时 / 断线 / PUBACK 超时 → 可重试（引擎决定重试次数）。
        var fatal = s.indexOf("鉴权失败") >= 0 ||
            s.indexOf("topic 非法") >= 0 ||
            s.indexOf("QoS") >= 0;
        return { ok: false, retryable: !fatal, error: s };
    }
    return { ok: true, external_id: topic + "/" + opts.qos };
}

// brokerOf 解析连接参数：cfg.host/cfg.port 优先；cfg.broker 形如
// [tcp://|ssl://]host[:port]（ssl/tls/mqtts/mqtt+ssl/tcps 前缀隐含 tls=true）。
// port 缺省：tls 时 8883，否则 1883。
function brokerOf(cfg) {
    var h = cfg.host;
    var p = cfg.port;
    var tls = !!cfg.tls;
    if (!h && cfg.broker) {
        var s = String(cfg.broker).trim();
        var m = s.match(/^([a-z+]+):\/\/(.*)$/i);
        if (m) {
            var scheme = m[1].toLowerCase();
            if (scheme === "ssl" || scheme === "tls" || scheme === "mqtts" ||
                scheme === "mqtt+ssl" || scheme === "tcps") {
                tls = true;
            }
            s = m[2];
        }
        var i = s.lastIndexOf(":");
        if (i > 0 && s.indexOf(":") === i) { // host:port（不含 IPv6 字面量）
            h = s.substring(0, i);
            p = parseInt(s.substring(i + 1), 10);
        } else {
            h = s;
        }
    }
    if (!h) {
        throw new TypeError("mqtt-generic: 需要配置 broker 或 host");
    }
    if (!p) {
        p = tls ? 8883 : 1883;
    }
    return { host: h, port: p, tls: tls };
}
