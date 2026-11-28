package sqlstore

import "testing"

// TestEscapeLikePattern 验证 LIKE 字面量转义：\ % _ 前加反斜杠，其余原样。
func TestEscapeLikePattern(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"hello", "hello"},
		{"100%", `100\%`},
		{"a_b", `a\_b`},
		{`back\slash`, `back\\slash`},
		{`50%_x\`, `50\%\_x\\`},
		{"中文 100%", `中文 100\%`},
	} {
		if got := escapeLikePattern(tc.in); got != tc.want {
			t.Errorf("escapeLikePattern(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// TestQCondition 验证检索条件形状：小写化的转义子串模式 + 固定条件。
func TestQCondition(t *testing.T) {
	cond, pat := qCondition("Deploy 100%_X")
	if cond != "LOWER(CAST(payload AS TEXT)) LIKE ?" {
		t.Fatalf("条件形状不符: %q", cond)
	}
	if pat != `%deploy 100\%\_x%` {
		t.Fatalf("模式应小写并转义, got %q", pat)
	}
}
