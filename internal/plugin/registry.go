package plugin

import (
	"errors"
	"fmt"
	"sync"

	"github.com/hi-mr-wind/herald/internal/core"
)

// ErrNotRegistered 指定 ID 不在注册表中（Unregister 时返回）。
var ErrNotRegistered = errors.New("plugin: 未注册")

// Registry 是进程内 Provider 注册表：按 ID 唯一，保持注册顺序。
// 注册表只做"存取"，不做加载 —— 加载见 loader.go。
type Registry struct {
	mu    sync.RWMutex
	byID  map[string]core.Provider
	order []string // 注册顺序，保证 List 稳定
}

// NewRegistry 创建一个空注册表。
func NewRegistry() *Registry {
	return &Registry{byID: make(map[string]core.Provider)}
}

// Register 注册一个 Provider。ID 为空或与已有注册重复时返回错误。
func (r *Registry) Register(p core.Provider) error {
	if p == nil {
		return fmt.Errorf("plugin: Register：Provider 不能为 nil")
	}
	id := p.ID()
	if id == "" {
		return fmt.Errorf("plugin: Register：Provider ID 不能为空")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, dup := r.byID[id]; dup {
		return fmt.Errorf("plugin: Register：ID %q 已注册", id)
	}
	r.byID[id] = p
	r.order = append(r.order, id)
	return nil
}

// Get 按 ID 查找 Provider。
func (r *Registry) Get(id string) (core.Provider, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	p, ok := r.byID[id]
	return p, ok
}

// List 按注册顺序返回全部 Provider。
func (r *Registry) List() []core.Provider {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]core.Provider, 0, len(r.order))
	for _, id := range r.order {
		out = append(out, r.byID[id])
	}
	return out
}

// Unregister 移除一个已注册的 Provider（禁用/卸载时用）。
// ID 不在注册表中时返回 ErrNotRegistered（可用 errors.Is 判定）。
func (r *Registry) Unregister(id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.byID[id]; !ok {
		return fmt.Errorf("plugin: Unregister：%s: %w", id, ErrNotRegistered)
	}
	delete(r.byID, id)
	for i, x := range r.order {
		if x == id {
			r.order = append(r.order[:i], r.order[i+1:]...)
			break
		}
	}
	return nil
}

// Replace 覆盖注册：ID 已存在时原位替换（保持注册顺序），不存在时等价 Register。
// 用于升级热生效——在途投递持有的旧 Provider 引用不受影响（引擎取配置快照）。
func (r *Registry) Replace(p core.Provider) error {
	if p == nil {
		return fmt.Errorf("plugin: Replace：Provider 不能为 nil")
	}
	id := p.ID()
	if id == "" {
		return fmt.Errorf("plugin: Replace：Provider ID 不能为空")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.byID[id]; !exists {
		r.order = append(r.order, id)
	}
	r.byID[id] = p
	return nil
}
