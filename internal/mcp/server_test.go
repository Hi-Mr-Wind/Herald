package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// allToolNames 是工具清单全集（22 个），tools/list 断言用。
var allToolNames = []string{
	"route_list", "route_get", "channel_list", "channel_get",
	"message_list", "message_get", "run_list", "run_get",
	"plugin_list", "plugin_get_config", "metrics_summary", "log_query", "audit_list",
	"notify_send", "route_apply", "channel_apply", "channel_test",
	"plugin_install", "plugin_upload", "message_replay",
	"plugin_dev_guide", "plugin_scaffold",
}

// TestToolsListAllSchemas ④tools/list 返回全部工具与参数 JSON Schema。
func TestToolsListAllSchemas(t *testing.T) {
	h := newHarness(t, stubOK)
	res, err := h.cs.ListTools(context.Background(), &mcpsdk.ListToolsParams{})
	if err != nil {
		t.Fatalf("tools/list: %v", err)
	}

	got := map[string]*mcpsdk.Tool{}
	for _, tool := range res.Tools {
		got[tool.Name] = tool
	}
	want := map[string]bool{}
	for _, n := range allToolNames {
		want[n] = true
	}
	gotNames := make([]string, 0, len(got))
	for n := range got {
		gotNames = append(gotNames, n)
	}
	sort.Strings(gotNames)
	if !reflect.DeepEqual(gotNames, sortedCopy(allToolNames)) {
		t.Fatalf("工具清单 = %v，期望 %v", gotNames, sortedCopy(allToolNames))
	}

	for name, tool := range got {
		if tool.Description == "" {
			t.Fatalf("工具 %s 缺描述", name)
		}
		// 每个工具都必须带合法 JSON Schema（object 根 + properties）。
		raw, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatalf("工具 %s schema 无法序列化: %v", name, err)
		}
		var schema map[string]any
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatalf("工具 %s schema 不是合法 JSON: %v\n%s", name, err, raw)
		}
		if schema["type"] != "object" {
			t.Fatalf("工具 %s schema 根类型应为 object: %v", name, schema["type"])
		}
		if _, ok := schema["properties"]; !ok {
			t.Fatalf("工具 %s schema 缺 properties", name)
		}
	}

	// 写工具的关键契约：notify_send 的 dry_run 缺省 true。
	ns := schemaOf(t, got["notify_send"])
	dryRun := propertyOf(t, ns, "dry_run")
	if dryRun["default"] != true {
		t.Fatalf("notify_send.dry_run schema 缺省应为 true: %v", dryRun)
	}
	if !equalStringSets(requiredOf(t, ns), []string{"route_id", "payload"}) {
		t.Fatalf("notify_send required = %v", requiredOf(t, ns))
	}
	ra := schemaOf(t, got["route_apply"])
	if !equalStringSets(requiredOf(t, ra), []string{"id", "name", "channel_ids"}) {
		t.Fatalf("route_apply required = %v", requiredOf(t, ra))
	}
	ca := schemaOf(t, got["channel_apply"])
	if !equalStringSets(requiredOf(t, ca), []string{"id", "provider_id", "name", "config"}) {
		t.Fatalf("channel_apply required = %v", requiredOf(t, ca))
	}
	// 危险性说明抽查。
	if !strings.Contains(got["notify_send"].Description, "dry_run") {
		t.Fatal("notify_send 描述应说明 dry_run 安全缺省")
	}
	if !strings.Contains(got["plugin_upload"].Description, "未实现") {
		t.Fatal("plugin_upload 描述应注明未实现")
	}
}

// TestInitializeHandshake ⑤initialize 握手（SDK 客户端完整走 initialize + initialized）。
func TestInitializeHandshake(t *testing.T) {
	h := newHarness(t, stubOK)
	info := h.cs.InitializeResult()
	if info == nil {
		t.Fatal("initialize 握手未返回 InitializeResult")
	}
	if info.ServerInfo.Name != serverName {
		t.Fatalf("serverInfo.name = %q，期望 %q", info.ServerInfo.Name, serverName)
	}
	if info.ServerInfo.Version != Version {
		t.Fatalf("serverInfo.version = %q，期望 %q", info.ServerInfo.Version, Version)
	}
	if info.ProtocolVersion == "" {
		t.Fatal("protocolVersion 不应为空")
	}
}

// —— 换行分隔 JSON-RPC 2.0 线格式握手（stdio 传输等价的裸协议测试）——

// wireTransport 把测试管道包装成 mcp.Transport。
type wireTransport struct{ conn *wireConn }

func (t *wireTransport) Connect(context.Context) (mcpsdk.Connection, error) { return t.conn, nil }

// wireConn 在管道上实现换行分隔 JSON-RPC 2.0 帧（与 stdio 传输同格式）。
type wireConn struct {
	in  *io.PipeReader
	out *io.PipeWriter
	rd  *bufio.Reader
}

func (c *wireConn) Read(context.Context) (jsonrpc.Message, error) {
	line, err := c.rd.ReadBytes('\n')
	if err != nil {
		return nil, err
	}
	return jsonrpc.DecodeMessage([]byte(strings.TrimSpace(string(line))))
}

func (c *wireConn) Write(_ context.Context, msg jsonrpc.Message) error {
	b, err := jsonrpc.EncodeMessage(msg)
	if err != nil {
		return err
	}
	_, err = c.out.Write(append(b, '\n'))
	return err
}

func (c *wireConn) Close() error {
	_ = c.in.Close()
	return c.out.Close()
}

func (c *wireConn) SessionID() string { return "wire-test" }

// TestWireNewlineJSONRPC ⑤裸线格式：换行分隔 JSON-RPC 2.0 的
// initialize → notifications/initialized → tools/list 全握手。
func TestWireNewlineJSONRPC(t *testing.T) {
	client := NewClient(Config{BaseURL: "http://127.0.0.1:0", APIKey: "test-key-never-echo"})
	srv := NewServer(client)

	toSrvR, toSrvW := io.Pipe() // 测试 → 服务端
	toCliR, toCliW := io.Pipe() // 服务端 → 测试
	conn := &wireConn{in: toSrvR, out: toCliW, rd: bufio.NewReader(toSrvR)}
	ss, err := srv.Connect(context.Background(), &wireTransport{conn}, nil)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer func() { _ = ss.Close() }()

	reader := bufio.NewReader(toCliR)
	send := func(line string) {
		t.Helper()
		if _, err := io.WriteString(toSrvW, line+"\n"); err != nil {
			t.Fatalf("写入请求失败: %v", err)
		}
	}
	// 读取一行响应，并校验是合法 JSON-RPC 2.0 对象（或跳过无 id 通知）。
	readResp := func(id float64) map[string]any {
		t.Helper()
		for {
			line, err := reader.ReadBytes('\n')
			if err != nil {
				t.Fatalf("读取响应失败: %v", err)
			}
			if !json.Valid(line) {
				t.Fatalf("响应不是合法 JSON（换行分隔帧要求每行一个 JSON）: %q", line)
			}
			var msg map[string]any
			if err := json.Unmarshal(line, &msg); err != nil {
				t.Fatalf("响应解析失败: %v", err)
			}
			if msg["jsonrpc"] != "2.0" {
				t.Fatalf("jsonrpc 版本 = %v，期望 \"2.0\"", msg["jsonrpc"])
			}
			if gotID, ok := msg["id"].(float64); ok && gotID == id {
				return msg
			}
			// 服务端主动消息（无 id）先跳过。
		}
	}

	// ① initialize
	send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"wire-test","version":"0.0.1"}}}`)
	init := readResp(1)
	result, ok := init["result"].(map[string]any)
	if !ok {
		t.Fatalf("initialize 无 result: %v", init)
	}
	info, _ := result["serverInfo"].(map[string]any)
	if info["name"] != serverName {
		t.Fatalf("serverInfo.name = %v，期望 %q", info["name"], serverName)
	}
	if _, ok := result["protocolVersion"].(string); !ok {
		t.Fatalf("protocolVersion 缺失: %v", result)
	}

	// ② notifications/initialized（通知：无 id、无响应）
	send(`{"jsonrpc":"2.0","method":"notifications/initialized","params":{}}`)

	// ③ tools/list
	send(`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`)
	list := readResp(2)
	listResult, ok := list["result"].(map[string]any)
	if !ok {
		t.Fatalf("tools/list 无 result: %v", list)
	}
	tools, ok := listResult["tools"].([]any)
	if !ok {
		t.Fatalf("tools/list result.tools 不是数组: %v", listResult)
	}
	if len(tools) != len(allToolNames) {
		t.Fatalf("tools/list 返回 %d 个工具，期望 %d", len(tools), len(allToolNames))
	}
	names := map[string]bool{}
	for _, item := range tools {
		m, _ := item.(map[string]any)
		name, _ := m["name"].(string)
		names[name] = true
		if _, ok := m["inputSchema"]; !ok {
			t.Fatalf("工具 %s 缺 inputSchema", name)
		}
	}
	for _, n := range allToolNames {
		if !names[n] {
			t.Fatalf("tools/list 缺工具 %s", n)
		}
	}

	// 收尾：关闭入端让服务端读到 EOF（会话由 defer 关闭）。
	_ = toSrvW.Close()
}

// —— schema 断言辅助 ——

func schemaOf(t *testing.T, tool *mcpsdk.Tool) map[string]any {
	t.Helper()
	raw, err := json.Marshal(tool.InputSchema)
	if err != nil {
		t.Fatalf("schema 序列化失败: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("schema 解析失败: %v", err)
	}
	return m
}

func propertyOf(t *testing.T, schema map[string]any, name string) map[string]any {
	t.Helper()
	props, _ := schema["properties"].(map[string]any)
	p, ok := props[name].(map[string]any)
	if !ok {
		t.Fatalf("schema 缺属性 %s", name)
	}
	return p
}

func requiredOf(t *testing.T, schema map[string]any) []string {
	t.Helper()
	req, _ := schema["required"].([]any)
	out := make([]string, 0, len(req))
	for _, r := range req {
		out = append(out, fmt.Sprint(r))
	}
	return out
}

func equalStringSets(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	as := sortedCopy(a)
	bs := sortedCopy(b)
	for i := range as {
		if as[i] != bs[i] {
			return false
		}
	}
	return true
}

func sortedCopy(in []string) []string {
	out := make([]string, len(in))
	copy(out, in)
	sort.Strings(out)
	return out
}
