package core

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sync/atomic"
	"time"
)

var idSeq uint32

// NewID 生成前缀化、按时间可排序的唯一 ID：
// <prefix>_<13位毫秒hex><2位序列hex><8位随机hex>，例如 msg_0193f2a1b0c007ab。
func NewID(prefix string) string {
	ms := time.Now().UnixMilli()
	var rnd [4]byte
	_, _ = rand.Read(rnd[:])
	seq := atomic.AddUint32(&idSeq, 1)
	return fmt.Sprintf("%s_%013x%02x%s", prefix, ms, byte(seq), hex.EncodeToString(rnd[:]))
}
