package sqlstore

import (
	"strconv"
	"strings"
)

// placeholders 生成 n 个 ? 占位符（", " 连接），用于 IN 子句等动态参数列表。
// 参数值始终通过占位符传入，杜绝 SQL 注入。
func placeholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.Repeat("?, ", n-1) + "?"
}

// rebind 将 SQL 模板转换为 PostgreSQL 可执行形式：
//   - ? 占位符转为 $1..$n；
//   - 反引号引用的标识符（如 `key`，MySQL 保留字）转为双引号形式（"key"）。
//
// MySQL 直接使用 ? 与反引号，无需转换；本函数仅在 postgres 驱动下调用。
func rebind(query string) string {
	buf := make([]byte, 0, len(query)+8)
	n := 0
	for i := 0; i < len(query); i++ {
		switch query[i] {
		case '?':
			n++
			buf = append(buf, '$')
			buf = strconv.AppendInt(buf, int64(n), 10)
		case '`':
			buf = append(buf, '"')
		default:
			buf = append(buf, query[i])
		}
	}
	return string(buf)
}
