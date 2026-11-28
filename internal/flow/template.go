package flow

import (
	"encoding/json"
	"fmt"
	"strings"
	"text/template"
)

// tplFuncs 模板函数集（与插件层同款：json/default/lower/upper/trim）。
var tplFuncs = template.FuncMap{
	"json":    tplJSON,
	"default": tplDefault,
	"lower":   strings.ToLower,
	"upper":   strings.ToUpper,
	"trim":    strings.TrimSpace,
}

// tplContextNames 是模板上下文的标准名（除 {{ .item }} 点号形式外，
// 也支持 {{ item }} 裸名形式 —— 以零参函数别名注册）。
var tplContextNames = []string{"payload", "variables", "params", "priority", "target", "item", "index", "nodes"}

// templateFuncs 组装模板函数集：插件层同款 + 上下文名零参别名。
// resolve 非 nil 时闭包取实际值（渲染期）；nil 时占位（仅解析校验期）。
func templateFuncs(names []string, resolve func(string) any) template.FuncMap {
	fm := make(template.FuncMap, len(tplFuncs)+len(names))
	for k, v := range tplFuncs {
		fm[k] = v
	}
	for _, n := range names {
		if n == "" {
			continue
		}
		if _, dup := fm[n]; dup {
			continue
		}
		name := n
		if resolve != nil {
			fm[name] = func() any { return resolve(name) }
		} else {
			fm[name] = func() any { return nil }
		}
	}
	return fm
}

// tplJSON 把任意值编码为 JSON 文本。
func tplJSON(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("json 编码失败: %w", err)
	}
	return string(b), nil
}

// tplDefault 实现 {{ default v fallback }}：v 为 nil 或空串时返回 fallback。
func tplDefault(v, fallback any) any {
	if v == nil {
		return fallback
	}
	if s, ok := v.(string); ok && s == "" {
		return fallback
	}
	return v
}

// parseTpl 解析模板（校验用，不上下文取值）；missingkey=zero 让缺失键以 nil 参与渲染。
// extraNames 为上下文额外名（loop.as 自定义绑定名）。
func parseTpl(name, text string, extraNames []string) (*template.Template, error) {
	names := append(append([]string{}, tplContextNames...), extraNames...)
	t, err := template.New(name).Funcs(templateFuncs(names, nil)).Option("missingkey=zero").Parse(text)
	if err != nil {
		return nil, fmt.Errorf("解析模板 %s: %w", name, err)
	}
	return t, nil
}

// renderTemplate 解析并渲染 Go 模板为字符串。data 为模板上下文
// （payload/variables/nodes/item/params/target/index 等）。
func renderTemplate(name, text string, data map[string]any, extraNames []string) (string, error) {
	names := make([]string, 0, len(data)+len(extraNames))
	for k := range data {
		names = append(names, k)
	}
	names = append(names, extraNames...)
	resolve := func(n string) any { return data[n] }
	t, err := template.New(name).Funcs(templateFuncs(names, resolve)).Option("missingkey=zero").Parse(text)
	if err != nil {
		return "", fmt.Errorf("解析模板 %s: %w", name, err)
	}
	var sb strings.Builder
	if err := t.Execute(&sb, data); err != nil {
		return "", fmt.Errorf("渲染模板 %s: %w", name, err)
	}
	return sb.String(), nil
}
