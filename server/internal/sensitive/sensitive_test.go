package sensitive

import "testing"

func TestHit(t *testing.T) {
	c := New([]string{"赌博", "fuck"})
	if hit, term := c.Hit("我要赌博"); !hit || term != "赌博" {
		t.Fatalf("Hit(赌博) = %v,%q", hit, term)
	}
	// 大小写折叠由 normalize.Username 负责；匹配器只接收已归一化文本。
	if hit, term := c.Hit("fuck"); !hit || term != "fuck" {
		t.Fatalf("Hit(fuck) = %v,%q", hit, term)
	}
	if hit, _ := c.Hit("正常用户名"); hit {
		t.Fatalf("Hit(正常) = true, want false")
	}
}

func TestHitEmptyTerm(t *testing.T) {
	c := New([]string{""})
	if hit, _ := c.Hit("anything"); hit {
		t.Fatalf("empty term should never hit")
	}
}
