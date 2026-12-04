package main

import "testing"

// 冒烟测试:30 天模拟,各核心机制都应工作
func TestSimSmoke(t *testing.T) {
	s := NewSim(42, "plan", false, 30)
	for s.Now < s.Horizon {
		s.Step()
	}
	if s.m.Generated < 30000 {
		t.Fatalf("数据产生量异常: %d", s.m.Generated)
	}
	if s.m.Delivered == 0 {
		t.Fatal("没有任何数据送达")
	}
	if s.m.AckDel == 0 {
		t.Fatal("没有回执返回浮标")
	}
	if s.m.CmdDel != s.m.CmdSent {
		t.Fatalf("指令未全部送达: %d/%d", s.m.CmdDel, s.m.CmdSent)
	}
	if s.m.RepDel == 0 {
		t.Fatal("没有指令回报到达岸站")
	}
	learned := 0
	for _, n := range s.Nodes {
		learned += len(n.Learned)
	}
	if learned == 0 {
		t.Fatal("没有识别出任何规律偶遇")
	}
	// 低电路径应被触发:有浮标跌破阈值、有数据被推迟
	low, def := 0, int64(0)
	for _, n := range s.Nodes {
		if n.Typ == Buoy && n.Batt < LowThresh {
			low++
		}
		def += n.DefBytes
	}
	if low == 0 || def == 0 {
		t.Fatalf("低电机制未触发: 低电浮标=%d 推迟字节=%d", low, def)
	}
	// 计划路由应明显优于仅卫星直发
	d := NewSim(42, "direct", false, 30)
	for d.Now < d.Horizon {
		d.Step()
	}
	if s.m.Delivered <= d.m.Delivered {
		t.Fatalf("计划路由(%d)应优于仅卫星直发(%d)", s.m.Delivered, d.m.Delivered)
	}
}

func TestProphetRuns(t *testing.T) {
	s := NewSim(42, "prophet", false, 30)
	for s.Now < s.Horizon {
		s.Step()
	}
	if s.m.Delivered == 0 {
		t.Fatal("相遇估计模式没有送达")
	}
	if s.m.CopiesMade == 0 {
		t.Fatal("相遇估计模式没有产生副本")
	}
	// 复制份数上限:每送达包的副本数应有限
	ratio := float64(s.m.CopiesMade) / float64(s.m.Delivered)
	if ratio > 6 {
		t.Fatalf("复制失控: 每送达包 %.1f 副本", ratio)
	}
}
