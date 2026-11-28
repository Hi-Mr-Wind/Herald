package flow

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"

	"github.com/expr-lang/expr"
	"github.com/expr-lang/expr/vm"

	"github.com/hi-mr-wind/herald/internal/core"
)

// exprEnvShape 记录运行期 env 的键（文档用途；编译期用 AllowUndefinedVariables
// 全动态类型检查 —— payload/item 等都是动态 JSON，静态类型检查只会误伤，
// 语法错误仍由编译器拦截）。
var exprEnvShape = map[string]any{
	"payload":   map[string]any{},
	"variables": map[string]string{},
	"params":    map[string]any{},
	"priority":  "",
	"target":    []core.Target{},
	"item":      nil,
	"index":     0,
	"nodes":     map[string]any{},
}

// exprCache 全局编译缓存：同一（kind, 源码, 额外变量名集）只编译一次。
var exprCache sync.Map

// compileEnvShape 按额外变量名组装编译期环境形状。
func compileEnvShape(extraNames []string) map[string]any {
	shape := make(map[string]any, len(exprEnvShape)+len(extraNames))
	for k, v := range exprEnvShape {
		shape[k] = v
	}
	for _, name := range extraNames {
		if name == "" || name == "item" || name == "index" {
			continue
		}
		shape[name] = nil
	}
	return shape
}

// compileExpr 编译表达式（带缓存）。kind 为 "bool" 时用 expr.AsBool() 收紧结果类型；
// extraNames 为上下文额外变量名（loop.as 自定义绑定名），参与缓存键。
func compileExpr(kind, src string, extraNames []string) (*vm.Program, error) {
	key := kind + "\x00" + src + "\x00" + strings.Join(extraNames, "\x01")
	if v, ok := exprCache.Load(key); ok {
		return v.(*vm.Program), nil
	}
	opts := []expr.Option{expr.AllowUndefinedVariables()}
	if kind == "bool" {
		opts = append(opts, expr.AsBool())
	}
	prog, err := expr.Compile(src, opts...)
	if err != nil {
		return nil, fmt.Errorf("表达式 %q 编译失败: %w", src, err)
	}
	exprCache.Store(key, prog)
	return prog, nil
}

// evalExpr 编译并求值表达式，返回原始结果。
func evalExpr(kind, src string, env map[string]any, extraNames []string) (any, error) {
	prog, err := compileExpr(kind, src, extraNames)
	if err != nil {
		return nil, err
	}
	out, err := expr.Run(prog, env)
	if err != nil {
		return nil, fmt.Errorf("表达式 %q 求值失败: %w", src, err)
	}
	return out, nil
}

// evalBool 求值 bool 表达式（condition 用）。
func evalBool(src string, env map[string]any, extraNames []string) (bool, error) {
	out, err := evalExpr("bool", src, env, extraNames)
	if err != nil {
		return false, err
	}
	b, ok := out.(bool)
	if !ok {
		return false, fmt.Errorf("表达式 %q 结果不是 bool（得到 %T）", src, out)
	}
	return b, nil
}

// evalString 求值字符串表达式（switch 用）：非字符串标量按 %v 转换。
func evalString(src string, env map[string]any, extraNames []string) (string, error) {
	out, err := evalExpr("any", src, env, extraNames)
	if err != nil {
		return "", err
	}
	switch v := out.(type) {
	case string:
		return v, nil
	case nil:
		return "", nil
	default:
		return fmt.Sprintf("%v", v), nil
	}
}

// evalList 求值列表表达式（loop.over 用）：反射展开任意切片/数组为 []any。
// evalCount 解析 loop 的 count：数字字面量或求值为整数的表达式。
func evalCount(raw json.RawMessage, env map[string]any, extraNames []string) (int, error) {
	var num json.Number
	if err := json.Unmarshal(raw, &num); err == nil {
		n, err := num.Int64()
		if err != nil {
			return 0, fmt.Errorf("loop.count 不是整数: %s", num)
		}
		return int(n), nil
	}
	var src string
	if err := json.Unmarshal(raw, &src); err != nil {
		return 0, fmt.Errorf("loop.count 必须是整数或表达式字符串")
	}
	out, err := evalExpr("loop.count", src, env, extraNames)
	if err != nil {
		return 0, err
	}
	switch v := out.(type) {
	case int:
		return v, nil
	case int64:
		return int(v), nil
	case float64:
		return int(v), nil
	}
	return 0, fmt.Errorf("loop.count 求值结果不是数字: %T", out)
}

func evalList(src string, env map[string]any, extraNames []string) ([]any, error) {
	out, err := evalExpr("any", src, env, extraNames)
	if err != nil {
		return nil, err
	}
	if out == nil {
		return nil, nil
	}
	if l, ok := out.([]any); ok {
		return l, nil
	}
	rv := reflect.ValueOf(out)
	if rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array {
		return nil, fmt.Errorf("表达式 %q 结果不是列表（得到 %T）", src, out)
	}
	l := make([]any, rv.Len())
	for i := 0; i < rv.Len(); i++ {
		l[i] = rv.Index(i).Interface()
	}
	return l, nil
}

// sortedExtras 从 spec 提取全部 loop.as 自定义绑定名（排序去重，供编译缓存键使用）。
func sortedExtras(spec core.PipelineSpec) []string {
	seen := map[string]bool{}
	for _, n := range spec.Nodes {
		if n.Type != TypeLoop {
			continue
		}
		var w loopWith
		if err := parseWith(n, &w); err != nil {
			continue
		}
		as := w.As
		if as == "" {
			as = "item"
		}
		if as != "item" && as != "index" {
			seen[as] = true
		}
	}
	if len(seen) == 0 {
		return nil
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
