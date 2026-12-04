package main

import (
	"fmt"
	"time"
)

var debugSim = false

type benchRow struct {
	name        string
	delivered   int
	generated   int
	rate        float64
	avgLat      float64
	p95Lat      float64
	copies      int
	wasted      int
	extraCopy   float64
	storagePeak int
	expired     int
	ackRate     float64
	cmdDel      int
	cmdSent     int
	repDel      int
	elapsed     time.Duration
}

func runOne(seed int64, mode string, inaccurate bool, days int) benchRow {
	s := NewSim(seed, mode, inaccurate, days)
	start := time.Now()
	for s.Now < s.Horizon {
		s.Step()
	}
	el := time.Since(start)
	if debugSim {
		var bufBuoy, bufBoat, bufSat, bufShore int
		ackAt := [4]int{}
		for _, n := range s.Nodes {
			switch n.Typ {
			case Buoy:
				bufBuoy += len(n.Buffer)
			case Boat:
				bufBoat += len(n.Buffer)
			case Satellite:
				bufSat += len(n.Buffer)
			case Shore:
				bufShore += len(n.Buffer)
			}
			for _, p := range n.Buffer {
				if p.Kind == KindAck {
					ackAt[n.Typ]++
				}
			}
		}
		fmt.Printf("    [debug] txSat=%d txBoat=%d txBuoy=%d | 末尾缓存 浮标=%d 船=%d 卫星=%d 岸站=%d | 过期按类型=%v | ACK在 浮标%d 船%d 卫星%d 岸站%d\n",
			s.txSat, s.txBoat, s.txBuoy, bufBuoy, bufBoat, bufSat, bufShore, s.expiredByKind, ackAt[0], ackAt[1], ackAt[2], ackAt[3])
	}
	rate := 0.0
	if s.m.Generated > 0 {
		rate = float64(s.m.Delivered) / float64(s.m.Generated) * 100
	}
	extra := 0.0
	if s.m.Delivered > 0 {
		extra = float64(s.m.CopiesMade) / float64(s.m.Delivered)
	}
	ackRate := 0.0
	if s.m.AckSent > 0 {
		ackRate = float64(s.m.AckDel) / float64(s.m.AckSent) * 100
	}
	name := mode
	if inaccurate {
		name += "+计划不准"
	} else {
		name += "+计划准确"
	}
	return benchRow{
		name: name, delivered: s.m.Delivered, generated: s.m.Generated,
		rate: rate, avgLat: s.avgLatency(), p95Lat: s.p95Latency(),
		copies: s.m.CopiesMade, wasted: s.m.WastedCopies, extraCopy: extra,
		storagePeak: s.m.StoragePeak, expired: s.m.Expired,
		ackRate: ackRate, cmdDel: s.m.CmdDel, cmdSent: s.m.CmdSent, repDel: s.m.RepDel,
		elapsed: el,
	}
}

func runBench(seed int64, days int) {
	fmt.Printf("固定种子 %d,模拟 %d 天,300 浮标 + 25 船 + 4 卫星 + 1 岸站\n\n", seed, days)
	cfgs := []struct {
		mode       string
		inaccurate bool
		label      string
	}{
		{"direct", false, "仅卫星直发(基线)"},
		{"plan", false, "计划路由·计划准确"},
		{"prophet", false, "相遇估计·计划准确"},
		{"direct", true, "仅卫星直发·计划不准"},
		{"plan", true, "计划路由·计划不准"},
		{"prophet", true, "相遇估计·计划不准"},
	}
	var rows []benchRow
	for _, c := range cfgs {
		r := runOne(seed, c.mode, c.inaccurate, days)
		r.name = c.label
		rows = append(rows, r)
		fmt.Printf("  [完成] %-18s 送达率 %.1f%%  耗时 %v\n", c.label, r.rate, r.elapsed.Round(time.Millisecond))
	}
	fmt.Println()
	fmt.Println("| 方案 | 送达率 | 平均延迟(h) | P95延迟(h) | 多余复制/送达包 | 冗余送达 | 存储峰值(KB) | 过期丢弃 | 回执返回率 | 指令送达 | 指令回报 |")
	fmt.Println("|---|---|---|---|---|---|---|---|---|---|---|")
	for _, r := range rows {
		fmt.Printf("| %s | %.1f%% (%d/%d) | %.1f | %.1f | %.2f | %d | %d | %d | %.1f%% | %d/%d | %d |\n",
			r.name, r.rate, r.delivered, r.generated, r.avgLat, r.p95Lat,
			r.extraCopy, r.wasted, r.storagePeak/1024, r.expired,
			r.ackRate, r.cmdDel, r.cmdSent, r.repDel)
	}
}
